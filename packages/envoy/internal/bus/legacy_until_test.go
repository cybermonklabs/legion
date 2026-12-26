package bus

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const untilBubbleChildEnv = "ENVOY_BUS_UNTIL_BUBBLE_CHILD"

var untilBubbleStarted atomic.Bool

func runUntilBubble(t *testing.T, f func(testing.TB)) {
	t.Helper()
	name := t.Name()
	if child := os.Getenv(untilBubbleChildEnv); child != "" {
		if child != name {
			t.Fatalf("the isolated bubble selected %q, want %q", name, child)
		}
		if !untilBubbleStarted.CompareAndSwap(false, true) {
			t.Fatal("the child already ran an isolated bubble")
		}
		completed := false
		testwait.Bubble(t, func(t testing.TB) {
			t.Cleanup(func() { completed = completed && !t.Failed() && !t.Skipped() })
			f(t)
			completed = true
		})
		if !completed || t.Failed() || t.Skipped() {
			t.Fatal("the isolated bubble did not finish successfully")
		}
		fmt.Printf("bus until bubble completed: %s\n", name)
		return
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	guard := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], guard, strings.Join(parts, "/"),
		untilBubbleChildEnv+"="+name, "TESTBRIDGE_TEST_ONLY=", "TEST_TOTAL_SHARDS=", "TEST_SHARD_INDEX=",
		"TEST_SHARD_STATUS_FILE=", "GO_TEST_WRAP=0", fmt.Sprintf("GOMAXPROCS=%d", runtime.GOMAXPROCS(0)))
	completions := 0
	for line := range strings.SplitAfterSeq(stdout, "\n") {
		if line == "bus until bubble completed: "+name+"\n" {
			completions++
		}
	}
	output := fmt.Sprintf("child stdout: %s\nchild stderr: %s", strings.ReplaceAll(stdout, "\n", "\nchild stdout: "), strings.ReplaceAll(stderr, "\n", "\nchild stderr: "))
	if err != nil || completions != 1 {
		t.Fatalf("the child must finish exactly one bubble for %s (%v):\n%s", name, err, output)
	}
	t.Log(output)
}

type untilWire struct {
	server   *natsserver.Server
	mu       sync.Mutex
	gates    []*untilReply
	sent     map[string]int
	answered map[string]int
	changed  chan struct{}
}

type untilReply struct {
	prefix  string
	skip    int
	flush   bool
	held    chan struct{}
	once    sync.Once
	pending []untilFrame
	open    bool
	wire    *untilWire
}

type untilFrame struct {
	write *untilWriter
	data  []byte
}

type untilWriter struct {
	net.Conn
	mu sync.Mutex
}

func (w *untilWriter) send(data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.Write(data)
	return err
}

func (w *untilWire) AwaitReply(t testing.TB, prefix string) {
	t.Helper()
	testwait.UntilChanged(t, "the native reply to "+prefix, func() (int, bool, <-chan struct{}) {
		w.mu.Lock()
		defer w.mu.Unlock()
		count := 0
		for subject, n := range w.answered {
			if strings.HasPrefix(subject, prefix) {
				count += n
			}
		}
		return count, count > 0, w.changed
	})
}

