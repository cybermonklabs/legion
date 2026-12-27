//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func init() {
	refusalRows = append(refusalRows, fenceRefusalRows...)
}

// fenceHistories is the verified transition histories of the latch rows' replicas, which each run's
// prepare sets before the registration it moves.
var fenceHistories = catchuptest.NewHistories()

// fenceClock is the clock of the collector row's replica, which each run's prepare sets back to now.
var fenceClock collectionClock

func latchHistories(c *catchup.Config) { c.ProfileHistory = fenceHistories }

func fenceClockNow(c *catchup.Config) { catchup.SetClock(c, fenceClock.now) }

// restoreEveryStep has step 2 store again each text and part it relies on, whatever its age.
func restoreEveryStep(c *catchup.Config) { catchup.SetTextRestoreAge(c, time.Nanosecond) }

// putAt stores value on subject of envoy_context_records' stream as another writer's write that
// expects the subject's last sequence to be expected, and answers its sequence.
func putAt(ctx context.Context, r *rig, subject string, value []byte, expected uint64) (uint64, error) {
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, catchuptest.ContextRecordsStream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(expected, 10))
	ack, err := r.js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: header, Data: value})
	if err != nil {
		return 0, fmt.Errorf("store %s at %d: %w", subject, expected, err)
	}
	return ack.Sequence, nil
}

// rewriteAt is another writer's write of a key's own bytes again, conditional on the revision the
// refused write expected, so the key's revision moves and its value stays.
func rewriteAt(r *rig) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if err != nil {
			return 0, err
		}
		if msg.Sequence != expected {
			return 0, fmt.Errorf("%s is at %d, not at the %d the refused write expects", subject, msg.Sequence, expected)
		}
		return putAt(ctx, r, subject, msg.Data, expected)
	}
}

// storeSlotRecord is another writer's slot record listing entries, stored on the refused write's
// subject at the sequence it expected.
func storeSlotRecord(r *rig, entries ...listenerwire.CatchupSlot) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupSlotRecord{Slots: append([]listenerwire.CatchupSlot{}, entries...)})
		if err != nil {
			return 0, err
		}
		return putAt(ctx, r, subject, body, expected)
	}
}

// callsOf is each conditional write of one of kinds on subject that the replica told the seam
// after the event after, in order.
func callsOf(seam *refusalSeam, subject string, after int, kinds ...string) []conditionalCall {
	seam.mu.Lock()
	defer seam.mu.Unlock()
	var calls []conditionalCall
	for _, call := range seam.calls {
		if slices.Contains(kinds, call.kind) && call.subject == subject && call.at > after {
			calls = append(calls, call)
		}
	}
	return calls
}

// changedSeq is the sequence of the write the run stored on the subject before the refusal.
func changedSeq(seam *refusalSeam) uint64 {
	seam.mu.Lock()
	defer seam.mu.Unlock()
	return seam.changed
}

// requireSentAt fails t unless the replica, after the refused write, wrote the refused write's
// subject as kind conditional on expected.
func requireSentAt(t *testing.T, seam *refusalSeam, refused conditionalCall, kind string, expected uint64) {
	t.Helper()
	calls := callsOf(seam, refused.subject, refused.at, kind)
	if !slices.ContainsFunc(calls, func(call conditionalCall) bool { return call.expected == expected }) {
		t.Errorf("after the refused %s write of %s at %d the replica wrote it %+v as %s, want a write at %d after it read again", refused.kind, refused.subject, refused.expected, calls, kind, expected)
	}
}

// requireGuardReadAgain fails t unless the guard of the refused expect-empty write listed its
// subject once more after the refusal: once before each guarded write of it, and once after the one
// refused.
func requireGuardReadAgain(t *testing.T, seam *refusalSeam, refused conditionalCall) {
	t.Helper()
	reads, guarded := seam.guard.readsOf(refused.kind, refused.subject)
	listings := 0
	for _, read := range reads {
		if strings.HasPrefix(read.api, "$JS.API.STREAM.INFO.") {
			listings++
		}
	}
	if listings != guarded+1 {
		t.Errorf("the guard listed %s %d times over its %d guarded %s writes, one of them refused; want %d, once before each and once after the refusal", refused.subject, listings, guarded, refused.kind, guarded+1)
	}
}

// requireNoneSentAt fails t where the replica, after the refused write, wrote its subject again as
// its kind conditional on the revision the refused write expected.
func requireNoneSentAt(t *testing.T, seam *refusalSeam, refused conditionalCall) {
	t.Helper()
	calls := callsOf(seam, refused.subject, refused.at, refused.kind)
	if slices.ContainsFunc(calls, func(call conditionalCall) bool { return call.expected == refused.expected }) {
		t.Errorf("after the refused %s write of %s at %d, over a subject another writer moved, the replica sent it again at %d: %+v", refused.kind, refused.subject, refused.expected, refused.expected, calls)
	}
}

// requireClassifiedAt fails t unless the replica classified c's head at revision after the event
// after.
func requireClassifiedAt(t *testing.T, seam *refusalSeam, c *contextClient, revision uint64, after int) {
	t.Helper()
	seam.mu.Lock()
	defer seam.mu.Unlock()
	if !slices.ContainsFunc(seam.classified, func(got refusalClassified) bool {
		return got.sid == c.sid && got.cid == c.ctx && got.revision == revision && got.at > after
	}) {
		t.Errorf("after the refusal the replica classified %+v, want the head of %s classified again at %d", seam.classified, c.ctx, revision)
	}
}

// unavailableReply fails t unless answer is the unavailable refusal with its retry interval.
func unavailableReply(t *testing.T, what string, answer registrationReply) {
	t.Helper()
	if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want unavailable with retry_after_ms %d", what, raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
}

// changeShapeCheck is the check of a context's change refused at one of its writes, a text store or
// its commit: over the subject unchanged the write is sent again on the same expectation, and over
// the subject another writer moved before the refusal the stale write is sent no more; settled
// then checks the answer, which over the moved head is the one the next attempt's read of it gives.
func changeShapeCheck(settled func(t *testing.T, run refusalRun)) func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
	return func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
		t.Helper()
		if run.changed {
			requireNoneSentAt(t, seam, refused)
		} else {
			requireSentAt(t, seam, refused, refused.kind, refused.expected)
		}
		settled(t, run)
	}
}

// commitExpected is the head revision the commit of change in c's context expected: its first
// record's, since a confirmation or a witness record after it expects the commit's own revision.
func commitExpected(t *testing.T, c *contextClient, change string) uint64 {
	t.Helper()
	for _, record := range c.records() {
		if record.record.Change.ID == change {
			return record.record.ExpectedRevision
		}
	}
	t.Fatalf("the subject %s holds no record of %s", c.contextSubject(), change)
	return 0
}

