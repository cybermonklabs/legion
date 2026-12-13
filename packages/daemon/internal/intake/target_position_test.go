package intake

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// probeGate is the probes' connection of a positionRig: the server's, but for the probes it is told
// to refuse, whose creates it refuses at once, as NATS refuses a publish the user lacks (the
// asynchronous error; the request itself is never answered, which TestAProbeAnswerThatIsNotThis
// CreatesReadsAsUnconfirmed holds). It counts each create it was sent, by the probe's name.
type probeGate struct {
	conn *nats.Conn

	mu      sync.Mutex
	refused map[string]bool
	sent    map[string]int
}

func (g *probeGate) NewInbox() string { return g.conn.NewInbox() }

func (g *probeGate) RequestMsgWithContext(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	// $JS.API.CONSUMER.CREATE.<stream>.<probe>.<filter>
	name := strings.Split(msg.Subject, ".")[5]
	g.mu.Lock()
	g.sent[name]++
	refused := g.refused[name]
	g.mu.Unlock()
	if refused {
		return nil, errors.New("nats: permissions violation")
	}
	return g.conn.RequestMsgWithContext(ctx, msg)
}

// refuse has the gate refuse the probes named, and no other.
func (g *probeGate) refuse(names ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refused = map[string]bool{}
	for _, name := range names {
		g.refused[name] = true
	}
}

// creates is how many creates of the probe named name the gate was sent.
func (g *probeGate) creates(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.sent[name]
}

// refusingCreates is the server's JetStream but for the consumers it is told to refuse, each of
// whose creates and updates it refuses at once.
type refusingCreates struct {
	jetstream.JetStream
	refused map[string]bool
}

func (r refusingCreates) CreateConsumer(ctx context.Context, stream string, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if r.refused[config.Durable] {
		return nil, fmt.Errorf("nats: permissions violation for the create of %s", config.Durable)
	}
	return r.JetStream.CreateConsumer(ctx, stream, config)
}

func (r refusingCreates) CreateOrUpdateConsumer(ctx context.Context, stream string, config jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	if r.refused[config.Durable] {
		return nil, fmt.Errorf("nats: permissions violation for the create of %s", config.Durable)
	}
	return r.JetStream.CreateOrUpdateConsumer(ctx, stream, config)
}

// positionRig is a notification stream carrying the private families on a server of the pool,
// and CAPTURE's consumers opened on it through a lagStandIn, whose uncounted makes every
// consumer's counts read nothing, with the creates of the consumers notOpen names refused, so
// each of them stays not open; their probes go through gate. js is the admin's client.
type positionRig struct {
	js        jetstream.JetStream
	stream    jetstream.Stream
	pool      *pgxpool.Pool
	standIn   *lagStandIn
	gate      *probeGate
	consumers *Consumers
	logs      *lockedBuffer
	feed      *dispatchFeed
}

// newPositionRig opens a positionRig, after arrange has stored what the row stores before the
// consumers open.
func newPositionRig(t *testing.T, arrange func(js jetstream.JetStream, feed *dispatchFeed), notOpen ...string) *positionRig {
	t.Helper()
	js := testnats.JetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: notificationStream, Subjects: privateFamilies})
	feed := newDispatchFeed()
	if arrange != nil {
		arrange(js, feed)
	}
	refused := map[string]bool{}
	for _, name := range notOpen {
		refused[name] = true
	}
	r := &positionRig{js: js, stream: stream, pool: migratedPool(t), logs: &lockedBuffer{}, feed: feed,
		standIn: &lagStandIn{JetStream: refusingCreates{JetStream: js, refused: refused}}, gate: &probeGate{conn: js.Conn(), sent: map[string]int{}}}
	spec := consumerSpec(r.logs)
	spec.ProbeConn = r.gate
	spec.ReadDispatchEvent = feed.read
	read, cancel := rowRead(t)()
	defer cancel()
	consumers, err := OpenConsumers(read, r.standIn, r.pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for _, consumer := range consumers.table {
		if (consumer.open() == nil) != refused[consumer.Name] {
			t.Fatalf("%s open = %v after OpenConsumers, want the consumers the row refuses alone not open", consumer.Name, consumer.open() != nil)
		}
	}
	r.consumers = consumers
	return r
}

