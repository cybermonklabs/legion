//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAFlaggedRetiredChallengeKeepsItsActivationAfterItsRecordExpires(t *testing.T) {
	t.Run("row 6 keeps ended activation beside a later transfer", func(t *testing.T) {
		m := newMovedTwice(t)
		c0, activated := m.movesToT1()
		c0.retired()
		m.activates(1, m.movesToT2())
		m.settles(m.t2)
		(resolutionState{c: c0, expireThrough: m.g.r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, m.g.r)
		tailUnavailable(t, "the first check after the records expired", c0.tailCheck())
		awaitSyncLanded(t, m.g.r)
		got := flaggedChallenge(t, c0, native.ContextChallengeUnknown)
		if !reflect.DeepEqual(got.Transfer, activated.Transfer) || !at(got.Place, 10) || !slices.Equal(got.Accepted, activated.Accepted) ||
			got.SessionTransfer != m.t2 || !at(got.SessionPlace, 20) || got.TransferTopics != nil || got.Restored != nil {
			t.Errorf("the row-6 challenge answered %s, want T1 %s at 10 with its accepted set, session_transfer %s at 20, and no transfer_topics", jsonText(t, got), m.t1, m.t2)
		}
		if got.Challenge.Retirement != nil {
			t.Errorf("the expired retirement has a position: %+v", got.Challenge.Retirement)
		}
	})
	t.Run("row 4 leaves out an unresolved retired activation", func(t *testing.T) {
		m := newMovedTwice(t)
		c0, _ := m.movesToT1()
		m.settles(m.t1)
		h := m.g.r.writer.Head(c0.sid, c0.ctx)
		v := *h.Value
		v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
		v.Registration.ContextRetirementPair, v.Registration.Witness = nil, nil
		v.Registration.Identity.Revision = new(h.Revision)
		v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: m.g.r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
		retired := m.g.r.writer.WriteHead(c0.sid, c0.ctx, v, h.Revision)
		(resolutionState{c: c0, expireThrough: m.g.r.writer.Landed(c0.sid, c0.ctx, retired)}).expireRecords(t, m.g.r)
		tailUnavailable(t, "the first check over the unresolved retired head", c0.tailCheck())
		awaitSyncLanded(t, m.g.r)
		got := flaggedChallenge(t, c0, native.ContextChallengeUnknown)
		if got.Transfer != nil || got.Place != nil || got.Accepted != nil ||
			got.SessionTransfer != m.t1 || !at(got.SessionPlace, 10) || !slices.Equal(got.TransferTopics, transferKeyTopics(t)) || got.Restored != nil {
			t.Errorf("the row-4 retired challenge answered %s, want no transfer fields and the key's topics for %s at 10", jsonText(t, got), m.t1)
		}
	})
}

func TestAFlaggedChallengeReadsTheLatchAfterTheTransferKey(t *testing.T) {
	m := newMovedTwice(t)
	m.movesToT1()
	key := m.movesToT2()
	c2 := m.g.r.contextOf(1, rigSession, 2)
	keySubject, err := native.TransferKeySubject(rigSession)
	if err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	var armed atomic.Bool
	armed.Store(true)
	answerPinnedReads(t, m.g.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
		if read.Subject == keySubject && armed.CompareAndSwap(true, false) {
			close(held)
			select {
			case <-release:
			case <-testwait.Context(t).Done():
			}
		}
		return leader()
	})
	answers := make(chan listenerwire.CatchupTailAnswer, 1)
	go func() {
		answers <- requestTail(t, c2, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
	}()
	testwait.Receive(t, "the challenge's transfer-key read", held)
	m.activates(1, key)
	m.settles(m.t2)
	once.Do(func() { close(release) })
	answer := testwait.Receive(t, "the challenge after the activation", answers)
	tailChallenge(t, "the concurrent challenge", native.ContextChallengeUnknown, answer)
	m.latchedAt("the concurrent challenge", *answer.Challenge, m.t2, 20)
}