func newUntilWire(t testing.TB) *untilWire {
	t.Helper()
	server, err := natsserver.NewServer(&natsserver.Options{
		DontListen: true, NoSigs: true, NoLog: true,
		JetStream: true, StoreDir: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	t.Cleanup(func() { server.Shutdown(); server.WaitForShutdown() })
	return &untilWire{server: server, sent: make(map[string]int), answered: make(map[string]int), changed: make(chan struct{})}
}

func (w *untilWire) Hold(prefix string) *untilReply {
	w.mu.Lock()
	defer w.mu.Unlock()
	gate := &untilReply{prefix: prefix, held: make(chan struct{}), wire: w}
	w.gates = append(w.gates, gate)
	return gate
}

func (g *untilReply) Withheld() <-chan struct{} { return g.held }

func (g *untilReply) Release() {
	g.wire.mu.Lock()
	g.open = true
	pending := g.pending
	g.pending = nil
	g.wire.mu.Unlock()
	for _, frame := range pending {
		_ = frame.write.send(frame.data)
	}
}

func (w *untilWire) Sent(subject string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sent[subject]
}

func (w *untilWire) AwaitSent(t testing.TB, subject string, count int) {
	t.Helper()
	testwait.UntilChanged(t, "the native request count for "+subject, func() (int, bool, <-chan struct{}) {
		w.mu.Lock()
		defer w.mu.Unlock()
		counted := 0
		for sent, n := range w.sent {
			if strings.HasPrefix(sent, subject) {
				counted += n
			}
		}
		return counted, counted >= count, w.changed
	})
}

func (w *untilWire) InProcessConn() (net.Conn, error) {
	server, err := w.server.InProcessConn()
	if err != nil {
		return nil, err
	}
	client, relay := net.Pipe()
	replies := make(map[string]*untilReply)
	requests := make(map[string]string)
	var flush *untilReply
	var pings, pongs, kept int
	var mu sync.Mutex
	writer := &untilWriter{Conn: relay}
	go func() {
		defer server.Close()
		defer relay.Close()
		lines := bufio.NewReader(relay)
		for {
			line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
			if err != nil {
				return
			}
			if fields[0] == "PUB" || fields[0] == "HPUB" {
				mu.Lock()
				if fields[0] == "PUB" && len(fields) == 4 || fields[0] == "HPUB" && len(fields) == 5 {
					requests[fields[2]] = fields[1]
				}
				mu.Unlock()
				w.mu.Lock()
				w.sent[fields[1]]++
				close(w.changed)
				w.changed = make(chan struct{})
				for i := len(w.gates) - 1; i >= 0; i-- {
					gate := w.gates[i]
					if gate.open || !strings.HasPrefix(fields[1], gate.prefix) {
						continue
					}
					if gate.skip > 0 {
						gate.skip--
						break
					}
					mu.Lock()
					if gate.flush {
						flush, kept = gate, pings+1
					} else if fields[0] == "PUB" && len(fields) == 4 || fields[0] == "HPUB" && len(fields) == 5 {
						replies[fields[2]] = gate
					}
					mu.Unlock()
					break
				}
				w.mu.Unlock()
			}
			if fields[0] == "PING" {
				mu.Lock()
				pings++
				mu.Unlock()
			}
			if _, err := server.Write(append(line, payload...)); err != nil {
				return
			}
		}
	}()
	go func() {
		defer server.Close()
		defer relay.Close()
		lines := bufio.NewReader(server)
		for {
			line, payload, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
			if err != nil {
				return
			}
			mu.Lock()
			var gate *untilReply
			var subject string
			if fields[0] == "MSG" || fields[0] == "HMSG" {
				subject = requests[fields[1]]
				delete(requests, fields[1])
				gate = replies[fields[1]]
				delete(replies, fields[1])
			} else if fields[0] == "PONG" {
				pongs++
				if pongs == kept {
					gate, flush, kept = flush, nil, 0
				}
			}
			mu.Unlock()
			data := append(line, payload...)
			w.mu.Lock()
			held := gate != nil && !gate.open
			if held {
				gate.pending = append(gate.pending, untilFrame{write: writer, data: data})
				gate.once.Do(func() { close(gate.held) })
			}
			w.mu.Unlock()
			if !held {
				if err := writer.send(data); err != nil {
					return
				}
				if subject != "" {
					w.mu.Lock()
					w.answered[subject]++
					close(w.changed)
					w.changed = make(chan struct{})
					w.mu.Unlock()
				}
			}
		}
	}()
	return client, nil
}

func (w *untilWire) Connect(t testing.TB) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(w), nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func (w *untilWire) StoredOn(t testing.TB, subject string) uint64 {
	t.Helper()
	js, err := JetStreamUntil(testwait.Context(t), w.Connect(t), testnats.GiveUpDeadline(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Subjects[subject]
}

func (w *untilWire) Client(t testing.TB, options ...ConnectOption) *Client {
	t.Helper()
	end := testnats.GiveUpDeadline(t)
	options = append([]ConnectOption{
		WithFallbackWaitUntil(end), WithStartDeadline(end),
		WithCredential(nats.InProcessServer(w), nil),
		WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour),
	}, options...)
	client, err := ConnectOwningStream([]string{nats.DefaultURL}, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func TestAnOwnerlessLegacyCallEndsAtItsRetainedWallDeadline(t *testing.T) {
	t.Parallel()
	runUntilBubble(t, func(t testing.TB) {
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		end := time.Now().Add(300 * time.Millisecond)
		js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		held := wire.Hold(jsAPI("STREAM.INFO", "absolute_legacy"))
		type completion struct {
			err error
			at  time.Time
		}
		answer := make(chan completion, 1)
		go func() {
			_, err := js.StreamInfo("absolute_legacy")
			answer <- completion{err: err, at: time.Now()}
		}()
		testwait.Receive(t, "the ownerless stream lookup's real reply to be withheld", held.Withheld())
		got := testwait.Receive(t, "the ownerless lookup to end while its reply remains withheld", answer)
		if !errors.Is(got.err, context.DeadlineExceeded) || !got.at.Equal(end) {
			t.Fatalf("the withheld lookup answered %v at %s, want context.DeadlineExceeded at %s", got.err, got.at, end)
		}
	})
}

func TestAnExpiredLegacyWallEndStartsNoNativeRequest(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	relay := testnats.StartUnansweredRelayOn(t, url, jsAPI("STREAM.INFO", "expired_legacy"))
	conn := testnats.Connect(t, relay.URL())
	relay.Arm(0)
	js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(time.Now().Add(-time.Second), true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.StreamInfo("expired_legacy"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("an expired legacy call answered %v, want context.DeadlineExceeded", err)
	}
	raw := jetStreamUntilTheGiveUp(t, conn)
	if _, err := raw.StreamInfo("expired_legacy"); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("the counting control answered %v, want nats.ErrStreamNotFound", err)
	}
	if got := relay.Sent(); got != 1 {
		t.Fatalf("native requests = %d, want only the counting control", got)
	}
}

func TestDirectLegacySetupDisposesASubscriptionThatAnswersAfterItsWallEnd(t *testing.T) {
	t.Parallel()
	for _, pull := range []bool{false, true} {
		t.Run(fmt.Sprintf("pull=%t", pull), func(t *testing.T) {
			t.Parallel()
			runUntilBubble(t, func(t testing.TB) {
				const stream, subject, consumer = "late_setup", "late.setup", "late_consumer"
				wire := newUntilWire(t)
				conn := wire.Connect(t)
				raw, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
					t.Fatal(err)
				}
				deleted, err := conn.SubscribeSync(jsAPI("CONSUMER.DELETE", stream, consumer))
				if err != nil {
					t.Fatal(err)
				}
				if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
					t.Fatal(err)
				}
				end := time.Now().Add(300 * time.Millisecond)
				js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true), nats.MaxWait(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				held := wire.Hold(jsAPI("CONSUMER.CREATE", stream, consumer, subject))
				type completion struct {
					sub *nats.Subscription
					err error
					at  time.Time
				}
				answer := make(chan completion, 1)
				life := testwait.Context(t)
				go func() {
					opts := []nats.SubOpt{nats.BindStream(stream), nats.SkipConsumerLookup(), nats.Context(life)}
					var sub *nats.Subscription
					var err error
					if pull {
						sub, err = js.PullSubscribe(subject, consumer, opts...)
					} else {
						sub, err = js.Subscribe(subject, func(*nats.Msg) {}, append(opts, nats.Durable(consumer))...)
					}
					answer <- completion{sub: sub, err: err, at: time.Now()}
				}()
				testwait.Receive(t, "the real consumer-create answer to be held", held.Withheld())
				got := testwait.Receive(t, "the direct setup to end while its create reply remains withheld", answer)
				if got.sub != nil || !errors.Is(got.err, context.DeadlineExceeded) || !got.at.Equal(end) {
					t.Fatalf("abandoned setup = (%v, %v) at %s, want nil and deadline at %s", got.sub, got.err, got.at, end)
				}
				held.Release()
				if _, err := deleted.NextMsgWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("the successful late subscription was not unsubscribed: %v", err)
				}
			})
		})
	}
}

func TestSuccessfulDirectLegacySetupKeepsItsSubscriptionLifetime(t *testing.T) {
	t.Parallel()
	for _, pull := range []bool{false, true} {
		t.Run(fmt.Sprintf("pull=%t", pull), func(t *testing.T) {
			t.Parallel()
			const stream, subject = "live_setup", "live.setup"
			_, url := testnats.Start(t)
			conn := testnats.Connect(t, url)
			raw := jetStreamUntilTheGiveUp(t, conn)
			if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
				t.Fatal(err)
			}
			js, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
			if err != nil {
				t.Fatal(err)
			}
			delivered := make(chan string, 1)
			var sub *nats.Subscription
			if pull {
				sub, err = js.PullSubscribe(subject, "", nats.BindStream(stream), nats.Context(testwait.Context(t)))
			} else {
				sub, err = js.Subscribe(subject, func(msg *nats.Msg) { delivered <- string(msg.Data) }, nats.BindStream(stream), nats.Context(testwait.Context(t)))
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sub.Unsubscribe() })
			if _, err := raw.Publish(subject, []byte("after setup")); err != nil {
				t.Fatal(err)
			}
			if pull {
				messages, err := sub.Fetch(1, nats.Context(testnats.Context(t)))
				if err != nil || len(messages) != 1 || string(messages[0].Data) != "after setup" {
					t.Fatalf("the successful pull setup lost its lifetime: messages=%v error=%v", messages, err)
				}
			} else if got := testwait.Receive(t, "a message after the temporary setup guard ended", delivered); got != "after setup" {
				t.Fatalf("the subscription delivered %q, want after setup", got)
			}
		})
	}
}

