//go:build odatrace

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The forced-order rows of the plan's families 2 to 6 and 8 for the session family, on the hooked
// server (scripts/forced-order.sh), each against the build under test and, through
// forced_order_mode_test.go's swap, the build before it. A race regression fails at the build
// before this one and passes at this one; a compatibility row passes at both. Each row runs its
// control first: a check that the interruption, the loss or the full cap it is about really happened.

// selectionBucket and selectionSentinel are the session consumers' selection bucket and its
// sentinel key (consumernames.SessionBucket, consumernames.SentinelKey), named here so the rows
// build against the build before them, which has no such package.
const (
	selectionBucket   = "envoy_session_consumers"
	selectionSentinel = "envoy.bucket"
)

// pendingSession is a session whose consumer delivered every one of its forcedMessages and has the
// first forcedAcked acknowledged, the rest awaiting an ack.
type pendingSession struct {
	id, agent string
	seqs      []uint64
	start     SessionConsumerStart
	// pulledAt is read right before the pull that takes the session's messages, so it is at or
	// before every pending timestamp the server then stamps (deliveredAfter).
	pulledAt time.Time
}

// pendingSession registers id and leaves it pending, every call made under the shared wait's
// context (testwait.Context) and made again once the connection is back where it sent nothing
// (madeAgainOnceBack, forcedPull).
func (r *forcedRig) pendingSession(t *testing.T, id string) *pendingSession {
	t.Helper()
	ctx := testwait.Context(t)
	s := &pendingSession{id: id, agent: contracts.LegacyAgentSubject(id)}
	s.seqs = r.publish(t, s.agent, forcedMessages)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = r.consumers.Ensure(ctx, id, []string{s.agent}, s.seqs[0])
		return err
	}); err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	s.start = start
	s.pulledAt = time.Now()
	pull, err := forcedPull(t, ctx, r.consumers, start, id)
	if err != nil {
		t.Fatalf("pull %s: %v", id, err)
	}
	var msgs []SessionMessage
	for range forcedMessages {
		msgs = append(msgs, next(t, pull))
	}
	for _, msg := range msgs[:forcedAcked] {
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	pull.Stop()
	waitForAckPending(t, r.consumers, id, forcedMessages-forcedAcked)
	return s
}

// consumerInfoWithin reads consumer name of Stream on js within ctx, each send bounded by reads' run
// and sent again while no member answers it (testnats.ReadAgain), so a send the server leaves
// unanswered costs one bound of the run rather than the rest of the caller's window.
func consumerInfoWithin(ctx context.Context, js natsgo.JetStreamContext, reads *testnats.ReadLimit, name string) (*natsgo.ConsumerInfo, error) {
	return testnats.ReadAgain(ctx, reads, func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
		return js.ConsumerInfo(Stream, name, natsgo.Context(ctx))
	})
}

