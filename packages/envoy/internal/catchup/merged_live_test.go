//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Topics of no project, which every scope sees, for the topic copies of the merged-view cases.
const (
	alphaTopic = "notifications.team.alpha"
	betaTopic  = "notifications.team.beta"
	gammaTopic = "notifications.team.gamma"
)

// viewCase is a merged-view case: a rig with one replica, the context N whose merged view the test
// reads through N's client, and a sibling context X of the same session. X registered first and N
// after it, each seeing catchuptest.CopyProject, so N's cut, the sequence of N's registration
// record, is above 1 and a source before it names a sequence.
type viewCase struct {
	t        *testing.T
	r        *rig
	a        *replica
	n, x     string
	identity string
	cut      uint64
	c        *client
}

// newViewCase starts a merged-view case whose replica runs with config and whose N accepts
// accepted.
func newViewCase(t *testing.T, config replicaConfig, accepted ...string) *viewCase {
	t.Helper()
	r := newRig(t, rigConfig{})
	v := &viewCase{t: t, r: r, a: r.start("a", 0, config), n: newContext(), x: newContext(), identity: r.writer.MailboxIdentity()}
	r.writer.ContextRecord(v.registration(v.x))
	v.cut = r.writer.ContextRecord(v.registration(v.n, accepted...))
	v.c = r.client(1, v.n)
	return v
}

// registration is a registration record of the rig session's context ctx that sees
// catchuptest.CopyProject and accepts topics, with the pair a registration keeps: ENVOY_MAILBOXES'
// identity and tail, and the time now.
func (v *viewCase) registration(ctx string, topics ...string) listenerwire.CatchupContextRecord {
	v.t.Helper()
	return listenerwire.CatchupContextRecord{
		SessionID:       rigSession,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		RequestID:       newRequestID(),
		Scope:           native.ProjectScopePerson,
		Projects:        []string{catchuptest.CopyProject},
		Topics:          append([]string{}, topics...),
		MailboxStreamID: v.identity,
		TailSeq:         v.r.writer.MailboxTail(),
		TailAt:          time.Now(),
	}
}

// change is a record of kind, a follow, an unfollow or a retirement, of ctx under its registration
// at registrationSeq, whose current topic set is topics.
func (v *viewCase) change(ctx string, kind listenerwire.CatchupContextRecordKind, registrationSeq uint64, topics ...string) listenerwire.CatchupContextRecord {
	v.t.Helper()
	record := v.registration(ctx, topics...)
	record.Kind, record.RegistrationSeq = kind, &registrationSeq
	return record
}

// copyIn stores c in the mailbox of the rig session's context ctx.
func (v *viewCase) copyIn(ctx string, c catchuptest.SessionCopy) uint64 {
	v.t.Helper()
	c.SessionID, c.ContextID = rigSession, ctx
	return v.r.writer.SessionCopy(c)
}

// own stores a direct copy of the session in N's own mailbox.
func (v *viewCase) own() uint64 {
	v.t.Helper()
	return v.copyIn(v.n, catchuptest.SessionCopy{SourceSeq: v.cut + 1})
}

// direct stores in ctx's mailbox a direct copy of the session, of a source after N's cut, stamped
// for ctx alone.
func (v *viewCase) direct(ctx string) uint64 {
	v.t.Helper()
	return v.copyIn(ctx, catchuptest.SessionCopy{SourceSeq: v.cut + 1})
}

// topic stores in ctx's mailbox a copy of topic of a source at sourceSeq, stamped for ctx and for
// each of stamped.
func (v *viewCase) topic(ctx, topic string, sourceSeq uint64, stamped ...string) uint64 {
	v.t.Helper()
	return v.copyIn(ctx, catchuptest.SessionCopy{OriginSubject: topic, SourceSeq: sourceSeq, SessionContexts: append([]string{ctx}, stamped...)})
}

// excluded stores in X's mailbox a copy N's view excludes: a copy of a topic of a source after N's
// cut, stamped for X alone.
func (v *viewCase) excluded() uint64 {
	v.t.Helper()
	return v.topic(v.x, betaTopic, v.cut+1)
}

// read reads N's merged view from readSeq under a fresh request id, and returns the answer's result
// and the frames that came before it.
func (v *viewCase) read(readSeq uint64) (listenerwire.CatchupFramesResult, []native.Frame) {
	v.t.Helper()
	id := newRequestID()
	v.r.idle(v.n)
	v.c.send(merged(id, v.identity, readSeq))
	answer, at := v.c.answerOf(id)
	result := resultOf(v.t, "a merged read", id, answer)
	var frames []native.Frame
	for _, f := range v.c.framesOf(id, at) {
		frames = append(frames, f.frame)
	}
	return result, frames
}

