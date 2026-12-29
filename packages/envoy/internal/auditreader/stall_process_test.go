//go:build unix

package auditreader

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader/audithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

const stalledProcessEnvironment = "AUDIT_READER_STALL_PROCESS"

type stalledProcessConfig struct {
	Server, Token string
	At            time.Time
}

type stalledProcessCommand struct {
	At time.Time
}

type stalledProcessReply struct {
	At    time.Time
	Ready string
}

func TestAStoppedProcessDoesNotClaimCoverageOfUndeliveredEvents(t *testing.T) {
	if settings := os.Getenv(stalledProcessEnvironment); settings != "" {
		if err := runStalledReaderProcess(settings); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		os.Exit(0)
	}

	ctx, cancel := context.WithTimeout(testwait.Context(t), 50*time.Second)
	t.Cleanup(cancel)
	services, err := config.ParseNATSServices(rows, boot.Settings{})
	require.NoError(t, err)
	started, err := audithub.Start(ctx, audithub.Settings{
		Dir: audithub.MemoryDir(t), Services: services,
		Static: []testnats.StaticUser{
			audithub.ObserverUser(),
			{NKey: audithub.StaticPublic(writer), Publish: []string{"$JS.API.STREAM.>"}, Subscribe: []string{"_INBOX.>"}},
		},
	})
	require.NoError(t, err)
	t.Cleanup(started.Close)
	h := hub{Hub: started, ctx: ctx}
	observer, err := h.Observe(ctx)
	require.NoError(t, err)
	t.Cleanup(observer.Close)
	writes := h.connect(t, 0, "writes around a stopped reader", audithub.AsStatic(writer))

	for _, pause := range []struct {
		name string
		step time.Duration
	}{
		{"one_long_pause", 40 * time.Second},
		{"repeated_short_pauses", 2800 * time.Millisecond},
	} {
		t.Run(pause.name, func(t *testing.T) {
			minute := time.Date(2000, time.January, 1, 12, 0, 0, 0, time.UTC)
			proxy := startStalledProcessProxy(t, ctx, h.URLs(0)[0])
			p := startStalledReaderProcess(t, ctx, h, proxy.url, minute.Add(-time.Minute))
			require.NoError(t, h.AwaitAuditInterest(ctx, audithub.Name(0)))
			write := func(stream string) string {
				t.Helper()
				stream = strings.ToUpper(pause.name) + "_" + stream
				subject := "$JS.API.STREAM.CREATE." + stream
				code, _ := h.answer(t, writes, subject, fmt.Sprintf(`{"name":%q,"storage":"memory","num_replicas":1}`, stream))
				require.Zero(t, code)
				var id string
				awaitStalledProcess(t, ctx, "the hub observer's "+subject, func() bool {
					for _, event := range observer.Events() {
						if event.Subject == subject {
							id = event.ID
							return true
						}
					}
					return false
				})
				require.NotEmpty(t, id)
				return id
			}
			read := func(id string) {
				t.Helper()
				awaitStalledProcess(t, ctx, "the reader's event "+id, func() bool {
					return strings.Contains(p.out.String(), `"event_id":"`+id+`"`)
				})
			}
			advance := func(until time.Time) stalledProcessReply {
				t.Helper()
				var reply stalledProcessReply
				for p.at.Before(until) {
					next := p.at.Add(2 * time.Second)
					if next.After(until) {
						next = until
					}
					reply = p.exchange(t, stalledProcessCommand{At: next})
				}
				return reply
			}

			read(write("QUIET_MINUTE_EARLY_EVENT"))
			require.Empty(t, advance(minute).Ready, "%s", p.log.String())
			awaitStalledProcess(t, ctx, "the baseline heartbeat", func() bool {
				text := p.out.String()
				return strings.Contains(text, `"kind":"heartbeat"`) && strings.HasSuffix(text, "\n")
			})
			beats := p.out.lines(t, "heartbeat")
			require.Len(t, beats, 1)
			require.Equal(t, minute.Add(-time.Minute), beats[0].Start)
			require.Equal(t, minute, beats[0].End)
			require.Equal(t, 1, beats[0].EventsRead)
			require.Zero(t, beats[0].EventsDropped)

			frozen, end := minute.Add(40*time.Second), minute.Add(time.Minute)
			advance(frozen)
			read(write("READ_BEFORE_THE_STOP"))
			require.Empty(t, p.exchange(t, stalledProcessCommand{At: frozen}).Ready)
			baseline := proxy.baseline()
			require.GreaterOrEqual(t, baseline, uint64(2), "the constructor's connect and subscription PINGs must already have completed")
			p.stop(t, ctx)
			proxy.hold()

			missed := []string{write("UNDELIVERED_WHILE_STOPPED_ONE"), write("UNDELIVERED_WHILE_STOPPED_TWO")}
			awaitStalledProcess(t, ctx, "both observer events in the held TCP prefix", func() bool {
				held := proxy.buffered()
				for _, id := range missed {
					if !strings.Contains(held, id) {
						return false
					}
				}
				return true
			})
			require.NotContains(t, proxy.buffered(), "PONG\r\n", "an earlier PONG must not validate this minute")
			for _, id := range missed {
				require.NotContains(t, p.out.String(), id)
			}
			require.Greater(t, end.Sub(frozen), 10*time.Second, "the unread span must exceed the accepted ten-second tail")

			for {
				resumed := p.at.Add(pause.step)
				require.NoError(t, p.commands.Encode(stalledProcessCommand{At: resumed}))
				require.NoError(t, p.cmd.Process.Signal(syscall.SIGCONT))
				if resumed.Before(end) {
					reply := p.receive(t)
					require.Equal(t, resumed, reply.At)
					require.Empty(t, reply.Ready, "%s", p.log.String())
					require.Equal(t, baseline, proxy.pingCount.Load(), "no minute has ended yet")
					p.stop(t, ctx)
					continue
				}

				select {
				case ping := <-proxy.pings:
					require.Greater(t, ping, baseline, "the minute fence must initiate a new PING")
				case result := <-p.replies:
					require.NoError(t, result.err, "stderr: %s", p.log.String())
					t.Fatalf("Ready answered at %s with %q before a post-boundary PING while observer events %v remain in the held TCP prefix", result.reply.At, result.reply.Ready, missed)
				case err := <-proxy.failed:
					t.Fatalf("the TCP proxy ended before the minute fence PING: %v", err)
				case <-ctx.Done():
					t.Fatal("the reader neither initiated its minute fence PING nor answered Ready before the process proof's deadline")
				}

				heldPrefix := testwait.UntilBeforeAnswer(t, "the observer MSG prefix followed by the minute fence PONG", "Ready", p.replies, func() (string, bool) {
					require.NoError(t, ctx.Err())
					held := proxy.buffered()
					return held, strings.Contains(held, "\r\nPONG\r\n")
				})
				pong := strings.LastIndex(heldPrefix, "\r\nPONG\r\n")
				for _, id := range missed {
					at := strings.Index(heldPrefix, id)
					require.GreaterOrEqual(t, at, 0, "the held TCP prefix lost observer event %s", id)
					require.Less(t, at, pong, "the server sent observer event %s after the minute fence PONG", id)
				}
				select {
				case result := <-p.replies:
					t.Fatalf("Ready answered before its matching PONG was delivered: %+v; stderr: %s", result, p.log.String())
				default:
				}
				for _, id := range missed {
					require.NotContains(t, p.out.String(), id, "the raw TCP gate must still hold each unread event")
				}
				require.NoError(t, proxy.release())
				reply := p.receive(t)
				require.Equal(t, resumed, reply.At)
				require.Empty(t, reply.Ready, "a successful fence must account the held prefix before Ready answers: %s", p.log.String())
				p.kill()
				break
			}

			seen, covered := map[string]bool{}, false
			for text := range strings.Lines(p.out.String()) {
				var record line
				require.NoError(t, json.Unmarshal([]byte(text), &record), "%s", text)
				if record.Kind == "write" {
					seen[record.EventID] = true
				}
				if record.Kind == "heartbeat" && record.Start.Equal(minute) {
					require.False(t, covered, "a minute must have only one heartbeat")
					covered = true
					require.Equal(t, end, record.End)
					for _, id := range missed {
						require.True(t, seen[id], "the coverage heartbeat preceded observer event %s", id)
					}
					require.Equal(t, 1+len(missed), record.EventsRead)
					require.Zero(t, record.EventsDropped)
				}
			}
			require.True(t, covered, "a successful same-connection fence must retain the ordinary coverage heartbeat; stdout: %s\nstderr: %s", p.out.String(), p.log.String())
			require.Empty(t, p.out.lines(t, "gap"), "no connection or event was lost")
		})
	}
}