// partSubjects is the subject of each authority part of c's scope.
func partSubjects(t *testing.T, c *contextClient) []string {
	t.Helper()
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	subjects := make([]string, len(parts))
	for n := range parts {
		if subjects[n], err = native.ContextAuthorityKeySubject(c.sid, c.ctx, uint64(n)); err != nil {
			t.Fatal(err)
		}
	}
	return subjects
}

// requireParts fails t unless each authority part of c's scope holds a value.
func requireParts(t *testing.T, r *rig, c *contextClient) {
	t.Helper()
	for _, subject := range partSubjects(t, c) {
		if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, subject, 0); !held {
			t.Errorf("the authority part %s holds %+v, want its value", subject, msg)
		}
	}
}

// textSubject is the subject of the text of topic in c's context.
func textSubject(t *testing.T, c *contextClient, topic string) string {
	t.Helper()
	digest, err := native.TopicDigest(topic)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.ContextTopicKey(c.sid, c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	return "$KV." + native.ContextRecordsBucket + "." + key
}

// fencedFollow readies a follow of topic by a registered context: its step 1 stores the topic's text
// and index keys in one batch fenced on the head, which the seam refuses, and another writer marks
// the head lost before the refusal in the changed run.
func fencedFollow(topic string) func(t *testing.T, r *rig, start func() *replica) refusalCase {
	return func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		change := newChangeID()
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: lostMark(r, catchuptest.HeadKey(t, c.sid, c.ctx)),
			act:    func(t *testing.T) { result, refusal = c.followAs(change, topic) },
			check: changeShapeCheck(func(t *testing.T, run refusalRun) {
				if run.changed {
					contextRefusedAs(t, "the follow over the head marked lost", native.ContextRefusalUnknown, result, refusal)
					return
				}
				stored(t, "the follow", result, refusal)
				if !following(t, c, topic) {
					t.Errorf("once the follow of %s was answered stored the head of %s does not follow it", topic, c.ctx)
				}
				if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, textSubject(t, c, topic), 0); !held {
					t.Errorf("once the follow of %s was answered stored its text holds %+v, want the text", topic, msg)
				}
			}),
		}
	}
}

// partRegistration readies a registration of beta by a context registered on alpha, which stores
// its authority parts again: with purged, after they were purged, so step 1 stores them fenced on
// the head; without, step 2 stores them again, each older than the replica's text restore age.
// Another writer marks the head lost before the refusal in the changed run.
func partRegistration(purged bool) func(t *testing.T, r *rig, start func() *replica) refusalCase {
	return func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		if purged {
			for _, subject := range partSubjects(t, c) {
				purgeSubject(t, r, catchuptest.ContextRecordsStream, subject)
			}
		}
		request := c.registerRequest(betaTopic)
		var answer registrationReply
		return refusalCase{
			change: lostMark(r, catchuptest.HeadKey(t, c.sid, c.ctx)),
			act:    func(t *testing.T) { answer = c.registerWith(request) },
			check: changeShapeCheck(func(t *testing.T, run refusalRun) {
				if run.changed {
					challengedUnknown(t, "the registration over the head marked lost", answer)
					return
				}
				result := admitted(t, "the registration", answer)
				if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != result.Commit.Change || !following(t, c, betaTopic) {
					raw, _ := json.Marshal(h)
					t.Errorf("once the registration %s was admitted the head of %s holds %s, want it, following %s", result.Commit.Change, c.ctx, raw, betaTopic)
				}
				requireParts(t, r, c)
			}),
		}
	}
}

// exhaustedCheck is the check of a change whose every send of its refused write was refused: it is
// answered unavailable only once its request_time is spent, and sends no write of that kind past it.
func exhaustedCheck(what string, began, answered *time.Time, unavailable func(t *testing.T)) func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
	return func(t *testing.T, _ refusalRun, refused conditionalCall, seam *refusalSeam) {
		t.Helper()
		unavailable(t)
		if took := answered.Sub(*began); took < shortRequestTime {
			t.Fatalf("%s was answered unavailable after %s, before its request_time of %s was spent", what, took, shortRequestTime)
		}
		seam.mu.Lock()
		defer seam.mu.Unlock()
		for _, call := range seam.calls {
			if call.kind == refused.kind && call.sent.After(began.Add(shortRequestTime+250*time.Millisecond)) {
				t.Errorf("%s sent its %s write at %s, past its request_time of %s from %s", what, refused.kind, call.sent, shortRequestTime, *began)
			}
		}
	}
}

// slotRegistration readies the registration of a context of rigSession that is not yet registered,
// whose commit carries the session's slot record in its batch: where first is not nil, after first
// registered, so the slot record is written conditional on its revision; where latch, under an
// open transfer of the session, so the batch carries the activation latch.
type slotRegistration struct {
	r        *rig
	c, first *contextClient
	latch    bool
	gate     *gate
	key      native.Transfer
	answer   registrationReply
}

func newSlotRegistration(t *testing.T, r *rig, start func() *replica, slotted, latch bool) *slotRegistration {
	t.Helper()
	fenceHistories.Set(rigSession, emptyHistory(catchup.ProfileNative))
	start()
	s := &slotRegistration{r: r, c: r.contextOf(1, rigSession, 0), latch: latch}
	if slotted {
		s.first = r.contextOf(1, rigSession, 1)
		s.first.registered(betaTopic)
	}
	if latch {
		transferID := id.New()
		fenceHistories.Set(rigSession, moved(t, transferID))
		s.gate = &gate{t: t, r: r, sid: rigSession, keyState: native.TransferOpen}
		s.key = s.gate.put(s.gate.key(native.TransferOpen, transferID, ""))
	}
	return s
}

func (s *slotRegistration) act(t *testing.T) {
	s.answer, _ = s.c.admit(s.c.registerRequest(betaTopic))
}