func challengedProgress(t *testing.T, lost bool) {
	t.Helper()
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	const pred = "ses_challenged_progress"
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), pred)...)
	var fail atomic.Bool
	var progressSubject string
	r.start("a", 0, replicaConfig{chain: chains, hooks: catchup.Hooks{
		ConditionalWrite: func(_ context.Context, _, subject string, _ uint64) error {
			if fail.Load() && subject == progressSubject {
				return errors.New("the predecessor progress store failed")
			}
			return nil
		},
	}})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	reader := r.client(1, c.ctx)
	earlier := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: newContext()})
	first := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: newContext()})
	last := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: pred, ContextID: newContext()})
	answer, frames := reader.inherit("", nil)
	requireInherited(t, answer, frames, earlier, first, last)
	reason := native.ContextChallengeRetired
	if lost {
		markedLost(t, r, c, listenerwire.CatchupLostKept)
		reason = native.ContextChallengeUnknown
	} else {
		c.retired()
	}
	var err error
	progressSubject, err = native.PredecessorProgressKeySubject(rigSession, c.ctx, pred)
	if err != nil {
		t.Fatal(err)
	}
	report := listenerwire.CatchupProgressReport{{Session: pred, LastSeq: first}}
	check := func() listenerwire.CatchupTailAnswer {
		return requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), Progress: &report})
	}
	tailChallenge(t, "the check reporting the first handled copy", reason, check())
	if got := r.predecessorProgress(rigSession, c.ctx, pred); got.Progress != first || got.SentThrough != last {
		t.Fatalf("the challenged check stored %+v, want progress %d and sent_through %d", got, first, last)
	}
	report[0].LastSeq = earlier
	tailChallenge(t, "the older report", reason, check())
	if got := r.predecessorProgress(rigSession, c.ctx, pred).Progress; got != first {
		t.Fatalf("the older report lowered progress to %d, want %d", got, first)
	}
	report[0].LastSeq = last + 100
	fail.Store(true)
	refused := check()
	if refused.Refusal == nil || refused.Refusal.Code != listenerwire.CatchupRefusalUnavailable || refused.Refusal.RetryAfterMs == nil || refused.Challenge != nil {
		t.Fatalf("the failed report answered %s, want unavailable before the challenge", jsonText(t, refused))
	}
	fail.Store(false)
	tailChallenge(t, "the capped report after the store recovers", reason, check())
	if got := r.predecessorProgress(rigSession, c.ctx, pred); got.Progress != last || got.SentThrough != last {
		t.Errorf("the capped challenged check stored %+v, want progress and sent_through %d", got, last)
	}
}

func TestARetiredTailCheckStoresItsPredecessorProgressBeforeTheChallenge(t *testing.T) {
	challengedProgress(t, false)
}

func TestALostTailCheckStoresItsPredecessorProgressBeforeTheChallenge(t *testing.T) {
	challengedProgress(t, true)
}

func TestAQuietContextsTailIgnoresOtherSessionsMail(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	handled := v.own()
	position := native.NativePosition{
		MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(),
		MailboxSeq: handled, ReadSeq: handled, Activated: true, AccountedSeq: handled, AccountedAt: time.Now(),
	}
	revision := v.r.writer.Position(rigSession, v.n, position)
	requests := v.r.requests().State.LastSeq
	var readRequests int
	for range 10 {
		v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_busy", ContextID: newContext()})
		tail := v.c.tail()
		if tail.TailSeq > position.ReadSeq {
			readRequests++
			got := v.c.catchUp(position.MailboxSeq)
			position.ReadSeq = got.result.TailSeq
			position.MailboxSeq = got.cursor
			v.r.writer.Position(rigSession, v.n, position)
		}
		if tail.TailSeq != handled {
			t.Errorf("the quiet context's tail is %d, want its newest item %d", tail.TailSeq, handled)
		}
	}
	if readRequests != 0 || v.r.requests().State.LastSeq != requests {
		t.Errorf("the ten quiet heartbeats started %d reads and moved the request stream, want none", readRequests)
	}
	subject, err := native.NativePositionKeySubject(rigSession, v.n)
	if err != nil {
		t.Fatal(err)
	}
	latest, err := v.r.js.Stream(testwait.Context(t), "KV_"+native.PositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := latest.GetLastMsgForSubject(testwait.Context(t), subject)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Sequence != revision {
		t.Errorf("the quiet heartbeats moved the position from %d to %d", revision, msg.Sequence)
	}
}

func TestAnActivatedTailNamesOnlyItsOwnMailbox(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	own := v.own()
	v.direct(v.x)
	v.r.writer.Position(rigSession, v.n, native.NativePosition{
		MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(),
		MailboxSeq: own, ReadSeq: own, Activated: true,
	})
	if got := v.c.tail().TailSeq; got != own {
		t.Errorf("the activated tail is %d, want its own newest item %d", got, own)
	}
}

func TestAnUnactivatedTailFindsASiblingsCopy(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	own := v.own()
	sibling := v.direct(v.x)
	for _, row := range []struct {
		name     string
		position native.NativePosition
	}{
		{"not activated", native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: own}},
		{"another mailbox identity", native.NativePosition{MailboxStreamID: "mailboxes-before-the-restore", RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: own, Activated: true}},
		{"another registration sequence", native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut - 1, RegistrationStream: v.r.writer.RegistrationStream(), ReadSeq: own, Activated: true}},
		{"another registration stream", native.NativePosition{MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: resolutionStream(t, "another-registration-stream"), ReadSeq: own, Activated: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			v.r.writer.Position(rigSession, v.n, row.position)
			if got := v.c.tail().TailSeq; got != sibling {
				t.Errorf("the tail is %d, want the sibling's newest item %d", got, sibling)
			}
		})
	}
	_, frames := v.read(own)
	if got := sequences(frames); !slices.Equal(got, []uint64{sibling}) {
		t.Errorf("the read after the unactivated check sent %v, want the sibling copy %d", got, sibling)
	}
}