type stalledProcessProxy struct {
	url       string
	mu        sync.Mutex
	client    net.Conn
	server    net.Conn
	holding   bool
	held      bytes.Buffer
	pingCount atomic.Uint64
	pings     chan uint64
	failed    chan error
}

func startStalledProcessProxy(t *testing.T, ctx context.Context, target string) *stalledProcessProxy {
	t.Helper()
	serverURL, err := url.Parse(target)
	require.NoError(t, err)
	require.NotEmpty(t, serverURL.Host)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	proxy := &stalledProcessProxy{
		url: "nats://" + listener.Addr().String(), pings: make(chan uint64, 16), failed: make(chan error, 2),
	}
	t.Cleanup(func() {
		_ = listener.Close()
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		if proxy.client != nil {
			_ = proxy.client.Close()
		}
		if proxy.server != nil {
			_ = proxy.server.Close()
		}
	})
	go func() {
		client, err := listener.Accept()
		if err != nil {
			proxy.failed <- err
			return
		}
		defer func() { _ = client.Close() }()
		server, err := (&net.Dialer{}).DialContext(ctx, "tcp", serverURL.Host)
		if err != nil {
			proxy.failed <- err
			return
		}
		defer func() { _ = server.Close() }()
		proxy.mu.Lock()
		proxy.client, proxy.server = client, server
		proxy.mu.Unlock()
		go func() {
			_, err := io.Copy(proxy, server)
			proxy.failed <- err
			_ = client.Close()
			_ = server.Close()
		}()
		reader := bufio.NewReader(client)
		for {
			frame, err := reader.ReadBytes('\n')
			if err != nil {
				proxy.failed <- err
				return
			}
			if bytes.Equal(frame, []byte("PING\r\n")) {
				proxy.pings <- proxy.pingCount.Add(1)
			}
			if _, err := server.Write(frame); err != nil {
				proxy.failed <- err
				return
			}
		}
	}()
	return proxy
}