// streamConsumerNames is every consumer name of the stream, listed on a JetStream context that
// takes testnats.MaxWait just before the listing, so the listing waits the span left to the end of
// a wait on the server's own fact, not nats.go's five seconds.
func (r *forcedRig) streamConsumerNames(t *testing.T) []string {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for name := range js.ConsumerNames(Stream) {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// requireDeliveredFrom fails t unless got holds every one of want, and nothing the stream did not
// store for the session (stored): a start before want's first message delivers some again, which a
// row whose rule may start at 1 allows, and losing one is what it refuses.
func requireDeliveredFrom(t *testing.T, got, want, stored []uint64, what string) {
	t.Helper()
	if len(want) == 0 {
		t.Fatalf("%s: the expected message set is empty, so the row judges nothing", what)
	}
	for _, seq := range want {
		if !slices.Contains(got, seq) {
			t.Fatalf("%s delivered %v; want every one of %v", what, got, want)
		}
	}
	for _, seq := range got {
		if !slices.Contains(stored, seq) {
			t.Fatalf("%s delivered %d, which is no message of the session: %v", what, seq, got)
		}
	}
}

// forcedSpy records the consumer names the server is asked to create on the stream, and its stream
// updates, through a subscription of the test's own on the account's API subjects.
type forcedSpy struct {
	mu      sync.Mutex
	creates []string
	updates int
}

func (r *forcedRig) spy(t *testing.T) (*forcedSpy, *natsgo.Conn) {
	t.Helper()
	conn := testnats.Connect(t, r.URL)
	t.Cleanup(conn.Close)
	spy := &forcedSpy{}
	sub, err := conn.Subscribe("$JS.API.>", func(msg *natsgo.Msg) {
		tokens := strings.Split(msg.Subject, ".")
		spy.mu.Lock()
		defer spy.mu.Unlock()
		switch {
		case len(tokens) >= 6 && tokens[2] == "CONSUMER" && tokens[3] == "CREATE" && tokens[4] == Stream:
			spy.creates = append(spy.creates, tokens[5])
		case len(tokens) >= 7 && tokens[2] == "CONSUMER" && tokens[3] == "DURABLE" && tokens[4] == "CREATE" && tokens[5] == Stream:
			spy.creates = append(spy.creates, tokens[6])
		case len(tokens) == 5 && tokens[2] == "STREAM" && tokens[3] == "UPDATE" && tokens[4] == Stream:
			spy.updates++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return spy, conn
}

// settled is what the spy heard once the server answered a request sent after every one it saw,
// and a span of 50 ms after. The rig's servers can be a cluster, where a request another
// connection sends reaches the spy's member over a route, which no flush of the spy's own
// connection orders, so the span is the window in which a create or an update sent before the
// call must reach the spy: each caller reads it for an absence (no name created twice, no stream
// update), which no later action on the spy's connection proves.
func (s *forcedSpy) settled(t *testing.T, conn *natsgo.Conn) ([]string, int) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.creates), s.updates
}

func createdTwice(names []string) string {
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return name
		}
		seen[name] = true
	}
	return ""
}

// Family 2. A repair of a consumer past the stream's end killed after it chose the replacement's
// start and before its create left the session's record an open replace: another process's
// registration must recover it, and every message after the floor arrive. The repair is the one
// restart that creates (freshRestartAtFloor); a restart of a consumer inside the stream RESETs it.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderARestartKilledBeforeItsCreateDeliversEveryMessageAfterRecoveryInAnotherProcess(t *testing.T) {
	forEachTopology(t, aRestartKilledBeforeItsCreate)
}

func aRestartKilledBeforeItsCreate(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_forced_killed_restart")
	freshCurrentPastTheEnd(t, r.owner, r.consumers, s.id, forcedName(s.start, s.id), []string{s.agent})
	killed := errors.New("the process was killed before its create")
	var fired atomic.Int32
	r.consumers.SetCreateFault(func(string) error {
		fired.Add(1)
		return killed
	})
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent}, SessionFence{})
		return err
	}); !errors.Is(err, killed) {
		t.Fatalf("the restart = %v, want the kill", err)
	}
	// Control: the kill reached the create.
	if fired.Load() == 0 {
		t.Fatal("control: the kill never reached a create, so the row interrupts nothing")
	}
	r.consumers.Close()
	other := forcedProcess(t, r.urls)
	var recovered SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		recovered, err = other.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, recovered, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer the other process recovered")
}

// Family 2. A creator paused inside its create while another process registers the same session:
// the other process's answer stands, and when the paused creator finishes no name has been created
// twice, and every message arrives from the one consumer the session keeps.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderAPausedCreatorThatFinishesAfterAnotherProcessRegisteredCreatesNoNameTwice(t *testing.T) {
	forEachTopology(t, aPausedCreator)
}

