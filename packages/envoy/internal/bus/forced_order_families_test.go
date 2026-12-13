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

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
}

func (r *forcedRig) pendingSession(t *testing.T, id string) *pendingSession {
	t.Helper()
	ctx := testwait.Context(t)
	// Ensure reads and writes the selection bucket, whose store gives a ctx that shows no deadline
	// (ctx under -timeout 0) a timeout of its own, so it takes ctx's shown view; the pull keeps ctx.
	selectionCtx, _ := clock.WithShownDeadline(ctx)
	s := &pendingSession{id: id, agent: contracts.LegacyAgentSubject(id)}
	s.seqs = r.publish(t, s.agent, forcedMessages)
	start, err := r.consumers.Ensure(selectionCtx, id, []string{s.agent}, s.seqs[0])
	if err != nil {
		t.Fatalf("register %s: %v", id, err)
	}
	s.start = start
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

// removeFromOutside deletes consumer name as the server's inactivity removal would, and confirms it
// is gone: every row that removes a consumer reads its control here. On a cluster the delete answers
// before every server has applied it, and for a moment the consumer's own replicas still answer its
// info (the R3 topology of the lost-state row read one so at a load of 900), so the read is repeated
// until the cluster answers that the consumer is gone, through the shared wait. Unanswered reads
// and the server's no-leader answer are retried (consumerInfoWithin), never read as absence.
func (r *forcedRig) removeFromOutside(t *testing.T, name string) {
	t.Helper()
	ctx := testwait.Context(t)
	requestCtx, _ := clock.WithShownDeadline(ctx)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(Stream, name, natsgo.Context(requestCtx)); err != nil {
		t.Fatalf("remove %s from outside: %v", name, err)
	}
	reads := testnats.NewReadLimit()
	testwait.Until(t, "the cluster to answer that consumer "+name+" is gone", func() (error, bool) {
		_, err := consumerInfoWithin(ctx, js, reads, name)
		return err, errors.Is(err, natsgo.ErrConsumerNotFound)
	})
}

// consumerInfoWithin retries unanswered and no-leader INFO sends without moving ctx's give-up.
// The 5 s guard ends only one send; an answer arriving with cancellation is not an answer.
func consumerInfoWithin(ctx context.Context, js natsgo.JetStreamContext, reads *testnats.ReadLimit, name string) (*natsgo.ConsumerInfo, error) {
	info, err := testnats.ReadAgain(ctx, reads, func(send context.Context) (*natsgo.ConsumerInfo, error) {
		return infoSend(send, 5*time.Second, func(attempt context.Context) (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(Stream, name, natsgo.Context(attempt))
		})
	})
	if ended := ctx.Err(); ended != nil {
		err = ended
	}
	return info, err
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

// forcedSpy records API publishes at their ingress member, before subscription matching, through
// the process-wide hook every rig already owns. Routed copies take processInboundRoutedMsg,
// not processInboundClientMsg, so each ClientPublish of kind Client counts one actual request,
// on any member, without duplicating it on the other members.
type forcedSpy struct {
	hooks *testnats.Hooks
	mark  int
}

func (r *forcedRig) spy(t *testing.T) *forcedSpy {
	t.Helper()
	return &forcedSpy{hooks: r.Hooks, mark: r.Hooks.Mark()}
}

// settled reads once every publisher's own connection has processed a later PING. The server's
// parser reports ClientPublish synchronously before matching that connection's earlier PUB, and
// processes its later PING only afterwards. Unlike a flush on a separate spy connection this
// closes the observation on every ingress member, even for a create whose reply was lost. Callers
// join every session call before coming here; the full-cap row also holds the keeper's clock.
func (s *forcedSpy) settled(t *testing.T, publishers ...*natsgo.Conn) ([]string, int) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	for _, conn := range publishers {
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatalf("observe every API publish before its publisher's later PING: %v", err)
		}
	}
	var creates []string
	var updates int
	for _, event := range s.hooks.Events(testnats.ClientPublish, testnats.After(s.mark)) {
		if event.Kind != "Client" || !strings.HasPrefix(event.Subject, "$JS.API.") {
			continue
		}
		tokens := strings.Split(event.Subject, ".")
		switch {
		case len(tokens) >= 6 && tokens[2] == "CONSUMER" && tokens[3] == "CREATE" && tokens[4] == Stream:
			creates = append(creates, tokens[5])
		case len(tokens) >= 7 && tokens[2] == "CONSUMER" && tokens[3] == "DURABLE" && tokens[4] == "CREATE" && tokens[5] == Stream:
			creates = append(creates, tokens[6])
		case len(tokens) == 5 && tokens[2] == "STREAM" && tokens[3] == "UPDATE" && tokens[4] == Stream:
			updates++
		}
	}
	return creates, updates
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

// Family 2. A relay restart killed after it chose the replacement's start and before its create
// left the session no consumer to deliver from, or its record an open replace: another process's
// registration must recover it, and every message after the floor arrive.
func TestForcedOrderARestartKilledBeforeItsCreateDeliversEveryMessageAfterRecoveryInAnotherProcess(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, aRestartKilledBeforeItsCreate)
}