// catchUp catches N's merged view up from readSeq as the library does (client.catchUpMerged).
func (v *viewCase) catchUp(readSeq uint64) caughtUp {
	v.t.Helper()
	v.r.idle(v.n)
	return v.c.catchUpMerged(v.identity, readSeq)
}

// refusal sends a merged read from 0 of the rig session's context ctx through its client c, and
// returns the refusal it is answered, failing the test on a result.
func (v *viewCase) refusal(ctx string, c *client) *listenerwire.CatchupRefusal {
	v.t.Helper()
	id := newRequestID()
	v.r.idle(ctx)
	c.send(merged(id, v.identity, 0))
	answer, _ := c.answerOf(id)
	if answer.RequestID != id || answer.Refusal == nil {
		v.t.Fatalf("the merged read %s was answered %+v, want a refusal", id, answer)
	}
	return answer.Refusal
}

// A merged read names the mailbox stream identity and read_seq, and reads every session mailbox of
// its session through one reader to one captured tail: its frames are N's own copies and the
// other mailboxes' copies of its view up to the tail it captured, and none stored after the
// capture; every reader the replica makes is filtered on all of the session's mailboxes, never on
// one; the answer names the captured tail; the reader is deleted once the read ends; and the next
// read takes the copies stored after the capture.
func TestAMergedReadUsesOneReaderToOneTail(t *testing.T) {
	id := newRequestID()
	captured := make(chan uint64, 1)
	written := make(chan struct{})
	var once sync.Once
	v := newViewCase(t, replicaConfig{hooks: catchup.Hooks{Captured: func(ctx context.Context, request listenerwire.CatchupQueuedRequest, tail uint64) {
		if request.Request.RequestID != id {
			return
		}
		once.Do(func() {
			captured <- tail
			select {
			case <-written:
			case <-ctx.Done():
			}
		})
	}}})
	third := newContext()
	want := []uint64{v.own(), v.direct(v.x), v.direct(third), v.own()}
	v.c.send(merged(id, v.identity, 0))
	tail := testwait.Receive(t, "the merged read's capture", captured)
	later := []uint64{v.direct(v.x), v.own()}
	close(written)
	answer, at := v.c.answerOf(id)
	result := resultOf(t, "the merged read", id, answer)
	var sent []native.Frame
	for _, f := range v.c.framesOf(id, at) {
		sent = append(sent, f.frame)
	}
	if got := sequences(sent); !slices.Equal(got, want) {
		t.Errorf("the merged read sent the frames %v, want the copies of its view to its captured tail %v and not the later copies %v", got, want, later)
	}
	if result.TailSeq != tail || result.BoundEnded || result.LastFrameSeq != want[len(want)-1] || result.MailboxStreamID != v.identity {
		t.Errorf("the answer names tail %d, bound ended %v, last frame %d and identity %q; want the captured tail %d, no bound, the last copy %d and %q",
			result.TailSeq, result.BoundEnded, result.LastFrameSeq, result.MailboxStreamID, tail, want[len(want)-1], v.identity)
	}
	session := native.SessionMailboxPrefix + rigSession + ".*"
	creates := 0
	for _, subject := range v.a.subjects(t) {
		if !strings.HasPrefix(subject, "$JS.API.CONSUMER.CREATE."+native.MailboxStream+".") {
			continue
		}
		creates++
		if !strings.HasSuffix(subject, "."+session) {
			t.Errorf("the replica made the reader %s, want one reader of every mailbox of the session, filtered on %s", subject, session)
		}
	}
	if creates == 0 {
		t.Errorf("the replica made no reader of %s", native.MailboxStream)
	}
	if readers := v.r.readers(); len(readers) != 0 {
		t.Errorf("ENVOY_MAILBOXES still holds the consumers %v once the answer came, want the reader deleted", readers)
	}
	if next := v.catchUp(result.TailSeq); !slices.Equal(next.handled, later) {
		t.Errorf("the next merged read handled %v, want the copies stored after the capture %v", next.handled, later)
	}
}

