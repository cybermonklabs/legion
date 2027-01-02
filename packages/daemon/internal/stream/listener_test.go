package stream

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type ackWindow struct {
	net.Conn
	admitted bool
	inside   bool
}

func (w *ackWindow) Write(b []byte) (int, error) {
	w.inside = w.admitted
	return w.Conn.Write(b)
}

func TestReadinessAckInsideAdmission(t *testing.T) {
	for _, revoked := range []bool{true, false} {
		server, client := net.Pipe()
		window := &ackWindow{Conn: server}
		ctx, cancel := context.WithCancel(t.Context())
		p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: ctx,
			Admit: func(apply func() bool) bool {
				window.admitted = true
				defer func() { window.admitted = false }()
				return apply()
			}}
		if revoked {
			cancel()
		}
		l := &Listener{}
		finished := make(chan string, 1)
		go func() {
			result := l.acknowledgeReadiness(window, p, time.Now().Add(5*time.Second))
			_ = server.Close()
			finished <- result
		}()
		_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
		line, err := shimwire.NewReader(client).ReadLine()
		cancel()
		_ = client.Close()
		result := testwait.Receive(t, "readiness handshake returned", finished)
		if revoked {
			if err == nil || result == "" || window.inside {
				t.Fatal("revoked permit reached the socket")
			}
			continue
		}
		frame, decodeErr := shimwire.Decode(line)
		if _, ok := frame.(shimwire.HelloAck); err != nil || decodeErr != nil || !ok || result != "" || !window.inside || len(l.conns) != 0 {
			t.Fatal("readiness write escaped admission or created a serving connection")
		}
	}
}

type blockedHelloAck struct {
	net.Conn
	entered chan struct{}
}

func (w *blockedHelloAck) Write(b []byte) (int, error) {
	close(w.entered)
	return w.Conn.Write(b)
}

func TestReadinessAckOrderedWithNarrow(t *testing.T) {
	for _, first := range []bool{true, false} {
		t.Run(map[bool]string{true: "narrow-first", false: "wire-first"}[first], func(t *testing.T) {
			server, client := net.Pipe()
			defer client.Close()
			l := &Listener{}
			wire := &blockedHelloAck{Conn: server, entered: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			admitting, proceed := make(chan struct{}), make(chan struct{})
			resume := sync.OnceFunc(func() { close(proceed) })
			defer resume()
			p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: ctx,
				Admit: func(apply func() bool) bool {
					close(admitting)
					<-proceed
					return apply()
				}}
			deadline := time.Now().Add(5 * time.Second)
			if err := client.SetReadDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			finished := make(chan struct{})
			go func() {
				l.acknowledgeReadiness(wire, p, deadline)
				_ = server.Close()
				close(finished)
			}()
			testwait.Receive(t, "before readiness admission", admitting)
			narrowed := make(chan struct{})
			narrow := func() {
				l.Narrow(func(claim.Token) bool { return false })
				close(narrowed)
			}
			if first {
				go narrow()
				testwait.Receive(t, "narrow before readiness", narrowed)
				resume()
			} else {
				resume()
				testwait.Receive(t, "admitted readiness write", wire.entered)
				if l.publication.TryLock() {
					l.publication.Unlock()
					t.Fatal("narrow could pass an admitted readiness write")
				}
				if !l.mu.TryLock() {
					t.Fatal("readiness held the listener map while writing")
				}
				l.mu.Unlock()
				go narrow()
				line, err := shimwire.NewReader(client).ReadLine()
				if err != nil {
					t.Fatal(err)
				}
				frame, err := shimwire.Decode(line)
				if _, ok := frame.(shimwire.HelloAck); err != nil || !ok {
					t.Fatal("admitted readiness acknowledgment was lost")
				}
				testwait.Receive(t, "narrow before readiness revocation", narrowed)
				cancel()
			}
			var b [1]byte
			if n, err := client.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
				t.Fatal("unexpected readiness bytes or missing EOF")
			}
			testwait.Receive(t, "readiness handler returned", finished)
		})
	}
}

func TestHelloOwnerTransferWaitsForPublication(t *testing.T) {
	for _, incumbent := range []bool{true, false} {
		server, client := net.Pipe()
		deadline := time.Now().Add(wait)
		if err := client.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		l := &Listener{timeout: wait, conns: make(map[claim.Token]*Conn), registered: make(chan struct{}), events: newEventQueue()}
		var published atomic.Bool
		p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: t.Context(), Incumbent: incumbent,
			Admit: func(apply func() bool) bool { return apply() }}
		p.PinOwner("before")
		p.Publish = func() bool { return published.Load() && p.Owns("after") }
		moved, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(done)
			p.MoveOwnerAndPublish("before", "after", func() {
				close(moved)
				<-resume
				published.Store(true)
			})
		}()
		testwait.Receive(t, "permit moved before publication", moved)
		checked := make(chan struct{})
		result := make(chan *Conn, 1)
		go func() {
			conn, _ := l.register(server, testClaim, testGeneration, shimwire.Hello2{}, func() bool {
				close(checked)
				return true
			}, nil, p, deadline)
			result <- conn
		}()
		testwait.Receive(t, "opening slot", checked)
		if err := client.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			close(resume)
			t.Fatal(err)
		}
		var first [1]byte
		n, readErr := client.Read(first[:])
		close(resume)
		var timeout net.Error
		if n != 0 || !errors.As(readErr, &timeout) || !timeout.Timeout() {
			t.Fatal("hello acknowledged a partially moved owner", n, readErr)
		}
		if err := client.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "published owner", done)
		if _, err := shimwire.NewReader(client).ReadLine(); err != nil {
			t.Fatal(err)
		}
		if conn := testwait.Receive(t, "registered socket", result); conn == nil || l.SocketPermit(testClaim) != p || !p.Current() {
			t.Fatal("owner movement lost the launching connection")
		}
		_ = server.Close()
		_ = client.Close()
		l.events.close()
		for range l.Events() {
		}
	}
}