func aRestartKilledBeforeItsCreate(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	s := r.pendingSession(t, "ses_forced_killed_restart")
	killed := errors.New("the process was killed before its create")
	var fired atomic.Int32
	r.consumers.SetCreateFault(func(string) error {
		fired.Add(1)
		return killed
	})
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	if _, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent}); !errors.Is(err, killed) {
		t.Fatalf("the restart = %v, want the kill", err)
	}
	// Control: the kill reached the create.
	if fired.Load() == 0 {
		t.Fatal("control: the kill never reached a create, so the row interrupts nothing")
	}
	r.consumers.Close()
	other := forcedProcess(t, r.urls)
	recovered, err := other.Ensure(ctx, s.id, []string{s.agent}, 0)
	if err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, recovered, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer the other process recovered")
}

// Family 2. A creator paused inside its create while another process registers the same session:
// the other process's answer stands, and when the paused creator finishes no name has been created
// twice, and every message arrives from the one consumer the session keeps.
func TestForcedOrderAPausedCreatorThatFinishesAfterAnotherProcessRegisteredCreatesNoNameTwice(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, aPausedCreator)
}

func aPausedCreator(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	spy := r.spy(t)
	id := "ses_forced_paused_creator"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, forcedMessages)
	reached, release := make(chan string, 1), make(chan struct{})
	releaseCreator := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseCreator)
	r.consumers.SetCreateFault(func(name string) error {
		reached <- name
		<-release
		return nil
	})
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	first := make(chan error, 1)
	go func() {
		_, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
		first <- err
	}()
	// Control: the first creator is inside its create.
	name := testwait.Receive(t, "the first creator to pause inside its create", reached)
	t.Logf("the first creator is paused in its create of %s", name)
	// Age only the persisted reservation, after boundedCreate has captured the first
	// creator's operation and entered its create. The other process can settle that input
	// immediately; the first creator stays held until the other registration answers.
	store := r.consumers.client.SelectionStore()
	record, revision, err := store.Read(ctx, id)
	if err != nil {
		t.Fatalf("read the paused creator's reservation: %v", err)
	}
	if record.Op == nil || record.Op.Candidate != name {
		t.Fatalf("control: the paused creator's reservation = %+v, want candidate %s", record.Op, name)
	}
	record.Op.ReservedAt = record.Op.ReservedAt.Add(-time.Hour)
	if _, err := store.Write(ctx, id, record, revision); err != nil {
		t.Fatalf("make the held reservation settle-eligible: %v", err)
	}
	other := forcedProcess(t, r.urls)
	// Both processes have the same configuration. A separately measured ACK wait would
	// make the resumed creator correct the current consumer through another CREATE.
	other.ackWait = r.consumers.ackWait
	registered, err := other.Ensure(ctx, id, []string{agent}, seqs[0])
	if err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	releaseCreator()
	t.Logf("the paused creator answered %v once released", testwait.Receive(t, "the paused creator's answer after its release", first))
	forcedCleanup(t, other, id)
	creates, _ := spy.settled(t, r.consumers.client.Connection(), other.client.Connection())
	if twice := createdTwice(creates); twice != "" {
		t.Fatalf("%s was sent to the server's create twice: %v", twice, creates)
	}
	if names := streamConsumers(t, r.conn); len(names) != 1 || names[0] != forcedName(registered, id) {
		t.Fatalf("the stream holds %v, want the one consumer %s", names, forcedName(registered, id))
	}
	got := delivered(t, r, agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, registered, id) })
	requireDelivered(t, got, seqs, "the session's one consumer")
}