// Another mailbox's floor is its mailbox_seq only while its position names the current mailbox
// stream identity: under an old identity it counts as 0, so X's copies at and below the
// mailbox_seq its position names are in N's view.
func TestAFloorUnderAnOldStreamIdentityCountsAsZero(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	handled := []uint64{v.direct(v.x), v.direct(v.x)}
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: "old-identity", MailboxSeq: handled[1]})
	if got := v.catchUp(0); !slices.Equal(got.handled, handled) {
		t.Errorf("N's merged view handled %v, want X's copies %v, which a floor under an old identity does not exclude", got.handled, handled)
	}
}

// Under the current identity another mailbox's floor is its mailbox_seq: X's copy at the floor,
// which X handled, is excluded and accounted for, and its copy above it is in N's view.
func TestAFloorUnderTheCurrentIdentityExcludesHandledCopies(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	handled := v.direct(v.x)
	unhandled := v.direct(v.x)
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: handled})
	own := v.own()
	got := v.catchUp(0)
	if want := []uint64{unhandled, own}; !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want %v: X's copy %d is at X's floor", got.handled, want, handled)
	}
	if got.cursor < own {
		t.Errorf("N's read_seq ended at %d, want the read's tail, at or above %d", got.cursor, own)
	}
}

// N's scope decides every copy of another mailbox: a direct copy of the session, a copy of an
// accepted topic from before N's cut and a copy stamped for N are each excluded when N's scope does
// not see their origin project, and in the view when it does.
func TestACopyOutsideTheScopeIsExcluded(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, "notifications.dispatch.issue.>")
	before, after := v.cut-1, v.cut+1
	var want []uint64
	v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject("OTHER", rigSession), SourceSeq: after})
	want = append(want, v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject(catchuptest.CopyProject, rigSession), SourceSeq: after}))
	v.topic(v.x, "notifications.dispatch.issue.OTHER.OTHER-7.updated", before)
	want = append(want, v.topic(v.x, "notifications.dispatch.issue.INFRA.INFRA-7.updated", before))
	v.topic(v.x, "notifications.dispatch.issue.OTHER.OTHER-8.updated", after, v.n)
	want = append(want, v.topic(v.x, "notifications.dispatch.issue.INFRA.INFRA-8.updated", after, v.n))
	if got := v.catchUp(0); !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want only the copies of a project its scope sees %v", got.handled, want)
	}
}

// A copy of a topic from before N's cut, stamped for another context alone, is in N's view only
// when its topic is in the topic set N's registration in force accepted: one outside that set is
// excluded.
func TestATopicCopyBeforeTheCutIsExcluded(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	accepted := v.topic(v.x, alphaTopic, v.cut-1)
	outside := v.topic(v.x, betaTopic, v.cut-1)
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted}) {
		t.Errorf("N's merged view handled %v, want the copy of its accepted topic %d alone, not the copy of a topic outside its accepted set %d", got.handled, accepted, outside)
	}
}

// A copy of another mailbox is in N's view by its Envoy-Session-Contexts stamp, from before and from
// after N's newest cut, whatever its topic; and, of three sibling copies of topics whose floor and
// scope N passes, one from after the cut with no stamp for N and a topic N follows now but did not
// follow at the source's position, and one from after the cut stamped for another context alone,
// are excluded, while one from before the cut of a topic N's registration accepted, stamped for
// another context alone, is in the view.
func TestATopicCopyInsideAndOutsideItsIntervals(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, alphaTopic, betaTopic))
	other := newContext()
	stampedBefore := v.topic(v.x, gammaTopic, v.cut-1, v.n)
	followedLater := v.topic(v.x, betaTopic, v.cut+1)
	stampedAfter := v.topic(v.x, gammaTopic, v.cut+1, v.n)
	stampedOtherAfter := v.topic(v.x, alphaTopic, v.cut+1, other)
	stampedOtherBefore := v.topic(v.x, alphaTopic, v.cut-1, other)
	got := v.catchUp(0)
	if want := []uint64{stampedBefore, stampedAfter, stampedOtherBefore}; !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want the copies stamped for N before and after its cut and the copy of its accepted topic from before its cut %v; not the copy of a topic N follows only now %d nor the copy stamped for another context from after the cut %d",
			got.handled, want, followedLater, stampedOtherAfter)
	}
}