func aPausedCreator(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	spy, spyConn := r.spy(t)
	id := "ses_forced_paused_creator"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, forcedMessages)
	reached, release := make(chan string, 1), make(chan struct{})
	r.consumers.SetCreateFault(func(name string) error {
		reached <- name
		<-release
		return nil
	})
	first := make(chan error, 1)
	go func() {
		first <- madeAgainOnceBack(ctx, func() error {
			_, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
			return err
		})
	}()
	// Control: the first creator is inside its create.
	name := testwait.Receive(t, "control: the first creator to reach its create", reached)
	t.Logf("the first creator is paused in its create of %s", name)
	other := forcedProcess(t, r.urls)
	var registered SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		registered, err = other.Ensure(ctx, id, []string{agent}, seqs[0])
		return err
	}); err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	close(release)
	err := testwait.Receive(t, "the paused creator to answer once released", first)
	t.Logf("the paused creator answered %v once released", err)
	forcedCleanup(t, other, id)
	creates, _ := spy.settled(t, spyConn)
	if twice := createdTwice(creates); twice != "" {
		t.Fatalf("%s was sent to the server's create twice: %v", twice, creates)
	}
	if names := r.streamConsumerNames(t); len(names) != 1 || names[0] != forcedName(registered, id) {
		t.Fatalf("the stream holds %v, want the one consumer %s", names, forcedName(registered, id))
	}
	got := delivered(t, seqs, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, registered, id) })
	requireDelivered(t, got, seqs, "the session's one consumer")
}

// Family 3. A replacement removed right after its publish, before any floor of its own was read:
// the record's saved start governs, and every message after the predecessor's floor arrives. The
// replacement is the past-end repair's (freshRestartAtFloor), the one restart that makes one.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderAReplacementLostRightAfterItsPublishStartsAtTheSavedStart(t *testing.T) {
	forEachTopology(t, aReplacementLostRightAfterItsPublish)
}

func aReplacementLostRightAfterItsPublish(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_forced_lost_after_publish")
	freshCurrentPastTheEnd(t, r.owner, r.consumers, s.id, forcedName(s.start, s.id), []string{s.agent})
	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent}, SessionFence{})
		return err
	}); err != nil {
		t.Fatalf("restart: %v", err)
	}
	r.RemoveFromOutside(t, r.conn, Stream, forcedName(restarted, s.id))
	other := forcedProcess(t, r.urls)
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = other.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, again, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer created again after the loss")
}

// A read of a consumer that a registration answered before the consumer had a leader waits for
// the leader, then gets every message after the saved start. Held here: the replacement-lost row
// on R3, with the new consumer's assignment held on every member past the create request's
// timeout. The registration then settles its create with an info, which finds the held candidate,
// and answers it with no leader; the holds are released only once a whole read window
// (forcedWindow) has passed since. A read whose window starts at the answer closes on nothing,
// which the replacement-lost row's R3 topology did once at a load of 1,176 ("delivered []"). The
// control in the row: the consumer has no leader when the registration answers. A server whose
// info answers a consumer no member has applied "not found" (forcedorder.InfoFindsAnUnappliedConsumer)
// holds the other order at this site instead (aRegistrationWhoseHeldCandidateReadsAbsent).
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the new consumer's assignment at that hook's hold points (Hooks.Hold at MetaApply).
func TestForcedOrderARegistrationAnsweredBeforeItsConsumerIsLedIsReadOnceItIs(t *testing.T) {
	skipOnARefusedServer(t)
	r := newForcedRig(t, forcedorder.Topologies[2])
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_forced_answered_unled")
	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent}, SessionFence{})
		return err
	}); err != nil {
		t.Fatalf("restart: %v", err)
	}
	r.RemoveFromOutside(t, r.conn, Stream, forcedName(restarted, s.id))
	other := forcedProcess(t, r.urls)
	replacement := testnats.Where("another consumer than the removed one", func(e testnats.Event) bool {
		return e.Consumer != "" && e.Consumer != forcedName(restarted, s.id)
	})
	var holds []*testnats.Hold
	for _, srv := range r.Servers.Servers {
		holds = append(holds, r.Hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream(Stream), replacement))
	}
	if !forcedorder.InfoFindsAnUnappliedConsumer() {
		aRegistrationWhoseHeldCandidateReadsAbsent(t, r, other, s, holds)
		return
	}
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = other.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	for _, hold := range holds {
		t.Logf("held %s", hold.Reached(t))
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = other.Info(ctx, s.id)
		return err
	}); err != nil || consumerLed(other.client.Connection(), info) {
		t.Fatalf("control: %s when the registration answered = %+v, %v; want its info, with no leader", forcedName(again, s.id), info, err)
	}
	released := time.AfterFunc(forcedWindow+time.Second, func() {
		for _, hold := range holds {
			hold.Release()
		}
	})
	t.Cleanup(func() { released.Stop() })
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, again, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer the registration answered before it was led")
}