func TestSecretWriteRechecksAfterAdmissionDelay(t *testing.T) {
	for _, enrollment := range []bool{true, false} {
		for _, incumbent := range []bool{true, false} {
			server, client := net.Pipe()
			life, revoke := context.WithCancel(t.Context())
			p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: life, Incumbent: incumbent,
				Admit: func(apply func() bool) bool { return apply() }}
			c := newConn(server, testClaim, wait, nil, nil)
			c.permit = p
			called := false
			ctx := runtime.WithSecretWrite(runtime.WithHelloPermit(t.Context(), p), func(_ context.Context, emit func() error) error {
				called = true
				revoke()
				return emit()
			})
			var err error
			if enrollment {
				err = c.AgentSecretsEnrollment(ctx, "test-id")
			} else {
				_, err = c.AgentSecretsToken(ctx)
			}
			_ = server.Close()
			var b [1]byte
			if n, readErr := client.Read(b[:]); !called || !errors.Is(err, runtime.ErrTokenRefused) || n != 0 || !errors.Is(readErr, io.EOF) {
				t.Fatal("revoked socket reached frame emission", err, readErr, n)
			}
			_ = client.Close()
		}
	}
}

func TestSecretFrameCompleteBeforeUncertainRelease(t *testing.T) {
	for _, enrollment := range []bool{false, true} {
		server, client := net.Pipe()
		defer server.Close()
		defer client.Close()
		if err := client.SetDeadline(time.Now().Add(wait)); err != nil {
			t.Fatal(err)
		}
		p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: t.Context(),
			Admit: func(apply func() bool) bool { return apply() }}
		c := newConn(server, testClaim, wait, nil, nil)
		c.permit = p
		lost := errors.New("release outcome unknown")
		calls := 0
		ctx := runtime.WithSecretWrite(runtime.WithHelloPermit(t.Context(), p), func(_ context.Context, emit func() error) error {
			calls++
			if err := emit(); err != nil {
				return err
			}
			return lost
		})
		result := make(chan error, 1)
		go func() {
			if enrollment {
				result <- c.AgentSecretsEnrollment(ctx, t.Name())
				return
			}
			_, err := c.AgentSecretsToken(ctx)
			result <- err
		}()
		reader := shimwire.NewReader(client)
		line, err := reader.ReadLine()
		if err != nil {
			t.Fatal(err)
		}
		frame, err := shimwire.Decode(line)
		if err != nil || enrollment && frame.FrameType() != shimwire.TypeAgentSecretsEnrollment || !enrollment && frame.FrameType() != shimwire.TypeAgentSecretsToken {
			t.Fatal("missing complete frame", err)
		}
		err = testwait.Receive(t, "uncertain release", result)
		if calls != 1 || !errors.Is(err, lost) || !errors.Is(err, runtime.ErrSecretFrameWritten) {
			t.Fatal("complete write lost its disposition", calls, err)
		}
		_ = server.Close()
		if _, err := reader.ReadLine(); !errors.Is(err, io.EOF) {
			t.Fatal("unexpected second attempt", err)
		}
	}
}

func TestCancelQueuedSecretFrame(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	wire := &blockedHelloAck{Conn: server, entered: make(chan struct{})}
	c := newConn(wire, testClaim, wait, nil, nil)
	p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: t.Context(),
		Admit: func(apply func() bool) bool { return apply() }}
	c.permit = p
	done := make(chan error, 1)
	go func() { done <- c.writer.WriteFrame(shimwire.HelloAck{}) }()
	testwait.Receive(t, "occupied slot", wire.entered)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	entered := false
	ctx = runtime.WithSecretWrite(runtime.WithHelloPermit(ctx, p), func(context.Context, func() error) error {
		entered = true
		return nil
	})
	if _, err := c.AgentSecretsToken(ctx); entered || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("queued write acquired authority", err)
	}
	_ = client.Close()
	if err := testwait.Receive(t, "failed blocker", done); !errors.Is(err, ErrClosed) {
		t.Fatal("closed peer", err)
	}
}

func TestSecretAdmissionAndPartialWriteDeadline(t *testing.T) {
	for _, blocked := range []bool{false, true} {
		server, client := net.Pipe()
		defer client.Close()
		defer server.Close()
		p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: t.Context(),
			Admit: func(apply func() bool) bool { return apply() }}
		p.PinOwner(t.Name())
		c := newConn(server, testClaim, wait, nil, nil)
		c.permit = p
		entered, unlock := make(chan struct{}), make(chan struct{})
		resume := sync.OnceFunc(func() { close(unlock) })
		defer resume()
		if blocked {
			go p.MoveOwnerAndPublish(t.Name(), t.Name(), func() {
				close(entered)
				<-unlock
			})
			testwait.Receive(t, "held transition", entered)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
		defer cancel()
		ctx = runtime.WithSecretWrite(runtime.WithHelloPermit(ctx, p), func(_ context.Context, emit func() error) error { return emit() })
		result := make(chan error, 1)
		go func() { result <- c.AgentSecretsEnrollment(ctx, t.Name()) }()
		if !blocked {
			if err := client.SetReadDeadline(time.Now().Add(wait)); err != nil {
				t.Fatal(err)
			}
			var first [1]byte
			if _, err := io.ReadFull(client, first[:]); err != nil {
				t.Fatal(err)
			}
		}
		err := testwait.Receive(t, "deadline before transition release", result)
		resume()
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, runtime.ErrSecretFrameWritten) || errors.Is(err, ErrClosed) == blocked {
			t.Fatal("deadline classification", blocked, err)
		}
	}
}

