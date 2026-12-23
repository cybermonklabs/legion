package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// unbounded is a fence call's bound that adds no deadline to the test's own context.
func unbounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

// oldRequest is a pull request a test sends on a connection of its own to consumer, as a socket
// a relay lost sends one: answered on inbox, which the connection keeps subscribed, so the server
// still reaches it, and acknowledged by nobody.
type oldRequest struct {
	conn  *nats.Conn
	sub   *nats.Subscription
	inbox string
	got   chan *nats.Msg
}

// sendOldRequest subscribes a new inbox on a connection of the test's own and sends one pull
// request for consumer from it, for 1,024 messages and expiring after expires, with no heartbeat.
func sendOldRequest(t *testing.T, url, consumer string, expires time.Duration) *oldRequest {
	t.Helper()
	conn := testnats.Connect(t, url)
	old := &oldRequest{conn: conn, inbox: conn.NewInbox(), got: make(chan *nats.Msg, 64)}
	var err error
	if old.sub, err = conn.ChanSubscribe(old.inbox, old.got); err != nil {
		t.Fatalf("subscribe the old request's inbox: %v", err)
	}
	request, err := json.Marshal(map[string]any{"batch": 1024, "expires": expires})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest(consumerAPI("MSG.NEXT", consumer), old.inbox, request); err != nil {
		t.Fatalf("send the old pull request: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the old pull request: %v", err)
	}
	return old
}

// deliveries takes every stream message the old request has been sent so far, statuses aside.
func (o *oldRequest) deliveries() []*nats.Msg {
	var got []*nats.Msg
	for {
		select {
		case msg := <-o.got:
			if strings.HasPrefix(msg.Reply, "$JS.ACK.") {
				got = append(got, msg)
			}
		default:
			return got
		}
	}
}

// awaitWaiting waits until the info of consumer name reports want waiting pull requests.
func awaitWaiting(t *testing.T, consumers *SessionConsumers, name string, want int) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, fmt.Sprintf("consumer %s to report %d waiting pull requests", name, want), func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumers.info(ctx, name)
		return info, err == nil && info.NumWaiting == want
	})
}

// wentOnEarly names, in each assertion that reads it, a fence call that went on before the info
// reported its pause applied with a late enough end.
const wentOnEarly = "the fence call went on before the info reported paused with a late enough end"