// aRegistrationWhoseHeldCandidateReadsAbsent is the row's order on a server whose info answers a
// consumer no member has applied "not found" (nats-server v2.15.4): the held candidate's create
// ends at its bound, its info answers not found, and the registration retires it and reserves a
// fresh candidate. The holds are released once that reservation is written, so the held candidate
// is applied after all, beside the fresh one. The registration answers the fresh candidate; the
// held one stays retired while the server holds it, until the sweep's cleanup (forcedCleanup)
// deletes it and drops it from the record, after which the stream holds no consumer of the
// session that the record does not name; and the fresh one delivers every message after the
// saved start. The control: the server answers the held candidate's info "not found" when the
// fresh one is reserved, so the retirement followed that answer. Each wait for the registration,
// its record and the held candidate's apply is a wait for that fact through the shared wait
// (testwait.Until, testwait.Receive), made under the shared wait's context (testwait.Context); the
// create's own bound is the product's (consumernames' CreateBound), which the row holds the
// candidate past.
func aRegistrationWhoseHeldCandidateReadsAbsent(t *testing.T, r *forcedRig, other *SessionConsumers, s *pendingSession, holds []*testnats.Hold) {
	t.Helper()
	ctx := testwait.Context(t)
	type answer struct {
		start SessionConsumerStart
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		var start SessionConsumerStart
		err := madeAgainOnceBack(ctx, func() (err error) {
			start, err = other.Ensure(ctx, s.id, []string{s.agent}, 0)
			return err
		})
		answered <- answer{start, err}
	}()
	held := ""
	for _, hold := range holds {
		event := hold.Reached(t)
		t.Logf("held %s", event)
		if held != "" && event.Consumer != held {
			t.Fatalf("the holds parked the applies of %s and %s, want one candidate's on every member", held, event.Consumer)
		}
		held = event.Consumer
	}
	// selection is what the row reads of the session's record while it waits for the fresh
	// candidate.
	type selection struct {
		Candidate string
		Retired   []string
	}
	reserved := testwait.Until(t, fmt.Sprintf("the registration to retire %s and reserve a fresh candidate", held), func() (selection, bool) {
		_, candidate, retired := forcedSelection(t, r.conn, s.id)
		return selection{Candidate: candidate, Retired: retired}, candidate != "" && candidate != held && slices.Contains(retired, held)
	})
	fresh := reserved.Candidate
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.ConsumerInfo(Stream, held); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("control: the info of the held candidate %s when %s was reserved = %v, want %v", held, fresh, err, natsgo.ErrConsumerNotFound)
	}
	for _, hold := range holds {
		hold.Release()
	}
	got := testwait.Receive(t, "the other process's registration to answer once the holds were released", answered)
	if got.err != nil {
		t.Fatalf("the other process's registration: %v", got.err)
	}
	if got.start.Name != fresh {
		t.Fatalf("the registration answered %s, want the fresh candidate %s", got.start.Name, fresh)
	}
	reads := testnats.NewReadLimit()
	testwait.Until(t, fmt.Sprintf("the held candidate %s to be applied once the holds were released", held), func() (string, bool) {
		_, err := consumerInfoWithin(ctx, js, reads, held)
		return fmt.Sprintf("its info answered %v", err), err == nil
	})
	if current, _, retired := forcedSelection(t, r.conn, s.id); current != fresh || !slices.Contains(retired, held) {
		t.Fatalf("the record names current %s and retired %v while the server holds %s; want current %s and %s retired", current, retired, held, fresh, held)
	}
	forcedCleanup(t, other, s.id)
	if current, _, retired := forcedSelection(t, r.conn, s.id); current != fresh || slices.Contains(retired, held) {
		t.Fatalf("after the cleanup the record names current %s and retired %v; want current %s and %s dropped", current, retired, fresh, held)
	}
	if names := forcedSessionNames(t, other, s.id); !slices.Equal(names, []string{fresh}) {
		t.Fatalf("after the cleanup the stream holds %v for %s, want only the current %s", names, s.id, fresh)
	}
	delivery := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, got.start, s.id) })
	requireDeliveredFrom(t, delivery, s.seqs[forcedAcked:], s.seqs, "the fresh candidate the registration answered after it retired the held one")
}