func TestSecretWriteReleasesAuthorityBeforeReply(t *testing.T) {
	for _, fail := range []bool{false, true} {
		server, client := net.Pipe()
		wire := &blockedHelloAck{Conn: server, entered: make(chan struct{})}
		var admission, row sync.Mutex
		p := &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: t.Context(),
			Admit: func(apply func() bool) bool {
				admission.Lock()
				defer admission.Unlock()
				return apply()
			}}
		c := newConn(wire, testClaim, wait, nil, nil)
		c.permit = p
		closed := make(chan struct{})
		c.releaseHello = sync.OnceFunc(func() {
			admission.Lock()
			defer admission.Unlock()
			row.Lock()
			defer row.Unlock()
			close(closed)
		})
		released := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		ctx = runtime.WithSecretWrite(runtime.WithHelloPermit(ctx, p), func(_ context.Context, emit func() error) error {
			row.Lock()
			defer close(released)
			defer row.Unlock()
			return emit()
		})
		result := make(chan error, 1)
		go func() { result <- c.AgentSecretsEnrollment(ctx, "test-id") }()
		testwait.Receive(t, "bounded secret write", wire.entered)
		if admission.TryLock() || row.TryLock() {
			t.Fatal("write ran outside admission or row protection")
		}
		if fail {
			_ = client.Close()
			testwait.Receive(t, "disconnect outside both locks", closed)
		} else {
			if _, err := shimwire.NewReader(client).ReadLine(); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "release before reply", released)
			if !admission.TryLock() || !row.TryLock() {
				t.Fatal("reply wait retained the write locks")
			}
			row.Unlock()
			admission.Unlock()
		}
		if !fail {
			cancel()
		}
		err := testwait.Receive(t, "wire result", result)
		cancel()
		if err == nil || fail && !errors.Is(err, ErrClosed) {
			t.Fatal("wrong wire result", fail, err)
		}
		_ = server.Close()
		_ = client.Close()
	}
}

func TestSecretRequestsRejectADifferentSocket(t *testing.T) {
	current := func() *runtime.HelloPermit {
		return &runtime.HelloPermit{Claim: testClaim, Generation: 1, Revoked: t.Context(),
			Admit: func(apply func() bool) bool { return apply() }}
	}
	// Both permits authorize this claim and generation. Only the pointer
	// belonging to this connection can authorize a secret request.
	conn := &Conn{claim: testClaim, permit: current()}
	for _, ctx := range []context.Context{t.Context(), runtime.WithHelloPermit(t.Context(), current())} {
		if err := conn.AgentSecretsEnrollment(ctx, t.Name()); !errors.Is(err, runtime.ErrTokenRefused) {
			t.Fatal("enrollment crossed sockets", err)
		}
		if _, err := conn.AgentSecretsToken(ctx); !errors.Is(err, runtime.ErrTokenRefused) {
			t.Fatal("token crossed sockets", err)
		}
	}
}

func TestOrdinaryHelloAckOrderedWithDisplacement(t *testing.T) {
	for _, narrow := range []bool{false, true} {
		kind := map[bool]string{true: "narrow", false: "replace"}[narrow]
		for _, first := range []bool{true, false} {
			t.Run(kind+"/"+map[bool]string{true: "displace-after-check", false: "write-before-displace"}[first], func(t *testing.T) {
				server, client := net.Pipe()
				defer server.Close()
				defer client.Close()
				wire := &blockedHelloAck{Conn: server, entered: make(chan struct{})}
				l := &Listener{timeout: wait, resolve: defaultResolver().resolve, conns: make(map[claim.Token]*Conn),
					registered: make(chan struct{}), events: newEventQueue()}
				defer func() {
					l.events.close()
					for range l.Events() {
					}
				}()
				var owner sync.Mutex
				life, revoke := context.WithCancel(t.Context())
				defer revoke()
				checked, proceed := make(chan struct{}), make(chan struct{})
				resume := sync.OnceFunc(func() { close(proceed) })
				defer resume()
				disconnecting, closeSocket := make(chan struct{}), make(chan struct{})
				defer close(closeSocket)
				l.bindHello = func(_ context.Context, _ string, c claim.Token, gen uint64, disconnect func()) (func() bool, func(), *runtime.HelloPermit) {
					stop := context.AfterFunc(life, func() {
						close(disconnecting)
						<-closeSocket
						disconnect()
					})
					p := &runtime.HelloPermit{Claim: c, Generation: gen, Revoked: life, Admit: func(f func() bool) bool {
						owner.Lock()
						defer owner.Unlock()
						return f()
					}}
					var once sync.Once
					valid := func() bool {
						ok := p.Current()
						once.Do(func() { close(checked); <-proceed })
						return ok
					}
					return valid, func() { stop() }, p
				}
				result := make(chan *Conn, 1)
				go func() {
					conn, _, _ := l.hello(wire, bufio.NewReaderSize(wire, shimwire.MaxHelloBytes+1))
					if conn == nil {
						_ = server.Close()
					}
					result <- conn
				}()
				if err := client.SetDeadline(time.Now().Add(wait)); err != nil {
					t.Fatal(err)
				}
				if err := shimwire.NewWriter(client).WriteFrame(shimwire.Hello2{BootToken: testToken}); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "valid snapshot", checked)
				if first {
					if narrow {
						l.Narrow(func(claim.Token) bool { return false })
					} else {
						owner.Lock()
						revoke()
						owner.Unlock()
						testwait.Receive(t, "disconnect still pending", disconnecting)
					}
					resume()
					var b [1]byte
					if n, err := client.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
						t.Fatal("a displaced peer received an acknowledgement byte or did not reach EOF")
					}
					if testwait.Receive(t, "displaced socket", result) != nil {
						t.Fatal("a displaced peer was registered")
					}
					if _, ok := l.Conn(testClaim); ok {
						t.Fatal("a displaced peer published a connection")
					}
					return
				}
				resume()
				testwait.Receive(t, "blocked wire acknowledgement", wire.entered)
				if owner.TryLock() {
					owner.Unlock()
					t.Fatal("ownership was unlocked during delivery")
				}
				if !l.mu.TryLock() {
					t.Fatal("a blocked acknowledgement held the listener lock")
				}
				l.mu.Unlock()
				if l.publication.TryLock() {
					l.publication.Unlock()
					t.Fatal("narrowing could pass a writing handshake")
				}
				finished := make(chan struct{})
				go func() {
					defer close(finished)
					if narrow {
						l.Narrow(func(claim.Token) bool { return false })
						return
					}
					owner.Lock()
					defer owner.Unlock()
					revoke()
				}()
				line, err := shimwire.NewReader(client).ReadLine()
				if err != nil {
					t.Fatal(err)
				}
				frame, err := shimwire.Decode(line)
				if _, ok := frame.(shimwire.HelloAck); err != nil || !ok {
					t.Fatal("the admitted acknowledgement was lost")
				}
				conn := testwait.Receive(t, "installed connection", result)
				if conn == nil {
					t.Fatal("acknowledged connection was not installed")
				}
				testwait.Receive(t, "ordered displacement or narrowing", finished)
				if narrow {
					var b [1]byte
					if n, err := client.Read(b[:]); n != 0 || !errors.Is(err, io.EOF) {
						t.Fatal("narrowing missed the installed socket")
					}
				} else {
					testwait.Receive(t, "later displacement", disconnecting)
				}
				hello, ok := testwait.Receive(t, "admitted hello", l.Events()).(Hello)
				if !ok || hello.Permit == nil || conn.permit != hello.Permit || hello.Permit.Current() != narrow {
					t.Fatal("published the wrong ownership lifetime")
				}
				conn.releaseHello()
			})
		}
	}
}

