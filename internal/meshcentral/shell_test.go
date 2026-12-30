package meshcentral

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/smartekIT/mesh-central-client-go/internal/config"
)

// sleepyServer is a server and a device's shells on it. sleep cuts every
// connection, as a client's sleep does, and refuses new ones until wake,
// which also expires the cookies given out before.
type sleepyServer struct {
	mu     sync.Mutex
	conns  []*websocket.Conn
	asleep bool
	cookie int
	shells int
	typed  []string // per shell
	stale  int      // tunnels dialed with an expired cookie
}

func (s *sleepyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if s.asleep {
		s.mu.Unlock()
		http.Error(w, "asleep", http.StatusServiceUnavailable)
		return
	}
	ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
	if err != nil {
		s.mu.Unlock()
		return
	}
	defer ws.Close()
	s.conns = append(s.conns, ws)
	if strings.HasSuffix(r.URL.Path, "/control.ashx") {
		s.mu.Unlock()
		ws.WriteMessage(websocket.TextMessage, []byte(`{"action":"serverinfo","serverinfo":{}}`))
		for {
			_, b, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if strings.Contains(string(b), `"authcookie"`) {
				s.mu.Lock()
				c := s.cookie
				s.mu.Unlock()
				ws.WriteMessage(websocket.TextMessage, fmt.Appendf(nil, `{"action":"authcookie","cookie":"c%d","rcookie":"r"}`, c))
			}
		}
	}
	if r.URL.Query().Get("auth") != fmt.Sprintf("c%d", s.cookie) {
		s.stale++
		s.mu.Unlock()
		return
	}
	n := s.shells
	s.shells++
	s.typed = append(s.typed, "")
	s.mu.Unlock()
	ws.WriteMessage(websocket.TextMessage, []byte("c"))
	ws.WriteMessage(websocket.BinaryMessage, fmt.Appendf(nil, "shell%d$ ", n))
	for {
		mt, b, err := ws.ReadMessage()
		if err != nil {
			return
		}
		if mt == websocket.BinaryMessage {
			s.mu.Lock()
			s.typed[n] += string(b)
			s.mu.Unlock()
		}
	}
}

func (s *sleepyServer) sleep() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = true
	for _, c := range s.conns {
		c.NetConn().Close()
	}
	s.conns = nil
}

func (s *sleepyServer) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asleep = false
	s.cookie++
}

// startSleepy signs in to a sleepyServer and opens a shell on it.
func startSleepy(t *testing.T) (s *sleepyServer, typing *io.PipeWriter, out *syncBuffer, done chan error) {
	t.Helper()
	s = &sleepyServer{}
	server := httptest.NewTLSServer(s)
	settings = Settings{Insecure: true}
	lost, status := OnConnectionLost, OnStatus
	OnConnectionLost, OnStatus = func(error) {}, func(string) {}
	t.Cleanup(func() {
		StopSocket()
		server.Close()
		settings = Settings{}
		OnConnectionLost, OnStatus = lost, status
	})
	if err := StartSocketAs(config.Profile{Name: "test", Server: strings.TrimPrefix(server.URL, "https://"), Username: "u", Password: "p"}); err != nil {
		t.Fatal(err)
	}
	in, typing := io.Pipe()
	out, done = &syncBuffer{}, make(chan error, 1)
	go func() {
		done <- RunShell("node//1", 1, false, in, out, func() (int, int) { return 80, 24 }, nil, SessionEvents{})
	}()
	waitOutput(t, out, "shell0$")
	return s, typing, out, done
}

func waitOutput(t *testing.T, out *syncBuffer, want string) {
	t.Helper()
	for end := time.Now().Add(15 * time.Second); !strings.Contains(out.String(), want); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %q in %q", want, out.String())
		}
	}
}

func waitEnd(t *testing.T, done chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		t.Fatal("the shell didn't end")
		return nil
	}
}

// A shell dropped together with the control connection waits for it and its
// new cookie, then starts a new shell, which doesn't get the keys typed
// in between.
func TestShellReconnectsAfterSleep(t *testing.T) {
	s, typing, out, done := startSleepy(t)
	s.sleep()
	waitOutput(t, out, "[reconnect]")
	typing.Write([]byte("rm -rf x\r"))
	time.Sleep(1500 * time.Millisecond) // past the first attempts of both
	s.wake()
	waitOutput(t, out, "shell1$")
	typing.Write([]byte("ls\r"))
	typing.Close()
	if err := waitEnd(t, done); err != nil {
		t.Error(err)
	}
	time.Sleep(50 * time.Millisecond) // for the server to read the last keys
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stale != 0 || s.shells != 2 || s.typed[1] != "ls\r" {
		t.Errorf("%d expired cookies, %d shells, typed %q", s.stale, s.shells, s.typed)
	}
	if n := strings.Count(out.String(), "[reconnect]"); n != 1 {
		t.Errorf("%d reconnect messages in %q", n, out.String())
	}
}

// Closing the tab or Ctrl-] ends a shell that waits for the connection.
func TestShellClosedWhileReconnecting(t *testing.T) {
	s, typing, out, done := startSleepy(t)
	s.sleep()
	waitOutput(t, out, "[reconnect]")
	typing.Write([]byte("x"))
	typing.Close()
	if err := waitEnd(t, done); err != nil {
		t.Error(err)
	}
}

// Once the control connection is given up or closed so is the shell.
func TestShellEndsWithControl(t *testing.T) {
	s, _, out, done := startSleepy(t)
	s.sleep()
	waitOutput(t, out, "[reconnect]")
	StopSocket()
	if err := waitEnd(t, done); err == nil || !strings.Contains(err.Error(), "server connection was closed") {
		t.Errorf("ended with %v", err)
	}
}