// consumerLed reports whether info, a consumer's info as the server conn is connected to answers
// it, shows the consumer led. On a cluster the info names the consumer's leader in its cluster
// information, which a member that has not applied the consumer's assignment yet leaves out
// (nats-server v2.15.1 jetstream_api.go :5686-5701). A lone server's consumer has no Raft group and
// no cluster information (consumer.go :3664-3666), and is led once it answers.
func consumerLed(conn *natsgo.Conn, info *jetstream.ConsumerInfo) bool {
	if conn.ConnectedClusterName() == "" {
		return true
	}
	return info.Cluster != nil && info.Cluster.Leader != ""
}

// Family 4. A delete (a deregistration's, the sweep's, the reaper's) of a session whose consumer the
// server already removed has no floor to read: it must not record one of 0, or none, and the next
// registration must start no later than the first message the session has not acknowledged.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderADeleteOfAConsumerAlreadyGoneKeepsEveryUnacknowledgedMessage(t *testing.T) {
	forEachTopology(t, aDeleteOfAConsumerAlreadyGone)
}

func aDeleteOfAConsumerAlreadyGone(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_forced_delete_absent")
	r.RemoveFromOutside(t, r.conn, Stream, forcedName(s.start, s.id))
	var floor uint64
	err := madeAgainOnceBack(ctx, func() (err error) {
		floor, err = r.consumers.Delete(ctx, s.id, nil)
		return err
	})
	t.Logf("the delete of the absent consumer answered floor %d, %v", floor, err)
	other := forcedProcess(t, r.urls)
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = other.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the next registration: %v", err)
	}
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, again, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer registered after the delete")
}

// Family 6. Lost selection state refuses to create: with the bucket deleted, one key deleted, or the
// bucket recreated empty with no sentinel, a registration whose consumer is gone creates nothing
// and runs no first-create rule. The control is a registration on the same process before the
// loss, which creates its consumer.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderLostSelectionStateRefusesToCreate(t *testing.T) {
	forEachTopology(t, lostSelectionStateRefusesToCreate)
}

func lostSelectionStateRefusesToCreate(t *testing.T, topo forcedTopology) {
	for name, lose := range map[string]func(t *testing.T, kv jetstream.JetStream, sessionID string){
		"the bucket deleted": func(t *testing.T, js jetstream.JetStream, _ string) {
			if err := js.DeleteKeyValue(testwait.Context(t), selectionBucket); err != nil {
				t.Fatal(err)
			}
		},
		"the key deleted": func(t *testing.T, js jetstream.JetStream, sessionID string) {
			ctx := testwait.Context(t)
			kv, err := js.KeyValue(ctx, selectionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(ctx, sessionID); err != nil {
				t.Fatal(err)
			}
		},
		"the bucket recreated empty with no sentinel": func(t *testing.T, js jetstream.JetStream, _ string) {
			ctx := testwait.Context(t)
			if err := js.DeleteKeyValue(ctx, selectionBucket); err != nil {
				t.Fatal(err)
			}
			if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: selectionBucket, History: 1, Storage: jetstream.FileStorage}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newForcedRig(t, topo)
			ctx := testwait.Context(t)
			id := "ses_forced_lost_state"
			agent := contracts.LegacyAgentSubject(id)
			seqs := r.publish(t, agent, 3)
			// Control: with the state intact the registration creates the session's consumer.
			var start SessionConsumerStart
			if err := madeAgainOnceBack(ctx, func() (err error) {
				start, err = r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
				return err
			}); err != nil {
				t.Fatalf("control: the registration before the loss: %v", err)
			}
			js, err := jetstream.New(r.conn, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			lose(t, js, id)
			r.RemoveFromOutside(t, r.conn, Stream, forcedName(start, id))
			other := forcedProcess(t, r.urls)
			err = madeAgainOnceBack(ctx, func() error {
				_, err := other.Ensure(ctx, id, []string{agent}, 0)
				return err
			})
			if err == nil || !forcedLostState(err) {
				t.Fatalf("the registration after the loss = %v, want a refusal for lost selection state", err)
			}
			if names := r.streamConsumerNames(t); len(names) != 0 {
				t.Fatalf("the stream holds %v after the refusal, want no consumer", names)
			}
		})
	}
}

