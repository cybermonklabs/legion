package intake

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const streamInfoRequest = "$JS.API.STREAM.INFO." + notificationStream

// refusedInfoRig runs the intake of one daemon on a real server through a proxy that refuses and counts
// its reads of the notification stream's info. The test itself publishes and looks past the proxy.
type refusedInfoRig struct {
	pool   *pgxpool.Pool
	logs   *lockedBuffer
	admin  jetstream.JetStream
	stream jetstream.Stream
	proxy  *testnats.RefusingProxy
	spec   ConsumerSpec
	clock  *sweepClock
	dial   func() *nats.Conn

	applied chan string
	seen    []string
	failing atomic.Bool
	rosters atomic.Int64
}

func newRefusedInfoRig(t *testing.T, server string) *refusedInfoRig {
	t.Helper()
	upstream, err := url.Parse(server)
	if err != nil {
		t.Fatal(err)
	}
	r := &refusedInfoRig{pool: migratedPool(t), logs: &lockedBuffer{}, clock: newSweepClock(), applied: make(chan string, 16),
		proxy: testnats.NewRefusingProxy(t, upstream.Host, streamInfoRequest)}
	r.dial = func() *nats.Conn { return testnats.Connect(t, "nats://"+r.proxy.Addr) }
	return r
}

func scopedRefusedInfoRig(t *testing.T) *refusedInfoRig {
	t.Helper()
	spec := consumerSpec(nil)
	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	r := newRefusedInfoRig(t, hub.URL())
	r.spec = consumerSpec(r.logs)
	r.spec.Scoped = true
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	r.admin = admin
	if r.stream, err = admin.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: notificationStream,
		Subjects: []string{"notifications.>", "private.*.notifications.>"}}); err != nil {
		t.Fatal(err)
	}
	file := daemonGrantTokenFile(t)
	r.dial = func() *nats.Conn {
		conn, err := natsauth.ConnectService([]string{"nats://" + r.proxy.Addr}, file, natsauth.ServiceTokenFileKey, t.Name(),
			nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond))
		if err != nil {
			t.Fatalf("connect the scoped daemon: %v\n%s", err, hub.ServiceLog())
		}
		t.Cleanup(conn.Close)
		return conn
	}
	return r
}

func fixedRefusedInfoRig(t *testing.T) *refusedInfoRig {
	t.Helper()
	js, stream := testJetStream(t)
	r := newRefusedInfoRig(t, js.Conn().ConnectedUrl())
	r.admin, r.stream, r.spec = js, stream, consumerSpec(r.logs)
	return r
}

func freshRefusedInfoRig(t *testing.T) *refusedInfoRig {
	t.Helper()
	js, stream, _ := freshJetStream(t)
	r := newRefusedInfoRig(t, js.Conn().ConnectedUrl())
	cutover(t, r.pool, consumernames.CutoverDone)
	proxied, err := jetstream.New(r.dial())
	if err != nil {
		t.Fatal(err)
	}
	r.admin, r.stream, r.spec = js, stream, freshSpec(t, r.logs, proxied)
	return r
}

// start runs the intake as the daemon does: its consumers with the issue worker's hand-over, the watch
// that asks for the Dispatch roster, and the hand-off consumer.
func (r *refusedInfoRig) start(t *testing.T) (*Consumers, func()) {
	t.Helper()
	js, err := jetstream.New(r.dial())
	if err != nil {
		t.Fatal(err)
	}
	spec := r.spec
	spec.Clock = r.clock
	spec.DispatchGap = func() { r.rosters.Add(1) }
	spec.HandoffIssue = func(_ context.Context, hint IssueHint, complete func(error)) bool {
		r.applied <- fmt.Sprintf("issue event %d", hint.Event)
		complete(nil)
		return true
	}
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(r.pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v\n%s", err, r.logs)
	}
	handoffs, err := OpenHandoffs(testwait.Context(t), js, testpg.ForProject(r.pool), spec)
	if err != nil {
		t.Fatalf("OpenHandoffs: %v\n%s", err, r.logs)
	}
	handler := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		wake, ok := fact.(ListenerWake)
		if !ok {
			return Result{}, fmt.Errorf("unexpected fact %T", fact)
		}
		if r.failing.Load() {
			return Result{}, errors.New("the wake cannot be applied yet")
		}
		r.applied <- wake.Session
		return Result{}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	if err := consumers.StartDispatch(ctx, handler); err != nil {
		t.Fatalf("StartDispatch: %v", err)
	}
	group, running := errgroup.WithContext(ctx)
	group.Go(func() error { return consumers.Run(running, handler) })
	group.Go(func() error { consumers.WatchTaskDispatchConnection(running); return nil })
	group.Go(func() error {
		return handoffs.Run(running, func(_ context.Context, handoff Handoff, _ []byte) (bool, error) {
			r.applied <- handoff.TargetSession
			return false, nil
		})
	})
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := group.Wait(); err != nil {
			t.Errorf("the intake ended with %v", err)
		}
		consumers.Close()
		handoffs.Close()
		js.Conn().Close()
	}
	t.Cleanup(stop)
	return consumers, stop
}