// Family 3. A replacement removed right after its publish, before any floor of its own was read:
// the record's saved start governs, and every message after the predecessor's floor arrives.
func TestForcedOrderAReplacementLostRightAfterItsPublishStartsAtTheSavedStart(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, aReplacementLostRightAfterItsPublish)
}

func aReplacementLostRightAfterItsPublish(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	s := r.pendingSession(t, "ses_forced_lost_after_publish")
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	restarted, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	r.removeFromOutside(t, forcedName(restarted, s.id))
	other := forcedProcess(t, r.urls)
	again, err := other.Ensure(ctx, s.id, []string{s.agent}, 0)
	if err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, again, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer created again after the loss")
}

// A read of a consumer that a registration answered before the consumer had a leader waits for
// the leader, then gets every message after the saved start. Held here: the replacement-lost row
// on R3, with the new consumer's assignment held on every member. The registration's first
// candidate is created by its real upsert, whose wait for the held answer runs on a clock the row
// moves only once every member's apply is held (expireHeldCreate); the registration then settles
// that create with an info, which finds the held candidate, and answers it with no leader. The
// holds are released only once the reader itself has read the candidate unled, and the read then
// ends at a later marker (delivered), so a read that closed before the consumer was led would miss
// the marker and every message before it. The control in the row: the create's own request ended
// on its clock, and the consumer has no leader when the registration answers and when the reader
// first reads it. A server whose info answers a consumer no member has applied "not found"
// (forcedorder.InfoFindsAnUnappliedConsumer) holds the other order at this site instead
// (aRegistrationWhoseHeldCandidateReadsAbsent).
func TestForcedOrderARegistrationAnsweredBeforeItsConsumerIsLedIsReadOnceItIs(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once, and holds the new consumer's assignment at that hook's hold points
	// (Hooks.Hold at MetaApply).
	skipOnARefusedServer(t)
	r := newForcedRig(t, forcedorder.Topologies[2])
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	s := r.pendingSession(t, "ses_forced_answered_unled")
	restarted, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	r.removeFromOutside(t, forcedName(restarted, s.id))
	other := forcedProcess(t, r.urls)
	replacement := testnats.Where("another consumer than the removed one", func(e testnats.Event) bool {
		return e.Consumer != "" && e.Consumer != forcedName(restarted, s.id)
	})
	var holds []*testnats.Hold
	for _, srv := range r.Servers.Servers {
		holds = append(holds, r.Hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream(Stream), replacement))
	}
	expire := expireHeldCreate(t, other, s, holds)
	if !forcedorder.InfoFindsAnUnappliedConsumer() {
		aRegistrationWhoseHeldCandidateReadsAbsent(t, r, other, s, holds, expire)
		return
	}
	type answer struct {
		start SessionConsumerStart
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		start, err := other.Ensure(ctx, s.id, []string{s.agent}, 0)
		answered <- answer{start, err}
	}()
	expire()
	for _, hold := range holds {
		t.Logf("held %s", hold.Reached(t))
	}
	a := testwait.Receive(t, "the registration to settle its timed-out create with an info", answered)
	if a.err != nil {
		t.Fatalf("the other process's registration: %v", a.err)
	}
	again := a.start
	if info, err := other.Info(ctx, s.id); err != nil || consumerLed(other, info) {
		t.Fatalf("control: %s when the registration answered = %+v, %v; want its info, with no leader", forcedName(again, s.id), info, err)
	}
	released := false
	got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) {
		if !released {
			if info, err := other.info(ctx, again.Name); err != nil || consumerLed(other, info) {
				t.Fatalf("control: the reader's first info of %s = %+v, %v; want no leader", again.Name, info, err)
			}
			for _, hold := range holds {
				hold.Release()
			}
			released = true
		}
		return forcedPull(t, ctx, other, again, s.id)
	})
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer the registration answered before it was led")
}

