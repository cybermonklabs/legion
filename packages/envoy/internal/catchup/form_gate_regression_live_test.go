//go:build natslive

package catchup

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
)

type formGateLog struct {
	line    string
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *formGateLog) Enabled(context.Context, slog.Level) bool { return true }
func (h *formGateLog) Handle(_ context.Context, record slog.Record) error {
	if record.Message == h.line {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	return nil
}

func (h *formGateLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *formGateLog) WithGroup(string) slog.Handler      { return h }

func newFormGateService(t *testing.T, uri string, logger *slog.Logger) *Service {
	t.Helper()
	s, err := newTestService(t, Config{
		Settings: Values{
			NATSURLs: []string{uri}, Identity: "gate-test", NATSTokenFile: "unused-before-start",
			HealthPort: 8080, ContextCap: 2, ReadBound: time.Minute, MaxQueueAge: time.Minute,
			ResponseThreshold: time.Hour, DrainLimit: 45 * time.Second, LandingWait: time.Second,
			RequestTime: 40 * time.Second, FollowsRate: 40,
		},
		Logger: logger, ProfileHistory: operationsStartFacts(true),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestABadConfirmationClosesPermissionBeforeEitherLoggerReturns(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		"catch-up serves nothing while a cause does not hold",
		"catch-up read a confirmation record it cannot take, and serves, sends and stores nothing",
	} {
		t.Run(line, func(t *testing.T) {
			_, uri := testnats.Start(t)
			log := &formGateLog{line: line, entered: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(log.release) })
			t.Cleanup(release)
			s := newFormGateService(t, uri, slog.New(log))
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			js, err := jetstream.New(admin)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{
				Name: native.ControlStream, Subjects: []string{"notifications.envoy.control.>"},
				Storage: jetstream.MemoryStorage, Metadata: map[string]string{bus.StreamIDMetadataKey: "gate-control"},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := js.Publish(testwait.Context(t), native.CatchupVisibilitySubject, []byte(`{"form":4}`)); err != nil {
				t.Fatal(err)
			}
			noEnv := func(string) (string, bool) { return "", false }
			client, err := bus.Connect([]string{uri}, bus.WithEnvironment(noEnv), bus.WithoutReconnect(), bus.WithoutStreamSubjects(), bus.WithStoreGate(s.holdStores, s.storePermission))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			s.store, s.answer, s.pinnedClient = client, client, client
			s.gate.notHolding[servingRecordForm] = false
			s.gate.notHolding[servingHubCheck] = false
			finished := make(chan error, 1)
			go func() { finished <- s.confirmationTry(testwait.Context(t), time.Now(), time.Minute, time.Minute) }()
			testwait.Receive(t, "the blocked refusal logger", log.entered)
			if !s.recordFormRefused() || !errors.Is(s.storePermission(), errStoresHeld) {
				t.Fatal("the bad record left a handoff permission open while its logger waited")
			}
			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			cause := make(chan bool, 1)
			go func() { cause <- s.causeHolds(servingRecordForm) }()
			select {
			case holds := <-cause:
				if holds {
					t.Error("the form cause still holds after decoding a bad record")
				}
			case <-ctx.Done():
				t.Error("the form cause waits on the blocked refusal logger")
			}
			if _, err := client.StoreUnconditional(ctx, native.ControlStream, bus.SubjectWrite{Subject: native.CatchupWitnessSubject}); !errors.Is(err, errStoresHeld) || errors.Is(err, bus.ErrUnacknowledged) {
				t.Errorf("a store while the refusal logger waited answered %v, want an unsent form refusal", err)
			}
			release()
			if err := testwait.Receive(t, "the confirmation attempt", finished); err != nil {
				t.Fatal(err)
			}
			if status, err := client.StreamStatus(testwait.Context(t), native.ControlStream, ""); err != nil || status.LastSequence != 1 {
				t.Fatalf("the stream after refusal: %+v (%v), want only the bad record", status, err)
			}
		})
	}
}

func TestACancelledContextChangeSendsNoReplyAfterBadFormButHealthyDrainAnswers(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"healthy drain", "bad form", "refused hub"} {
		t.Run(name, func(t *testing.T) {
			bad, refused := name == "bad form", name == "refused hub"
			_, uri := testnats.Start(t)
			s := newFormGateService(t, uri, slog.New(slog.NewTextHandler(io.Discard, nil)))
			noEnv := func(string) (string, bool) { return "", false }
			client, err := bus.Connect([]string{uri}, bus.WithEnvironment(noEnv), bus.WithoutStreamSubjects())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			s.store, s.answer = client, client
			s.gate.notHolding[servingRecordForm] = false
			s.gate.notHolding[servingHubCheck] = false
			s.hubGate = func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
				rule := natsversion.HubRule{}
				if refused {
					rule = natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{{Version: "0.0.0", GitCommit: "refused"}}}
				}
				return bus.NewHubGateForTest(t, service, rule, clients...)
			}
			service, err := client.AddService(bus.ServiceConfig{Name: "formgate", Version: "1.0.0", ReplyGate: s.storePermission})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = service.Stop() })
			const sid = "ses_gate"
			cid := strings.Repeat("a", 64)
			key, err := native.ContextCkey(sid, cid)
			if err != nil {
				t.Fatal(err)
			}
			release, err := s.takeContextTurn(testwait.Context(t), key)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			answered := make(chan error, 1)
			subject := native.CatchupPrefix + "follow.session." + sid + "." + cid
			if err := service.AddEndpoint("follow", subject, func(ctx context.Context, req *bus.ServiceRequest) {
				go func() { answered <- s.contextEndpoint(listenerwire.CatchupVerbFollow)(ctx, req) }()
			}); err != nil {
				t.Fatal(err)
			}
			requester := testnats.Connect(t, uri)
			t.Cleanup(requester.Close)
			inbox, err := requester.SubscribeSync("gate.context.reply")
			if err != nil {
				t.Fatal(err)
			}
			if err := requester.PublishRequest(subject, "gate.context.reply", []byte(`{"change":"0123456789abcdef0123456789abcdef"}`)); err != nil {
				t.Fatal(err)
			}
			testwait.Until(t, "the context handler to wait for its turn", func() (int, bool) {
				s.turnMu.Lock()
				defer s.turnMu.Unlock()
				n := s.turns[key].requests
				return n, n == 2
			})
			s.confirmation.mu.Lock()
			s.confirmation.formBad = bad
			s.confirmation.mu.Unlock()
			if err := service.Stop(); err != nil {
				t.Fatal(err)
			}
			err = testwait.Receive(t, "the cancelled context handler", answered)
			if (bad || refused) && !errors.Is(err, errStoresHeld) || !bad && !refused && err != nil {
				t.Fatalf("the cancelled context handler answered %v under %s", err, name)
			}
			if bad || refused {
				if err := client.Send(bus.SubjectWrite{Subject: "gate.context.reply", Data: []byte("marker")}); err != nil {
					t.Fatal(err)
				}
			}
			if err := client.Flush(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			msg, err := inbox.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			if bad || refused {
				if string(msg.Data) != "marker" {
					t.Fatalf("a cancelled handler sent a reply under %s before the marker: %q (%v)", name, msg.Data, msg.Header)
				}
			} else if refusal, err := native.DecodeContextRefusal(msg.Data); err != nil || refusal.Refused != native.ContextRefusalUnavailable {
				t.Fatalf("healthy drain answered %q (%v), want unavailable", msg.Data, err)
			}
		})
	}
}