// admitted fails t unless the registration was admitted, as the activation of the open transfer
// where it runs under one, with its commit in the head and the slot record listing want and the
// registration's own entry, and the latch where it activated.
func (s *slotRegistration) admitted(t *testing.T, want ...listenerwire.CatchupSlot) {
	t.Helper()
	var result listenerwire.CatchupRegisterResult
	if s.latch {
		s.gate.t = t
		result = s.gate.activation(s.c, s.answer, s.key)
		latchIs(t, s.r, "the activation", rigSession, &listenerwire.CatchupSlotLatch{Transfer: s.key.TransferID, Place: moved(t, s.key.TransferID).NewestMove.Place})
	} else {
		result = admitted(t, "the registration", s.answer)
	}
	if h := s.r.writer.Head(s.c.sid, s.c.ctx); h.Value == nil || h.Value.Registration.ID != result.Commit.Change {
		raw, _ := json.Marshal(h)
		t.Fatalf("once the registration %s was admitted the head of %s holds %s, want its commit", result.Commit.Change, s.c.ctx, raw)
	}
	if s.first != nil {
		want = append(want, listenerwire.CatchupSlot{Context: s.first.ctx, Change: s.r.writer.Head(s.first.sid, s.first.ctx).Value.Registration.ID})
	}
	want = append(want, listenerwire.CatchupSlot{Context: s.c.ctx, Change: result.Commit.Change})
	slots, revision := slotRecord(t, s.r, rigSession)
	sortSlots := func(entries []listenerwire.CatchupSlot) []listenerwire.CatchupSlot {
		return slices.SortedFunc(slices.Values(entries), func(a, b listenerwire.CatchupSlot) int { return strings.Compare(a.Context, b.Context) })
	}
	if !slices.Equal(sortSlots(slots.Slots), sortSlots(want)) {
		t.Errorf("the slot record at %d lists %+v, want %+v", revision, slots.Slots, want)
	}
}

// nothingCommitted fails t unless the registration was answered unavailable and wrote no slot
// record and no commit.
func (s *slotRegistration) nothingCommitted(t *testing.T, what string) {
	t.Helper()
	unavailableReply(t, what, s.answer)
	if h := s.r.writer.Head(s.c.sid, s.c.ctx); h.Value != nil {
		raw, _ := json.Marshal(h)
		t.Errorf("%s left the head of %s holding %s, want no commit", what, s.c.ctx, raw)
	}
	if slots, revision := slotRecord(t, s.r, rigSession); revision != 0 {
		t.Errorf("%s left the slot record %+v at %d, want none", what, slots, revision)
	}
}

// slotFirstCase is the expect-empty row of the session's first slot record in a registration's
// batch, with the activation latch where latch: another writer's first slot record lists another
// context, and the replica's own earlier one its own context, each found by the guard's read again
// after the refusal.
func slotFirstCase(latch bool) func(t *testing.T, r *rig, start func() *replica) refusalCase {
	return func(t *testing.T, r *rig, start func() *replica) refusalCase {
		s := newSlotRegistration(t, r, start, false, latch)
		other := listenerwire.CatchupSlot{Context: contextIDOf(t, rigSession, 5), Change: newChangeID()}
		return refusalCase{
			change: storeSlotRecord(r, other),
			own:    storeSlotRecord(r, listenerwire.CatchupSlot{Context: s.c.ctx, Change: newChangeID()}),
			act:    s.act,
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				switch {
				case run.unready:
					s.nothingCommitted(t, "the registration whose first slot record the guard found unreadable")
					return
				case run.shape == refusedAtZero:
					s.nothingCommitted(t, "the registration whose first slot record was refused at 0")
					return
				case run.changed:
					s.admitted(t, other)
					requireSentAt(t, seam, refused, "slot-write", changedSeq(seam))
				case run.own:
					s.admitted(t)
					requireSentAt(t, seam, refused, "slot-write", changedSeq(seam))
				default:
					s.admitted(t)
					requireSentAt(t, seam, refused, "slot-first", 0)
				}
				requireGuardReadAgain(t, seam, refused)
			},
		}
	}
}

// slotWriteCase is the row of a registration's batch whose slot record is conditional on its
// revision, the activation latch in it where latch: another writer's write of the slot record moves
// its revision before the refusal in the changed run.
func slotWriteCase(latch bool) func(t *testing.T, r *rig, start func() *replica) refusalCase {
	return func(t *testing.T, r *rig, start func() *replica) refusalCase {
		s := newSlotRegistration(t, r, start, true, latch)
		return refusalCase{
			change: rewriteAt(r),
			act:    s.act,
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				s.admitted(t)
				if !run.changed {
					requireSentAt(t, seam, refused, refused.kind, refused.expected)
					return
				}
				requireNoneSentAt(t, seam, refused)
				requireSentAt(t, seam, refused, refused.kind, changedSeq(seam))
				requireClassifiedAt(t, seam, s.c, commitExpected(t, s.c, s.r.writer.Head(s.c.sid, s.c.ctx).Value.Registration.ID), refused.at)
			},
		}
	}
}

// dispatchFor is Dispatch's case on a rig its row made with dispatchIdentity, over replica a.
func dispatchFor(t *testing.T, r *rig, a *replica) *dispatchCase {
	t.Helper()
	return &dispatchCase{t: t, r: r, a: a, dispatch: r.cluster.Connect(t, 2, r.cluster.Dispatch(t, dispatchIdentity))}
}

const refusalRateSlots = 72

// refusalSlotSteps is the replica's slot clock stepped a second at a time: for each step, the
// clock's reading, the wall time the step ended at and the rate slots the replica covered then.
type refusalSlotSteps struct {
	at      []time.Duration
	ended   []time.Time
	covered [][]bool
}

// stepSlots steps a's slot clock a second at a time until a covers every rate slot or bound passes
// on it.
func (s *refusalSlotSteps) stepSlots(t *testing.T, a *replica, bound time.Duration) {
	t.Helper()
	until := a.slotRun.Now() + bound
	for a.slotRun.Now() < until {
		a.slotRun.Step(t, time.Second)
		covered := make([]bool, refusalRateSlots)
		all := true
		for i := range covered {
			covered[i] = catchup.SlotCoverForTest(a.service, i)
			all = all && covered[i]
		}
		s.at, s.ended, s.covered = append(s.at, a.slotRun.Now()), append(s.ended, time.Now()), append(s.covered, covered)
		if all {
			return
		}
	}
}

// stepOf is the first step that ended after at, the step a write sent at at went in.
func (s *refusalSlotSteps) stepOf(at time.Time) int {
	for step, ended := range s.ended {
		if ended.After(at) {
			return step
		}
	}
	return len(s.ended)
}

// slotOf is the rate slot whose key subject is subject.
func slotOf(t *testing.T, subject string) int {
	t.Helper()
	digits, ok := strings.CutPrefix(subject, "$KV."+native.ContextRecordsBucket+".q.")
	slot, err := strconv.Atoi(digits)
	if !ok || err != nil {
		t.Fatalf("%s is no rate slot's key", subject)
	}
	return slot
}