func TestListenAcceptsAHelloOverUnixAndTCP(t *testing.T) {
	for _, addr := range []string{"unix://" + shortSocketPath(t), "tcp://127.0.0.1:0"} {
		t.Run(strings.SplitN(addr, ":", 2)[0], func(t *testing.T) {
			h := startListener(t, harnessOptions{addr: addr})
			got := h.listener.Addr()
			if strings.HasPrefix(addr, "tcp://") {
				if !strings.HasPrefix(got, "tcp://127.0.0.1:") || strings.HasSuffix(got, ":0") {
					t.Fatalf("Addr() = %q, want tcp://127.0.0.1:<bound port>", got)
				}
			} else if got != addr {
				t.Fatalf("Addr() = %q, want %q", got, addr)
			}

			p := dial(t, got)
			p.hello(testToken)
			p.expect(shimwire.TypeHelloAck)
			if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
				t.Fatalf("event = %#v, want Hello{%s, %d}", event, testClaim, testGeneration)
			}
			if _, ok := h.listener.Conn(testClaim); !ok {
				t.Fatal("Conn: the accepted connection is not registered")
			}
			if lines := h.logs.Lines(); len(lines) != 0 {
				t.Fatalf("an accepted hello logged %q", lines)
			}
		})
	}
}

func TestListenRefusesAnAddressItDoesNotSpeak(t *testing.T) {
	for _, addr := range []string{
		"",
		"127.0.0.1:0",
		"http://127.0.0.1:0",
		"unix://relative/worker-stream.sock",
		"unix://",
		"tcp://127.0.0.1",
		"tcp://127.0.0.1:port",
		"ws://daemon.example.test:443/stream",
		"wss://daemon.example.test:443/",
		"wss://daemon.example.test:443/stream?token=example",
	} {
		ctx, cancel := context.WithCancel(context.Background())
		_, err := Listen(ctx, addr, defaultResolver().resolve, Options{RPCTimeout: time.Second})
		cancel()
		if err == nil {
			t.Errorf("Listen(%q) accepted an address it does not speak", addr)
		}
	}
}

func TestListenRefusesANonPositiveRPCTimeout(t *testing.T) {
	_, err := Listen(context.Background(), "tcp://127.0.0.1:0", defaultResolver().resolve, Options{})
	if err == nil {
		t.Fatal("Listen accepted a zero RPCTimeout: every hello would time out at once")
	}
}

func TestHelloRejectionsCloseLogAndChangeNothing(t *testing.T) {
	stale := &resolver{fn: func(string) (claim.Token, uint64, bool, bool, error) {
		return testClaim, testGeneration - 1, true, true, nil
	}}
	for _, test := range []struct {
		name          string
		reason        string
		payload       string
		resolver      *resolver
		resolverCalls int32
	}{
		{"not json", "not json", "nope\n", nil, 0},
		{"a JSON value that is not an object", "malformed hello", "123\n", nil, 0},
		{"another frame type", "malformed hello", `{"type":"hi","bootToken":"boot-token-1"}` + "\n", nil, 0},
		{"no boot token", "malformed hello", `{"type":"hello2"}` + "\n", nil, 0},
		{"an empty boot token", "malformed hello", `{"type":"hello2","bootToken":""}` + "\n", nil, 0},
		{"a boot token that is not a string", "malformed hello", `{"type":"hello2","bootToken":7}` + "\n", nil, 0},
		{"an unknown boot token", "unknown boot token", `{"type":"hello2","bootToken":"boot-token-2"}` + "\n", nil, 1},
		{"a stale generation", "stale worker generation", `{"type":"hello2","bootToken":"boot-token-1"}` + "\n", stale, 1},
		{"no newline within MaxHelloBytes", "hello too long", strings.Repeat("a", shimwire.MaxHelloBytes+1), nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{resolver: test.resolver})
			p := dial(t, h.listener.Addr())
			p.writeRaw(test.payload)
			p.awaitClosed()

			want := []string{"worker-stream: rejected hello (" + test.reason + ")"}
			if got := h.logs.Lines(); !slices.Equal(got, want) {
				t.Fatalf("logs = %q, want %q", got, want)
			}
			if calls := h.resolver.calls.Load(); calls != test.resolverCalls {
				t.Fatalf("resolver called %d times, want %d", calls, test.resolverCalls)
			}
			if _, ok := h.listener.Conn(testClaim); ok {
				t.Fatal("a rejected hello registered a connection")
			}
			if events := h.stop(); len(events) != 0 {
				t.Fatalf("a rejected hello emitted %#v", events)
			}
		})
	}
}