// Family 5. A full consumer cap, with no cap update: a relay restart, a deregistration followed at
// once by a registration, and a filter change each answer, and the pending messages arrive, while
// no request updates the stream. The restart is the repair of a consumer past the stream's end,
// the one restart that creates at the cap. The control is a raw create on the full cap, which the
// server refuses.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderAFullCapServesEverySessionCallWithNoCapUpdate(t *testing.T) {
	forEachTopology(t, aFullCap)
}

func aFullCap(t *testing.T, topo forcedTopology) {
	// The keeper's period is an hour, so the cap lowered below stays lowered for the row.
	r := newForcedRig(t, topo, WithKeepInterval(time.Hour))
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_forced_full_cap")
	freshCurrentPastTheEnd(t, r.owner, r.consumers, s.id, forcedName(s.start, s.id), []string{s.agent})
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	capped := info.Config
	capped.MaxConsumers = info.State.Consumers + 2
	if _, err := js.UpdateStream(&capped); err != nil {
		t.Fatalf("lower the consumer cap to %d: %v", capped.MaxConsumers, err)
	}
	filler := func(i int) *natsgo.ConsumerConfig {
		return &natsgo.ConsumerConfig{Durable: fmt.Sprintf("s-ses_forced_filler_%d", i), FilterSubject: contracts.LegacyAgentSubject(fmt.Sprintf("ses_forced_filler_%d", i)), AckPolicy: natsgo.AckExplicitPolicy}
	}
	filled := 0
	for ; filled < capped.MaxConsumers; filled++ {
		if _, err := js.AddConsumer(Stream, filler(filled)); err != nil {
			break
		}
	}
	// Control: the cap is full.
	var api *natsgo.APIError
	if _, err := js.AddConsumer(Stream, filler(filled+1)); !errors.As(err, &api) || api.ErrorCode != natsgo.ErrorCode(jetstream.JSErrCodeMaximumConsumersLimit) {
		t.Fatalf("control: a create on the full cap answered %v, want the server's maximum consumers refusal", err)
	}
	spy, spyConn := r.spy(t)

	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent}, SessionFence{})
		return err
	}); err != nil {
		t.Fatalf("the restart at a full cap: %v", err)
	}
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) {
		return forcedPull(t, ctx, r.consumers, restarted, s.id)
	})
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer the repair created at a full cap")
	// The deregistration records the consumer's ack floor as the server reports it, and the
	// registration after it starts at the sequence after that floor (Delete, Ensure). The read
	// above acks each message without waiting for the server (deliveredAfter), and on a cluster the
	// server can answer the delete's read of the floor before it has applied those acks: the
	// registration then starts below them and hands them over again, which a session's
	// at-least-once delivery allows and the exact check below does not. An R1 cluster did that in
	// #9300's merge group (run 50194000659), handing 25 to 30 over again. So the row deregisters
	// once the server holds nothing awaiting an ack, as pendingSession waits for its own acks.
	waitForAckPending(t, r.consumers, s.id, 0)

	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.consumers.Delete(ctx, s.id, nil)
		return err
	}); err != nil {
		t.Fatalf("the deregistration at a full cap: %v", err)
	}
	later := r.publish(t, s.agent, 3)
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the registration right after the deregistration at a full cap: %v", err)
	}
	got = delivered(t, later, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
	requireDelivered(t, got, later, "the consumer registered again at a full cap")

	if err := madeAgainOnceBack(ctx, func() error {
		return r.consumers.UpdateFilter(ctx, s.id, []string{s.agent, "notifications.team.forced-full-cap"})
	}); err != nil {
		t.Fatalf("the filter change at a full cap: %v", err)
	}
	if _, updates := spy.settled(t, spyConn); updates != 0 {
		t.Fatalf("%d stream updates were sent at a full cap, want none", updates)
	}
}