// requireSlotWait fails t unless the replica, after the refused write of a rate slot, covered that
// slot at no step before its next take or renewal of it, sent at least wait on its slot clock after
// the refusal, and covered the slot again by the last step; it answers that next write.
func requireSlotWait(t *testing.T, steps *refusalSlotSteps, seam *refusalSeam, refused conditionalCall, wait time.Duration) conditionalCall {
	t.Helper()
	slot := slotOf(t, refused.subject)
	from := steps.stepOf(refused.sent)
	writes := callsOf(seam, refused.subject, refused.at, "slot-take", "slot-renewal")
	until := len(steps.covered)
	if len(writes) > 0 {
		until = steps.stepOf(writes[0].sent)
	}
	for step := from; step < until && step < len(steps.covered); step++ {
		if steps.covered[step][slot] {
			t.Fatalf("the replica covered slot %d at %s on its slot clock, after its refused %s write and before any take or renewal of its own of it", slot, steps.at[step], refused.kind)
		}
	}
	if len(writes) == 0 {
		t.Fatalf("after the refused %s write of slot %d the replica took or renewed it no more by %s on its slot clock", refused.kind, slot, steps.at[len(steps.at)-1])
	}
	next := writes[0]
	if from > 0 && until < len(steps.at) && steps.at[until]-steps.at[from-1] < wait {
		t.Errorf("the replica wrote slot %d as %s %s on its slot clock after its refused %s write, want at least %s", slot, next.kind, steps.at[until]-steps.at[from-1], refused.kind, wait)
	}
	if last := steps.covered[len(steps.covered)-1]; !last[slot] {
		t.Errorf("by %s on its slot clock the replica covers no slot %d again after its refused %s write", steps.at[len(steps.at)-1], slot, refused.kind)
	}
	return next
}

// requireNextWrite fails t unless next, a write of a rate slot, is of kind want conditional on
// expected.
func requireNextWrite(t *testing.T, next conditionalCall, want string, expected uint64) {
	t.Helper()
	if next.kind != want || next.expected != expected {
		t.Errorf("the replica next wrote %s as %s at %d, want %s at %d", next.subject, next.kind, next.expected, want, expected)
	}
}

// slotTakeWait is the wait between a take round's two reads, and from a found slot's read to its
// write (R3).
const slotTakeWait = 20 * time.Second

// slotRefusalCase is the row of a rate slot's take or renewal: where taken, every slot holds a value
// of a replica that stopped before the replica starts, so it takes each slot; another replica's
// value on the slot moves its revision before the refusal in the changed run.
func slotRefusalCase(taken bool) func(t *testing.T, r *rig, start func() *replica) refusalCase {
	return func(t *testing.T, r *rig, start func() *replica) refusalCase {
		if taken {
			for slot := range refusalRateSlots {
				if _, err := r.js.Publish(testnats.Context(t), fmt.Sprintf("$KV.%s.q.%d", native.ContextRecordsBucket, slot), []byte("stopped-instance")); err != nil {
					t.Fatal(err)
				}
			}
		}
		a := start()
		steps := &refusalSlotSteps{}
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return putAt(ctx, r, subject, []byte("another-instance"), expected)
			},
			act: func(t *testing.T) { steps.stepSlots(t, a, 2*time.Minute) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				expected := refused.expected
				if run.changed {
					expected = changedSeq(seam)
				}
				requireNextWrite(t, requireSlotWait(t, steps, seam, refused, slotTakeWait), "slot-take", expected)
			},
		}
	}
}