// A fence call whose pause the server answers before it applies it, as a cluster's meta leader
// answers one, goes on only once the consumer's info reports paused with an end no earlier than its
// last read's server time plus L, and the hand-over's RESET after it gives back the deliveries the
// consumer selected before the pause applied: the old request gets those and nothing selected
// after the pause applied, and once the pause ends the live pull gets every message, with a
// delivery count of 1, in store order.
//
// The seam holds each pause's apply while the fence goes on (SetPauseHold). While it holds, the
// row stores two messages: the consumer, not paused yet, selects each for the old request, the
// only one waiting, which a socket of the row's own holds and never acknowledges. Between the two
// the row waits for three reads of the consumer's info after the pause was sent, which a fence
// that waits for paused makes as it polls and one that goes on at the pause's answer has made
// before it returns. The row then reads that the fence call has not returned and sent no RESET,
// releases the apply, and reads the fence's last read: paused, late enough, with both deliveries
// awaiting an ack. It stores a third message while the pause stands, RESETs as a hand-over does
// (ResetHandedOver), and stores a fourth.
//
// The control is a fence that goes on at the pause's answer, skipping the wait of step 3 and the
// confirmation of step 4: it returns while the apply is still held, and the row fails naming
// wentOnEarly.
func TestAFenceWhosePauseAppliesLateHoldsOffTheOldRequestAndItsResetGivesBackWhatItTook(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	// L is shortened so the pause ends within the row: L + D after the first read.
	consumers.pullExpires, consumers.pullHeartbeat = 5*time.Second, 2*time.Second
	ctx := testwait.Context(t)
	const session = "ses_fence_late_apply"
	agent := contracts.LegacyAgentSubject(session)
	start, err := consumers.Ensure(ctx, session, []string{agent}, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := start.Name
	old := sendOldRequest(t, testnats.URL(t), name, consumers.pullExpires)
	awaitWaiting(t, consumers, name, 1)

	observer := testnats.Connect(t, testnats.URL(t))
	resets := make(chan *nats.Msg, 4)
	if _, err := observer.ChanSubscribe(consumerAPI("RESET", name), resets); err != nil {
		t.Fatal(err)
	}
	infos := make(chan *nats.Msg, 1024)
	if _, err := observer.ChanSubscribe(consumerAPI("INFO", name), infos); err != nil {
		t.Fatal(err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}

	held, release := make(chan struct{}, 4), make(chan struct{})
	consumers.SetPauseHold(func(string) {
		held <- struct{}{}
		<-release
	})
	type fenceAnswer struct {
		fence SessionFence
		err   error
	}
	fenced := make(chan fenceAnswer, 1)
	go func() {
		fence, err := consumers.Fence(ctx, session, nil, false, unbounded)
		fenced <- fenceAnswer{fence, err}
	}()
	testwait.Receive(t, "the fence call to send its pause", held)
	for len(infos) > 0 {
		<-infos
	}

	first := publishStored(t, owner, agent, "selected before the pause applied")
	took := testwait.Receive(t, "the old request to be sent the first message stored before the pause applied", old.got)
	if meta, err := took.Metadata(); err != nil || meta.Sequence.Stream != first || meta.NumDelivered != 1 {
		t.Fatalf("the old request was sent %v (%v), want stream sequence %d as delivery 1", meta, err, first)
	}
	for read := range 3 {
		testwait.Receive(t, fmt.Sprintf("read %d of the consumer's info after the pause was sent", read+1), infos)
	}
	second := publishStored(t, owner, agent, "also selected before the pause applied")
	took = testwait.Receive(t, "the old request to be sent the second message stored before the pause applied", old.got)
	if meta, err := took.Metadata(); err != nil || meta.Sequence.Stream != second || meta.NumDelivered != 1 {
		t.Fatalf("the old request was sent %v (%v), want stream sequence %d as delivery 1", meta, err, second)
	}
	select {
	case answer := <-fenced:
		t.Fatalf("%s: it returned while its pause's apply was still held: %+v, %v", wentOnEarly, answer.fence, answer.err)
	default:
	}
	select {
	case <-resets:
		t.Fatal("a RESET was sent while the pause's apply was held")
	default:
	}
	// The server's time just before the release: a fence that waited for its pause to apply read
	// its last info after it.
	beforeRelease := consumerInfo(t, consumers, session).TimeStamp
	close(release)
	consumers.SetPauseHold(nil)
	answer := testwait.Receive(t, "the fence call to return once its pause applied", fenced)
	if answer.err != nil {
		t.Fatalf("the fence call: %v", answer.err)
	}
	fence := answer.fence
	if !fence.Fenced() || fence.last == nil || !fence.last.Paused || !fence.last.TimeStamp.After(beforeRelease) {
		t.Fatalf("%s: it returned %+v, whose last read does not report paused or was made before the pause's apply was released at server time %s", wentOnEarly, fence, beforeRelease)
	}
	end := pauseEnd(fence.last)
	if wantAtLeast := fence.last.TimeStamp.Add(consumers.pullExpires); end.Before(wantAtLeast) || end.Before(fence.until) {
		t.Fatalf("%s: its last read reports a pause end of %s, before its server time %s plus L %s or the end %s its step confirmed", wentOnEarly, end, fence.last.TimeStamp, consumers.pullExpires, fence.until)
	}
	if fence.last.NumAckPending != 2 {
		t.Fatalf("the fence's last read reports %d awaiting an ack, want 2: the deliveries selected before the pause applied", fence.last.NumAckPending)
	}

	third := publishStored(t, owner, agent, "stored while the pause stands")
	reset, err := consumers.ResetHandedOver(ctx, fence)
	if err != nil || !reset {
		t.Fatalf("the hand-over's RESET = %t, %v; want it sent", reset, err)
	}
	fourth := publishStored(t, owner, agent, "stored after the RESET")

	live := pullSessionNamed(t, consumers, session, name)
	for _, want := range []uint64{first, second, third, fourth} {
		msg := next(t, live)
		if msg.StreamSeq != want || msg.Delivered != 1 {
			t.Fatalf("the live pull was sent stream sequence %d as delivery %d, want %d as delivery 1", msg.StreamSeq, msg.Delivered, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	if more := old.deliveries(); len(more) != 0 {
		t.Fatalf("the old request was sent %d more messages after the two selected before the pause applied, want none", len(more))
	}
}

// A fence call of a restart that follows no lost pull reads the consumer again after a second,
// holding nothing, and pauses nothing where the request its first read saw has ended by then, as
// an old relay's detach ends its request. The row ends the request between the two reads: its
// socket unsubscribes the inbox once the first read is made.
func TestAFenceCallThatReadsAgainPausesNothingOnceTheRequestItFirstSawHasEnded(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_fence_read_again"
	start, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	old := sendOldRequest(t, testnats.URL(t), start.Name, consumers.pullExpires)
	listed := awaitWaiting(t, consumers, start.Name, 1)
	if err := old.sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if err := old.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	var paused atomic.Bool
	consumers.SetPauseHold(func(string) { paused.Store(true) })
	fence, err := consumers.Fence(ctx, session, listed, true, unbounded)
	if err != nil {
		t.Fatalf("the fence call: %v", err)
	}
	if fence.Fenced() || paused.Load() {
		t.Fatalf("the fence call paused the consumer (%t, a pause sent: %t), want no pause once the request its first read saw had ended", fence.Fenced(), paused.Load())
	}
	if info := consumerInfo(t, consumers, session); info.Paused {
		t.Fatalf("the consumer reads paused until %s after a fence call that found no request waiting at its second read", pauseEnd(info))
	}
}

// KeepListed keeps no consumer whose listing reports a waiting pull request, though it would keep
// it otherwise: nothing awaits an ack, its filters are the ones asked for and no restart left it a
// pending start. The control is the same consumer listed with no request waiting, which it keeps.
func TestKeepListedKeepsNoConsumerWhoseListingReportsAWaitingPullRequest(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_listed_waiting"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	start, err := consumers.Ensure(ctx, session, subjects, 0)
	if err != nil {
		t.Fatal(err)
	}
	idle := consumerInfo(t, consumers, session)
	if _, kept, err := consumers.KeepListed(ctx, session, subjects, idle); err != nil || !kept {
		t.Fatalf("KeepListed of the consumer listed with no request waiting = %t, %v; want it kept", kept, err)
	}
	sendOldRequest(t, testnats.URL(t), start.Name, consumers.pullExpires)
	waiting := awaitWaiting(t, consumers, start.Name, 1)
	if _, kept, err := consumers.KeepListed(ctx, session, subjects, waiting); err != nil || kept {
		t.Fatalf("KeepListed of the consumer listed with a pull request waiting = %t, %v; want it not kept", kept, err)
	}
}

// Every session consumer carries MaxRequestExpires equal to the pull expiry its SessionConsumers
// is given, L: a create gives it, and a consumer an earlier build created with no bound is updated
// to it by the next Ensure, so the server refuses a pull that would wait longer than L.
func TestASessionConsumerCarriesItsPullExpiryAsItsMaxRequestExpires(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_max_request_expires"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, subjects, 0); err != nil {
		t.Fatal(err)
	}
	if got := consumerInfo(t, consumers, session).Config.MaxRequestExpires; got != sessionPullExpires {
		t.Fatalf("the created consumer carries MaxRequestExpires %s, want L, %s", got, sessionPullExpires)
	}
	unbound := consumerInfo(t, consumers, session).Config
	unbound.MaxRequestExpires = 0
	if _, err := consumers.upsert(ctx, unbound.Durable, unbound, "update"); err != nil {
		t.Fatalf("clear the consumer's MaxRequestExpires as an earlier build left it: %v", err)
	}
	if got := consumerInfo(t, consumers, session).Config.MaxRequestExpires; got != 0 {
		t.Fatalf("the consumer carries MaxRequestExpires %s after the update that cleared it", got)
	}
	updated, err := consumers.Ensure(ctx, session, subjects, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := consumerInfo(t, consumers, session).Config.MaxRequestExpires; !updated.Updated || got != sessionPullExpires {
		t.Fatalf("the next Ensure updated the consumer: %t, and left MaxRequestExpires %s; want it updated to L, %s", updated.Updated, got, sessionPullExpires)
	}
}

// CleanRetired deletes no retired predecessor while its info reports a pull request waiting on it,
// as a relay of the session can still pull it during a move between listeners, and counts it kept,
// not as a failed clean-up, in the counters' callback (ObserveNames); it deletes it once no request
// waits. The predecessor is the one a replace published past and could not delete, its delete
// failed by the row, so it stays retired for the clean-up.
//
// The control is the code of c88e5ff8, where the bus refused that delete behind the clean-up's read
// and the clean-up counted the refusal as cleanup/error.
func TestCleanRetiredDeletesNoRetiredConsumerAPullRequestWaitsOn(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	conn := testnats.Connect(t, url)
	if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	consumers, err := ConnectSessionConsumers([]string{url}, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	const session = "ses_retired_waiting"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	filters, err := freshTarget(session, subjects)
	if err != nil {
		t.Fatal(err)
	}
	created, err := consumers.Ensure(ctx, session, subjects, 0)
	if err != nil {
		t.Fatal(err)
	}
	predecessor := created.Name
	sel, err := consumers.fresh.names.Select(ctx, session, nil)
	if err != nil {
		t.Fatal(err)
	}
	consumers.SetDeleteSendFault(func(name string) error {
		if name == predecessor {
			return errors.New("the row holds the predecessor's delete")
		}
		return nil
	})
	var result SessionConsumerStart
	replaced, err := consumers.fresh.names.Replace(ctx, sel, created.StartSeq, consumers.freshCreate(session, filters, &result, nil, nil))
	consumers.SetDeleteSendFault(nil)
	if err != nil {
		t.Fatalf("replace the current: %v", err)
	}
	if replaced.Record.Current == predecessor {
		t.Fatalf("the replace left %s current", predecessor)
	}
	old := sendOldRequest(t, url, predecessor, consumers.pullExpires)
	awaitWaiting(t, consumers, predecessor, 1)
	var observedMu sync.Mutex
	var observed []string
	consumers.ObserveNames(func(op consumernames.Operation, outcome consumernames.Outcome) {
		observedMu.Lock()
		defer observedMu.Unlock()
		observed = append(observed, string(op)+"/"+string(outcome))
	})
	if deleted, err := consumers.CleanRetired(ctx, session); err != nil || deleted != 0 {
		t.Fatalf("CleanRetired with a pull request waiting on the retired %s deleted %d, %v; want none", predecessor, deleted, err)
	}
	observedMu.Lock()
	counted := slices.Clone(observed)
	observedMu.Unlock()
	if !slices.Contains(counted, "cleanup/kept") || slices.Contains(counted, "cleanup/error") {
		t.Fatalf("CleanRetired that kept the retired %s, a pull request waiting on it, counted %v; want cleanup/kept and no cleanup/error", predecessor, counted)
	}
	if _, err := consumers.info(ctx, predecessor); err != nil {
		t.Fatalf("the retired %s, a pull request waiting on it, after CleanRetired: %v; want it still held", predecessor, err)
	}
	if err := old.sub.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	if err := old.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if deleted, err := consumers.CleanRetired(ctx, session); err != nil || deleted != 1 {
		t.Fatalf("CleanRetired once no request waits on the retired %s deleted %d, %v; want it", predecessor, deleted, err)
	}
	if _, err := consumers.info(ctx, predecessor); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the retired %s after the clean-up: %v; want it deleted", predecessor, err)
	}
}

// A fresh-mode launch at the stream's consumer cap deletes the session's retired consumers to free
// a slot, but not one a pull request still waits on: the replace frees its slot from the current
// it replaces instead, and the retired consumer stays held.
func TestALaunchAtTheConsumerCapDeletesNoRetiredConsumerAPullRequestWaitsOn(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	conn := testnats.Connect(t, url)
	if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	consumers, err := ConnectSessionConsumers([]string{url}, 0, nil, answered(t, WithConsumerNames(consumernames.ModeFresh))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	const session = "ses_retired_waiting_cap"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	filters, err := freshTarget(session, subjects)
	if err != nil {
		t.Fatal(err)
	}
	created, err := consumers.Ensure(ctx, session, subjects, 0)
	if err != nil {
		t.Fatal(err)
	}
	predecessor := created.Name
	sel, err := consumers.fresh.names.Select(ctx, session, nil)
	if err != nil {
		t.Fatal(err)
	}
	consumers.SetDeleteSendFault(func(name string) error {
		if name == predecessor {
			return errors.New("the row holds the predecessor's delete")
		}
		return nil
	})
	var result SessionConsumerStart
	_, err = consumers.fresh.names.Replace(ctx, sel, created.StartSeq, consumers.freshCreate(session, filters, &result, nil, nil))
	consumers.SetDeleteSendFault(nil)
	if err != nil {
		t.Fatalf("replace the current: %v", err)
	}
	sendOldRequest(t, url, predecessor, consumers.pullExpires)
	awaitWaiting(t, consumers, predecessor, 1)

	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	capped := info.Config
	capped.MaxConsumers = info.State.Consumers
	if _, err := js.UpdateStream(&capped); err != nil {
		t.Fatalf("lower the consumer cap to %d: %v", capped.MaxConsumers, err)
	}
	sel, err = consumers.fresh.names.Select(ctx, session, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := consumers.fresh.names.Replace(ctx, sel, created.StartSeq, consumers.freshCreate(session, filters, &result, nil, nil)); err != nil {
		t.Fatalf("replace the current at the full cap: %v", err)
	}
	if _, err := consumers.info(ctx, predecessor); err != nil {
		t.Fatalf("the retired %s, a pull request waiting on it, after a launch at the full cap: %v; want it still held", predecessor, err)
	}
}

// A pull reports a connection event once its connection reconnects in place after its request was
// sent, and none before.
func TestAPullReportsAConnectionEventAfterItsRequestWasSent(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_pull_event"
	if _, err := consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
		t.Fatal(err)
	}
	pull := pullSession(t, consumers, session)
	if pull.ConnectionEvent() {
		t.Fatal("a pull on a connection that had no event reports one")
	}
	if err := consumers.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the pull to report its connection's in-place reconnect", func() (bool, bool) {
		event := pull.ConnectionEvent()
		return event, event
	})
}

// A hand-over of a session whose selection record names another session's live consumer sends that
// consumer nothing: its fence call refuses the consumer (fenceOwns), so no PAUSE goes out, the
// hand-over's RESET is not sent, and the consumer's delivered and ack-floor sequences stay as they
// were. The other session's consumer holds a message awaiting an ack and a waiting pull request,
// which a fence call pauses and a hand-over resets; a record naming it passes the record fence,
// which judges only the session prefix every session shares. The refusal is the session's key
// refusal in SelectionHealth, as every other fresh-mode refusal of a record is (freshAnswer), until
// a fence call of the session finds its record naming its own consumer again.
//
// The control is the code of c18c3488, whose fence call read the consumer the record names with no
// owner check: it pauses that consumer, and the hand-over resets it. The control of the health read
// is fenceOwns returning OwnsFamily's refusal as it is: SelectionHealth answers nil.
func TestAHandOverWhoseRecordNamesAnotherSessionsConsumerSendsItNothing(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	consumers.ackWait = pastTheDeadline(t)
	ctx := testwait.Context(t)
	const victim, tampered = "ses_fence_victim", "ses_fence_tampered"
	victimAgent := contracts.LegacyAgentSubject(victim)
	other, err := consumers.Ensure(ctx, victim, []string{victimAgent}, 0)
	if err != nil {
		t.Fatal(err)
	}
	own, err := consumers.Ensure(ctx, tampered, []string{contracts.LegacyAgentSubject(tampered)}, 0)
	if err != nil {
		t.Fatal(err)
	}
	old := sendOldRequest(t, testnats.URL(t), other.Name, consumers.pullExpires)
	publishStored(t, owner, victimAgent, "held by the other session's pull")
	testwait.Receive(t, "the other session's pull to be sent the stored message", old.got)
	before := testwait.Until(t, "the other session's consumer to report a message awaiting its ack and a waiting pull request", func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumers.info(ctx, other.Name)
		return info, err == nil && info.NumAckPending == 1 && info.NumWaiting == 1
	})

	record, revision, err := store.Read(ctx, tampered)
	if err != nil {
		t.Fatal(err)
	}
	record.Current = other.Name
	if _, err := store.Write(ctx, tampered, record, revision); err != nil {
		t.Fatalf("write %s's record naming %s's consumer %s: %v", tampered, victim, other.Name, err)
	}
	observer := testnats.Connect(t, testnats.URL(t))
	sent := make(chan *nats.Msg, 16)
	for _, op := range []string{"PAUSE", "RESET"} {
		if _, err := observer.ChanSubscribe(consumerAPI(op, other.Name), sent); err != nil {
			t.Fatal(err)
		}
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}

	fence, fenceErr := consumers.Fence(ctx, tampered, nil, false, unbounded)
	reset, resetErr := consumers.ResetHandedOver(ctx, fence)
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 0 || reset {
		var subjects []string
		for len(sent) > 0 {
			subjects = append(subjects, (<-sent).Subject)
		}
		t.Fatalf("the hand-over of %s sent %v to %s's consumer %s (RESET sent: %t); want nothing sent to it", tampered, subjects, victim, other.Name, reset)
	}
	if !errors.Is(fenceErr, consumernames.ErrMalformedRecord) || resetErr != nil {
		t.Fatalf("the fence call of %s answered %v and its RESET %v; want the fence refusing %s's consumer and no RESET", tampered, fenceErr, resetErr, victim)
	}
	after, err := consumers.info(ctx, other.Name)
	if err != nil || after.Paused || after.Delivered.Stream != before.Delivered.Stream || after.AckFloor.Stream != before.AckFloor.Stream {
		t.Fatalf("%s's consumer after the hand-over of %s: %+v, %v; want it unpaused at delivered %d and ack floor %d", victim, tampered, after, err, before.Delivered.Stream, before.AckFloor.Stream)
	}
	if health := consumers.SelectionHealth(ctx); !errors.Is(health, consumernames.ErrMalformedRecord) || !strings.Contains(health.Error(), tampered) {
		t.Fatalf("SelectionHealth after the fence of %s refused %s's consumer = %v; want the refusal of %s's key", tampered, victim, health, tampered)
	}

	record, revision, err = store.Read(ctx, tampered)
	if err != nil {
		t.Fatal(err)
	}
	record.Current = own.Name
	if _, err := store.Write(ctx, tampered, record, revision); err != nil {
		t.Fatalf("write %s's record naming its own consumer %s again: %v", tampered, own.Name, err)
	}
	if _, err := consumers.Fence(ctx, tampered, nil, false, unbounded); err != nil {
		t.Fatalf("the fence call of %s once its record names its own consumer %s: %v", tampered, own.Name, err)
	}
	if health := consumers.SelectionHealth(ctx); health != nil {
		t.Fatalf("SelectionHealth after a fence call of %s on its own consumer = %v; want nil", tampered, health)
	}
}
