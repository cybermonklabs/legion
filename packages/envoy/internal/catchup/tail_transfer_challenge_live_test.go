//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func flaggedChallenge(t *testing.T, c *contextClient, reason string) listenerwire.CatchupTailChallenge {
	t.Helper()
	for _, flag := range []*bool{nil, new(false)} {
		unflagged := requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: flag})
		tailChallenge(t, "the unflagged challenge", reason, unflagged)
		if unflagged.Challenge.RegistrationSet != nil || unflagged.Challenge.SessionTransfer != "" || unflagged.Challenge.SessionPlace != nil || unflagged.Challenge.Transfer != nil || unflagged.Challenge.Place != nil || unflagged.Challenge.Accepted != nil || unflagged.Challenge.TransferTopics != nil || unflagged.Challenge.Restored != nil {
			t.Errorf("the unflagged challenge answered transfer metadata: %s", jsonText(t, unflagged.Challenge))
		}
	}
	answer := requestTail(t, c, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
	tailChallenge(t, "the flagged challenge", reason, answer)
	if answer.Challenge.RegistrationSet == nil || !*answer.Challenge.RegistrationSet {
		t.Fatalf("the flagged challenge did not echo registration_set: %+v", answer.Challenge)
	}
	return *answer.Challenge
}

func transferKeyTopics(t *testing.T) []string {
	t.Helper()
	topics := topicDigests(t, transferFollowed)
	slices.Sort(topics)
	return topics
}

func TestAFlaggedRetiredChallengeAnswersItsActivatingDescriptor(t *testing.T) {
	s := activateDistinctSet(t)
	s.c.retired()
	got := flaggedChallenge(t, s.c, native.ContextChallengeRetired)
	place := s.key.Commit.Transition.Place
	if got.SessionTransfer != s.result.Transfer.ID || !at(got.SessionPlace, place) || !reflect.DeepEqual(got.Transfer, s.result.Transfer) || !at(got.Place, place) || !slices.Equal(got.Accepted, s.result.Accepted) || got.TransferTopics != nil || got.Restored != nil {
		t.Errorf("the retired activating descriptor answered %s, want session_transfer, transfer and accepted with their place %d alone", jsonText(t, got), place)
	}
}

func TestAFlaggedChallengeAnswersTheMatchingTransferKeyTopicsWithoutADescriptorSet(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason string
		end    func(t *testing.T, s transferredSet) *contextClient
	}{
		{"an ordinary retired descriptor", native.ContextChallengeRetired, func(t *testing.T, s transferredSet) *contextClient {
			c := s.g.r.contextOf(1, rigSession, 1)
			c.registered(betaTopic)
			c.retired()
			return c
		}},
		{"a lost head", native.ContextChallengeUnknown, func(t *testing.T, s transferredSet) *contextClient {
			markedLost(t, s.g.r, s.c, listenerwire.CatchupLostKept)
			return s.c
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s := activateDistinctSet(t)
			c := row.end(t, s)
			got := flaggedChallenge(t, c, row.reason)
			if got.SessionTransfer != s.result.Transfer.ID || !at(got.SessionPlace, s.key.Commit.Transition.Place) || got.Transfer != nil || got.Place != nil || got.Accepted != nil || !slices.Equal(got.TransferTopics, transferKeyTopics(t)) || got.Restored != nil {
				t.Errorf("the challenge answered %s, want session_transfer with its place and the matching key's sorted topics alone", jsonText(t, got))
			}
		})
	}
}

func TestAFlaggedChallengeOmitsTransferTopicsWhenTheKeyNamesAnotherTransfer(t *testing.T) {
	s := activateDistinctSet(t)
	markedLost(t, s.g.r, s.c, listenerwire.CatchupLostKept)
	s.g.put(s.g.key(native.TransferOpen, id.New(), ""))
	got := flaggedChallenge(t, s.c, native.ContextChallengeUnknown)
	if got.SessionTransfer != s.result.Transfer.ID || !at(got.SessionPlace, s.key.Commit.Transition.Place) || got.Transfer != nil || got.Place != nil || got.Accepted != nil || got.TransferTopics != nil || got.Restored != nil {
		t.Errorf("the challenge under another transfer key answered %s, want session_transfer with its place alone", jsonText(t, got))
	}
}