var fenceRefusalRows = []refusalRow{
	{kind: "creation", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		creation := encode(t, listenerwire.CatchupContextCreation{Create: true})
		found := func(ctx context.Context, subject string, expected uint64) (uint64, error) {
			return putAt(ctx, r, subject, creation, expected)
		}
		var answer registrationReply
		return refusalCase{
			change: found,
			own:    found,
			act:    func(t *testing.T) { answer, _ = c.admit(c.registerRequest("notifications.test.refusal.creation")) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				again := callsOf(seam, refused.subject, refused.at, "creation")
				switch {
				case run.unready || run.shape == refusedAtZero:
					unavailableReply(t, "the registration whose creation record was refused", answer)
					if h := r.writer.Head(c.sid, c.ctx); h.Revision != 0 {
						t.Errorf("the refused registration left the head key of %s at %d, want nothing", c.ctx, h.Revision)
					}
					if len(again) != 0 {
						t.Errorf("the registration answered unavailable wrote its creation record again: %+v", again)
					}
					return
				case run.changed || run.own:
					if len(again) != 0 {
						t.Errorf("the registration wrote a creation record %+v over the one its re-read found at %d", again, changedSeq(seam))
					}
					requireClassifiedAt(t, seam, c, changedSeq(seam), refused.at)
				default:
					requireSentAt(t, seam, refused, "creation", 0)
				}
				result := admitted(t, "the registration", answer)
				if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != result.Commit.Change {
					raw, _ := json.Marshal(h)
					t.Fatalf("once the registration %s was admitted the head of %s holds %s, want its commit", result.Commit.Change, c.ctx, raw)
				}
				if expected := commitExpected(t, c, result.Commit.Change); (run.changed || run.own) && expected != changedSeq(seam) {
					t.Errorf("the registration committed on the head at %d, want the creation record its re-read found at %d", expected, changedSeq(seam))
				}
			},
		}
	}},
	{kind: "read-fence", family: familySubjectKey, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		head, fence := catchuptest.HeadKey(t, c.sid, c.ctx), fenceSubject(t, c.sid)
		creation := encode(t, listenerwire.CatchupContextCreation{Create: true})
		before := streamLast(t, r, catchuptest.ContextRecordsStream)
		var answer listenerwire.CatchupTailAnswer
		return refusalCase{
			guarded: head,
			change: func(ctx context.Context, _ string, _ uint64) (uint64, error) {
				return putAt(ctx, r, head, creation, 0)
			},
			own: func(ctx context.Context, subject string, _ uint64) (uint64, error) {
				return putAt(ctx, r, subject, nil, 0)
			},
			act: func(t *testing.T) { answer = c.tailCheck() },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				switch {
				case run.unready || run.shape == refusedAtZero:
					tailUnavailable(t, "the tail check whose read fence was refused", answer)
					if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, fence, before); held {
						t.Errorf("the tail check answered unavailable with its read fence stored at %d", msg.Sequence)
					}
					if again := callsOf(seam, refused.subject, refused.at, "read-fence", "read-fence-above"); len(again) != 0 {
						t.Errorf("the tail check answered unavailable after it fenced again: %+v", again)
					}
				case run.changed:
					found := changedSeq(seam)
					requireClassifiedAt(t, seam, c, found, refused.at)
					if again := callsOf(seam, refused.subject, refused.at, "read-fence"); len(again) != 0 {
						t.Errorf("the tail check fenced again at 0 %+v over the creation record its re-read found", again)
					}
					if answer.Challenge == nil {
						// The tail check proves a head's landing by reads alone, so a creation record
						// that has not landed yet answers unavailable; once it lands, the head found
						// is fenced above 0.
						tailUnavailable(t, "the tail check over another writer's creation record", answer)
						r.writer.Landed(c.sid, c.ctx, found)
						answer = c.tailCheck()
					}
					if got := tailChallenge(t, "the tail check over another writer's creation record", native.ContextRefusalUnknown, answer); got.Challenge.Revision != found {
						t.Errorf("the tail check's challenge binds the head at %d, want the creation record found at %d", got.Challenge.Revision, found)
					}
					requireSentAt(t, seam, refused, "read-fence-above", found)
					if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, fence, found); !held {
						t.Errorf("the tail check answered unknown with its fence holding %+v, want a fence over the head found", msg)
					}
				default:
					if got := tailChallenge(t, "the tail check", native.ContextRefusalUnknown, answer); got.Challenge.Revision != 0 {
						t.Errorf("the tail check's challenge binds the head at %d, want no head", got.Challenge.Revision)
					}
					requireClassifiedAt(t, seam, c, 0, refused.at)
					requireSentAt(t, seam, refused, "read-fence", 0)
					if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, fence, max(before, changedSeq(seam))); !held {
						t.Errorf("the tail check answered unknown with its fence holding %+v, want its own fence stored after the refusal", msg)
					}
				}
			},
		}
	}},
	{kind: "staged-part", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
		if err != nil {
			t.Fatal(err)
		}
		others, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, contextProjects(3))
		if err != nil {
			t.Fatal(err)
		}
		change := newChangeID()
		subject, err := native.ContextStagedKeySubject(c.sid, c.ctx, change, 0)
		if err != nil {
			t.Fatal(err)
		}
		var reply []byte
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return putAt(ctx, r, subject, others[0], expected)
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return putAt(ctx, r, subject, parts[0], expected)
			},
			act: func(t *testing.T) {
				body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
				if err != nil {
					t.Fatal(err)
				}
				msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbRegister), body)
				if err != nil {
					t.Fatal(err)
				}
				reply = msg.Data
			},
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				again := callsOf(seam, refused.subject, refused.at, "staged-part")
				held, holds := storedAfter(t, r, catchuptest.ContextRecordsStream, subject, 0)
				if run.unready || run.shape == refusedAtZero {
					if refusal, err := native.DecodeContextRefusal(reply); err != nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
						t.Fatalf("the part request whose staged part was refused was answered %q, want unavailable with retry_after_ms %d", reply, listenerwire.CatchupUnavailableRetryAfterMs)
					}
					if holds || len(again) != 0 {
						t.Errorf("the part request answered unavailable left %s holding %+v and wrote it again %+v, want nothing", subject, held, again)
					}
					return
				}
				if answer, err := native.DecodeContextPartAnswer(reply); err != nil || answer.Stored != 1 {
					t.Fatalf("the part request was answered %q (%v), want its part stored", reply, err)
				}
				want := parts[0]
				switch {
				case run.changed || run.own:
					if len(again) != 0 {
						t.Errorf("the part request wrote its staged part again %+v over the value its re-read found", again)
					}
					if run.changed {
						want = others[0]
					}
				default:
					requireSentAt(t, seam, refused, "staged-part", 0)
				}
				if !holds || string(held.Data) != string(want) {
					t.Errorf("the staged part %s holds %+v, want %q", subject, held, want)
				}
			},
		}
	}},
	{kind: "slot-first", family: familyStore, rig: rigConfig{dispatchIdentities: []string{dispatchIdentity}}, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		d := dispatchFor(t, r, start())
		other := listenerwire.CatchupSlot{Context: contextIDOf(t, rigSession, 5), Change: newChangeID()}
		request := removal(rigSession, newChangeID(), alphaTopic)
		var answer listenerwire.CatchupDispatchUnfollowAnswer
		return refusalCase{
			change: storeSlotRecord(r, other),
			own:    storeSlotRecord(r),
			act:    func(t *testing.T) { answer = d.remove(request) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				slots, revision := slotRecord(t, r, rigSession)
				switch {
				case run.unready || run.shape == refusedAtZero:
					refusedRemoval(t, "the removal whose validation of an empty slot record was refused", request.RequestID, answer, listenerwire.CatchupRefusalUnavailable)
					if revision != 0 {
						t.Errorf("the removal answered unavailable left the slot record %+v at %d, want none", slots, revision)
					}
					if again := callsOf(seam, refused.subject, refused.at, "slot-first", "validation-write"); len(again) != 0 {
						t.Errorf("the removal answered unavailable wrote the slot record again: %+v", again)
					}
					return
				case run.changed || run.own:
					requireSentAt(t, seam, refused, "validation-write", changedSeq(seam))
				default:
					requireSentAt(t, seam, refused, "slot-first", 0)
				}
				removedFrom(t, "the removal of a session with no slot record", request, answer, 0, 0)
				want := []listenerwire.CatchupSlot{}
				if run.changed {
					want = append(want, other)
				}
				if revision == 0 || !slices.Equal(slots.Slots, want) {
					t.Errorf("the removal left the slot record %+v at %d, want %+v", slots, revision, want)
				}
			},
		}
	}},
	{kind: "slot-first", name: "slot-first-registration", family: familyBatch, configure: latchHistories, prepare: slotFirstCase(false)},
	{kind: "slot-first", name: "slot-first-latch", family: familyBatch, configure: latchHistories, prepare: slotFirstCase(true)},
	{kind: "slot-write", family: familyBatch, configure: latchHistories, prepare: slotWriteCase(false)},
	{kind: "slot-write", name: "slot-write-latch", family: familyBatch, configure: latchHistories, prepare: slotWriteCase(true)},
	{kind: "slot-write", name: "slot-write-collector", family: familyStore, configure: fenceClockNow, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		fenceClock.offset.Store(0)
		a := start()
		c, _ := collectableRetirement(t, r)
		kept := r.contextOf(1, rigSession, 1)
		kept.registered(betaTopic)
		fenceClock.advance(73 * time.Hour)
		return refusalCase{
			change: rewriteAt(r),
			act:    func(t *testing.T) { collectionPass(t, passCollector(a)) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if h := r.writer.Head(c.sid, c.ctx); h.Marker {
					t.Errorf("the pass whose removal of %s's slot entry was refused deleted its head at %d, want the context left to the next pass", c.ctx, h.Revision)
				}
				if again := callsOf(seam, refused.subject, refused.at, "slot-write"); len(again) != 0 {
					t.Errorf("the pass wrote the slot record again %+v after its refused removal, want the context left to the next pass", again)
				}
				collectionPass(t, passCollector(a))
				headMarked(t, r, c.ctx)
				listsExactly(t, r, "after the next pass", rigSession, kept)
			},
		}
	}},
	{kind: "validation-write", family: familyStore, rig: rigConfig{dispatchIdentities: []string{dispatchIdentity}}, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		d := dispatchFor(t, r, start())
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		request := removal(rigSession, newChangeID(), alphaTopic)
		var answer listenerwire.CatchupDispatchUnfollowAnswer
		return refusalCase{
			change: rewriteAt(r),
			act:    func(t *testing.T) { answer = d.remove(request) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				removedFrom(t, "the removal whose validation was refused", request, answer, 1,
					unfollowedBy(t, c, derivedOf(t, request.Change, c), []string{alphaTopic}, nil))
				if !run.changed {
					requireSentAt(t, seam, refused, "validation-write", refused.expected)
					return
				}
				requireNoneSentAt(t, seam, refused)
				requireSentAt(t, seam, refused, "validation-write", changedSeq(seam))
			},
		}
	}},
	{kind: "fenced-text", family: familyBatch, prepare: fencedFollow("notifications.test.refusal.text")},
	{kind: "fenced-index-key", family: familyBatch, prepare: fencedFollow("notifications.test.refusal.index")},
	{kind: "fenced-part", family: familySubjectKey, prepare: partRegistration(true)},
	{kind: "fenced-part", name: "fenced-part-again", family: familySubjectKey, configure: restoreEveryStep, prepare: partRegistration(false)},
	{kind: "fenced-text", name: "fenced-text-again", family: familySubjectKey, configure: restoreEveryStep, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic, betaTopic)
		change := newChangeID()
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: lostMark(r, catchuptest.HeadKey(t, c.sid, c.ctx)),
			act:    func(t *testing.T) { result, refusal = c.unfollowAs(change, alphaTopic) },
			check: changeShapeCheck(func(t *testing.T, run refusalRun) {
				if run.changed {
					contextRefusedAs(t, "the unfollow over the head marked lost", native.ContextRefusalUnknown, result, refusal)
					return
				}
				stored(t, "the unfollow", result, refusal)
				if following(t, c, alphaTopic) || !following(t, c, betaTopic) {
					t.Errorf("once the unfollow of %s was answered stored the head of %s does not follow %s alone", alphaTopic, c.ctx, betaTopic)
				}
			}),
		}
	}},
	{kind: "fenced-text", name: "fenced-text-exhausted", family: familyBatch, exhausts: true, configure: shortRequestTimes, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		change := newChangeID()
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		var began, answered time.Time
		return refusalCase{
			act: func(t *testing.T) {
				began = time.Now()
				result, refusal = c.followAs(change, "notifications.test.refusal.exhausted")
				answered = time.Now()
			},
			check: exhaustedCheck("the follow whose every text store is refused", &began, &answered, func(t *testing.T) {
				contextRefusedAs(t, "the follow whose every text store is refused", native.ContextRefusalUnavailable, result, refusal)
			}),
		}
	}},
	{kind: "fenced-part", name: "fenced-part-exhausted", family: familySubjectKey, exhausts: true, configure: shortRequestTimes, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		for _, subject := range partSubjects(t, c) {
			purgeSubject(t, r, catchuptest.ContextRecordsStream, subject)
		}
		request := c.registerRequest(betaTopic)
		var answer registrationReply
		var began, answered time.Time
		return refusalCase{
			act: func(t *testing.T) {
				began = time.Now()
				answer = c.registerWith(request)
				answered = time.Now()
			},
			check: exhaustedCheck("the registration whose every authority part store is refused", &began, &answered, func(t *testing.T) {
				unavailableReply(t, "the registration whose every authority part store is refused", answer)
			}),
		}
	}},
	{kind: "head-commit", name: "head-commit-registration", family: familyBatch, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered(alphaTopic)
		request := c.registerRequest(betaTopic)
		var answer registrationReply
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { answer = c.registerWith(request) },
			check: changeShapeCheck(func(t *testing.T, run refusalRun) {
				if run.changed {
					challengedUnknown(t, "the registration over the head marked lost", answer)
					return
				}
				result := admitted(t, "the registration", answer)
				if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ID != result.Commit.Change || h.Value.Lost != "" || !following(t, c, betaTopic) {
					raw, _ := json.Marshal(h)
					t.Fatalf("once the registration %s was admitted the head of %s holds %s, want its commit", result.Commit.Change, c.ctx, raw)
				}
				listsExactly(t, r, "after the registration", rigSession, c)
			}),
		}
	}},
	{kind: "slot-take", family: familyStore, prepare: slotRefusalCase(true)},
	{kind: "slot-renewal", family: familyStore, prepare: slotRefusalCase(false)},
	{kind: "rate-slot", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		steps, instance := &refusalSlotSteps{}, []byte(catchup.SlotInstanceForTest(a.service))
		if len(instance) == 0 {
			t.Fatal("the replica serves no instance its slot values name")
		}
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return putAt(ctx, r, subject, []byte("another-instance"), expected)
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return putAt(ctx, r, subject, instance, expected)
			},
			act: func(t *testing.T) { steps.stepSlots(t, a, 75*time.Second) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				slot := slotOf(t, refused.subject)
				if last := steps.covered[len(steps.covered)-1]; !run.unready && !last[slot] {
					steps.stepSlots(t, a, time.Minute)
				}
				switch {
				case run.changed || run.own:
					requireNextWrite(t, requireSlotWait(t, steps, seam, refused, slotTakeWait), "slot-take", changedSeq(seam))
				case run.unready:
					from := steps.stepOf(refused.sent)
					for step := from; step < len(steps.covered); step++ {
						if steps.covered[step][slot] {
							t.Fatalf("the replica covered slot %d at %s on its slot clock, whose create the guard found unreadable", slot, steps.at[step])
						}
					}
					seam.guard.release()
					more := &refusalSlotSteps{}
					more.stepSlots(t, a, 2*time.Minute)
					if last := more.covered[len(more.covered)-1]; !last[slot] {
						t.Errorf("once the seam answered normally the replica covers no slot %d by %s on its slot clock", slot, more.at[len(more.at)-1])
					}
				default:
					creates := callsOf(seam, refused.subject, refused.at, "rate-slot")
					if len(creates) == 0 || creates[0].expected != 0 {
						t.Fatalf("after its refused create of slot %d the replica created it %+v, want a create through the guard again", slot, creates)
					}
					if next := requireSlotWait(t, steps, seam, refused, slotTakeWait); next.kind != "slot-renewal" {
						t.Errorf("after its create of slot %d again the replica next wrote it as %s at %d, want its renewal", slot, next.kind, next.expected)
					}
				}
			},
		}
	}},
}