func (r *refusedInfoRig) wake(t *testing.T, subject, session string) *jetstream.PubAck {
	t.Helper()
	return publish(t, r.admin, subject, nativeWakeEnvelope(t, session))
}

func (r *refusedInfoRig) issueEvent(t *testing.T, subject string, id int) *jetstream.PubAck {
	t.Helper()
	return publish(t, r.admin, subject, envelopeJSON(t, DispatchEventID(int64(id)), "dispatch",
		fmt.Sprintf(`{"id":%d,"issue_key":"CAPTURE-3","seq":%[1]d,"type":"issue.updated","payload":{"status":"todo"}}`, id)))
}

func (r *refusedInfoRig) handoff(t *testing.T, session string) {
	t.Helper()
	publish(t, r.admin, listenerwire.LegionHandoffSubject(captureToken, session), handoffJSON(t, captureToken, session))
}

// requireApplied waits for each of want. Delivery is at least once, so an earlier message can come again.
func (r *refusedInfoRig) requireApplied(t *testing.T, want ...string) {
	t.Helper()
	for left := slices.Clone(want); len(left) > 0; {
		got := testwait.Receive(t, fmt.Sprintf("the intake to apply %q", left), r.applied)
		if at := slices.Index(left, got); at >= 0 {
			left = slices.Delete(left, at, at+1)
		} else if !slices.Contains(r.seen, got) {
			t.Fatalf("the intake applied %q, want %q", got, left)
		}
	}
	r.seen = append(r.seen, want...)
}

func (r *refusedInfoRig) requireRosterAfter(t *testing.T, before int64, when string) {
	t.Helper()
	testwait.Eventually(t, "the intake to ask for the Dispatch roster at "+when, func() bool { return r.rosters.Load() > before })
}

func (r *refusedInfoRig) requireNoInfoRead(t *testing.T) {
	t.Helper()
	if asked := r.proxy.Refused(streamInfoRequest); asked != 0 {
		t.Errorf("the intake asked for the info of %s %d times, want none", notificationStream, asked)
	}
}

func (r *refusedInfoRig) durable(t *testing.T, logical string) string {
	t.Helper()
	if r.spec.Names == consumernames.ModeFresh {
		return currentName(t, r.pool, logical)
	}
	return logical
}

// probeRequests are the requests that ask the stream about the Dispatch consumer's messages.
func (r *refusedInfoRig) probeRequests(t *testing.T) []string {
	t.Helper()
	logical := dispatchConsumerName(r.spec.Project)
	open := "$JS.API.CONSUMER.CREATE." + notificationStream + "." + logical + "-probe"
	filter := consumerInfo(t, r.stream, r.durable(t, logical)).Config.FilterSubject
	if filter == "" {
		return []string{open + "-leader"}
	}
	return []string{open + "." + filter, open + "-leader." + filter}
}