// A later follow or unfollow changes no pre-registration copy's place in N's view: after N unfollows
// a topic its registration accepted, the copy of it from before the cut stays, and after N follows
// a topic, the copy of it from before the cut stays out. A copy stamped for N stays in the view
// after N registers again without its topic, while a copy that only the earlier registration's
// accepted set admitted leaves it with that registration.
func TestALaterFollowChangeMovesNoPreRegistrationCopy(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic, gammaTopic)
	accepted := v.topic(v.x, alphaTopic, v.cut-1)
	notAccepted := v.topic(v.x, betaTopic, v.cut-1)
	stamped := v.topic(v.x, gammaTopic, v.cut+1, v.n)
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted, stamped}) {
		t.Fatalf("before any follow change, N's merged view handled %v, want %v", got.handled, []uint64{accepted, stamped})
	}
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextUnfollow, v.cut, gammaTopic))
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, betaTopic, gammaTopic))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted, stamped}) {
		t.Errorf("after N unfollowed %s and followed %s, its merged view handled %v, want still %v and not the copy of the newly followed topic %d",
			alphaTopic, betaTopic, got.handled, []uint64{accepted, stamped}, notAccepted)
	}
	v.r.writer.ContextRecord(v.registration(v.n))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{stamped}) {
		t.Errorf("after N registered again without %s, its merged view handled %v, want the copy stamped for N %d alone", gammaTopic, got.handled, stamped)
	}
}

// Direct mail of the session in another mailbox is in N's view whatever N follows: a copy of the
// session's agent subject under a project, and one in the old form that names no project, in X's
// mailbox and in the mailbox of a context that holds no record.
func TestDirectMailIsInTheView(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	third := newContext()
	want := []uint64{
		v.direct(v.x),
		v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.LegacyAgentSubject(rigSession), SourceSeq: v.cut + 1}),
		v.direct(third),
		v.own(),
	}
	if got := v.catchUp(0); !slices.Equal(got.handled, want) {
		t.Errorf("N's merged view handled %v, want the direct mail of every mailbox of the session %v", got.handled, want)
	}
}

// The merged view's copies come in mailbox stream order across the session's mailboxes, N's own and
// two others, each frame chaining from the one before it.
func TestMergedCopiesComeInMailboxStreamOrder(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	third := newContext()
	want := []uint64{
		v.own(),
		v.direct(v.x),
		v.direct(third),
		v.own(),
		v.topic(v.x, alphaTopic, v.cut-1),
		v.topic(third, gammaTopic, v.cut+1, v.n),
		v.direct(v.x),
	}
	result, frames := v.read(0)
	if got := sequences(frames); !slices.Equal(got, want) || result.BoundEnded {
		t.Errorf("the merged read sent %v (bound ended %v), want the view's copies in stream order %v", got, result.BoundEnded, want)
	}
	last := uint64(0)
	for _, frame := range frames {
		if frame.LastSequence != last {
			t.Errorf("the frame of %d names the predecessor %d, want the frame before it, %d", frame.Sequence, frame.LastSequence, last)
		}
		last = frame.Sequence
	}
}

// An excluded copy before a returned one is accounted for: the read passes it, returns the eligible
// copy after it with the start cursor as its chain predecessor, and reaches its tail, so the cursor
// moves past both and past an excluded copy after them, and the next read from it returns nothing.
func TestAnExcludedCopyBeforeAReturnedOneIsAccountedFor(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	before := v.excluded()
	returned := v.direct(v.x)
	trailing := v.excluded()
	result, frames := v.read(0)
	if got := sequences(frames); !slices.Equal(got, []uint64{returned}) {
		t.Fatalf("the merged read sent %v, want the eligible copy %d alone after passing the excluded copy %d", got, returned, before)
	}
	if frames[0].LastSequence != 0 {
		t.Errorf("the frame of %d names the predecessor %d, want the start cursor 0", returned, frames[0].LastSequence)
	}
	if result.BoundEnded || result.LastFrameSeq != returned || result.TailSeq < trailing {
		t.Errorf("the answer names bound ended %v, last frame %d and tail %d; want a read that reached its tail, at or above the excluded copy %d, with the last frame %d",
			result.BoundEnded, result.LastFrameSeq, result.TailSeq, trailing, returned)
	}
	next, frames := v.read(result.TailSeq)
	if len(frames) != 0 || next.BoundEnded {
		t.Errorf("the read from the tail %d sent %v (bound ended %v), want nothing: every copy up to it is returned or accounted for", result.TailSeq, sequences(frames), next.BoundEnded)
	}
}

