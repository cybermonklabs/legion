package stream

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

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

			h.acceptLaunchers()
			h.connect()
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
		_, err := Listen(ctx, addr, Options{RPCTimeout: time.Second})
		cancel()
		if err == nil {
			t.Errorf("Listen(%q) accepted an address it does not speak", addr)
		}
	}
}

func TestListenRefusesANonPositiveRPCTimeout(t *testing.T) {
	_, err := Listen(context.Background(), "tcp://127.0.0.1:0", Options{})
	if err == nil {
		t.Fatal("Listen accepted a zero RPCTimeout: every hello would time out at once")
	}
}

func TestHelloRejectionsCloseLogAndChangeNothing(t *testing.T) {
	const notALauncher = "not the hello of a launcher: the daemon speaks to an agent only through its launcher"
	for _, test := range []struct{ name, reason, payload string }{
		{"not json", "not json", "nope\n"},
		{"a JSON value that is not an object", "malformed hello", "123\n"},
		{"another frame type", notALauncher, `{"type":"hi","token":"launcher-token"}` + "\n"},
		{"the hello of an agent of an older release", notALauncher, `{"type":"hello2","bootToken":"boot-token-1"}` + "\n"},
		{"no token", "malformed launcher hello", `{"type":"launcher_hello"}` + "\n"},
		{"a token that is not a string", "malformed hello", `{"type":"launcher_hello","token":7}` + "\n"},
		{"no newline within MaxHelloBytes", "hello too long", strings.Repeat("a", shimwire.MaxHelloBytes+1)},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			var resolved atomic.Int32
			h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
				resolved.Add(1)
				return nil, shimwire.LauncherHelloAck{}, "resolved"
			})
			p := dial(t, h.listener.Addr())
			p.writeRaw(test.payload)
			p.awaitClosed()

			want := []string{"worker-stream: rejected hello (" + test.reason + ")"}
			if got := h.logs.Lines(); !slices.Equal(got, want) {
				t.Fatalf("logs = %q, want %q", got, want)
			}
			if calls := resolved.Load(); calls != 0 {
				t.Fatalf("the launcher resolver was called %d times for a hello that is none", calls)
			}
		})
	}
}

func TestAHelloAtTheByteBoundIsRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	h.acceptLaunchers()
	p := dial(t, h.listener.Addr())
	line := string(mustJSON(t, testHello))
	p.writeRaw(line + strings.Repeat(" ", shimwire.MaxHelloBytes-len(line)) + "\n")
	p.expect(shimwire.TypeLauncherHelloAck)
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
		})
	}
}

func TestAConnectionThatClosesBeforeItsHelloLogsNothing(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hel`)
	p.conn.Close()
	h.stop()
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

func TestFramesInTheHellosOwnWriteAreRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	served := h.acceptLaunchers()
	p := dial(t, h.listener.Addr())
	p.writeRaw(string(mustJSON(t, testHello)) + "\n" + string(mustJSON(t, shimwire.LauncherState{})) + "\n")
	p.expect(shimwire.TypeLauncherHelloAck)
	select {
	case frame := <-served.frames:
		if _, ok := frame.(shimwire.LauncherState); !ok {
			t.Fatalf("the launcher handler read %#v, want the state in the hello's own write", frame)
		}
	case <-time.After(wait):
		t.Fatal("the frame in the hello's own write never reached the launcher's handler")
	}
}

func TestTheListenerEndsWithItsContext(t *testing.T) {
	path := shortSocketPath(t)
	h := startListener(t, harnessOptions{addr: "unix://" + path})
	h.acceptLaunchers()
	p := h.connect()
	pre := dial(t, h.listener.Addr())

	h.stop()
	p.awaitClosed()
	pre.awaitClosed()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket file outlived the listener: %v", err)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("shutting down logged %q", lines)
	}
}

func TestClosedClosesWhenTheListenerShutsDownAndNotBefore(t *testing.T) {
	h := startListener(t, harnessOptions{})
	select {
	case <-h.listener.Closed():
		t.Fatal("Closed closed while launchers can still connect")
	default:
	}
	h.stop()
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
	h.acceptLaunchers()
	h.connect()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Listen(ctx, "unix://"+path, Options{RPCTimeout: time.Second}); err == nil {
		t.Fatal("Listen took over a socket another listener is serving")
	}

	regular := shortSocketPath(t)
	if err := os.WriteFile(regular, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(ctx, "unix://"+regular, Options{RPCTimeout: time.Second}); err == nil {
		t.Fatal("Listen bound over a regular file")
	}
	if content, err := os.ReadFile(regular); err != nil || string(content) != "not a socket" {
		t.Fatalf("the regular file was touched: %q, %v", content, err)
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

func TestALauncherHelloReachesTheLauncherAcceptor(t *testing.T) {
	h := startListener(t, harnessOptions{})
	served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
	var got shimwire.LauncherHello
	h.listener.SetLauncherResolver(func(hello shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		got = hello
		return served, shimwire.LauncherHelloAck{}, ""
	})
	p := dial(t, h.listener.Addr())
	p.send(testHello)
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
	if !reflect.DeepEqual(got, testHello) {
		t.Fatalf("the acceptor saw %+v, want %+v", got, testHello)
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
			p.send(testHello)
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
			p.send(testHello)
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
	p.send(testHello)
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
	p.send(testHello)
	p.awaitClosed()
	if waited := time.Since(sent); waited < launcherWait {
		t.Fatalf("the hello was refused after %s, want the whole %s wait first", waited, launcherWait)
	}
	want := []string{"worker-stream: rejected hello (launcher acceptor unavailable)"}
	if got := h.logs.Lines(); !slices.Equal(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}
}
