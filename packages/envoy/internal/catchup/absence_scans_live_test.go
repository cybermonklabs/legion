//go:build natslive

package catchup_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestARetirementWhoseEvidenceScanAnswersNoMessageIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	cut := c.retired()
	h := landedHead(t, r, c)
	subject := c.contextSubject()
	missed, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0
	})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	tailUnavailable(t, "the retirement whose retained record the evidence scan missed", c.tailCheck())
	if missed.Load() == 0 {
		t.Fatal("the evidence scan read no record")
	}
	committedNothing(t, r, c, "the incomplete evidence scan", h.Revision, before)
	restore()
	answer := c.tailCheck()
	if answer.Challenge == nil || answer.Challenge.Challenge.Reason != "retired" || answer.Challenge.Challenge.Retirement == nil || answer.Challenge.Challenge.Retirement.Seq != cut {
		t.Fatalf("the complete evidence scan answered %+v, want a retired challenge at %d", answer, cut)
	}
}

func TestARegistrationWhoseCarryingRecordScanAnswersNoMessageIsNotConfirmed(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, accepted, cut := unconfirmedRegistration(t, r, c)
	h := r.writer.Head(c.sid, c.ctx)
	value := *h.Value
	value.Registration.Identity.Revision = new(accepted)
	value.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	revision := r.writer.WriteHead(c.sid, c.ctx, value, h.Revision)
	r.writer.Landed(c.sid, c.ctx, revision)
	a := r.start("a", 0, replicaConfig{})
	subject := c.contextSubject()
	missed, restore := missPinnedReads(t, a, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0
	})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	tailUnavailable(t, "the registration whose carrying-record scan stopped early", c.tailCheck())
	if missed.Load() == 0 {
		t.Fatal("the carrying-record scan read no record")
	}
	committedNothing(t, r, c, "the incomplete carrying-record scan", revision, before)
	if got := r.writer.Head(c.sid, c.ctx); got.Value.Registration.ContextRetirementPair != nil {
		t.Fatalf("the incomplete scan confirmed the registration at %d", got.Value.Registration.Seq)
	}
	restore()
	answer := c.tailCheck()
	if answer.Result == nil || answer.Result.Registration.Seq != cut {
		t.Fatalf("the complete scan answered %+v, want the original registration at %d", answer, cut)
	}
}

func TestARetryWhoseIndexScanStopsBeforeItsOwnRecordIsUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("writer", 0, replicaConfig{})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	change := newChangeID()
	result, refusal := c.followAs(change, betaTopic)
	cut := stored(t, "the follow", result, refusal)
	c.unfollowed(betaTopic)
	stopReplica(t, a)
	reader := r.start("fresh-reader", 2, replicaConfig{})
	subject := c.contextSubject()
	missed, restore := missPinnedReads(t, reader, func(read bus.StreamRead) bool {
		return read.Stream == bus.Stream && read.Subject == subject && read.Seq != 0 && read.Seq <= cut
	})
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	result, refusal = c.followAs(change, betaTopic)
	contextRefusedAs(t, "the retry whose index scan stopped before its own record", native.ContextRefusalUnavailable, result, refusal)
	if missed.Load() == 0 {
		t.Fatal("the retry did not scan its head subject")
	}
	committedNothing(t, r, c, "the incomplete index scan", revision, before)
	restore()
	result, refusal = c.followAs(change, betaTopic)
	if got := stored(t, "the retry after the complete index scan", result, refusal); got != cut {
		t.Fatalf("the retry answered %d, want the original follow at %d", got, cut)
	}
	committedNothing(t, r, c, "the completed index scan", revision, before)
}

func TestEverySourcedLandingDecisionRejectsARecoveryChangeAcrossItsRead(t *testing.T) {
	for _, kind := range []string{"sync", "collector", "tail_check"} {
		t.Run(kind, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			a := r.start("a", 0, replicaConfig{})
			syncNow(t, r)
			revision := syncPut(t, r)
			landSync(t, r)
			revision = syncPut(t, r)
			var changed atomic.Bool
			restore := catchup.AnswerStoreReadsForTest(a.service, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				msg, err := leader()
				if err == nil && read.Stream == bus.Stream && (read.Subject == native.ContextSyncSubject || read.Subject == native.ContextPrefix+">") && changed.CompareAndSwap(false, true) {
					r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-landing-read-recovery", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "notifications-after-landing-read", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
				}
				return msg, err
			})
			t.Cleanup(restore)
			got, held, err := catchup.SourcedLandingDecisionForTest(context.Background(), a.service, kind, revision)
			if !changed.Load() {
				t.Fatal("the landing decision read no sourced record")
			}
			if err == nil {
				t.Fatalf("%s decided revision %d, held %v across a recovery change, want unavailable", kind, got, held)
			}
			restore()
			got, held, err = catchup.SourcedLandingDecisionForTest(testnats.Context(t), a.service, kind, revision)
			if err != nil || !held || got < revision {
				t.Fatalf("%s under unchanged recovery state answered %d, held %v, %v; want at least %d", kind, got, held, err, revision)
			}
		})
	}
}