func TestLaterConsumerNamesPagesKeepTheExplicitOwnersWallEnd(t *testing.T) {
	t.Parallel()
	runUntilBubble(t, func(t testing.TB) {
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		raw, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"page.probe"}, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
		end := time.Now().Add(500 * time.Millisecond)
		owner := &Client{clock: clock.Real(), fallbackWaitUntil: clock.DeadlineAt(end, true)}
		pages := consumerNamesOn(owner, conn)
		if _, err := pages(testwait.Context(t), 0); err != nil {
			t.Fatal(err)
		}
		held := wire.Hold(StreamConsumerNamesSubject)
		type completion struct {
			err error
			at  time.Time
		}
		answer := make(chan completion, 1)
		go func() {
			_, err := pages(context.Background(), 1)
			answer <- completion{err: err, at: time.Now()}
		}()
		testwait.Receive(t, "the later consumer-name page's actual reply to be withheld", held.Withheld())
		got := testwait.Receive(t, "the later page to end at the same absolute end as page zero", answer)
		if !errors.Is(got.err, context.DeadlineExceeded) || !got.at.Equal(end) {
			t.Fatalf("the later page answered %v at %s, want deadline at %s", got.err, got.at, end)
		}
	})
}

func TestALegacyWallEndAllowsAnAnswerAfterTheOldNativeChildWait(t *testing.T) {
	t.Parallel()
	runUntilBubble(t, func(t testing.TB) {
		const stream, subject = "late_answer", "late.answer"
		wire := newUntilWire(t)
		conn := wire.Connect(t)
		raw, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
			t.Fatal(err)
		}
		end := time.Now().Add(8 * time.Second)
		js, err := JetStreamUntil(testwait.Context(t), conn, clock.DeadlineAt(end, true))
		if err != nil {
			t.Fatal(err)
		}
		held := wire.Hold(jsAPI("STREAM.INFO", stream))
		type completion struct {
			info *nats.StreamInfo
			err  error
			at   time.Time
		}
		answer := make(chan completion, 1)
		go func() {
			info, err := js.StreamInfo(stream)
			answer <- completion{info: info, err: err, at: time.Now()}
		}()
		testwait.Receive(t, "the server's actual stream-info reply to be withheld", held.Withheld())
		releaseAt := time.Now().Add(5100 * time.Millisecond)
		timer := time.AfterFunc(time.Until(releaseAt), held.Release)
		defer timer.Stop()
		got := testwait.Receive(t, "the stream lookup to accept the real reply after its old native child", answer)
		if got.err != nil || got.info == nil || got.info.Config.Name != stream || got.at.Before(releaseAt) || !got.at.Before(end) {
			t.Fatalf("the delayed stream lookup = (%v, %v) at %s, want success after %s before %s", got.info, got.err, got.at, releaseAt, end)
		}
	})
}