// An interval of excluded copies alone, of another mailbox's topics outside N's view, outside N's
// scope and at another mailbox's floor, reaches its captured tail with no data returned: the answer
// names that tail and the start cursor as its last frame, and does not say it ended before the tail.
func TestAnAllExcludedIntervalReachesItsTailWithNoData(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	cursor := v.own()
	handled := v.direct(v.x)
	v.r.writer.Position(rigSession, v.x, native.NativePosition{MailboxStreamID: v.identity, MailboxSeq: handled})
	v.excluded()
	v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject("OTHER", rigSession), SourceSeq: v.cut + 1})
	last := v.excluded()
	result, frames := v.read(cursor)
	if len(frames) != 0 {
		t.Errorf("the merged read sent %v, want no data from an interval of excluded copies", sequences(frames))
	}
	if result.BoundEnded || result.TailSeq != last || result.LastFrameSeq != cursor {
		t.Errorf("the answer names bound ended %v, tail %d and last frame %d; want the captured tail %d reached, with the start cursor %d as the last frame",
			result.BoundEnded, result.TailSeq, result.LastFrameSeq, last, cursor)
	}
}

// A page ends on its byte budget before the eligible copy whose frame would carry it past the
// budget: the answer names the last frame sent and says the read ended before its tail, so the
// cursor stays before the held copy, and the continuation from that frame returns it.
func TestAByteLimitedEligibleCopyRemainsForTheContinuation(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	budget, err := native.StoredReadPageBudgetBytes(v.r.operator.MaxPayload())
	if err != nil {
		t.Fatalf("the page budget of the servers' max_payload: %v", err)
	}
	// Two such bodies and their headers fit the budget, and three do not.
	body := []byte(strings.Repeat("b", int(budget*2/5)))
	first := v.copyIn(v.n, catchuptest.SessionCopy{SourceSeq: v.cut + 1, Data: body})
	second := v.copyIn(v.x, catchuptest.SessionCopy{SourceSeq: v.cut + 1, Data: body})
	v.excluded()
	held := v.copyIn(v.x, catchuptest.SessionCopy{SourceSeq: v.cut + 1, Data: body})
	result, frames := v.read(0)
	if got := sequences(frames); !slices.Equal(got, []uint64{first, second}) {
		t.Errorf("the first page sent %v, want the copies its byte budget of %d bytes holds, %v", got, budget, []uint64{first, second})
	}
	if !result.BoundEnded || result.LastFrameSeq != second {
		t.Fatalf("the first page's answer names bound ended %v and last frame %d, want a read that ended before its tail at its last frame %d, so the cursor stays before the held copy %d",
			result.BoundEnded, result.LastFrameSeq, second, held)
	}
	next, frames := v.read(result.LastFrameSeq)
	if got := sequences(frames); !slices.Equal(got, []uint64{held}) || next.BoundEnded {
		t.Errorf("the continuation from %d sent %v (bound ended %v), want the held copy %d", result.LastFrameSeq, got, next.BoundEnded, held)
	}
}

// Writes to another mailbox and to N's own mailbox after a read appear in the next read, from the
// cursor the first left.
func TestWritesBetweenTwoPagesAppearInTheNextRead(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	early := []uint64{v.direct(v.x), v.own()}
	first := v.catchUp(0)
	if !slices.Equal(first.handled, early) {
		t.Fatalf("the first read handled %v, want %v", first.handled, early)
	}
	late := []uint64{v.direct(v.x), v.own()}
	if next := v.catchUp(first.cursor); !slices.Equal(next.handled, late) {
		t.Errorf("the read after the late writes, from %d, handled %v, want the late copies %v", first.cursor, next.handled, late)
	}
}

// A copy of the daemon's agent-input family in another mailbox of the session is in N's view as
// direct mail of its own session; a family copy addressed to another session is in no view, stamped
// for N or not, and so is a family copy in another session's mailbox.
func TestAnAgentInputCopyIsDirectMailOfItsOwnSessionOnly(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	const otherSession = "ses_catchup_other"
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	ownInput, err := native.AgentInputSubject(token, rigSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	otherInput, err := native.AgentInputSubject(token, otherSession, native.AgentInputInstruction)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	addressed := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: ownInput, SourceSeq: v.cut + 1})
	other := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: otherInput, SourceSeq: v.cut - 1, SessionContexts: []string{v.x, v.n}})
	elsewhere := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: otherSession, ContextID: newContext(), OriginSubject: otherInput, SourceSeq: v.cut + 1})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Errorf("N's merged view handled %v, want the family copy addressed to its session %d alone, not the copy addressed to another session %d nor the copy in another session's mailbox %d",
			got.handled, addressed, other, elsewhere)
	}
}