func (p *stalledProcessProxy) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.holding {
		return p.held.Write(data)
	}
	return p.client.Write(data)
}

func (p *stalledProcessProxy) baseline() uint64 {
	for {
		select {
		case <-p.pings:
		default:
			return p.pingCount.Load()
		}
	}
}

func (p *stalledProcessProxy) hold() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.holding = true
}

func (p *stalledProcessProxy) buffered() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.held.String()
}

func (p *stalledProcessProxy) release() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, err := p.held.WriteTo(p.client); err != nil {
		return err
	}
	p.holding = false
	return nil
}

type stalledProcessResult struct {
	reply stalledProcessReply
	err   error
}

type stalledReaderProcess struct {
	cmd      *exec.Cmd
	commands *json.Encoder
	replies  chan stalledProcessResult
	out, log output
	at       time.Time
	kill     func()
}

func startStalledReaderProcess(t *testing.T, ctx context.Context, h hub, server string, at time.Time) *stalledReaderProcess {
	t.Helper()
	service, exists := h.Service(config.NATSAuditRead)
	require.True(t, exists)
	settings, err := json.Marshal(stalledProcessConfig{Server: server, Token: h.Token(service, time.Hour), At: at})
	require.NoError(t, err)
	binary, err := os.Executable()
	require.NoError(t, err)
	input, commands, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = input.Close(), commands.Close() })
	replies, responses, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = replies.Close(), responses.Close() })
	deadline, ok := ctx.Deadline()
	require.True(t, ok)
	require.NoError(t, commands.SetWriteDeadline(deadline))
	require.NoError(t, replies.SetReadDeadline(deadline))

	p := &stalledReaderProcess{commands: json.NewEncoder(commands), replies: make(chan stalledProcessResult, 2), at: at}
	p.cmd = exec.CommandContext(ctx, binary, "-test.run=^TestAStoppedProcessDoesNotClaimCoverageOfUndeliveredEvents$", "-test.timeout=55s")
	p.cmd.Env = append(os.Environ(), stalledProcessEnvironment+"="+string(settings))
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = input, &p.out, &p.log
	p.cmd.ExtraFiles = []*os.File{responses}
	p.cmd.WaitDelay = time.Second
	require.NoError(t, p.cmd.Start())
	p.kill = sync.OnceFunc(func() {
		if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("kill the stalled reader: %v", err)
		}
		err := p.cmd.Wait()
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			t.Errorf("the reader did not exit by SIGKILL: %v; stderr: %s", err, p.log.String())
			return
		}
		status, ok := exited.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Errorf("the reader did not exit by SIGKILL: %v; stderr: %s", err, p.log.String())
		}
	})
	t.Cleanup(p.kill)
	require.NoError(t, input.Close())
	require.NoError(t, responses.Close())
	go func() {
		decoder := json.NewDecoder(replies)
		for {
			var result stalledProcessResult
			result.err = decoder.Decode(&result.reply)
			p.replies <- result
			if result.err != nil {
				return
			}
		}
	}()
	require.Equal(t, at, p.receive(t).At)
	return p
}