type movedTwice struct {
	g        *gate
	chain    moveChain
	t1, t2   string
	keyFails *atomic.Bool
}

func newMovedTwice(t *testing.T) movedTwice {
	t.Helper()
	r := newRig(t, rigConfig{})
	histories, logs, keyFails := catchuptest.NewHistories(), &logLines{}, &atomic.Bool{}
	a := r.start("a", 0, replicaConfig{histories: histories, logger: slog.New(slog.NewJSONHandler(logs, nil)), hooks: catchup.Hooks{
		TransferKeyReadFails: func(_ context.Context, sid string) error {
			if sid == rigSession && keyFails.Load() {
				return errors.New("the transfer key's leader did not answer")
			}
			return nil
		},
	}})
	return movedTwice{
		g:     &gate{t: t, r: r, a: a, histories: histories, logs: logs, sid: rigSession},
		chain: chainOf(t, histories, rigSession), t1: id.New(), t2: id.New(), keyFails: keyFails,
	}
}

func (m movedTwice) opens(transferID string) native.Transfer {
	m.g.t.Helper()
	m.g.keyState = native.TransferOpen
	return m.g.put(m.g.key(native.TransferOpen, transferID, ""))
}

func (m movedTwice) settles(transferID string) {
	m.g.t.Helper()
	m.g.keyState = native.TransferActivated
	m.g.put(m.g.key(native.TransferActivated, transferID, ""))
}

func (m movedTwice) activates(index int, key native.Transfer) (*contextClient, listenerwire.CatchupRegisterResult) {
	m.g.t.Helper()
	c, answer := m.g.register(index, nil)
	return c, m.g.activation(c, answer, key)
}

func (m movedTwice) movesToT1() (*contextClient, listenerwire.CatchupRegisterResult) {
	m.g.t.Helper()
	m.chain.toNative(m.t1, 10)
	return m.activates(0, m.opens(m.t1))
}

func (m movedTwice) movesToT2() native.Transfer {
	m.g.t.Helper()
	m.chain.toLegacy(15)
	m.chain.toNative(m.t2, 20)
	return m.opens(m.t2)
}

func (m movedTwice) restoredToT2(what string, got listenerwire.CatchupTailChallenge) {
	m.g.t.Helper()
	if got.SessionTransfer != m.t2 || !at(got.SessionPlace, 20) || !slices.Equal(got.TransferTopics, transferKeyTopics(m.g.t)) || got.Restored == nil || !*got.Restored ||
		got.Transfer != nil || got.Place != nil || got.Accepted != nil {
		m.g.t.Errorf("%s answered %s, want session_transfer %s at session_place 20, its key's topics and restored, with no transfer", what, jsonText(m.g.t, got), m.t2)
	}
}

func (m movedTwice) latchedAt(what string, got listenerwire.CatchupTailChallenge, transferID string, place uint64) {
	m.g.t.Helper()
	if got.SessionTransfer != transferID || !at(got.SessionPlace, place) || got.Restored != nil {
		m.g.t.Errorf("%s answered %s, want session_transfer %s at session_place %d from the latch and no restored", what, jsonText(m.g.t, got), transferID, place)
	}
}

func (m movedTwice) writesOnlyFences(what string, cs []*contextClient, check func()) {
	t, r, a := m.g.t, m.g.r, m.g.a
	t.Helper()
	fence := fenceSubject(t, rigSession)
	_, slot := slotRecord(t, r, rigSession)
	heads := make([]uint64, len(cs))
	for i, c := range cs {
		heads[i] = headRevision(t, r, c)
	}
	before, reads := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq, m.g.histories.Reads(rigSession)
	sent, pinned := len(a.subjects(t)), len(a.pinnedSubjects(t))
	check()
	if _, after := slotRecord(t, r, rigSession); after != slot {
		t.Errorf("%s moved the session's slot record from %d to %d", what, slot, after)
	}
	for i, c := range cs {
		if after := headRevision(t, r, c); after != heads[i] {
			t.Errorf("%s moved the head of %s from %d to %d", what, c.ctx, heads[i], after)
		}
	}
	onlyLandingSyncs(t, r, what, before, fence)
	for _, subject := range slices.Concat(a.subjects(t)[sent:], a.pinnedSubjects(t)[pinned:]) {
		if strings.HasPrefix(subject, "$KV.") && subject != fence && subject != native.ContextSyncKeySubject {
			t.Errorf("%s published on %s, want no key but the read fence's and the sync's", what, subject)
		}
	}
	if after := m.g.histories.Reads(rigSession); after != reads {
		t.Errorf("%s read the session's transition history %d times, want none", what, after-reads)
	}
}