// The registration's creation record, an expect-empty write through the guard, takes each refusal
// shape: on 10164 and on 10071 above 0 the registration reads the key again through the guard; a
// creation record found then, another writer's or its own whose answer was lost, is never written
// over, the registration reads the head again and commits on the record found; an unreadable record
// answers unavailable; a key still empty is written again at 0. On 10071 at 0 it answers
// unavailable and stores nothing.
func TestEveryConditionalWriteTakesEachRefusalShapeOnACreationRecord(t *testing.T) {
	runRefusalRows(t, "creation")
}

// The read fence over a head key that answered no message, an expect-empty write of the session's
// fence key guarded on the head subject, takes each refusal shape: on 10164 and on 10071 above 0 the
// tail check reads the head subject again; another writer's creation record found there sends it
// to classify again, so it is never fenced at 0 again, answers unavailable while that record has not
// landed and fences it above 0 once it has; an unreadable head subject answers unavailable,
// never unknown, with no fence stored; a head subject still empty is fenced again. On 10071 at 0
// it answers unavailable with no fence stored.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAReadFenceOverNoHead(t *testing.T) {
	runRefusalRows(t, "read-fence")
}

// A staged part, an expect-empty write of its own key, takes each refusal shape: on 10164 and on
// 10071 above 0 the part request reads the key again; a value found then is left as it is, another
// writer's or its own; an unreadable key answers unavailable with nothing stored; a key still empty
// is written again. On 10071 at 0 it answers unavailable and stores nothing.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAStagedPart(t *testing.T) {
	runRefusalRows(t, "staged-part")
}