// expireHeldCreate sends the first candidate's real upsert through the existing create-fault
// seam, on a request clock the row moves only after every MetaApply hold is reached. Its actual
// timeout returns through freshCreate and boundedCreate to Names.launch's ordinary INFO
// settlement. The request does not take boundedCreate's child context, so that child's expiry
// cannot decide this held request; freshCreate's pre-entry stream reads remain ordinary setup.
//
// The name, freshTarget filters and freshConfig are the ordinary create's. Names.reserve saved
// the start it passes to freshCreate in this record. That start must be inside the stored fixture
// messages, so pastStreamEnd does not clamp it. A retry takes freshCreate's ordinary path.
func expireHeldCreate(t *testing.T, consumers *SessionConsumers, session *pendingSession, holds []*testnats.Hold) func() {
	t.Helper()
	filters, err := freshTarget(session.id, []string{session.agent})
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Now())
	end := fake.Now().Add(storedMessageWait)
	parent, _ := clock.WithShownDeadline(testwait.Context(t))
	ctx, cancel := context.WithCancel(parent)
	store := consumers.client.SelectionStore()
	answered := make(chan error, 1)
	// A failed control never reaches the holds, so their notifications share its channel.
	reached := make(chan error, len(holds)+1)
	fail := func(err error) error {
		reached <- err
		return err
	}
	for _, hold := range holds {
		testnats.SetOnReached(hold, func() { reached <- nil })
	}
	var taken atomic.Bool
	consumers.SetCreateFault(func(name string) error {
		if !taken.CompareAndSwap(false, true) {
			return nil
		}
		record, _, err := store.Read(ctx, session.id)
		if err != nil {
			return fail(fmt.Errorf("read the reservation of the held create: %w", err))
		}
		if record.Op == nil || record.Op.Candidate != name {
			return fail(fmt.Errorf("control: the reservation %+v does not name candidate %s", record.Op, name))
		}
		if record.Start < session.seqs[0] || record.Start > session.seqs[len(session.seqs)-1] {
			return fail(fmt.Errorf("control: start %d is outside the stored messages %v", record.Start, session.seqs))
		}
		request, cancel := fake.WithTimeout(ctx, storedMessageWait)
		defer cancel()
		config := consumers.freshConfig(name, session.id, record.Start, filters)
		_, err = consumers.upsert(request, name, config, "create")
		answered <- err
		return err
	})
	t.Cleanup(func() {
		consumers.SetCreateFault(nil)
		cancel()
	})
	return func() {
		t.Helper()
		for range holds {
			if err := testwait.Receive(t, "every member to hold the candidate's assignment", reached); err != nil {
				t.Fatal(err)
			}
		}
		select {
		case err := <-answered:
			t.Fatalf("control: the held create answered %v before its request clock moved", err)
		default:
		}
		testwait.Until(t, "the held create's request timeout", func() ([]time.Time, bool) {
			armed := fake.Armed()
			return armed, slices.ContainsFunc(armed, end.Equal)
		})
		fake.Set(end)
		if err := testwait.Receive(t, "the held create's request to end on its clock", answered); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("control: the held create answered %v, want its request's timeout", err)
		}
	}
}