func (p *stalledReaderProcess) receive(t *testing.T) stalledProcessReply {
	t.Helper()
	result := testwait.Receive(t, "the reader's Ready response", p.replies)
	require.NoError(t, result.err, "stdout: %s\nstderr: %s", p.out.String(), p.log.String())
	p.at = result.reply.At
	return result.reply
}

func (p *stalledReaderProcess) exchange(t *testing.T, command stalledProcessCommand) stalledProcessReply {
	t.Helper()
	require.NoError(t, p.commands.Encode(command))
	reply := p.receive(t)
	require.Equal(t, command.At, reply.At)
	return reply
}

func (p *stalledReaderProcess) stop(t *testing.T, ctx context.Context) {
	t.Helper()
	require.NoError(t, p.cmd.Process.Signal(syscall.SIGSTOP))
	type stopped struct {
		pid    int
		status syscall.WaitStatus
		err    error
	}
	observed := make(chan stopped, 1)
	go func() {
		var result stopped
		result.pid, result.err = syscall.Wait4(p.cmd.Process.Pid, &result.status, syscall.WUNTRACED, nil)
		observed <- result
	}()
	select {
	case result := <-observed:
		require.NoError(t, result.err)
		require.Equal(t, p.cmd.Process.Pid, result.pid)
		require.True(t, result.status.Stopped(), "the child exited instead of stopping: %v; stderr: %s", result.status, p.log.String())
		require.Equal(t, syscall.SIGSTOP, result.status.StopSignal())
	case <-ctx.Done():
		t.Fatal("the kernel did not acknowledge SIGSTOP before the process proof's deadline")
	}
}

func awaitStalledProcess(t *testing.T, ctx context.Context, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		require.NoError(t, ctx.Err(), "waiting for %s", what)
		return what, holds()
	})
}

func runStalledReaderProcess(settings string) error {
	var config stalledProcessConfig
	if err := json.Unmarshal([]byte(settings), &config); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	makers, err := NewMakers([]string{maker})
	if err != nil {
		return err
	}
	var clock atomic.Int64
	clock.Store(config.At.UnixNano())
	timing := Deployed()
	timing.Settle, timing.Ping = 0, time.Hour
	r := New(Config{
		Servers: []string{config.Server}, Token: tokenText(config.Token), Replica: "stopped", Makers: makers,
		Out: os.Stdout, Log: slog.New(slog.NewJSONHandler(os.Stderr, nil)), Timing: timing,
	})
	r.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	connection, err := r.dial(config.Token)
	if err != nil {
		return err
	}
	defer connection.close()
	connection.checked = r.now()
	connection.sub, err = connection.conn.ChanSubscribe(natsgrant.AuditSubject, connection.events)
	if err != nil {
		return err
	}
	connection.status = connection.sub.StatusChanged(nats.SubscriptionSlowConsumer, nats.SubscriptionActive)
	r.countDrops(connection)
	if _, err := connection.confirm(); err != nil {
		return err
	}
	connection.started, connection.confirmed, connection.checked = config.At, config.At, config.At
	r.current = connection
	exited := make(chan error, 1)
	go func() { exited <- r.Run(ctx) }()
	defer func() {
		cancel()
		<-exited
	}()

	responses := os.NewFile(3, "audit-reader-process-responses")
	defer func() { _ = responses.Close() }()
	encoder, decoder := json.NewEncoder(responses), json.NewDecoder(os.Stdin)
	answer := func() error {
		reply := stalledProcessReply{At: r.now()}
		if err := r.Ready(ctx); err != nil {
			reply.Ready = err.Error()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return encoder.Encode(reply)
	}
	if err := answer(); err != nil {
		return err
	}
	for {
		var command stalledProcessCommand
		if err := decoder.Decode(&command); err != nil {
			return err
		}
		clock.Store(command.At.UnixNano())
		if err := answer(); err != nil {
			return err
		}
	}
}