// target is DispatchTarget, read within the row's bound.
func (r *positionRig) target(t *testing.T) int64 {
	t.Helper()
	read, cancel := rowRead(t)()
	defer cancel()
	target, err := r.consumers.DispatchTarget(read)
	if err != nil {
		t.Fatalf("DispatchTarget: %v\n%s", err, r.logs)
	}
	return target
}

// position is DispatchPosition, or ReconcilePosition where reconcile is set, read within the row's
// bound.
func (r *positionRig) position(t *testing.T, reconcile bool) DispatchConsumerPosition {
	t.Helper()
	read, cancel := rowRead(t)()
	defer cancel()
	reading := r.consumers.DispatchPosition
	if reconcile {
		reading = r.consumers.ReconcilePosition
	}
	position, err := reading(read)
	if err != nil {
		t.Fatalf("reading the Dispatch consumers' position (reconcile %v): %v\n%s", reconcile, err, r.logs)
	}
	return position
}

// positions is DispatchPosition and ReconcilePosition, each read once, which a row whose readings
// agree holds alike.
func (r *positionRig) positions(t *testing.T) []DispatchConsumerPosition {
	t.Helper()
	return []DispatchConsumerPosition{r.position(t, false), r.position(t, true)}
}

// warnings is how many WARN lines of the consumers' log hold every one of parts.
func (r *positionRig) warnings(parts ...string) int {
	return logLines(r.logs.String(), append([]string{"level=WARN"}, parts...)...)
}

// runHolding runs the consumers with a handler that applies the first apply facts at once and
// holds every later one until the row ends, so a consumer handed one has it awaiting its
// acknowledgement (busy) for the rest of the row.
func (r *positionRig) runHolding(t *testing.T, apply int32) {
	t.Helper()
	var calls atomic.Int32
	stop := runConsumers(t, r.consumers, handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		if calls.Add(1) <= apply {
			return Result{}, nil
		}
		<-ctx.Done()
		return Result{}, ctx.Err()
	}))
	t.Cleanup(stop)
}

// awaitBusy waits until consumer has acknowledged through floor and holds one message awaiting its
// acknowledgement, with none left to deliver.
func (r *positionRig) awaitBusy(t *testing.T, consumer string, floor uint64) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%s busy with one message at ack floor %d", consumer, floor), func() bool {
		info := consumerInfo(t, r.stream, consumer)
		return info.AckFloor.Stream == floor && info.NumAckPending == 1 && info.NumPending == 0
	})
}

// Position tests that run intake need distinct stored Dispatch rows, not just
// distinct stream messages, to reach their blocking handlers after read-back.
func storeIssueEvent(t *testing.T, js jetstream.JetStream, feed *dispatchFeed, subject string, id int64) *jetstream.PubAck {
	t.Helper()
	return publish(t, js, subject, feed.renumbered(t, capturedIssueUpdatedEnvelope(t), id))
}

const publicIssueSubject = "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"