// aRegistrationWhoseHeldCandidateReadsAbsent is the row's order on a server whose info answers a
// consumer no member has applied "not found" (nats-server v2.15.3): the held candidate's create
// ends at its bound, its info answers not found, and the registration retires it and reserves a
// fresh candidate. The holds are released once that reservation is written, so the held candidate
// is applied after all, beside the fresh one. The registration answers the fresh candidate; the
// held one stays retired while the server holds it, until the sweep's cleanup (forcedCleanup)
// deletes it and drops it from the record, after which the stream holds no consumer of the
// session that the record does not name; and the fresh one delivers every message after the
// saved start. The control: the server answers the held candidate's info "not found" when the
// fresh one is reserved, so the retirement followed that answer.
func aRegistrationWhoseHeldCandidateReadsAbsent(t *testing.T, r *forcedRig, other *SessionConsumers, s *pendingSession, holds []*testnats.Hold, expire func()) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	type answer struct {
		start SessionConsumerStart
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		start, err := other.Ensure(ctx, s.id, []string{s.agent}, 0)
		answered <- answer{start, err}
	}()
	expire()
	held := ""
	for _, hold := range holds {
		event := hold.Reached(t)
		t.Logf("held %s", event)
		if held != "" && event.Consumer != held {
			t.Fatalf("the holds parked the applies of %s and %s, want one candidate's on every member", held, event.Consumer)
		}
		held = event.Consumer
	}
	type reservation struct {
		Candidate string
		Retired   []string
	}
	fresh := testwait.Until(t, "the registration to retire "+held+" and reserve a fresh candidate", func() (reservation, bool) {
		_, candidate, retired := forcedSelection(t, ctx, r.conn, s.id)
		return reservation{candidate, retired}, candidate != "" && candidate != held && slices.Contains(retired, held)
	}).Candidate
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.ConsumerInfo(Stream, held, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("control: the info of the held candidate %s when %s was reserved = %v, want %v", held, fresh, err, natsgo.ErrConsumerNotFound)
	}
	for _, hold := range holds {
		hold.Release()
	}
	got := testwait.Receive(t, "the registration's answer after the candidate's assignment is released", answered)
	if got.err != nil {
		t.Fatalf("the other process's registration: %v", got.err)
	}
	if got.start.Name != fresh {
		t.Fatalf("the registration answered %s, want the fresh candidate %s", got.start.Name, fresh)
	}
	reads := testnats.NewReadLimit()
	testwait.Until(t, "the held candidate "+held+" to be applied after the release", func() (error, bool) {
		_, err := consumerInfoWithin(ctx, js, reads, held)
		return err, err == nil
	})
	if current, _, retired := forcedSelection(t, ctx, r.conn, s.id); current != fresh || !slices.Contains(retired, held) {
		t.Fatalf("the record names current %s and retired %v while the server holds %s; want current %s and %s retired", current, retired, held, fresh, held)
	}
	forcedCleanup(t, other, s.id)
	if current, _, retired := forcedSelection(t, ctx, r.conn, s.id); current != fresh || slices.Contains(retired, held) {
		t.Fatalf("after the cleanup the record names current %s and retired %v; want current %s and %s dropped", current, retired, fresh, held)
	}
	if names := forcedSessionNames(t, other, s.id); !slices.Equal(names, []string{fresh}) {
		t.Fatalf("after the cleanup the stream holds %v for %s, want only the current %s", names, s.id, fresh)
	}
	delivery := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, got.start, s.id) })
	requireDeliveredFrom(t, delivery, s.seqs[forcedAcked:], s.seqs, "the fresh candidate the registration answered after it retired the held one")
}

// consumerLed reports whether info, a consumer's info as the server consumers are connected to
// answers it, shows the consumer led. On a cluster the info names the consumer's leader in its
// cluster information, which a member that has not applied the consumer's assignment yet leaves
// out (nats-server v2.15.1 jetstream_api.go :5686-5701). A lone server's consumer has no Raft group
// and no cluster information (consumer.go :3664-3666), and is led once it answers.
func consumerLed(consumers *SessionConsumers, info *jetstream.ConsumerInfo) bool {
	if consumers.client.Connection().ConnectedClusterName() == "" {
		return true
	}
	return info.Cluster != nil && info.Cluster.Leader != ""
}