// Family 8. Out-of-order acks with an earlier message still pending: a restart starts after the
// floor, which the pending earlier message holds back, so it arrives again with the later ones.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderOutOfOrderAcksKeepTheEarlierPendingMessage(t *testing.T) {
	forEachTopology(t, outOfOrderAcks)
}

func outOfOrderAcks(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	id := "ses_forced_out_of_order"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, 3)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pull, err := forcedPull(t, ctx, r.consumers, start, id)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []SessionMessage{next(t, pull), next(t, pull), next(t, pull)}
	for _, msg := range msgs[1:] {
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	pull.Stop()
	// Control: the first message is still awaiting its ack.
	waitForAckPending(t, r.consumers, id, 1)
	var restarted SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		restarted, err = r.consumers.RestartAtFloor(ctx, id, []string{agent}, SessionFence{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := delivered(t, seqs, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, restarted, id) })
	requireDelivered(t, got, seqs, "the restarted consumer")
}

// Family 8. A saved start that retention has passed is raised to the stream's first sequence, as
// today: the registration after a deregistration delivers what the stream still holds.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderASavedStartRetentionPassedStartsAtTheStreamsFirstSequence(t *testing.T) {
	forEachTopology(t, aSavedStartRetentionPassed)
}

func aSavedStartRetentionPassed(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	id := "ses_forced_retention"
	agent := contracts.LegacyAgentSubject(id)
	first := r.publish(t, agent, 3)
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = r.consumers.Ensure(ctx, id, []string{agent}, first[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := delivered(t, first, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, start, id) })
	requireDelivered(t, got, first, "the first consumer")
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.consumers.Delete(ctx, id, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	later := r.publish(t, agent, 4)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(Stream, &natsgo.StreamPurgeRequest{Sequence: later[2]}); err != nil {
		t.Fatal(err)
	}
	// Control: the stream no longer holds the first messages after the deregistration's floor.
	if info, err := js.StreamInfo(Stream); err != nil || info.State.FirstSeq != later[2] {
		t.Fatalf("control: the stream's first sequence after the purge is %v (%v), want %d", info, err, later[2])
	}
	var again SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		again, err = r.consumers.Ensure(ctx, id, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got = delivered(t, later[2:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, id) })
	requireDelivered(t, got, later[2:], "the consumer registered after retention passed its start")
}

// Family 8. Long ids: 253 bytes are accepted, 254 refused with the server's 10102 answer as today,
// and two 253-byte ids that share their first 250 bytes keep consumers and messages of their own.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderLongSessionIDsAreKeptApartAndRefusedAsToday(t *testing.T) {
	forEachTopology(t, longSessionIDs)
}

func longSessionIDs(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	long := strings.Repeat("a", 254)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.consumers.Ensure(ctx, long, []string{contracts.LegacyAgentSubject(long)}, 0)
		return err
	}); err == nil || !strings.Contains(err.Error(), "consumer name is too long, maximum allowed is 255") {
		t.Fatalf("a 254-byte id: %v, want the server's 10102 answer", err)
	}
	ids := []string{strings.Repeat("a", 250) + "bbb", strings.Repeat("a", 250) + "ccc"}
	names := map[string]bool{}
	for _, id := range ids {
		agent := contracts.LegacyAgentSubject(id)
		seqs := r.publish(t, agent, 2)
		var start SessionConsumerStart
		if err := madeAgainOnceBack(ctx, func() (err error) {
			start, err = r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
			return err
		}); err != nil {
			t.Fatalf("a 253-byte id: %v", err)
		}
		names[forcedName(start, id)] = true
		got := delivered(t, seqs, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, start, id) })
		requireDelivered(t, got, seqs, "a 253-byte id's consumer")
	}
	if len(names) != 2 {
		t.Fatalf("two 253-byte ids share a consumer: %v", names)
	}
}