// The reconcile target is the largest last stored sequence over all four Dispatch filters.
// Each probe reads its filter, not the stream's latest sequence: GitHub events and wakes do not
// move it, public issue and project updates do, and private issues and project updates of CAPTURE
// move it while those of OTHER do not.
//
// Control: the stream's last sequence would be every row's answer read from STREAM.INFO, which the
// second and third rows tell apart.
func TestTheReconcileTargetIsTheLastStoredSequenceOfEachDispatchFilter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		store func(t *testing.T, js jetstream.JetStream, feed *dispatchFeed) (target uint64)
	}{
		{"no Dispatch event stored", func(t *testing.T, js jetstream.JetStream, _ *dispatchFeed) uint64 {
			publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
			publish(t, js, legionWakeSubject, envelopeJSON(t, "wake-1", "envoy", `{"kind":"listener_ready","at":1}`))
			return 0
		}},
		{"a public issue event, then a GitHub event", func(t *testing.T, js jetstream.JetStream, feed *dispatchFeed) uint64 {
			issue := storeIssueEvent(t, js, feed, publicIssueSubject, 101)
			publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
			return issue.Sequence
		}},
		{"a public issue, a private issue of CAPTURE, then one of OTHER", func(t *testing.T, js jetstream.JetStream, feed *dispatchFeed) uint64 {
			storeIssueEvent(t, js, feed, publicIssueSubject, 101)
			private := storeIssueEvent(t, js, feed, privateIssueSubject, 201)
			storeIssueEvent(t, js, feed, subjectforms.PrivateSubject("OTHER", "notifications.dispatch.issue.OTHER.OTHER-1.issue.updated"), 301)
			return private.Sequence
		}},
		{"a public project update, then a wake", func(t *testing.T, js jetstream.JetStream, _ *dispatchFeed) uint64 {
			update := publish(t, js, projectUpdatedSubject("RANK"), envelopeJSON(t, "rank-public", "dispatch",
				`{"project":"RANK","seq":6,"type":"project.updated","payload":{}}`))
			publish(t, js, legionWakeSubject, envelopeJSON(t, "later-wake", "envoy", `{"kind":"listener_ready","at":1}`))
			return update.Sequence
		}},
		{"private project updates of CAPTURE then OTHER", func(t *testing.T, js jetstream.JetStream, _ *dispatchFeed) uint64 {
			update := publish(t, js, subjectforms.PrivateSubject("CAPTURE", projectUpdatedSubject("CAPTURE")), envelopeJSON(t, "rank-private", "dispatch",
				`{"project":"CAPTURE","seq":6,"type":"project.updated","payload":{}}`))
			publish(t, js, subjectforms.PrivateSubject("OTHER", projectUpdatedSubject("OTHER")), envelopeJSON(t, "rank-other-private", "dispatch",
				`{"project":"OTHER","seq":6,"type":"project.updated","payload":{}}`))
			return update.Sequence
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPositionRig(t, nil)
			want := row.store(t, r.js, r.feed)
			if got := r.target(t); got != int64(want) {
				t.Fatalf("DispatchTarget = %d, want %d, the last stored sequence over the Dispatch filters\n%s", got, want, r.logs)
			}
			if r.warnings() != 0 {
				t.Fatalf("the target's reading logged a warning:\n%s", r.logs)
			}
		})
	}
}