// Family 4. A delete (a deregistration's, the sweep's, the reaper's) of a session whose consumer the
// server already removed has no floor to read: it must not record one of 0, or none, and the next
// registration must start no later than the first message the session has not acknowledged.
func TestForcedOrderADeleteOfAConsumerAlreadyGoneKeepsEveryUnacknowledgedMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, aDeleteOfAConsumerAlreadyGone)
}

func aDeleteOfAConsumerAlreadyGone(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	s := r.pendingSession(t, "ses_forced_delete_absent")
	r.removeFromOutside(t, forcedName(s.start, s.id))
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	floor, err := r.consumers.Delete(ctx, s.id, nil)
	t.Logf("the delete of the absent consumer answered floor %d, %v", floor, err)
	other := forcedProcess(t, r.urls)
	again, err := other.Ensure(ctx, s.id, []string{s.agent}, 0)
	if err != nil {
		t.Fatalf("the next registration: %v", err)
	}
	got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, again, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer registered after the delete")
}

// Family 6. Lost selection state refuses to create: with the bucket deleted, one key deleted, or the
// bucket recreated empty with no sentinel, a registration whose consumer is gone creates nothing
// and runs no first-create rule. The control is a registration on the same process before the
// loss, which creates its consumer.
func TestForcedOrderLostSelectionStateRefusesToCreate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, lostSelectionStateRefusesToCreate)
}

func lostSelectionStateRefusesToCreate(t *testing.T, topo forcedTopology) {
	for name, lose := range map[string]func(t *testing.T, kv jetstream.JetStream, sessionID string){
		"the bucket deleted": func(t *testing.T, js jetstream.JetStream, _ string) {
			ctx, _ := clock.WithShownDeadline(testwait.Context(t))
			if err := js.DeleteKeyValue(ctx, selectionBucket); err != nil {
				t.Fatal(err)
			}
		},
		"the key deleted": func(t *testing.T, js jetstream.JetStream, sessionID string) {
			ctx, _ := clock.WithShownDeadline(testwait.Context(t))
			kv, err := js.KeyValue(ctx, selectionBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(ctx, sessionID); err != nil {
				t.Fatal(err)
			}
		},
		"the bucket recreated empty with no sentinel": func(t *testing.T, js jetstream.JetStream, _ string) {
			ctx, _ := clock.WithShownDeadline(testwait.Context(t))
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
			ctx, _ := clock.WithShownDeadline(testwait.Context(t))
			id := "ses_forced_lost_state"
			agent := contracts.LegacyAgentSubject(id)
			seqs := r.publish(t, agent, 3)
			// Control: with the state intact the registration creates the session's consumer.
			start, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
			if err != nil {
				t.Fatalf("control: the registration before the loss: %v", err)
			}
			js, err := jetstream.New(r.conn, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			lose(t, js, id)
			r.removeFromOutside(t, forcedName(start, id))
			other := forcedProcess(t, r.urls)
			_, err = other.Ensure(ctx, id, []string{agent}, 0)
			if err == nil || !forcedLostState(err) {
				t.Fatalf("the registration after the loss = %v, want a refusal for lost selection state", err)
			}
			if names := streamConsumers(t, r.conn); len(names) != 0 {
				t.Fatalf("the stream holds %v after the refusal, want no consumer", names)
			}
		})
	}
}

// Family 5. A full consumer cap, with no cap update: a relay restart, a deregistration followed at
// once by a registration, and a filter change each answer, and the pending messages arrive, while
// no request updates the stream. The control is a raw create on the full cap, which the server
// refuses.
func TestForcedOrderAFullCapServesEverySessionCallWithNoCapUpdate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, aFullCap)
}