func TestAnEmptyMailboxTailIsZeroAndStartsNoRead(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	handled := v.own()
	claimDelete(v.r, native.MailboxStream, handled)
	v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_tail_busy", ContextID: newContext()})
	before := v.r.requests().State.LastSeq
	for _, activated := range []bool{false, true} {
		v.r.writer.Position(rigSession, v.n, native.NativePosition{
			MailboxStreamID: v.identity, RegistrationSeq: v.cut, RegistrationStream: v.r.writer.RegistrationStream(), MailboxSeq: handled, ReadSeq: handled, Activated: activated,
		})
		if got := v.c.tail().TailSeq; got != 0 {
			t.Errorf("the empty mailboxes' tail with activated=%t is %d, want 0", activated, got)
		}
	}
	if got := v.r.requests().State.LastSeq; got != before {
		t.Errorf("the empty tail checks changed the read request stream from %d to %d", before, got)
	}
}

func TestARestoredQuietTailNamesItsMailboxBelowTheRestoreBoundary(t *testing.T) {
	for _, kept := range []bool{true, false} {
		t.Run(map[bool]string{true: "one kept marker", false: "no kept item"}[kept], func(t *testing.T) {
			v := newViewCase(t, replicaConfig{})
			var newest uint64
			if kept {
				newest = v.r.writer.RegistrationMarker(rigSession, v.n, v.cut)
			}
			boundary := v.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "ses_restore_busy", ContextID: newContext()})
			const restored = "mailboxes-restored-for-quiet-tail"
			v.r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{
				RecoveryID: "quiet-tail-restore", PreviousStreamID: v.identity, StreamID: restored, RestoredThrough: boundary,
			})
			ctx, cancel := context.WithTimeout(testwait.Context(t), 3*time.Second)
			defer cancel()
			subject, err := native.SessionServiceSubject("tail", rigSession, v.n)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := v.c.conn.RequestWithContext(ctx, subject, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()}))
			if err != nil {
				t.Fatalf("the restored quiet tail was not answered: %v", err)
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](raw.Data)
			if err != nil || answer.Result == nil {
				t.Fatalf("the restored quiet tail %s was not taken: %v", raw.Data, err)
			}
			got := answer.Result
			if got.MailboxStreamID != restored || got.TailSeq != newest || got.RestoredThrough == nil || *got.RestoredThrough != boundary {
				t.Fatalf("the restored quiet tail answered %s, want identity %s, tail %d and restored_through %d", raw.Data, restored, newest, boundary)
			}
			if kept {
				id := newRequestID()
				v.c.send(own(id, 0))
				read, at := v.c.answerOf(id)
				result := resultOf(t, "the restored marker read", id, read)
				frames := v.c.framesOf(id, at)
				if result.MailboxStreamID != restored || len(frames) != 1 || frames[0].frame.Sequence != newest || frames[0].frame.Item.Type != native.ItemTypeMarker {
					t.Errorf("the restored marker read answered %+v and %v, want the kept marker %d under %s", result, frames, newest, restored)
				}
			}
		})
	}
}

func TestARestoredBoundaryAboveTheCapturedTailAnswersUnavailable(t *testing.T) {
	v := newViewCase(t, replicaConfig{})
	last := v.own()
	v.r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{
		RecoveryID: "above-tail-restore", PreviousStreamID: v.identity, StreamID: "mailboxes-above-tail", RestoredThrough: last + 1,
	})
	got := v.c.tailProgress(nil)
	if got.Refusal == nil || got.Refusal.Code != listenerwire.CatchupRefusalUnavailable || got.Result != nil {
		t.Fatalf("a restore boundary above the captured tail answered %+v, want unavailable", got)
	}
}
