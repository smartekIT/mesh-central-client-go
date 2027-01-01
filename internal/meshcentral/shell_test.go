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

// Keys typed before the device joins reach the agent after the protocol
// number, which it takes the first message that isn't options for. Closing the
// tab meanwhile still ends the session.
func TestShellKeysBeforeStart(t *testing.T) {
	join, got := make(chan struct{}), make(chan string, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer ws.Close()
		go func() {
			<-join
			ws.WriteMessage(websocket.TextMessage, []byte("c"))
		}()
		for {
			_, b, err := ws.ReadMessage()
			if err != nil {
				return
			}
			if b[0] != '{' {
				got <- string(b)
			}
		}
	}))
	defer server.Close()
	start := func() (chan []byte, chan bool) {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Fatal(err)
		}
		input, ended := make(chan []byte), make(chan bool, 1)
		go func() {
			closed, _ := runShellSession(conn, 1, false, input, io.Discard, func() (int, int) { return 80, 24 }, nil, SessionEvents{})
			ended <- closed
		}()
		return input, ended
	}
	waitClosed := func(ended chan bool) {
		t.Helper()
		select {
		case closed := <-ended:
			if !closed {
				t.Error("the session didn't end by its input")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("the session didn't end")
		}
	}

	input, ended := start()
	input <- []byte("x")
	close(input)
	waitClosed(ended)

	input, ended = start()
	input <- []byte("l")
	input <- []byte("s")
	close(join)
	for _, want := range []string{"1", "ls"} {
		select {
		case b := <-got:
			if b != want {
				t.Fatalf("the agent got %q, want %q", b, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("the agent didn't get %q", want)
		}
	}
	input <- []byte("\r")
	if b := <-got; b != "\r" {
		t.Errorf("the agent got %q after the start", b)
	}
	close(input)
	waitClosed(ended)
}

// The agent is told to join at the path of the server's domain, whatever path
// the profile reaches the server by.
func TestTunnelPath(t *testing.T) {
	for _, c := range []struct{ name, profilePath, domain, want string }{
		{"root", "", "", "*/meshrelay.ashx"},
		{"domain", "/tenant", "tenant", "*/tenant/meshrelay.ashx"},
		{"proxy's path", "/proxy", "", "*/meshrelay.ashx"},
		{"domain behind a proxy's path", "/proxy/tenant", "tenant", "*/tenant/meshrelay.ashx"},
		{"trailing slash", "/", "", "*/meshrelay.ashx"},
	} {
		t.Run(c.name, func(t *testing.T) {
			joined := make(chan string, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					return
				}
				defer ws.Close()
				if strings.HasSuffix(r.URL.Path, "/control.ashx") {
					ws.WriteMessage(websocket.TextMessage, fmt.Appendf(nil, `{"action":"serverinfo","serverinfo":{"domainsuffix":%q}}`, c.domain))
				}
				for {
					var m struct{ Action, Type, Value string }
					if ws.ReadJSON(&m) != nil {
						return
					}
					if m.Action == "authcookie" {
						ws.WriteMessage(websocket.TextMessage, []byte(`{"action":"authcookie","cookie":"c","rcookie":"r"}`))
					} else if m.Type == "tunnel" {
						joined <- m.Value
					}
				}
			}))
			settings = Settings{Insecure: true}
			t.Cleanup(func() {
				StopSocket()
				server.Close()
				settings = Settings{}
			})
			if err := StartSocketAs(config.Profile{Name: "test", Server: strings.TrimPrefix(server.URL, "https://") + c.profilePath, Username: "u", Password: "p"}); err != nil {
				t.Fatal(err)
			}
			conn, err := dialTunnel("node//1", 1)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			select {
			case v := <-joined:
				if got, _, _ := strings.Cut(v, "?"); got != c.want {
					t.Errorf("the agent joins at %q, want %q", got, c.want)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the agent wasn't asked to join")
			}
		})
	}
}