func TestABadFormDuringTheHubWaitPreventsTheSendingDial(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	log := &formGateLog{line: "catch-up waits for a sending connection", entered: make(chan struct{}), release: make(chan struct{})}
	unlog := sync.OnceFunc(func() { close(log.release) })
	t.Cleanup(unlog)
	s := newFormGateService(t, uri, slog.New(log))
	noEnv := func(string) (string, bool) { return "", false }
	client, err := bus.Connect([]string{uri}, bus.WithEnvironment(noEnv), bus.WithoutStreamSubjects())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var dials atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			_ = conn.Close()
		}
	}()
	s.hooks.sendingURLs = []string{"nats://" + listener.Addr().(*net.TCPAddr).String()}
	s.store, s.answer = client, client
	s.gate.notHolding[servingStartWait] = false
	s.gate.notHolding[servingRecordForm] = false
	entered, release := make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	var checked sync.Once
	s.hubGate = func(service natsversion.Service, clients ...*bus.Client) *bus.HubGate {
		checked.Do(func() { close(entered) })
		<-release
		return bus.NewHubGateForTest(t, service, natsversion.HubRule{}, clients...)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	s.startSending(ctx)
	testwait.Receive(t, "the sending loop's hub wait", entered)
	s.confirmation.mu.Lock()
	s.confirmation.formBad = true
	s.confirmation.mu.Unlock()
	free()
	testwait.Receive(t, "the refused sending attempt", log.entered)
	if n := dials.Load(); n != 0 {
		t.Errorf("the sending loop dialled %d sockets after bad form during its hub wait, want none", n)
	}
	close(s.stop)
	unlog()
	s.handlers.Wait()
}