// The position combines the public and private Dispatch issue and project-update consumers. A
// private consumer that is not open counts through its probe. The position is idle when every
// consumer is idle, and its ack floor is the lowest among the busy ones. A hold releases once all
// are idle or have reached
// the target (Reached). The rows exercise these states:
//   - all idle: the reading is idle, and the target 0;
//   - one with a pending message: not idle, at its floor, short of the target;
//   - one past the target and one idle: not idle, at the busy one's floor, which reaches the target;
//   - one behind the target and the rest idle: not idle, short of the target;
//   - a stored message its consumer has not counted (lagStandIn's uncounted, the moment between the
//     server's store and its count): not idle, from the probe, with no warning;
//   - a private consumer not open with nothing stored on its filter: idle;
//   - with a message stored on it: not idle, at ack floor 0, and its sequence the target;
//   - with its probe unconfirmed too: the target omits it after one bounded probe, and both
//     position readings report it unread, short of even target zero. Once the probe confirms,
//     the hold waits for catch-up even if a later target includes the filter;
//   - an unconfirmed probe of an open consumer in the target: tried again until the call's context
//     ends, then an error wrapping ErrTargetUnconfirmed and no target;
//   - an unconfirmed probe of an open consumer in a position reading: a reconcile's reading is not
//     idle, the poller's keeps the counts' idle, each with one warning.
//
// Control: an unconfirmed probe of an open consumer read as idle releases the reconcile's hold
// (the last row), and one read as no stored message makes the target 0 (the row before it).
// Ignoring the unread flag lets a position at floor zero reach a target of zero.
func TestTheDispatchPositionCombinesEveryDispatchConsumer(t *testing.T) {
	t.Parallel()
	const project = "CAPTURE"
	dispatch, privateDispatch := dispatchConsumerName(project), privateDispatchConsumerName(project)
	privateProbe := tableRow(project, "private-dispatch").Probe
	holdWaits := "an admission hold waits for a confirmed reading"

	t.Run("all idle", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		publish(t, r.js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
		for _, position := range r.positions(t) {
			if !position.Idle {
				t.Fatalf("position with no Dispatch event stored = %+v, want idle", position)
			}
		}
		if target := r.target(t); target != 0 {
			t.Fatalf("DispatchTarget with no Dispatch event stored = %d, want 0", target)
		}
	})

	t.Run("one with a pending message", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		sent := storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 101)
		awaitWaiting(t, r.stream, dispatch, 1)
		target := r.target(t)
		for _, position := range r.positions(t) {
			if position.Idle || position.AckFloorStream != 0 || position.Reached(target) {
				t.Fatalf("position with event %d pending on %s = %+v, want not idle at ack floor 0, short of the target %d", sent.Sequence, dispatch, position, target)
			}
		}
	})

	t.Run("one past the target and one idle", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 101)
		target := r.target(t)
		storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 102)
		applied := storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 103)
		storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 104)
		r.runHolding(t, 3)
		r.awaitBusy(t, dispatch, applied.Sequence)
		for _, position := range r.positions(t) {
			if position.Idle || position.AckFloorStream != int64(applied.Sequence) || !position.Reached(target) {
				t.Fatalf("position with %s busy past the target %d at ack floor %d and %s idle = %+v, want not idle at that floor, which reaches the target",
					dispatch, target, applied.Sequence, privateDispatch, position)
			}
		}
	})

	t.Run("one behind the target and the rest idle", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		issue := storeIssueEvent(t, r.js, r.feed, privateIssueSubject, 201)
		target := r.target(t)
		r.runHolding(t, 0)
		r.awaitBusy(t, privateDispatch, 0)
		for _, position := range r.positions(t) {
			if position.Idle || position.AckFloorStream != 0 || position.Reached(target) {
				t.Fatalf("position with %s busy with event %d, behind the target %d, = %+v, want not idle at ack floor 0, short of the target", privateDispatch, issue.Sequence, target, position)
			}
		}
	})

	t.Run("a stored message its consumer has not counted", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		r.standIn.uncounted = true
		sent := storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 101)
		for _, position := range r.positions(t) {
			if position.Idle || position.Reached(int64(sent.Sequence)) {
				t.Fatalf("position with event %d stored on %s and its counts reading nothing = %+v, want not idle: the probe reads what the counts miss", sent.Sequence, dispatch, position)
			}
		}
		if r.warnings() != 0 {
			t.Fatalf("the readings logged a warning, want none: the probe confirmed a message waits\n%s", r.logs)
		}
	})

	t.Run("a private consumer not open with nothing stored on its filter", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil, privateDispatch)
		storeIssueEvent(t, r.js, r.feed, subjectforms.PrivateSubject("OTHER", "notifications.dispatch.issue.OTHER.OTHER-1.issue.updated"), 301)
		for _, position := range r.positions(t) {
			if !position.Idle {
				t.Fatalf("position with %s not open and nothing stored on its filter = %+v, want idle", privateDispatch, position)
			}
		}
		if target := r.target(t); target != 0 || r.warnings(holdWaits) != 0 {
			t.Fatalf("DispatchTarget = %d, and %d warnings say a hold waits on a consumer; want 0 and none\n%s", target, r.warnings(holdWaits), r.logs)
		}
	})

	t.Run("a private consumer not open with a message stored on its filter", func(t *testing.T) {
		t.Parallel()
		var stored *jetstream.PubAck
		r := newPositionRig(t, func(js jetstream.JetStream, feed *dispatchFeed) {
			stored = storeIssueEvent(t, js, feed, privateIssueSubject, 201)
		}, privateDispatch)
		target := r.target(t)
		if target != int64(stored.Sequence) {
			t.Fatalf("DispatchTarget = %d, want the private event's %d: a consumer not open counts through its probe", target, stored.Sequence)
		}
		for _, position := range r.positions(t) {
			if position.Idle || position.AckFloorStream != 0 || position.Reached(target) {
				t.Fatalf("position with %s not open and event %d stored on its filter = %+v, want not idle at ack floor 0, short of the target", privateDispatch, stored.Sequence, position)
			}
		}
	})

	t.Run("a private consumer not open whose probe is unconfirmed too", func(t *testing.T) {
		t.Parallel()
		var stored *jetstream.PubAck
		r := newPositionRig(t, func(js jetstream.JetStream, feed *dispatchFeed) {
			stored = storeIssueEvent(t, js, feed, privateIssueSubject, 201)
		}, privateDispatch)
		r.gate.refuse(privateProbe)
		target := r.target(t)
		if target != 0 {
			t.Fatalf("DispatchTarget with only an unread filter storing a message = %d, want 0", target)
		}
		if tries := r.gate.creates(privateProbe); tries != 1 {
			t.Fatalf("the refused probe was sent %d creates, want one", tries)
		}
		applied := storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 101)
		r.runHolding(t, 1)
		assertAcknowledgedThrough(t, r.stream, dispatch, applied)
		for _, position := range r.positions(t) {
			if position.Idle || position.AckFloorStream != 0 || !position.Unread || position.Reached(target) {
				t.Fatalf("position with %s unread and the public event applied = %+v, want unread at floor 0 and not reached at target %d",
					privateDispatch, position, target)
			}
		}
		named := []string{"consumer=" + privateDispatch, "probe=" + privateProbe, "project=" + project}
		if got := r.warnings(append(named, "the reconcile target omits its filter")...); got != 1 {
			t.Fatalf("got %d warnings naming the filter omitted from the target, want one\n%s", got, r.logs)
		}
		if got := r.warnings(append(named, holdWaits)...); got != 2 {
			t.Fatalf("got %d warnings naming the unread filter in position readings, want two\n%s", got, r.logs)
		}

		r.gate.refuse()
		if position := r.position(t, false); position.Unread || !position.CatchUpPending || position.Reached(target) {
			t.Fatalf("position after %s's probe reads event %d while still unopened = %+v, want catch-up pending at target %d",
				privateDispatch, stored.Sequence, position, target)
		}
		target = r.target(t)
		if target != int64(applied.Sequence) {
			t.Fatalf("DispatchTarget after the probe confirms = %d, want %d", target, applied.Sequence)
		}
		if position := r.position(t, false); position.Unread || !position.CatchUpPending || position.Reached(target) {
			t.Fatalf("position after the next target includes %s = %+v, want catch-up pending and behind target %d",
				privateDispatch, position, target)
		}
	})

	t.Run("an unconfirmed probe of an open consumer in the target", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		storeIssueEvent(t, r.js, r.feed, publicIssueSubject, 101)
		r.gate.refuse(tableRow(project, "dispatch").Probe)
		read, cancel := context.WithTimeout(context.Background(), 4*probeRetry)
		target, err := r.consumers.DispatchTarget(read)
		cancel()
		if !errors.Is(err, ErrTargetUnconfirmed) || target != 0 {
			t.Fatalf("DispatchTarget with %s's probe refused = %d, %v; want no target and an error wrapping ErrTargetUnconfirmed", dispatch, target, err)
		}
		if tries := r.gate.creates(tableRow(project, "dispatch").Probe); tries < 2 {
			t.Fatalf("the refused probe was sent %d creates, want it tried again within the call's context", tries)
		}
	})

	t.Run("an unconfirmed probe of an open consumer in a position reading", func(t *testing.T) {
		t.Parallel()
		r := newPositionRig(t, nil)
		r.gate.refuse(tableRow(project, "dispatch").Probe)
		if position := r.position(t, true); position.Idle {
			t.Fatalf("a reconcile's position with %s's probe refused = %+v, want not idle", dispatch, position)
		}
		if got := r.warnings("a reconcile reads the consumer as not idle", "consumer="+dispatch); got != 1 {
			t.Fatalf("%d warnings say the reconcile reads %s as not idle, want one\n%s", got, dispatch, r.logs)
		}
		if position := r.position(t, false); !position.Idle {
			t.Fatalf("the poller's position with %s's probe refused = %+v, want the counts' idle", dispatch, position)
		}
		if got := r.warnings("its idle is its own count alone", "consumer="+dispatch); got != 1 {
			t.Fatalf("%d warnings say %s's idle is its count alone, want one\n%s", got, dispatch, r.logs)
		}
	})
}