func TestAHelloTheDaemonCouldNotResolveClosesUnrefused(t *testing.T) {
	var failed atomic.Bool
	flaky := &resolver{fn: func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		if failed.CompareAndSwap(false, true) {
			return "", 0, false, false, errors.New("read claim: context deadline exceeded")
		}
		return testClaim, testGeneration, false, true, nil
	}}
	h := startListener(t, harnessOptions{resolver: flaky})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hello2","bootToken":"boot-token-1"}` + "\n")
	p.awaitClosed()

	lines := h.logs.Lines()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "worker-stream: could not resolve a hello's boot token; the shim redials") ||
		!strings.Contains(lines[0], "read claim: context deadline exceeded") {
		t.Fatalf("logs = %q, want one line naming the failed read and no refusal", lines)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("a hello the daemon could not resolve registered a connection")
	}

	redial := dial(t, h.listener.Addr())
	redial.writeRaw(`{"type":"hello2","bootToken":"boot-token-1"}` + "\n")
	redial.expect(shimwire.TypeHelloAck)
	if events := h.stop(); !slices.Equal(events, []Event{Hello{Claim: testClaim, Generation: testGeneration}, Closed{Claim: testClaim}}) {
		t.Fatalf("events = %#v, want only the redial's hello and its close", events)
	}
	if lines := h.logs.Lines(); len(lines) != 1 {
		t.Fatalf("logs = %q, want only the failed read", lines)
	}
}

func TestBufferedTurnsRequireTheInstalledOwner(t *testing.T) {
	for _, cut := range []string{"legacy", "live", "displaced"} {
		t.Run(cut, func(t *testing.T) {
			l := &Listener{events: newEventQueue()}
			defer func() {
				l.events.close()
				for range l.Events() {
				}
			}()
			life, revoke := context.WithCancel(t.Context())
			defer revoke()
			server, peer := net.Pipe()
			defer server.Close()
			defer peer.Close()
			c := newConn(server, testClaim, wait, nil, l.events)
			c.generation = testGeneration
			if cut != "legacy" {
				c.permit = &runtime.HelloPermit{Claim: testClaim, Generation: testGeneration, Revoked: life,
					Admit: func(f func() bool) bool { return f() }}
			}
			var buffered strings.Builder
			w := shimwire.NewWriter(&buffered)
			if err := w.WriteFrame(shimwire.AgentStart{}); err != nil {
				t.Fatal(err)
			}
			if err := w.WriteFrame(shimwire.AgentEnd{TurnEnd: 7}); err != nil {
				t.Fatal(err)
			}
			if cut == "displaced" {
				revoke()
			}
			// Both complete frames are already buffered. Neither socket has closed.
			c.read(strings.NewReader(buffered.String()))
			l.Pass()
			next := func() Event { return testwait.Receive(t, "buffered turn or barrier", l.Events()) }
			if cut != "displaced" {
				start, ok := next().(TurnStart)
				if !ok || start.Claim != testClaim || start.Permit != c.permit {
					t.Fatal("valid start did not preserve its owner")
				}
				end, ok := next().(TurnEnd)
				if !ok || end.Claim != testClaim || end.Generation != testGeneration || end.Number != 7 || end.Permit != c.permit {
					t.Fatal("valid end did not preserve its owner")
				}
			}
			mark, ok := next().(Passed)
			if !ok {
				t.Fatal("buffered turn from displaced owner escaped before disconnect")
			}
			close(mark.Done)
		})
	}
}

func TestNarrowKeepsTheNamedClaimsAndAnswersOnlyLaunchers(t *testing.T) {
	const otherClaim claim.Token = "legion-acme-LEGION-2-tester"
	two := &resolver{fn: func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		switch bootToken {
		case testToken:
			return testClaim, testGeneration, false, true, nil
		case "boot-token-2":
			return otherClaim, testGeneration, false, true, nil
		}
		return "", 0, false, false, nil
	}}
	h := startListener(t, harnessOptions{resolver: two})
	kept := h.connect(testToken)
	other := dial(t, h.listener.Addr())
	other.hello("boot-token-2")
	other.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: otherClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want the other claim's hello", event)
	}
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return &launcherServe{frames: make(chan shimwire.Frame, 4)}, shimwire.LauncherHelloAck{}, ""
	})

	h.listener.Narrow(func(token claim.Token) bool { return token == testClaim })

	other.awaitClosed()
	if event := h.next(); event != (Closed{Claim: otherClaim}) {
		t.Fatalf("event = %#v, want the other claim's close", event)
	}
	if _, ok := h.listener.Conn(testClaim); !ok {
		t.Fatal("Narrow closed the connection of a claim it was told to keep")
	}
	calls := two.calls.Load()
	redial := dial(t, h.listener.Addr())
	redial.hello("boot-token-2")
	redial.awaitClosed()
	if got := two.calls.Load(); got != calls {
		t.Fatalf("a hello after Narrow was resolved (%d calls, want %d)", got, calls)
	}
	launcher := dial(t, h.listener.Addr())
	launcher.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	launcher.expect(shimwire.TypeLauncherHelloAck)
	kept.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want the kept connection's frames to go on arriving", event)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want nothing logged for a hello the stopping daemon does not answer", lines)
	}
	if events := h.stop(); !slices.Equal(events, []Event{Closed{Claim: testClaim}}) {
		t.Fatalf("events = %#v, want only the kept connection's close at the listener's end", events)
	}
}

func TestAHelloAtTheByteBoundIsRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	line := `{"type":"hello2","bootToken":"boot-token-1"}`
	p.writeRaw(line + strings.Repeat(" ", shimwire.MaxHelloBytes-len(line)) + "\n")
	p.expect(shimwire.TypeHelloAck)
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

func TestAHelloNotCompletedInTimeIsRejected(t *testing.T) {
	for name, payload := range map[string]string{"silence": "", "an unfinished line": `{"type":"hel`} {
		t.Run(name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: 50 * time.Millisecond})
			p := dial(t, h.listener.Addr())
			if payload != "" {
				p.writeRaw(payload)
			}
			p.awaitClosed()
			want := []string{"worker-stream: rejected hello (hello timeout)"}
			if got := h.logs.Lines(); !slices.Equal(got, want) {
				t.Fatalf("logs = %q, want %q", got, want)
			}
			if events := h.stop(); len(events) != 0 {
				t.Fatalf("a timed-out hello emitted %#v", events)
			}
		})
	}
}

func TestAConnectionThatClosesBeforeItsHelloLogsNothing(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hel`)
	p.conn.Close()
	if events := h.stop(); len(events) != 0 {
		t.Fatalf("events = %#v, want none", events)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

func TestAHelloForAClaimBoundByALiveConnectionIsRejected(t *testing.T) {
	h := startListener(t, harnessOptions{})
	first := h.connect(testToken)
	bound := h.conn()

	second := dial(t, h.listener.Addr())
	second.hello(testToken)
	second.awaitClosed()

	want := []string{"worker-stream: rejected hello (already bound to a live stream)"}
	if got := h.logs.Lines(); !slices.Equal(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}
	if h.conn() != bound {
		t.Fatal("the rejected hello replaced the live binding")
	}
	first.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want the first stream's TurnStart", event)
	}
	if events := h.stop(); !slices.Equal(events, []Event{Closed{Claim: testClaim}}) {
		t.Fatalf("remaining events = %#v, want only the first stream's Closed", events)
	}
}

func TestAHelloReplacesABindingWhoseConnectionClosed(t *testing.T) {
	h := startListener(t, harnessOptions{})
	first := h.connect(testToken)
	old := h.conn()
	first.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("a closed connection is still registered")
	}

	h.connect(testToken)
	if h.conn() == old {
		t.Fatal("the reconnect did not replace the closed binding")
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

func TestFramesInTheHellosOwnWriteAreRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hello2","bootToken":"boot-token-1"}` + "\n" + `{"type":"agent_start"}` + "\n")
	p.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Hello", event)
	}
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want TurnStart", event)
	}
}

func TestAwaitReturnsWhenTheRegistrationLands(t *testing.T) {
	h := startListener(t, harnessOptions{})
	awaited := make(chan error, 1)
	var got any
	go func() {
		conn, err := h.listener.Await(context.Background(), testClaim)
		got = conn
		awaited <- err
	}()
	select {
	case err := <-awaited:
		t.Fatalf("Await returned before any hello: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	h.connect(testToken)
	if err := awaitResult(t, awaited); err != nil {
		t.Fatalf("Await: %v", err)
	}
	if got != any(h.conn()) {
		t.Fatal("Await returned a connection other than the registered one")
	}
	conn, err := h.listener.Await(context.Background(), testClaim)
	if err != nil || conn != any(h.conn()) {
		t.Fatalf("Await on a registered claim = %v, %v", conn, err)
	}
}

func TestAwaitHonoursItsContext(t *testing.T) {
	h := startListener(t, harnessOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	conn, err := h.listener.Await(ctx, testClaim)
	if !errors.Is(err, context.DeadlineExceeded) || conn != nil {
		t.Fatalf("Await = %v, %v; want nil and context.DeadlineExceeded", conn, err)
	}
}

func TestTheListenerEndsWithItsContext(t *testing.T) {
	path := shortSocketPath(t)
	h := startListener(t, harnessOptions{addr: "unix://" + path})
	p := h.connect(testToken)
	pre := dial(t, h.listener.Addr())

	awaited := async(func() error {
		_, err := h.listener.Await(context.Background(), "legion-acme-LEGION-2-planner")
		return err
	})
	events := h.stop()
	if !slices.Equal(events, []Event{Closed{Claim: testClaim}}) {
		t.Fatalf("events after the context ended = %#v, want the one Closed", events)
	}
	if err := awaitResult(t, awaited); !errors.Is(err, ErrListenerClosed) {
		t.Fatalf("Await after the listener ended = %v, want ErrListenerClosed", err)
	}
	if _, err := h.listener.Await(context.Background(), testClaim); !errors.Is(err, ErrListenerClosed) {
		t.Fatalf("Await on an ended listener = %v, want ErrListenerClosed", err)
	}
	p.awaitClosed()
	pre.awaitClosed()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket file outlived the listener: %v", err)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("shutting down logged %q", lines)
	}
}

func TestClosedClosesWhenTheListenerShutsDownAndNotWhenItNarrows(t *testing.T) {
	h := startListener(t, harnessOptions{})
	h.listener.Narrow(func(claim.Token) bool { return false })
	select {
	case <-h.listener.Closed():
		t.Fatal("Closed closed when the listener narrowed, while launchers can still connect")
	default:
	}
	h.stop()
	select {
	case <-h.listener.Closed():
	default:
		t.Fatal("Closed stayed open after the listener shut down")
	}
}

func TestAUnixSocketLeftByADeadListenerIsTakenOver(t *testing.T) {
	path := shortSocketPath(t)
	dead, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	dead.(*net.UnixListener).SetUnlinkOnClose(false)
	dead.Close()

	h := startListener(t, harnessOptions{addr: "unix://" + path})
	h.connect(testToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Listen(ctx, "unix://"+path, defaultResolver().resolve, Options{RPCTimeout: time.Second}); err == nil {
		t.Fatal("Listen took over a socket another listener is serving")
	}

	regular := shortSocketPath(t)
	if err := os.WriteFile(regular, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(ctx, "unix://"+regular, defaultResolver().resolve, Options{RPCTimeout: time.Second}); err == nil {
		t.Fatal("Listen bound over a regular file")
	}
	if content, err := os.ReadFile(regular); err != nil || string(content) != "not a socket" {
		t.Fatalf("the regular file was touched: %q, %v", content, err)
	}
}

var testIdentity = shimwire.AgentSecretsHello{Thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs", PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.sig"}

func TestAHello2WithAnIdentityRegistersAndReportsIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	identity := testIdentity
	p.send(shimwire.Hello2{BootToken: testToken, AgentSecrets: &identity})
	p.expect(shimwire.TypeHelloAck)
	hello, ok := h.next().(Hello)
	if !ok || hello.Claim != testClaim || hello.Generation != testGeneration || hello.AgentSecrets == nil ||
		*hello.AgentSecrets != (AgentSecretsIdentity{Thumbprint: identity.Thumbprint, PodToken: identity.PodToken}) {
		t.Fatalf("event = %#v, want a Hello carrying the identity", hello)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("an accepted hello2 logged %q", lines)
	}
}

func TestAHello2WithoutAnIdentityRegistersWithNone(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.Hello2{BootToken: testToken})
	p.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Hello{%s, %d} with no identity", event, testClaim, testGeneration)
	}
}

func TestAHello2SaysWhetherTheShimNumbersItsTurnEnds(t *testing.T) {
	for _, numbers := range []bool{true, false} {
		h := startListener(t, harnessOptions{})
		p := dial(t, h.listener.Addr())
		p.send(shimwire.Hello2{BootToken: testToken, TurnEnds: numbers})
		p.expect(shimwire.TypeHelloAck)
		if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration, TurnEnds: numbers}) {
			t.Fatalf("event = %#v, want Hello{%s, %d} with TurnEnds %t", event, testClaim, testGeneration, numbers)
		}
	}
}