func aFullCap(t *testing.T, topo forcedTopology) {
	// The keeper's clock never moves, so no periodic pass raises the cap this row lowers.
	r := newForcedRig(t, topo, WithKeepClock(clocktest.New(time.Now())))
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	s := r.pendingSession(t, "ses_forced_full_cap")
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	capped := info.Config
	capped.MaxConsumers = info.State.Consumers + 2
	if _, err := js.UpdateStream(&capped, natsgo.Context(ctx)); err != nil {
		t.Fatalf("lower the consumer cap to %d: %v", capped.MaxConsumers, err)
	}
	filler := func(i int) *natsgo.ConsumerConfig {
		return &natsgo.ConsumerConfig{Durable: fmt.Sprintf("s-ses_forced_filler_%d", i), FilterSubject: contracts.LegacyAgentSubject(fmt.Sprintf("ses_forced_filler_%d", i)), AckPolicy: natsgo.AckExplicitPolicy}
	}
	filled := 0
	for ; filled < capped.MaxConsumers; filled++ {
		if _, err := js.AddConsumer(Stream, filler(filled), natsgo.Context(ctx)); err != nil {
			break
		}
	}
	// Control: the cap is full.
	var api *natsgo.APIError
	if _, err := js.AddConsumer(Stream, filler(filled+1), natsgo.Context(ctx)); !errors.As(err, &api) || api.ErrorCode != natsgo.ErrorCode(jetstream.JSErrCodeMaximumConsumersLimit) {
		t.Fatalf("control: a create on the full cap answered %v, want the server's maximum consumers refusal", err)
	}
	spy := r.spy(t)

	restarted, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
	if err != nil {
		t.Fatalf("the restart at a full cap: %v", err)
	}
	got := delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) {
		return forcedPull(t, ctx, r.consumers, restarted, s.id)
	})
	requireDelivered(t, got, s.seqs[forcedAcked:], "the consumer restarted at a full cap")

	floor, err := r.consumers.Delete(ctx, s.id, nil)
	if err != nil {
		t.Fatalf("the deregistration at a full cap: %v", err)
	}
	later := r.publish(t, s.agent, 3)
	again, err := r.consumers.Ensure(ctx, s.id, []string{s.agent}, 0)
	if err != nil {
		t.Fatalf("the registration right after the deregistration at a full cap: %v", err)
	}
	// delivered drops the acknowledged floor marker, so its exact set cannot detect a server start
	// at that floor. The reported start can also differ from the configuration NATS actually stored.
	if again.StartSeq != floor+1 {
		t.Fatalf("the registration right after the deregistration at a full cap starts at %d, want %d: the deregistration's floor %d plus one", again.StartSeq, floor+1, floor)
	}
	name := forcedName(again, s.id)
	var consumer *natsgo.ConsumerInfo
	testwait.Until(t, "the server configuration of "+name, func() (error, bool) {
		var err error
		consumer, err = infoSend(ctx, storedMessageWait, func(attempt context.Context) (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(Stream, name, natsgo.Context(attempt))
		})
		return err, err == nil
	})
	t.Logf("the server configuration of %s after re-registration = %+v; reported start %d, deregistration floor %d", name, consumer.Config, again.StartSeq, floor)
	if consumer.Config.OptStartSeq != floor+1 {
		t.Fatalf("the server configuration of %s starts at %d, want %d: the deregistration's floor %d plus one", name, consumer.Config.OptStartSeq, floor+1, floor)
	}
	got = delivered(t, r, s.agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, s.id) })
	requireDelivered(t, got, later, "the consumer registered again at a full cap")

	if err := r.consumers.UpdateFilter(ctx, s.id, []string{s.agent, "notifications.team.forced-full-cap"}); err != nil {
		t.Fatalf("the filter change at a full cap: %v", err)
	}
	if _, updates := spy.settled(t, r.consumers.client.Connection()); updates != 0 {
		t.Fatalf("%d stream updates were sent at a full cap, want none", updates)
	}
}