// Dispatch's removal of a session with no slot record validates an empty slot record through the
// guard, which takes each refusal shape: a slot record found by the re-read sends the removal to
// read and enumerate again and validate that record on its revision, keeping another writer's
// entries; an unreadable record answers unavailable with nothing stored; a key still empty is
// written again at 0. On 10071 at 0 it answers unavailable and stores nothing.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAnEmptySlotValidation(t *testing.T) {
	runRefusalRows(t, "slot-first")
}

// The session's first slot record in a registration's batch, and in an activation's with the latch,
// takes each refusal shape: a slot record found after the refusal, another writer's or one listing
// the registration's own context, is written again conditional on its revision, so the commit lists
// every entry found and the registration's own; an unreadable record answers unavailable with
// nothing committed; a key still empty is written again at 0. On 10071 at 0 the registration answers
// unavailable and commits nothing.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAFirstSlotRecordInABatch(t *testing.T) {
	runRefusalRows(t, "slot-first-registration")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnAFirstSlotRecordWithTheLatch(t *testing.T) {
	runRefusalRows(t, "slot-first-latch")
}

// acknowledgedFirstSlot is a registration of a context of a session that holds no slot record, with
// the activation latch where latch, ready to commit: a part request stored its creation record, and
// the request acknowledges the challenge that binds it.
func acknowledgedFirstSlot(t *testing.T, r *rig, seam *refusalSeam, latch bool) (*slotRegistration, *replica, listenerwire.CatchupRegisterRequest) {
	t.Helper()
	var a *replica
	s := newSlotRegistration(t, r, func() *replica {
		config := seam.replicaConfig()
		config.configure = latchHistories
		a = r.start("a", 0, config)
		return a
	}, false, latch)
	parts, err := listenerwire.EncodeCatchupAuthorityParts(s.c.sid, s.c.scope, false, s.c.projects)
	if err != nil {
		t.Fatal(err)
	}
	s.c.t = t
	sendContextPart(s.c, listenerwire.CatchupVerbRegister, newChangeID(), native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]})
	request := s.c.registerRequest(betaTopic)
	return s, a, acknowledging(request, challenged(t, "the registration over its creation record", s.c.registerWith(request)).Challenge)
}

// The batch of a session's first slot record, refused with 10071 at 0, ends the request
// unavailable also where the read of the head that follows the refusal fails (R1: "catch-up answers
// its caller `unavailable` with the usual retry, never as done"). A registration, and an activation
// with the latch, acknowledges the creation record a part request stored; its batch draws that
// refusal and the next read of the head an error. It answers unavailable, commits nothing and sends
// the batch no more, though later reads of the head succeed, and the registration sent again commits.
func TestAFirstSlotRecordRefusedAtZeroWhoseHeadReadFailsAnswersUnavailable(t *testing.T) {
	for _, latch := range []bool{false, true} {
		t.Run(fmt.Sprintf("latch %t", latch), func(t *testing.T) {
			seam := &refusalSeam{}
			r := newRig(t, rigConfig{})
			s, a, request := acknowledgedFirstSlot(t, r, seam, latch)
			head := catchuptest.HeadKey(t, s.c.sid, s.c.ctx)
			var failed atomic.Bool
			answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				seam.mu.Lock()
				refused := len(seam.refused) > 0
				seam.mu.Unlock()
				if refused && read.Stream == catchuptest.ContextRecordsStream && read.Subject == head && failed.CompareAndSwap(false, true) {
					return bus.SubjectMessage{}, errors.New("the read of the head after the refusal fails")
				}
				return leader()
			})
			row, run := refusalRow{kind: "slot-first", family: familyBatch}, refusalRun{shape: refusedAtZero}
			seam.arm(row, run, refusalCase{})
			s.answer = s.c.registerWith(request)
			refused := seam.requireRefused(t, row, run)
			if !failed.Load() {
				t.Fatal("the replica read the head no more after the refusal, so no read of it failed")
			}
			s.nothingCommitted(t, "the registration whose first slot record was refused at 0 and whose read of the head failed")
			if again := callsOf(seam, refused.subject, refused.at, "slot-first", "slot-write"); len(again) != 0 {
				t.Errorf("the registration answered unavailable sent its batch again: %+v", again)
			}
			s.answer = s.c.registerWith(retryOf(request))
			s.admitted(t)
		})
	}
}