func TestAV1HelloIsRefusedByName(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.Hello{BootToken: testToken})
	p.awaitClosed()
	lines := h.logs.Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "rejected hello (hello v1: the shim predates hello2") {
		t.Fatalf("log = %q, want one refusal naming the v1 hello", lines)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("the v1 hello registered")
	}
}

type launcherServe struct{ frames chan shimwire.Frame }

func (s *launcherServe) ServeLauncher(_ net.Conn, reader *bufio.Reader, _ *shimwire.Writer) {
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			close(s.frames)
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			close(s.frames)
			return
		}
		s.frames <- frame
	}
}

func TestALauncherHelloReachesTheLauncherAcceptorAlone(t *testing.T) {
	h := startListener(t, harnessOptions{})
	served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
	var got shimwire.LauncherHello
	h.listener.SetLauncherResolver(func(hello shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		got = hello
		return served, shimwire.LauncherHelloAck{}, ""
	})
	p := dial(t, h.listener.Addr())
	hello := shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"}
	p.send(hello)
	p.expect(shimwire.TypeLauncherHelloAck)
	p.send(shimwire.LauncherState{})
	select {
	case frame := <-served.frames:
		if _, ok := frame.(shimwire.LauncherState); !ok {
			t.Fatalf("the launcher handler read %#v, want its state", frame)
		}
	case <-time.After(wait):
		t.Fatal("the accepted launcher's frames never reached its handler")
	}
	if !reflect.DeepEqual(got, hello) {
		t.Fatalf("the acceptor saw %+v, want %+v", got, hello)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("a launcher hello bound a claim connection")
	}
	if events := h.stop(); len(events) != 0 {
		t.Fatalf("a launcher connection emitted agent events %v", events)
	}
}

func TestMemoryGuardTheListenerWritesTheResolversAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name string
		ack  shimwire.LauncherHelloAck
	}{
		{"settings", shimwire.LauncherHelloAck{MemoryGuard: &shimwire.LauncherMemoryGuard{
			ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 250,
		}}},
		{"none", shimwire.LauncherHelloAck{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
			h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
				return served, tc.ack, ""
			})
			p := dial(t, h.listener.Addr())
			p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
			got := p.expect(shimwire.TypeLauncherHelloAck).(shimwire.LauncherHelloAck)
			if !reflect.DeepEqual(got, tc.ack) {
				t.Fatalf("the launcher read %+v (memory guard %+v), want the resolver's %+v (memory guard %+v)",
					got, got.MemoryGuard, tc.ack, tc.ack.MemoryGuard)
			}
		})
	}
}

func TestTheLauncherHelloAckCarriesWhatItsAcceptorHanded(t *testing.T) {
	for name, handed := range map[string]*shimwire.LauncherVolumeTrim{
		"a daemon with trimmer settings": {HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60},
		"a daemon with none":             nil,
	} {
		t.Run(name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
			h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
				return served, shimwire.LauncherHelloAck{VolumeTrim: handed}, ""
			})
			p := dial(t, h.listener.Addr())
			p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
			ack := p.expect(shimwire.TypeLauncherHelloAck).(shimwire.LauncherHelloAck)
			switch {
			case handed == nil && ack.VolumeTrim != nil:
				t.Fatalf("the ack carries %+v, want no member at all", *ack.VolumeTrim)
			case handed != nil && ack.VolumeTrim == nil:
				t.Fatal("the ack carries no settings, want the ones its acceptor handed")
			case handed != nil && *ack.VolumeTrim != *handed:
				t.Fatalf("the ack carries %+v, want %+v", *ack.VolumeTrim, *handed)
			}
		})
	}
}

