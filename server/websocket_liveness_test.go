package server

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/komari-monitor/komari-agent/ws"
)

func saveWebSocketLivenessVars(t *testing.T) {
	t.Helper()
	origHeartbeat := wsHeartbeatInterval
	origPongWait := wsPongWait
	origWriteWait := wsWriteWait
	origPostReportTimeout := postReportTimeout
	origPostPullTimeout := postPullTimeout
	origUpdateBasicInfo := updateBasicInfoFn
	origEndpoint := flags.Endpoint
	origToken := flags.Token
	origReconnectInterval := flags.ReconnectInterval
	t.Cleanup(func() {
		wsHeartbeatInterval = origHeartbeat
		wsPongWait = origPongWait
		wsWriteWait = origWriteWait
		postReportTimeout = origPostReportTimeout
		postPullTimeout = origPostPullTimeout
		updateBasicInfoFn = origUpdateBasicInfo
		flags.Endpoint = origEndpoint
		flags.Token = origToken
		flags.ReconnectInterval = origReconnectInterval
	})
}

func TestWebSocketReadDeadlineTriggersWithoutPong(t *testing.T) {
	saveWebSocketLivenessVars(t)
	wsHeartbeatInterval = 40 * time.Millisecond
	wsPongWait = 150 * time.Millisecond
	wsWriteWait = 100 * time.Millisecond

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		// Intentionally suppress Pong replies to simulate a half-open NAT drop.
		c.SetPingHandler(func(string) error { return nil })
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, err := connectWebSocket(wsURL)
	if err != nil {
		t.Fatalf("connectWebSocket failed: %v", err)
	}
	defer conn.Close()

	done := make(chan struct{})
	go handleWebSocketMessages(conn, done)

	stopPing := make(chan struct{})
	defer close(stopPing)
	go func() {
		tk := time.NewTicker(wsHeartbeatInterval)
		defer tk.Stop()
		for {
			select {
			case <-stopPing:
				return
			case <-tk.C:
				_ = conn.WriteMessage(websocket.PingMessage, nil)
			}
		}
	}()

	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("handleWebSocketMessages did not time out when peer suppressed Pong")
	}
}

func TestWebSocketStaysAliveWithPong(t *testing.T) {
	saveWebSocketLivenessVars(t)
	wsHeartbeatInterval = 40 * time.Millisecond
	wsPongWait = 180 * time.Millisecond
	wsWriteWait = 100 * time.Millisecond

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	conn, err := connectWebSocket(wsURL)
	if err != nil {
		t.Fatalf("connectWebSocket failed: %v", err)
	}
	defer conn.Close()

	done := make(chan struct{})
	go handleWebSocketMessages(conn, done)

	stopPing := make(chan struct{})
	go func() {
		tk := time.NewTicker(wsHeartbeatInterval)
		defer tk.Stop()
		for {
			select {
			case <-stopPing:
				return
			case <-tk.C:
				_ = conn.WriteMessage(websocket.PingMessage, nil)
			}
		}
	}()

	timer := time.NewTimer(350 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-done:
		close(stopPing)
		t.Fatal("connection closed despite receiving Pong replies")
	case <-timer.C:
	}
	close(stopPing)
	_ = conn.Close()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("handleWebSocketMessages did not exit after Close")
	}
}

func TestSafeConnWriteTimeoutFailsOnStalledPeer(t *testing.T) {
	clientPipe, serverPipe := net.Pipe()
	defer clientPipe.Close()
	defer serverPipe.Close()

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srvDone := make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		// Stop reading immediately so subsequent writes stall on net.Pipe.
		<-srvDone
	}))
	defer close(srvDone)
	go func() {
		_ = http.Serve(&singleConnListener{conn: serverPipe}, srv.Config.Handler)
	}()

	dialer := websocket.Dialer{
		HandshakeTimeout: time.Second,
		NetDialContext: func(context.Context, string, string) (net.Conn, error) {
			return clientPipe, nil
		},
	}
	rawConn, _, err := dialer.Dial("ws://pipe.local/ws", nil)
	if err != nil {
		t.Fatalf("pipe dial failed: %v", err)
	}
	safeConn := ws.NewSafeConn(rawConn)
	safeConn.SetWriteTimeout(60 * time.Millisecond)

	start := time.Now()
	err = safeConn.WriteMessage(websocket.TextMessage, []byte("stalled-payload"))
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected WriteMessage timeout error on stalled peer")
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("WriteMessage took %v, want prompt timeout near 60ms", elapsed)
	}
	netErr, ok := err.(net.Error)
	if !ok || !netErr.Timeout() {
		t.Fatalf("expected timeout net.Error, got %T: %v", err, err)
	}
}

type singleConnListener struct {
	conn net.Conn
	used atomic.Bool
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if l.used.CompareAndSwap(false, true) {
		return l.conn, nil
	}
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error   { return nil }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

func TestTriggerBasicInfoRefreshDeduplicatesConcurrentCalls(t *testing.T) {
	saveWebSocketLivenessVars(t)
	basicInfoRefreshRunning.Store(false)
	t.Cleanup(func() { basicInfoRefreshRunning.Store(false) })

	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var calls atomic.Int32
	updateBasicInfoFn = func() {
		calls.Add(1)
		started <- struct{}{}
		<-release
	}

	triggerBasicInfoRefresh()
	select {
	case <-started:
	case <-time.After(1 * time.Second):
		t.Fatal("first basicInfo refresh did not start")
	}

	// Second call while the first is still running must be dropped.
	triggerBasicInfoRefresh()
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 concurrent refresh call, got %d", got)
	}

	close(release)
	deadline := time.Now().Add(1 * time.Second)
	for basicInfoRefreshRunning.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if basicInfoRefreshRunning.Load() {
		t.Fatal("basicInfoRefreshRunning flag was not released")
	}

	// Once released, a subsequent reconnect can trigger another refresh.
	release2 := make(chan struct{})
	release = release2
	triggerBasicInfoRefresh()
	select {
	case <-started:
	case <-time.After(1 * time.Second):
		t.Fatal("subsequent basicInfo refresh did not start after release")
	}
	close(release2)
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 2 total refresh calls, got %d", got)
	}
}

func TestRunPostFallbackRecoversWebSocketWhileReportPostStalls(t *testing.T) {
	saveWebSocketLivenessVars(t)
	postReportTimeout = 5 * time.Second
	postPullTimeout = 5 * time.Second
	flags.ReconnectInterval = 1
	flags.Token = "test-token"

	var postStarted atomic.Int32
	releasePost := make(chan struct{})
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			postStarted.Add(1)
			select {
			case <-r.Context().Done():
			case <-releasePost:
			}
			return
		}
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		for {
			if _, _, err := c.ReadMessage(); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	defer srv.CloseClientConnections()
	defer close(releasePost)

	flags.Endpoint = srv.URL
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/clients/v2/rpc?token=" + flags.Token

	start := time.Now()
	conn, err := runPostFallback(wsURL, 0.05)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("runPostFallback failed: %v", err)
	}
	defer conn.Close()
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("WebSocket recovery waited %v despite stalled POST", elapsed)
	}
	if postStarted.Load() == 0 {
		t.Fatal("expected fallback POST loop to start while waiting for WebSocket recovery")
	}
}