// A family copy addressed to N's session in another mailbox is direct mail, which no follow
// matches: it is in N's view before and after N follows and unfollows topics.
func TestAnAgentInputCopyStaysAfterAFollowChange(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	token, err := listenerwire.LegionProjectToken(catchuptest.CopyProject)
	if err != nil {
		t.Fatalf("the project token: %v", err)
	}
	input, err := native.AgentInputSubject(token, rigSession, native.AgentInputControl)
	if err != nil {
		t.Fatalf("the agent-input subject: %v", err)
	}
	addressed := v.copyIn(v.x, catchuptest.SessionCopy{OriginSubject: input, SourceSeq: v.cut + 1})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Fatalf("N's merged view handled %v, want the family copy %d", got.handled, addressed)
	}
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, alphaTopic, betaTopic))
	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextUnfollow, v.cut, betaTopic))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{addressed}) {
		t.Errorf("after N's follow changes its merged view handled %v, want the family copy %d still", got.handled, addressed)
	}
}

// A project-less direct copy of the session (notifications.agent._.<sid>, of no origin project) in
// a wider context's mailbox is in the view of a narrower context of the session, whose scope does
// not see a direct copy of a project of the wider context's.
func TestAProjectlessDirectCopyReachesANarrowerContextOfItsSession(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	wider := newContext()
	record := v.registration(wider)
	record.Projects = []string{catchuptest.CopyProject, "OTHER"}
	v.r.writer.ContextRecord(record)
	projectless := v.copyIn(wider, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject(contracts.NoProject, rigSession), SourceSeq: v.cut + 1})
	otherProject := v.copyIn(wider, catchuptest.SessionCopy{OriginSubject: contracts.AgentSubject("OTHER", rigSession), SourceSeq: v.cut + 1})
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{projectless}) {
		t.Errorf("the narrower context's merged view handled %v, want the project-less direct copy %d alone, not the direct copy of a project its scope does not see %d", got.handled, projectless, otherProject)
	}
}

// A merged read takes the view of the context's record in force: a context whose subject holds no
// record is refused unknown, and one whose record in force is a retirement retired, naming it; an
// owner's retirement takes effect only when the record it names comes just before it, so one that
// names an older record leaves the record before it in force, whose registration's view the read
// takes.
func TestAMergedReadTakesTheRecordInForce(t *testing.T) {
	v := newViewCase(t, replicaConfig{}, alphaTopic)
	accepted := v.topic(v.x, alphaTopic, v.cut-1)
	retiredAs := func(what, ctx string, want uint64) {
		t.Helper()
		refusal := v.refusal(ctx, v.r.client(1, ctx))
		if refusal.Code != listenerwire.CatchupRefusalRetired || refusal.RetirementSeq == nil || *refusal.RetirementSeq != want {
			t.Errorf("%s was refused %+v, want retired naming the record %d", what, *refusal, want)
		}
	}
	owner := func(ctx string, registered, named uint64) listenerwire.CatchupContextRecord {
		record := v.change(ctx, listenerwire.CatchupContextOwnerRetirement, registered, alphaTopic)
		term := uint64(1)
		record.RequestID, record.Term, record.NamedSeq = "", &term, &named
		return record
	}

	unknown := newContext()
	if refusal := v.refusal(unknown, v.r.client(1, unknown)); refusal.Code != listenerwire.CatchupRefusalUnknown {
		t.Errorf("a context with no record was refused %+v, want unknown", *refusal)
	}

	retired := newContext()
	registered := v.r.writer.ContextRecord(v.registration(retired, alphaTopic))
	retiredAs("a retired context", retired, v.r.writer.ContextRecord(v.change(retired, listenerwire.CatchupContextRetirement, registered, alphaTopic)))

	ownerRetired := newContext()
	registered = v.r.writer.ContextRecord(v.registration(ownerRetired, alphaTopic))
	retiredAs("a context whose owner's retirement names the record before it", ownerRetired, v.r.writer.ContextRecord(owner(ownerRetired, registered, registered)))

	v.r.writer.ContextRecord(v.change(v.n, listenerwire.CatchupContextFollow, v.cut, alphaTopic, betaTopic))
	v.r.writer.ContextRecord(owner(v.n, v.cut, v.cut))
	if got := v.catchUp(0); !slices.Equal(got.handled, []uint64{accepted}) {
		t.Errorf("under an owner's retirement that names an older record than the one before it, N's merged view handled %v, want the view of its registration %v", got.handled, []uint64{accepted})
	}
}