// Each row runs after the one before it on one server and one database.
//
//nolint:paralleltest // its reads go through probes inside scopedProbeReadBound, 2 s, a wall-clock bound the load of tests beside it can cross.
func TestTheIntakeLosesNoWorkWhileNATSRefusesTheStreamsInfo(t *testing.T) {
	const issueSubject = "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	wake := WakeConsumerName(captureProject)
	for _, path := range []struct {
		name string
		rig  func(*testing.T) *refusedInfoRig
	}{
		{"scoped, through the auth service", scopedRefusedInfoRig},
		{"fixed names", fixedRefusedInfoRig},
		{"fresh names", freshRefusedInfoRig},
	} {
		t.Run(path.name, func(t *testing.T) {
			r := path.rig(t)
			ctx := testwait.Context(t)
			row := func(name string, run func(*testing.T)) {
				t.Helper()
				if !t.Run(name, func(t *testing.T) { run(t); r.requireNoInfoRead(t) }) {
					t.FailNow()
				}
			}
			var consumers *Consumers
			var stop func()
			start := func(t *testing.T) {
				before := r.rosters.Load()
				consumers, stop = r.start(t)
				r.requireRosterAfter(t, before, "its start")
			}
			// A row's own cleanup would stop an intake that the next row still uses.
			whole := t

			row("start", func(t *testing.T) {
				start(whole)
				r.wake(t, legionWakeSubject, "started")
				r.issueEvent(t, issueSubject, 2001)
				r.handoff(t, "ses_started")
				r.requireApplied(t, "started", "issue event 2001", "ses_started")
			})
			row("restart", func(t *testing.T) {
				stop()
				r.wake(t, legionWakeSubject, "stored while stopped")
				r.issueEvent(t, issueSubject, 2002)
				r.handoff(t, "ses_stopped")
				start(whole)
				r.requireApplied(t, "stored while stopped", "issue event 2002", "ses_stopped")
			})
			row("a missing reader with a saved place", func(t *testing.T) {
				stop()
				if saved := storedStreamSeq(t, r.pool, wake); saved == 0 {
					t.Fatal("control: the wake consumer has no saved place")
				}
				for _, logical := range []string{wake, dispatchConsumerName(captureProject)} {
					if err := r.stream.DeleteConsumer(ctx, r.durable(t, logical)); err != nil {
						t.Fatal(err)
					}
				}
				r.wake(t, legionWakeSubject, "stored without a reader")
				start(whole)
				r.requireApplied(t, "stored without a reader")
			})
			if r.spec.Scoped {
				row("ordinary and private events", func(t *testing.T) {
					r.wake(t, legionWakeSubject, "ordinary")
					r.wake(t, "private.CAPTURE."+legionWakeSubject, "private")
					r.issueEvent(t, issueSubject, 2003)
					r.issueEvent(t, "private.CAPTURE."+issueSubject, 2004)
					r.requireApplied(t, "ordinary", "private", "issue event 2003", "issue event 2004")
				})
			}
			row("a recorded failure", func(t *testing.T) {
				r.failing.Store(true)
				sent := r.wake(t, legionWakeSubject, "failed first")
				waitOpenFailures(t, r.pool, wake, sent.Sequence)
				stored, err := r.stream.GetMsg(ctx, sent.Sequence)
				if err != nil {
					t.Fatal(err)
				}
				if failure, _ := intakeRecordOf(t, r.pool, wake, sent.Sequence); !failure.StoredAt.Equal(stored.Time.Truncate(time.Microsecond)) {
					t.Errorf("the failure record says its message was stored at %s, want the stream's %s", failure.StoredAt, stored.Time)
				}
				r.failing.Store(false)
				r.requireApplied(t, "failed first")
				assertAcknowledgedThrough(t, r.stream, r.durable(t, wake), sent)
				if failure, found := intakeRecordOf(t, r.pool, wake, sent.Sequence); found {
					t.Errorf("the applied message keeps the failure %+v", failure)
				}
			})
			row("a reconcile whose probe is unanswered", func(t *testing.T) {
				last := r.issueEvent(t, issueSubject, 2005)
				r.requireApplied(t, "issue event 2005")
				assertAcknowledgedThrough(t, r.stream, r.durable(t, dispatchConsumerName(captureProject)), last)
				// The consumer never reaches another reader's message, so only the stream can say that nothing
				// waits before it.
				beyond := int64(r.wake(t, legionWakeSubject, "beyond the Dispatch consumer").Sequence)
				r.requireApplied(t, "beyond the Dispatch consumer")
				for _, request := range r.probeRequests(t) {
					r.proxy.Refuse(request)
				}
				if target, err := consumers.DispatchTarget(ctx); err == nil {
					t.Errorf("DispatchTarget with its probe unanswered = %d, want an error: the last message is unknown", target)
				}
				if position, err := consumers.DispatchPosition(ctx, beyond); err != nil || position.Reached(beyond) {
					t.Errorf("DispatchPosition with its probe unanswered = %+v, %v; want it short of %d", position, err, beyond)
				}
				for _, request := range r.probeRequests(t) {
					if r.proxy.Refused(request) == 0 {
						t.Fatalf("control: the intake never sent %s", request)
					}
					r.proxy.Allow(request)
				}
				target, err := consumers.DispatchTarget(ctx)
				if err != nil || target != int64(last.Sequence) {
					t.Fatalf("DispatchTarget once its probe is answered = %d, %v; want %d", target, err, last.Sequence)
				}
				r.clock.ahead.Add(int64(dispatchCoverageRetry))
				if position, err := consumers.DispatchPosition(ctx, beyond); err != nil || !position.Reached(beyond) {
					t.Errorf("DispatchPosition once its probe is answered = %+v, %v; want it at %d", position, err, beyond)
				}
			})
			row("a reconnect", func(t *testing.T) {
				for _, request := range r.probeRequests(t) {
					r.proxy.Refuse(request)
				}
				before := r.rosters.Load()
				r.proxy.Drop()
				r.requireRosterAfter(t, before, "the reconnect, while no probe of the log is answered")
				r.wake(t, legionWakeSubject, "after the reconnect")
				r.requireApplied(t, "after the reconnect")
			})
			stop()
			r.requireNoInfoRead(t)

			js, err := jetstream.New(r.dial())
			if err != nil {
				t.Fatal(err)
			}
			asking, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
			defer cancel()
			if _, err := js.Stream(asking, notificationStream); !errors.Is(err, context.DeadlineExceeded) || r.proxy.Refused(streamInfoRequest) != 1 {
				t.Errorf("control: a read of the stream's info = %v with %d counted, want it unanswered and counted", err, r.proxy.Refused(streamInfoRequest))
			}
		})
	}
}