// restore_r2: a flagged challenge names the session's activated transfer key in place of a latch
// that a restore of envoy_context_records alone removed or put back below the key's place. S
// activates T1, at 10 in its chain, on C0, and T2, at 20, on C1; each run has its own S.
func TestARestoredChallengeAnswersAnActivatedKeyAboveItsLatch(t *testing.T) {
	// The restore goes to before T1's activation, so the slot record holds no latch and each head is
	// lost: C0's flagged challenge names T2 from the key, and writes nothing but its read fences.
	t.Run("no latch", func(t *testing.T) {
		m := newMovedTwice(t)
		snapshot := snapshotBucket(t, m.g.r)
		c0, _ := m.movesToT1()
		c1, _ := m.activates(1, m.movesToT2())
		m.settles(m.t2)
		restoreBucketFrom(t, m.g.r, c0, snapshot, c1)
		landSync(t, m.g.r)
		latchIs(t, m.g.r, "the restore", rigSession, nil)
		const what = "C0's flagged challenge beside no latch"
		m.writesOnlyFences(what, []*contextClient{c0, c1}, func() {
			m.restoredToT2(what, flaggedChallenge(t, c0, native.ContextChallengeUnknown))
		})
	})
	// The restore goes to between the activations, after C1's registration under T1: the latch names
	// T1, C1's head is lost and C0's is unchanged. C1's challenge names T2 from the key, C0's
	// registered answer names T1 from the latch, and C1's registration that acknowledges its
	// challenge writes the latch back at T2's place and counts it once.
	t.Run("latch below the key", func(t *testing.T) {
		m := newMovedTwice(t)
		r := m.g.r
		c0, _ := m.movesToT1()
		c1, answer := m.g.register(1, nil)
		m.g.ordinary(c1, answer)
		snapshot := snapshotBucket(t, r)
		m.activates(1, m.movesToT2())
		m.settles(m.t2)
		restoreBucketFrom(t, r, c0, snapshot, c1)
		landSync(t, r)
		latchIs(t, r, "the restore", rigSession, &listenerwire.CatchupSlotLatch{Transfer: m.t1, Place: 10})
		lost := flaggedChallenge(t, c1, native.ContextChallengeUnknown)
		m.restoredToT2("C1's flagged challenge beside T1's latch", lost)
		kept := registeredTail(t, "C0's flagged tail check beside T1's latch", requestTail(t, c0, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})).Registration
		if kept.SessionTransfer != m.t1 || !at(kept.SessionPlace, 10) || kept.Transfer == nil || kept.Transfer.ID != m.t1 || !at(kept.Place, 10) {
			t.Errorf("C0's flagged tail check answered %s, want T1 %s at 10 from its head and from the latch", jsonText(t, kept), m.t1)
		}
		written := counter(t, m.g.a.service, catchup.TransferLatchWrittenBackSeries)
		again := admitted(t, "C1's registration that acknowledges its restored challenge", c1.registerWith(acknowledging(c1.registerRequest(betaTopic), lost.Challenge)))
		if again.Transfer != nil || again.Place != nil {
			t.Errorf("C1's registration answered %s, want an ordinary one", jsonText(t, again))
		}
		latchIs(t, r, "C1's registration", rigSession, &listenerwire.CatchupSlotLatch{Transfer: m.t2, Place: 20})
		if n := counter(t, m.g.a.service, catchup.TransferLatchWrittenBackSeries) - written; n != 1 {
			t.Errorf("C1's registration counted %d latch write-backs, want one", n)
		}
	})
	// With no restore the latch names T2 itself, so a context that never registered is answered from
	// the latch.
	t.Run("no restore", func(t *testing.T) {
		m := newMovedTwice(t)
		m.movesToT1()
		m.activates(1, m.movesToT2())
		m.settles(m.t2)
		m.latchedAt("C2's flagged challenge", flaggedChallenge(t, m.g.r.contextOf(1, rigSession, 2), native.ContextChallengeUnknown), m.t2, 20)
	})
	// T2's key is open above T1's latch, and restores nothing.
	t.Run("open key above the latch", func(t *testing.T) {
		m := newMovedTwice(t)
		m.movesToT1()
		m.movesToT2()
		got := flaggedChallenge(t, m.g.r.contextOf(1, rigSession, 2), native.ContextChallengeUnknown)
		m.latchedAt("C2's flagged challenge under an open key", got, m.t1, 10)
		if got.TransferTopics != nil {
			t.Errorf("C2's flagged challenge under T2's key answered transfer_topics %v, want none beside T1", got.TransferTopics)
		}
	})
	// The activated key names another session: it restores nothing and gives no topics, so the
	// challenge answers the slot record as it stands, which holds no latch.
	t.Run("a key of another session", func(t *testing.T) {
		m := newMovedTwice(t)
		m.g.r.contextOf(1, rigSession, 0).registered()
		m.chain.toNative(m.t1, 10)
		m.g.keyState = native.TransferActivated
		foreign := m.g.key(native.TransferActivated, m.t1, "")
		foreign.SessionID = "ses_catchup_other"
		m.g.put(foreign)
		latchIs(t, m.g.r, "a registration before any move", rigSession, nil)
		got := flaggedChallenge(t, m.g.r.contextOf(1, rigSession, 2), native.ContextChallengeUnknown)
		if got.Restored != nil || got.SessionTransfer != "" || got.SessionPlace != nil || got.TransferTopics != nil || got.Transfer != nil {
			t.Errorf("C2's flagged challenge under a key of another session answered %s, want no transfer, no topics and no restored", jsonText(t, got))
		}
	})
	// The read of the transfer key fails: the flagged check answers unavailable alone, and an
	// unflagged one, which reads no key, its challenge.
	t.Run("the key read fails", func(t *testing.T) {
		m := newMovedTwice(t)
		m.movesToT1()
		m.activates(1, m.movesToT2())
		m.settles(m.t2)
		c2 := m.g.r.contextOf(1, rigSession, 2)
		m.keyFails.Store(true)
		answer := requestTail(t, c2, listenerwire.CatchupTailRequest{RequestID: newRequestID(), RegistrationSet: new(true)})
		if answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalUnavailable || answer.Result != nil || answer.Challenge != nil {
			t.Errorf("the flagged check whose key read failed answered %s, want unavailable with neither result nor challenge", jsonText(t, answer))
		}
		tailChallenge(t, "the unflagged check while the key read fails", native.ContextChallengeUnknown, requestTail(t, c2, listenerwire.CatchupTailRequest{RequestID: newRequestID()}))
	})
	// The restore goes to after C0's retirement and before C1's registration, so C0's retired head is
	// unchanged: its challenge carries its own ended activation, T1 at 10, beside T2 at 20 from the
	// key, and no transfer_topics.
	t.Run("retired activating head", func(t *testing.T) {
		m := newMovedTwice(t)
		r := m.g.r
		c0, activated := m.movesToT1()
		c0.retired()
		snapshot := snapshotBucket(t, r)
		c1, _ := m.activates(1, m.movesToT2())
		m.settles(m.t2)
		restoreBucketFrom(t, r, c0, snapshot, c1)
		landSync(t, r)
		latchIs(t, r, "the restore", rigSession, &listenerwire.CatchupSlotLatch{Transfer: m.t1, Place: 10})
		got := flaggedChallenge(t, c0, native.ContextChallengeRetired)
		if !reflect.DeepEqual(got.Transfer, activated.Transfer) || !at(got.Place, 10) || !slices.Equal(got.Accepted, activated.Accepted) ||
			got.SessionTransfer != m.t2 || !at(got.SessionPlace, 20) || got.Restored == nil || !*got.Restored || got.TransferTopics != nil {
			t.Errorf("C0's retired challenge answered %s, want T1 %s at 10 with its accepted set, session_transfer %s at 20, restored, and no transfer_topics", jsonText(t, got), m.t1, m.t2)
		}
	})
}