func TestALegacyWallEndPreservesStreamInfoOptionsAndCallerRequest(t *testing.T) {
	t.Parallel()
	const stream, subject = "request_options", "options.match"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	raw := jetStreamUntilTheGiveUp(t, conn)
	if _, err := raw.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Publish(subject, []byte("stored")); err != nil {
		t.Fatal(err)
	}
	sent := make(chan string, 8)
	js, err := JetStreamUntil(testwait.Context(t), conn, testnats.GiveUpDeadline(t), nats.APIPrefix("$JS.API"), nats.ClientTrace{
		RequestSent: func(subject string, _ []byte) {
			select {
			case sent <- subject:
			default:
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := &nats.StreamInfoRequest{SubjectsFilter: subject}
	info, err := js.StreamInfo(stream, request, nats.MaxWait(time.Hour))
	if err != nil {
		t.Fatalf("the explicit wait/options collided with the effective context: %v", err)
	}
	if info.State.Subjects[subject] != 1 || request.SubjectsFilter != subject {
		t.Fatalf("stream info/options changed: subjects=%v request=%+v", info.State.Subjects, request)
	}
	if got := testwait.Receive(t, "the retained handle's native trace", sent); got != jsAPI("STREAM.INFO", stream) {
		t.Fatalf("API prefix/trace used %q, want the stream-info request", got)
	}
}