// Family 8. Out-of-order acks with an earlier message still pending: a restart starts after the
// floor, which the pending earlier message holds back, so it arrives again with the later ones.
func TestForcedOrderOutOfOrderAcksKeepTheEarlierPendingMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, outOfOrderAcks)
}

func outOfOrderAcks(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	// The registration and the restart read and write the selection bucket, whose store gives a
	// ctx that shows no deadline (ctx under -timeout 0) a timeout of its own, so they take ctx's
	// shown view; the pull keeps ctx.
	selectionCtx, _ := clock.WithShownDeadline(ctx)
	id := "ses_forced_out_of_order"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, 3)
	start, err := r.consumers.Ensure(selectionCtx, id, []string{agent}, seqs[0])
	if err != nil {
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
	restarted, err := r.consumers.RestartAtFloor(selectionCtx, id, []string{agent})
	if err != nil {
		t.Fatal(err)
	}
	got := delivered(t, r, agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, restarted, id) })
	requireDelivered(t, got, seqs, "the restarted consumer")
}

// Family 8. A saved start that retention has passed is raised to the stream's first sequence, as
// today: the registration after a deregistration delivers what the stream still holds.
func TestForcedOrderASavedStartRetentionPassedStartsAtTheStreamsFirstSequence(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, aSavedStartRetentionPassed)
}

func aSavedStartRetentionPassed(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	id := "ses_forced_retention"
	agent := contracts.LegacyAgentSubject(id)
	first := r.publish(t, agent, 3)
	start, err := r.consumers.Ensure(ctx, id, []string{agent}, first[0])
	if err != nil {
		t.Fatal(err)
	}
	got := delivered(t, r, agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, start, id) })
	requireDelivered(t, got, first, "the first consumer")
	if _, err := r.consumers.Delete(ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	later := r.publish(t, agent, 4)
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(Stream, &natsgo.StreamPurgeRequest{Sequence: later[2]}, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	// Control: the stream no longer holds the first messages after the deregistration's floor.
	if info, err := js.StreamInfo(Stream, natsgo.Context(ctx)); err != nil || info.State.FirstSeq != later[2] {
		t.Fatalf("control: the stream's first sequence after the purge is %v (%v), want %d", info, err, later[2])
	}
	again, err := r.consumers.Ensure(ctx, id, []string{agent}, 0)
	if err != nil {
		t.Fatal(err)
	}
	got = delivered(t, r, agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, again, id) })
	requireDelivered(t, got, later[2:], "the consumer registered after retention passed its start")
}

// Family 8. Long ids: 253 bytes are accepted, 254 refused with the server's 10102 answer as today,
// and two 253-byte ids that share their first 250 bytes keep consumers and messages of their own.
func TestForcedOrderLongSessionIDsAreKeptApartAndRefusedAsToday(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test
	// hooking the server at once.
	forEachTopology(t, longSessionIDs)
}

func longSessionIDs(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	long := strings.Repeat("a", 254)
	if _, err := r.consumers.Ensure(ctx, long, []string{contracts.LegacyAgentSubject(long)}, 0); err == nil || !strings.Contains(err.Error(), "consumer name is too long, maximum allowed is 255") {
		t.Fatalf("a 254-byte id: %v, want the server's 10102 answer", err)
	}
	ids := []string{strings.Repeat("a", 250) + "bbb", strings.Repeat("a", 250) + "ccc"}
	names := map[string]bool{}
	for _, id := range ids {
		agent := contracts.LegacyAgentSubject(id)
		seqs := r.publish(t, agent, 2)
		start, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
		if err != nil {
			t.Fatalf("a 253-byte id: %v", err)
		}
		names[forcedName(start, id)] = true
		got := delivered(t, r, agent, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, r.consumers, start, id) })
		requireDelivered(t, got, seqs, "a 253-byte id's consumer")
	}
	if len(names) != 2 {
		t.Fatalf("two 253-byte ids share a consumer: %v", names)
	}
}