func TestARefusedLauncherHelloIsClosedAndLogged(t *testing.T) {
	const reason = "launcher token is not current"
	h := startListener(t, harnessOptions{})
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return nil, shimwire.LauncherHelloAck{}, reason
	})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.LauncherHello{Token: "stale", Sandbox: "s", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	p.awaitClosed()
	if lines := h.logs.Lines(); len(lines) != 1 || !strings.Contains(lines[0], reason) {
		t.Fatalf("log = %q, want one refusal naming %q", lines, reason)
	}
}

func TestALauncherHelloBeforeTheAcceptorIsServedAfterIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	select {
	case frame := <-p.frames:
		t.Fatalf("a hello sent before the acceptor was answered with %s", frame.FrameType())
	case <-p.closed:
		t.Fatal("a hello sent before the acceptor was refused instead of waiting for it")
	case <-time.After(50 * time.Millisecond):
	}

	served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
	handed := shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60}
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return served, shimwire.LauncherHelloAck{VolumeTrim: &handed}, ""
	})

	ack := p.expect(shimwire.TypeLauncherHelloAck).(shimwire.LauncherHelloAck)
	if ack.VolumeTrim == nil || *ack.VolumeTrim != handed {
		t.Fatalf("the ack served after the wait carries %v, want %+v", ack.VolumeTrim, handed)
	}
	p.send(shimwire.LauncherState{})
	select {
	case frame := <-served.frames:
		if _, ok := frame.(shimwire.LauncherState); !ok {
			t.Fatalf("the launcher handler read %#v, want the state the waiting launcher sent", frame)
		}
	case <-time.After(wait):
		t.Fatal("the served launcher's frames never reached its handler")
	}
	lines := h.logs.Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "the launcher acceptor is installed") || !strings.Contains(lines[0], "hellos=1") {
		t.Fatalf("logs = %q, want one line reporting the window the one hello waited in", lines)
	}
}

func TestALauncherHelloIsRefusedOnceTheWaitRunsOut(t *testing.T) {
	const launcherWait = 50 * time.Millisecond
	h := startListener(t, harnessOptions{launcherWait: launcherWait})
	p := dial(t, h.listener.Addr())
	sent := time.Now()
	p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	p.awaitClosed()
	if waited := time.Since(sent); waited < launcherWait {
		t.Fatalf("the hello was refused after %s, want the whole %s wait first", waited, launcherWait)
	}
	want := []string{"worker-stream: rejected hello (launcher acceptor unavailable)"}
	if got := h.logs.Lines(); !slices.Equal(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}
}

func TestAHello2WithAMalformedIdentityIsRefused(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hello2","bootToken":"` + testToken + `","agentSecrets":{"thumbprint":"short","podToken":"a.b.c"}}` + "\n")
	p.awaitClosed()
	if lines := h.logs.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "rejected hello (malformed hello)") {
		t.Fatalf("log = %q", lines)
	}
}

func TestADrainMarkFollowsEveryEventQueuedBeforeIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	done := h.listener.Drain(testClaim)
	if got := h.next(); got != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("first event = %#v, want the hello queued before the mark", got)
	}
	mark, ok := h.next().(Drained)
	if !ok || mark.Claim != testClaim {
		t.Fatalf("second event = %#v, want the mark of %s", mark, testClaim)
	}
	select {
	case <-done:
		t.Fatal("the mark's answer is closed before its consumer handled it")
	default:
	}
	close(mark.Done)
	testwait.Receive(t, "the drain mark's answer once its consumer closed it", done)
	p.send(shimwire.Raw{Type: "message_end", JSON: []byte(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"second-model"}}`)})
	if got := h.next(); got != (Answered{Claim: testClaim, Provider: "second", Model: "second-model", Generation: testGeneration, ConnSequence: h.conn().Sequence()}) {
		t.Fatalf("third event = %#v, want the answer read after the mark", got)
	}
	h.stop()
	select {
	case <-h.listener.Drain(testClaim):
	default:
		t.Fatal("an ended listener's mark is not answered at once")
	}
}

func TestAPassMarkFollowsEveryFrameOfAConnectionThatIsGone(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	final := shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{}}
	p.send(shimwire.ModelTotalsFinal{Totals: final})
	p.conn.Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, ok := h.listener.Conn(testClaim); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the closed connection is still answered by Conn after 10 s")
		}
	}
	done := h.listener.Pass()
	if got := h.next(); got != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("first event = %#v, want the hello", got)
	}
	if got, ok := h.next().(FinalTotals); !ok || got.Claim != testClaim || got.Totals.Read != 1 {
		t.Fatalf("second event = %#v, want the final totals the connection sent", got)
	}
	if got := h.next(); got != (Closed{Claim: testClaim}) {
		t.Fatalf("third event = %#v, want the connection's Closed", got)
	}
	mark, ok := h.next().(Passed)
	if !ok {
		t.Fatalf("fourth event = %#v, want the pass mark", mark)
	}
	select {
	case <-done:
		t.Fatal("the mark's answer is closed before its consumer took it")
	default:
	}
	close(mark.Done)
	testwait.Receive(t, "the pass mark's answer once its consumer closed it", done)
	h.stop()
	select {
	case <-h.listener.Pass():
	default:
		t.Fatal("an ended listener's mark is not answered at once")
	}
}