// A registration whose guard cannot read the session's first slot record sends no batch, so no head
// can have moved under one: it answers unavailable (R1: "a stored but unreadable record answers
// `unavailable`") with nothing committed and no read of the head after the guard's.
func TestAFirstSlotRecordTheGuardCannotReadAnswersUnavailableWithNoReadOfTheHead(t *testing.T) {
	seam := &refusalSeam{}
	r := newRig(t, rigConfig{})
	s, a, request := acknowledgedFirstSlot(t, r, seam, false)
	head := catchuptest.HeadKey(t, s.c.sid, s.c.ctx)
	var guarding atomic.Bool
	var reads atomic.Int64
	answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if guarding.Load() && read.Stream == catchuptest.ContextRecordsStream && read.Subject == head {
			reads.Add(1)
		}
		return leader()
	})
	seam.guard.hold(slotSubject(t, rigSession))
	seam.guard.mu.Lock()
	seam.guard.firstRead = func() { guarding.Store(true) }
	seam.guard.mu.Unlock()
	s.answer = s.c.registerWith(request)
	after := reads.Load()
	if !guarding.Load() {
		t.Fatal("the registration's guard read no slot record")
	}
	s.nothingCommitted(t, "the registration whose first slot record the guard cannot read")
	if after != 0 {
		t.Errorf("the registration read the head %d times after its guard found the slot record unreadable, want none", after)
	}
	seam.guard.release()
	s.answer = s.c.registerWith(retryOf(request))
	s.admitted(t)
}

// A registration's batch whose slot record is conditional on its revision, and an activation's that
// carries the latch in it, takes a refusal, 10164, 10071 above 0 or 10071 at 0, as a refusal: over
// the slot record unchanged the batch is sent again, and over a slot record another writer moved
// the stale batch is sent no more and the next attempt classifies the head again and commits on the
// revision it reads. The registration is admitted only with its commit in the head and its entry
// beside the earlier context's.
func TestEveryConditionalWriteTakesEachRefusalShapeOnASlotWriteInABatch(t *testing.T) {
	runRefusalRows(t, "slot-write")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnASlotWriteWithTheLatch(t *testing.T) {
	runRefusalRows(t, "slot-write-latch")
}

// The collector's removal of a retired context's slot entry takes a refusal, 10164, 10071 above 0 or
// 10071 at 0, as a refusal that leaves the context to the next pass: the pass deletes no head and
// writes the slot record no more, and the next pass removes the entry and deletes the head.
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheCollectorsSlotEntryRemoval(t *testing.T) {
	runRefusalRows(t, "slot-write-collector")
}

// Dispatch's removal's validation write of the slot record takes a refusal, 10164, 10071 above 0 or
// 10071 at 0, as a refusal: the removal reads the slot record and enumerates again, and validates
// the record on the revision it then reads, so it answers its unfollow only once a validation lands.
func TestEveryConditionalWriteTakesEachRefusalShapeOnARemovalsValidationWrite(t *testing.T) {
	runRefusalRows(t, "validation-write")
}

// A follow's step 1 batch of a topic's text and index keys, fenced on the head, takes a refusal at
// the text or at an index key, 10164, 10071 above 0 or 10071 at 0, as a refusal: over the head
// unchanged the batch is sent again and the follow is stored only once its text is; over the head
// marked lost by another write before the refusal the next attempt classifies the lost head and the
// follow is refused unknown.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAFollowsFencedText(t *testing.T) {
	runRefusalRows(t, "fenced-text")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnAFollowsFencedIndexKey(t *testing.T) {
	runRefusalRows(t, "fenced-index-key")
}

// A registration's store of an authority part fenced on the head, at step 1 where the part holds no
// value and at step 2 where it is older than the text restore age, takes a refusal, 10164, 10071
// above 0 or 10071 at 0, as a refusal: over the head unchanged the part is stored again and the
// registration admitted with every part held; over the head marked lost before the refusal the next
// attempt classifies the lost head and challenges the registration unknown.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAFencedAuthorityPart(t *testing.T) {
	runRefusalRows(t, "fenced-part")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnAnAuthorityPartStoredAgain(t *testing.T) {
	runRefusalRows(t, "fenced-part-again")
}

// An unfollow's step 2 store again of a topic's text, fenced on the head, takes a refusal, 10164,
// 10071 above 0 or 10071 at 0, as a refusal: over the head unchanged the text is stored again and
// the unfollow stored; over the head marked lost before the refusal it is refused unknown.
func TestEveryConditionalWriteTakesEachRefusalShapeOnATextStoredAgain(t *testing.T) {
	runRefusalRows(t, "fenced-text-again")
}

// A change's text store or authority part store refused again at each send over a head that stays
// unchanged is sent again within the request's request_time, and the change answers unavailable
// only once that time is spent, sending no such store past it.
func TestEveryConditionalWriteTakesEachRefusalShapeOnATextStoreWhoseEveryResendIsRefused(t *testing.T) {
	runRefusalRows(t, "fenced-text-exhausted")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnAPartStoreWhoseEveryResendIsRefused(t *testing.T) {
	runRefusalRows(t, "fenced-part-exhausted")
}

// A registration's commit of the head in its batch with the slot record takes a refusal, 10164,
// 10071 above 0 or 10071 at 0, as a refusal: over the head unchanged the batch is sent again and
// the registration admitted only with its commit in the head; over the head marked lost before the
// refusal the next attempt classifies the lost head and challenges the registration unknown.
func TestEveryConditionalWriteTakesEachRefusalShapeOnARegistrationsCommit(t *testing.T) {
	runRefusalRows(t, "head-commit-registration")
}

// A rate slot's take, conditional on the revision a take round read, and its renewal, conditional
// on the slot's revision, take a refusal, 10164, 10071 above 0 or 10071 at 0, as a refusal: the
// replica covers the slot no more, takes no admission on it, and takes it again only by a take
// after a new round's two reads 20 seconds apart, conditional on the revision it then reads.
func TestEveryConditionalWriteTakesEachRefusalShapeOnARateSlotsTake(t *testing.T) {
	runRefusalRows(t, "slot-take")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnARateSlotsRenewal(t *testing.T) {
	runRefusalRows(t, "slot-renewal")
}

// A rate slot's first create, an expect-empty write through the guard, takes each refusal shape:
// a value the re-read finds, another replica's or its own whose answer was lost, is taken as a
// written slot, covered only after a take conditional on the revision found, sent 20 seconds after
// that read; an unreadable slot is never covered until the seam answers normally; a slot still empty
// is created again through the guard and covered only after its renewal. On 10071 at 0 the slot is
// covered only after a later create and its renewal. The runs are dealt into two tests.
func TestEveryConditionalWriteTakesEachRefusalShapeOnARateSlotsCreatePart1Of2(t *testing.T) {
	runRefusalRowsPart(t, 1, 2, "rate-slot")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnARateSlotsCreatePart2Of2(t *testing.T) {
	runRefusalRowsPart(t, 2, 2, "rate-slot")
}
