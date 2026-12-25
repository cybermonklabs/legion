//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// committedNothing fails t unless the registration what committed nothing on c: the head key is at
// revision as before, and the bucket stored nothing after before but the landing wait's sync.
func committedNothing(t *testing.T, r *rig, c *contextClient, what string, revision, before uint64) {
	t.Helper()
	if got := headRevision(t, r, c); got != revision {
		t.Errorf("%s moved the head from %d to %d", what, revision, got)
	}
	onlyLandingSyncs(t, r, what, before)
}

// fencedNothing is committedNothing for what, whose unknown answers each wait for one read fence
// over the head they answer from (R7): the bucket may also store the session's read-fence key, and
// fences, which counts that key's writes from before what (publishesOn), counts want of them.
func fencedNothing(t *testing.T, r *rig, c *contextClient, what string, revision, before uint64, fences func() int, want int) {
	t.Helper()
	if got := headRevision(t, r, c); got != revision {
		t.Errorf("%s moved the head from %d to %d", what, revision, got)
	}
	onlyLandingSyncs(t, r, what, before, fenceSubject(t, c.sid))
	if got := fences(); got != want {
		t.Errorf("%s wrote %d read fences, want %d: one for each unknown answer", what, got, want)
	}
}

// replacedBy fails t unless result is the commit of request, the registration in force of c's head
// with no lost member and its confirmation.
func replacedBy(t *testing.T, r *rig, c *contextClient, what string, request listenerwire.CatchupRegisterRequest, result listenerwire.CatchupRegisterResult) {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	if result.Commit.Change != request.Change || h.Value == nil || h.Value.Registration.ID != request.Change || h.Value.Lost != "" || h.Value.Registration.ContextRetirementPair == nil {
		t.Errorf("%s answered %+v and left the head %+v, want the registration %s in force, confirmed, with no lost member", what, result.Commit, h, request.Change)
	}
}

// challengeOf sends request on c and fails t unless it is answered a challenge that commits
// nothing; it returns the challenge. An unknown challenge writes one read fence over the head it
// answered from (R7), and every other none.
func challengeOf(t *testing.T, r *rig, c *contextClient, what string, request listenerwire.CatchupRegisterRequest) native.ContextChallenge {
	t.Helper()
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	challenge := challenged(t, what, c.registerWith(request))
	want := 0
	if challenge.Challenge.Reason == native.ContextChallengeUnknown {
		want = 1
	}
	fencedNothing(t, r, c, what, revision, before, fences, want)
	return challenge
}

// sameButAt reports whether two bindings are equal in every field but at.
func sameButAt(a, b native.ContextBinding) bool {
	a.At = b.At
	return a.Context == b.Context && a.Generation == b.Generation && a.Revision == b.Revision && a.State == b.State &&
		a.History == b.History && a.Reason == b.Reason && (a.Retirement == nil) == (b.Retirement == nil) &&
		(a.Retirement == nil || *a.Retirement == *b.Retirement)
}

// collectHead writes the collection's delete marker of c's head key, conditional on its revision,
// with ttl as its time to live.
func collectHead(t *testing.T, r *rig, c *contextClient, ttl string) {
	t.Helper()
	key := catchuptest.HeadKey(t, c.sid, c.ctx)
	marker := bus.SubjectWrite{Subject: key, Header: map[string][]string{"KV-Operation": {"DEL"}, "Nats-TTL": {ttl}}}
	if _, err := (&bus.Client{Conn: r.operator}).PublishIfLastSubjectSequence(testnats.Context(t), catchuptest.ContextRecordsStream, marker, "", r.writer.Head(c.sid, c.ctx).Revision); err != nil {
		t.Fatal(err)
	}
}

// A registration replaces a context in a recovery state only with acknowledges set to the binding
// of the challenge that state gives, equal in every field but at, the context's own ckey included,
// with at at most 72 hours before step 2's read: each row is a schedule of case (25), on a session
// and a replica of its own, with a test client sending what a library sends and no library running.
func TestOnlyAnAcknowledgedRegistrationReplacesARecoveryStateInCases25aTo25e(t *testing.T) {
	replacesARecoveryState(t, []replacementRow{
		{"(25a) and (25b) a registration that resolves unknown", func(t *testing.T, r *rig, sid string) {
			c := r.contextOf(1, sid, 0)
			unresolvedRegistration(t, r, c)
			r.start("a", 0, replicaConfig{})
			request := c.registerRequest()
			challenge := challengeOf(t, r, c, "the registration without acknowledges", request)
			acknowledged := acknowledging(request, challenge.Challenge)
			result := admitted(t, "the acknowledged registration", c.registerWith(acknowledged))
			replacedBy(t, r, c, "the acknowledged registration", acknowledged, result)
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			again := admitted(t, "the acknowledged registration sent again", c.registerWith(retryOf(acknowledged)))
			if !sameCommit(again.Commit, result.Commit) {
				t.Errorf("the acknowledged registration sent again answered %+v, want its committed change's %+v", again.Commit, result.Commit)
			}
			committedNothing(t, r, c, "the acknowledged registration sent again", revision, before)
		}},
		{"(25c) a second client's unequal registration commits first and the first acknowledgement moves", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			first, second := r.contextOf(1, sid, 0), r.contextOf(2, sid, 0)
			firstRequest := first.registerRequest(alphaTopic)
			held := challengeOf(t, r, first, "the first client's registration", firstRequest)
			secondRequest := second.registerRequest(betaTopic)
			own := challengeOf(t, r, second, "the second client's registration", secondRequest)
			secondAcknowledged := acknowledging(secondRequest, own.Challenge)
			replacedBy(t, r, second, "the second client's acknowledged registration", secondAcknowledged, admitted(t, "the second client's acknowledged registration", second.registerWith(secondAcknowledged)))
			firstAcknowledged := acknowledging(firstRequest, held.Challenge)
			revision, before := r.writer.Head(first.sid, first.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			moved := first.registerWith(firstAcknowledged)
			if moved.Refusal == nil || moved.Refusal.Refused != native.ContextRefusalRegistrationMoved || moved.Refusal.Change != firstAcknowledged.Change {
				t.Errorf("the first client's acknowledged registration over a registered context answered %+v, want registration_moved", moved)
			}
			committedNothing(t, r, first, "the first client's moved acknowledgement", revision, before)
			if accepted := r.writer.Head(first.sid, first.ctx).Value.Registration.Accepted; len(accepted) != 1 || accepted[0] != topicDigests(t, []string{betaTopic})[0] {
				t.Errorf("the moved acknowledgement left accepted %v, want the second client's beta", accepted)
			}
		}},
		{"(25d) an acknowledgement of E1 after a restore gave E2", func(t *testing.T, _ *rig, _ string) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{})
			first, second := r.contextOf(1, rigSession, 0), r.contextOf(2, rigSession, 0)
			firstRequest := first.registerRequest(alphaTopic)
			e1 := challengeOf(t, r, first, "the first client's registration", firstRequest)
			second.registered(alphaTopic)
			(resolutionState{c: second, expireThrough: r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, r)
			r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-e2", PreviousStreamID: "test-written-archive", StreamID: "restored-from-an-archive", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
			e2 := challengeOf(t, r, first, "the late acknowledgement of E1", acknowledging(firstRequest, e1.Challenge))
			if e2.Challenge.Reason != native.ContextChallengeUnknown || e2.Challenge.Revision != r.writer.Head(first.sid, first.ctx).Revision || sameButAt(e1.Challenge, e2.Challenge) {
				t.Errorf("the late acknowledgement of E1 %+v was answered %+v, want E2's unknown challenge of the registration R1 left", e1.Challenge, e2.Challenge)
			}
		}},
		{"(25e) an acknowledgement made stale by another client's unequal registration", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			first, second := r.contextOf(1, sid, 0), r.contextOf(2, sid, 0)
			firstRequest := first.registerRequest(betaTopic)
			held := challengeOf(t, r, first, "the first client's registration", firstRequest)
			second.registered(alphaTopic)
			second.registered(betaTopic)
			inForce := r.writer.Head(second.sid, second.ctx).Value.Registration.ID
			revision, before := r.writer.Head(first.sid, first.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			moved := first.registerWith(acknowledging(firstRequest, held.Challenge))
			if moved.Refusal == nil || moved.Refusal.Refused != native.ContextRefusalRegistrationMoved {
				t.Errorf("the stale acknowledgement of a registration equal to the one in force answered %+v, want registration_moved over %s", moved, inForce)
			}
			committedNothing(t, r, first, "the stale acknowledgement", revision, before)
		}},
		{"(25e) an acknowledgement after a collection of a retired head", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, sid, 0)
			c.registered(alphaTopic)
			c.retired()
			request := c.registerRequest(alphaTopic)
			held := challengeOf(t, r, c, "the registration of the retired context", request)
			collectHead(t, r, c, "72h")
			fresh := challengeOf(t, r, c, "the acknowledgement after the collection", acknowledging(request, held.Challenge))
			if fresh.Challenge.Reason != native.ContextChallengeUnknown || fresh.Challenge.Revision != r.writer.Head(c.sid, c.ctx).Revision {
				t.Errorf("the acknowledgement after the collection was answered %+v, want the collected head's unknown challenge", fresh.Challenge)
			}
		}},
		{"(25e) an acknowledgement after a restore of the bucket that reuses revisions", func(t *testing.T, _ *rig, _ string) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			request := c.registerRequest(alphaTopic)
			held := challengeOf(t, r, c, "the registration of a new context", request)
			writeBucketRecovery(t, r, r.writer.ContextRecordsIdentity(), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq, 2)
			fresh := challengeOf(t, r, c, "the acknowledgement after the bucket's restore", acknowledging(request, held.Challenge))
			if fresh.Challenge.Revision != held.Challenge.Revision || fresh.Challenge.Generation == held.Challenge.Generation {
				t.Errorf("the acknowledgement of %+v after the bucket's restore was answered %+v, want the challenge of the same revision under the new generation", held.Challenge, fresh.Challenge)
			}
		}},
		{"(25e) an acknowledgement whose at is more than 72 hours old", func(t *testing.T, r *rig, sid string) {
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, sid, 0)
			request := c.registerRequest(alphaTopic)
			held := challengeOf(t, r, c, "the registration of a new context", request)
			clock.advance(72*time.Hour + time.Minute)
			fresh := challengeOf(t, r, c, "the acknowledgement older than 72 hours", acknowledging(request, held.Challenge))
			if !sameButAt(fresh.Challenge, held.Challenge) || !fresh.Challenge.At.After(held.Challenge.At.Add(72*time.Hour)) {
				t.Errorf("the acknowledgement of %+v was answered %+v, want the same binding read more than 72 hours later", held.Challenge, fresh.Challenge)
			}
		}},
	})
}

func TestOnlyAnAcknowledgedRegistrationReplacesARecoveryStateInCase24h(t *testing.T) {
	for _, row := range []struct{ name, history string }{
		{"(24h) an equal registration over (24d) with the records above 33 expired", "24h unknown expired above 33"},
		{"(24h) an equal registration over an excluded confirmation", "24h unknown excluded confirmation"},
		{"(24h) an equal registration over an unreached confirmation", "24h unknown unreached confirmation"},
		{"(24h) an equal registration over a restore from an archive of an earlier identity", "24h unknown archive of an earlier identity"},
	} {
		t.Run(row.name, func(t *testing.T) { equalRegistrationOver(t, newRig(t, rigConfig{}), row.history) })
	}
}

func TestOnlyAnAcknowledgedRegistrationReplacesARecoveryStateInCase25h(t *testing.T) {
	replacesARecoveryState(t, []replacementRow{
		{"(25h) a missing head of a new context", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, sid, 0)
			request := c.registerRequest(alphaTopic)
			challenge := challengeOf(t, r, c, "the registration of a new context", request)
			acknowledged := acknowledging(request, challenge.Challenge)
			replacedBy(t, r, c, "the acknowledged registration of a new context", acknowledged, admitted(t, "the acknowledged registration", c.registerWith(acknowledged)))
		}},
		{"(25h) a missing head of a collected context", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, sid, 0)
			c.registered(alphaTopic)
			c.retired()
			collectHead(t, r, c, "72h")
			request := c.registerRequest(alphaTopic)
			challenge := challengeOf(t, r, c, "the registration of a collected context", request)
			acknowledged := acknowledging(request, challenge.Challenge)
			replacedBy(t, r, c, "the acknowledged registration of a collected context", acknowledged, admitted(t, "the acknowledged registration", c.registerWith(acknowledged)))
		}},
		{"(25h) second history: registered, retired, collected and registered again", func(t *testing.T, r *rig, sid string) {
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, sid, 0)
			request := c.registerRequest(alphaTopic)
			first := challengeOf(t, r, c, "the first registration", request)
			acknowledged := acknowledging(request, first.Challenge)
			admitted(t, "the first acknowledged registration", c.registerWith(acknowledged))
			c.retired()
			collectHead(t, r, c, "1s")
			testwait.Until(t, "the head's delete marker to expire", func() (uint64, bool) {
				h := r.writer.Head(c.sid, c.ctx)
				return h.Revision, h.Revision == 0
			})
			early := challengeOf(t, r, c, "the registration again without acknowledges, within 72 hours of the first acknowledgement", c.registerRequest(alphaTopic))
			if !sameButAt(first.Challenge, early.Challenge) || early.Challenge.At.Equal(first.Challenge.At) {
				t.Errorf("the challenge of the registration again %+v, want the first %+v in every field but at", early.Challenge, first.Challenge)
			}
			// The first binding can come back only once a retirement, a collection and its marker's
			// expiry have each taken 72 hours, which the test's 1-second marker skips.
			clock.advance(72*time.Hour + time.Minute)
			again := c.registerRequest(alphaTopic)
			second := challengeOf(t, r, c, "the registration again without acknowledges", again)
			if !sameButAt(first.Challenge, second.Challenge) || !second.Challenge.At.After(first.Challenge.At.Add(72*time.Hour)) {
				t.Errorf("the second challenge %+v, want the first %+v in every field but at, read more than 72 hours later", second.Challenge, first.Challenge)
			}
			stale := challengeOf(t, r, c, "the registration again acknowledging the first binding", acknowledging(again, first.Challenge))
			if !sameButAt(stale.Challenge, second.Challenge) {
				t.Errorf("the acknowledgement of the first binding %+v was answered %+v, want the second challenge %+v again", first.Challenge, stale.Challenge, second.Challenge)
			}
			acknowledged = acknowledging(again, second.Challenge)
			replacedBy(t, r, c, "the registration again acknowledging the second binding", acknowledged, admitted(t, "the registration again", c.registerWith(acknowledged)))
		}},
	})
}

func TestOnlyAnAcknowledgedRegistrationReplacesARecoveryStateInCases25fTo25n(t *testing.T) {
	replacesARecoveryState(t, []replacementRow{
		{"(25f) an owner's retirement lands between the first request and step 2", func(t *testing.T, r *rig, sid string) {
			heldRegistration(t, r, sid, native.ContextChallengeRetired, func(c *contextClient, h catchuptest.StoredHead) {
				v := *h.Value
				v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
				v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
				v.Retirement = &listenerwire.CatchupHeadRetirement{Term: 1, Revision: h.Revision}
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
			})
		}},
		{"(25f) a restore's loss mark lands between the first request and step 2", func(t *testing.T, r *rig, sid string) {
			heldRegistration(t, r, sid, native.ContextChallengeUnknown, func(c *contextClient, h catchuptest.StoredHead) {
				v := *h.Value
				v.Lost = listenerwire.CatchupLostKept
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
			})
		}},
		{"(25f) a collection lands between the first request and step 2", func(t *testing.T, r *rig, sid string) {
			heldRegistration(t, r, sid, native.ContextChallengeUnknown, func(c *contextClient, h catchuptest.StoredHead) {
				collectHead(t, r, c, "72h")
			})
		}},
		{"(25j) a found change id over a lost head, acknowledged under a new change id", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			c, request, challenge := foundOverALostHead(t, r, sid)
			acknowledged := acknowledging(request, challenge.Challenge)
			replacedBy(t, r, c, "the acknowledged registration under a new change id", acknowledged, admitted(t, "the acknowledged registration", c.registerWith(acknowledged)))
		}},
		{"(25j) a found change id over a lost head, acknowledged under the old change id", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			c, request, challenge := foundOverALostHead(t, r, sid)
			old := retryOf(request)
			old.Acknowledges = &challenge.Challenge
			again := challengeOf(t, r, c, "the acknowledgement under the old change id", old)
			if !sameButAt(again.Challenge, challenge.Challenge) {
				t.Errorf("the acknowledgement under the old change id was answered %+v, want the challenge again %+v", again.Challenge, challenge.Challenge)
			}
		}},
		{"(25l) an acknowledged registration's commit at a full bucket", func(t *testing.T, _ *rig, _ string) {
			r := newRig(t, rigConfig{store: limitedContextRecords})
			c := r.contextOf(1, rigSession, 0)
			var armed atomic.Bool
			var free func()
			var before, revision uint64
			r.start("full", 0, replicaConfig{hooks: catchup.Hooks{RecordWriting: func(_ context.Context, subject string) {
				if subject == c.contextSubject() && armed.CompareAndSwap(true, false) {
					revision = r.writer.Head(c.sid, c.ctx).Revision
					free = fillContextRecords(t, r)
					before = r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
				}
			}}})
			request := c.registerRequest()
			request = acknowledging(request, challenged(t, "the registration before the full commit", c.registerWith(request)).Challenge)
			armed.Store(true)
			answer := c.registerWith(request)
			if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable || answer.Refusal.RetryAfterMs != 1000 {
				t.Fatalf("full commit answered %+v", answer)
			}
			if n := commitsOf(r, c, request.Change); n != 0 {
				t.Fatalf("full commit stored %d commits", n)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Revision != revision || h.Creation == nil {
				t.Errorf("refused commit left the head %+v, want the creation record its attempt stored at %d", h, revision)
			}
			if got := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; got != before {
				t.Errorf("refused commit moved last sequence from %d to %d", before, got)
			}
			free()
			// The creation record that the refused attempt stored binds another state than the one
			// its retry acknowledges, so the retry classifies again and is challenged (R7).
			const retry = "the acknowledged retry after room frees"
			again := challengeOf(t, r, c, retry, retryOf(request))
			if again.Challenge.Reason != native.ContextChallengeUnknown {
				t.Errorf("%s was answered %+v, want the creation record's unknown challenge", retry, again.Challenge)
			}
			bindsHead(t, r, c, retry, again)
			acknowledged := acknowledging(request, again.Challenge)
			replacedBy(t, r, c, "the acknowledgement of the creation record", acknowledged, admitted(t, "the acknowledgement of the creation record", c.registerWith(acknowledged)))
			if refused, committed := commitsOf(r, c, request.Change), commitsOf(r, c, acknowledged.Change); refused != 0 || committed != 1 {
				t.Fatalf("the refused change stored %d commits and its acknowledgement %d, want none and one", refused, committed)
			}
		}},
		{"(25m) a manifest meets an unconfirmed head whose registration resolves unknown", func(t *testing.T, r *rig, sid string) {
			c := r.contextOf(1, sid, 0)
			_, revision, seq := unconfirmedRegistration(t, r, c)
			v := *r.writer.Head(c.sid, c.ctx).Value
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: resolutionStream(t, "archive")}}
			revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
			(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			manifestMeetsARecoveryState(t, r, c, clock)
		}},
		{"(25m) a manifest whose staged parts wait to be copied meets a lost head", func(t *testing.T, r *rig, sid string) {
			c := r.contextOf(1, sid, 0)
			creation := r.writer.WriteHead(c.sid, c.ctx, listenerwire.CatchupContextCreation{Create: true}, 0)
			identity := listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}
			lost := listenerwire.CatchupContextHead{
				Status: listenerwire.CatchupStatusRegistered, StatusBefore: listenerwire.CatchupStatusUnknown,
				Registration: listenerwire.CatchupHeadRegistration{ID: newChangeID(), Identity: identity, Accepted: []string{}, Watermark: listenerwire.CatchupHeadWatermark{MailboxStreamID: r.writer.MailboxIdentity(), ContextWatermark: native.ContextWatermark{Seq: r.writer.MailboxTail(), At: time.Now()}}},
				Follows:      []string{}, Change: listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: identity, Kind: listenerwire.CatchupChangeRegistration, Topics: []listenerwire.CatchupHeadTouch{}},
				Parts: 1,
				Lost:  listenerwire.CatchupLostKept,
			}
			lost.Change.ID = lost.Registration.ID
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, creation))
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			manifestMeetsARecoveryState(t, r, c, clock)
		}},
		{"(25n) another context's binding replaces nothing", func(t *testing.T, r *rig, sid string) {
			r.start("a", 0, replicaConfig{})
			c1, c2 := r.contextOf(1, sid, 0), r.contextOf(1, sid, 1)
			bound := challengeOf(t, r, c1, "the first context's registration", c1.registerRequest(alphaTopic))
			request := c2.registerRequest(alphaTopic)
			request.Acknowledges = &bound.Challenge
			own := challengeOf(t, r, c2, "the second context's registration acknowledging the first's binding", request)
			ckey, err := native.ContextCkey(c2.sid, c2.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if own.Challenge.Context != ckey || own.Challenge.Context == bound.Challenge.Context || own.Challenge.Revision != 0 {
				t.Errorf("the second context was answered %+v, want its own challenge of no head key", own.Challenge)
			}
		}},
	})
}

// replacementRow is one schedule of case (25), run on a session and a replica of its own, on the
// rig its test's rows share or on one the row makes. The rows run as three tests of their own, so
// the shards of catchup_natslive_test share the slowest of them out.
type replacementRow struct {
	name string
	run  func(t *testing.T, r *rig, sid string)
}

func replacesARecoveryState(t *testing.T, rows []replacementRow) {
	var sessions []string
	for i := range rows {
		sessions = append(sessions, fmt.Sprintf("ses_replacement_%02d", i))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) { row.run(t, r.on(t), sessions[i]) })
	}
}

// equalRegistrationOver runs a (24h) row on the unknown history of resolution fixture history: the
// registration of the context's accepted set sent without acknowledges is answered the unknown
// challenge that binds the head and commits nothing, and only that registration sent again with
// acknowledges set to the challenge's binding commits a new registration, whose accepted set is the
// old one's.
func equalRegistrationOver(t *testing.T, r *rig, history string) {
	c := testWrittenResolution(t, r, history).c
	r.start("a", 0, replicaConfig{})
	request := c.registerRequest()
	const what = "the equal registration without acknowledges"
	challenge := challengeOf(t, r, c, what, request)
	if challenge.Challenge.Reason != native.ContextChallengeUnknown {
		t.Errorf("%s was answered %+v, want an unknown challenge", what, challenge.Challenge)
	}
	bindsHead(t, r, c, what, challenge)
	acknowledged := acknowledging(request, challenge.Challenge)
	result := admitted(t, "the equal registration with acknowledges", c.registerWith(acknowledged))
	replacedBy(t, r, c, "the equal registration with acknowledges", acknowledged, result)
	if accepted := r.writer.Head(c.sid, c.ctx).Value.Registration.Accepted; len(accepted) != 0 {
		t.Errorf("the new registration accepts %v, want the old one's empty set", accepted)
	}
}

// heldRegistration runs a (25f) row: a registered context is sent a registration without
// acknowledges that follows one more topic. Its step 1 stores that topic's text, and its next
// attempt's step 2 commit is held at the replica's RecordWriting hook while land writes a recovery
// state, so the recovery state lands after step 1's stores and after the class that commit was
// read on. Once the hold ends the commit is refused, and the attempt after it answers the challenge
// of reason, commits nothing and collects nothing, writing only the read fence that an unknown
// challenge waits for.
func heldRegistration(t *testing.T, r *rig, sid, reason string, land func(c *contextClient, h catchuptest.StoredHead)) {
	t.Helper()
	hold := newBucketHold()
	t.Cleanup(hold.end)
	r.start("held", 2, replicaConfig{hooks: catchup.Hooks{RecordWriting: hold.writing}})
	c := r.contextOf(2, sid, 0)
	c.registered(alphaTopic)
	digest := topicDigests(t, []string{betaTopic})[0]
	text, err := native.ContextTopicKeySubject(c.sid, c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	textKey, err := native.ContextTopicKey(c.sid, c.ctx, digest)
	if err != nil {
		t.Fatal(err)
	}
	hold.arm(c.contextSubject())
	answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, c.registerRequest(alphaTopic, betaTopic)))
	testwait.Receive(t, "the registration's step 2 to reach its commit", hold.reached)
	if _, held := collectionKey(t, r, textKey); !held {
		t.Fatalf("the registration reached its commit with no text of beta under %s, want step 1's store before it", textKey)
	}
	land(c, r.writer.Head(c.sid, c.ctx))
	landed, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	hold.end()
	got := testwait.Receive(t, "the held registration's answer", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	challenge := challenged(t, "the registration whose step 2 follows a recovery state", got.answer)
	if challenge.Challenge.Reason != reason || challenge.Challenge.Revision != landed {
		t.Errorf("the held registration was answered %+v, want the %s challenge of the state at %d", challenge.Challenge, reason, landed)
	}
	if h := r.writer.Head(c.sid, c.ctx); h.Revision != landed {
		t.Errorf("the held registration moved the head from %d to %d", landed, h.Revision)
	}
	onlyLandingSyncs(t, r, "the held registration", before, text, fenceSubject(t, c.sid))
	want := 0
	if reason == native.ContextChallengeUnknown {
		want = 1
	}
	if got := fences(); got != want {
		t.Errorf("the held registration wrote %d read fences, want %d", got, want)
	}
}

// foundOverALostHead registers a context, writes a loss mark over its registration, and sends the
// registration again under its own change id, whose step 2 finds its change and answers the lost
// head's challenge (case 25j). It returns the context, the registration and the challenge.
func foundOverALostHead(t *testing.T, r *rig, sid string) (*contextClient, listenerwire.CatchupRegisterRequest, native.ContextChallenge) {
	t.Helper()
	c := r.contextOf(1, sid, 0)
	answer, request := c.admit(c.registerRequest(alphaTopic))
	admitted(t, "the registration", answer)
	h := r.writer.Head(c.sid, c.ctx)
	lost := *h.Value
	lost.Lost = listenerwire.CatchupLostKept
	r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, h.Revision))
	challenge := challengeOf(t, r, c, "the registration sent again over the lost head", retryOf(request))
	if challenge.Challenge.Reason != native.ContextChallengeUnknown {
		t.Fatalf("the registration sent again over the lost head was answered %+v, want an unknown challenge", challenge.Challenge)
	}
	return c, request, challenge
}

// manifestMeetsARecoveryState sends c a registration in parts, a topic text and the context's
// staged authority parts, moves the replica's clock past the age at which a change stores its texts
// again, so the text's key is old enough for a store to write it, and then sends its manifest. It
// fails t unless the manifest is answered the challenge with no confirmation, witness record, copy of
// a staged part or store again of a text (case 25m).
func manifestMeetsARecoveryState(t *testing.T, r *rig, c *contextClient, clock *collectionClock) {
	t.Helper()
	change := newChangeID()
	text, err := listenerwire.EncodeCatchupTopicText(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
	parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
	if err != nil {
		t.Fatal(err)
	}
	for n, part := range parts {
		sendContextPart(c, listenerwire.CatchupVerbRegister, change, native.ContextPartItem{Kind: native.ContextPartStagedAuthorityPart, Index: uint64(n), Bytes: part})
	}
	authority, err := native.ContextAuthorityKeySubject(c.sid, c.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	authorityBefore, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, authority)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		t.Fatal(err)
	}
	topicKey, err := native.ContextTopicKey(c.sid, c.ctx, topicDigests(t, []string{alphaTopic})[0])
	if err != nil {
		t.Fatal(err)
	}
	textBefore, held := collectionKey(t, r, topicKey)
	if !held {
		t.Fatalf("the part request stored no text under %s", topicKey)
	}
	clock.advance(catchup.TextRestoreAge + time.Hour)
	revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	manifest := manifestBody(t, change, native.ContextChangeRegistration, uint64(len(parts)), alphaTopic)
	answer := askContext[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, manifest)
	challenge := challenged(t, "the manifest that meets a recovery state", answer)
	if challenge.Challenge.Revision != revision {
		t.Errorf("the manifest was answered %+v, want the challenge of the head at %d", challenge.Challenge, revision)
	}
	if textAfter, _ := collectionKey(t, r, topicKey); textAfter.Sequence != textBefore.Sequence {
		t.Errorf("the manifest that meets a recovery state stored the text %s again, at %d after %d", topicKey, textAfter.Sequence, textBefore.Sequence)
	}
	want := 0
	if challenge.Challenge.Reason == native.ContextChallengeUnknown {
		want = 1
	}
	fencedNothing(t, r, c, "the manifest that meets a recovery state", revision, before, fences, want)
	authorityAfter, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, authority)
	if err != nil && !errors.Is(err, bus.ErrNoMessage) {
		t.Fatal(err)
	}
	if authorityAfter.Sequence != authorityBefore.Sequence {
		t.Errorf("the manifest that meets a recovery state copied a staged part to %s", authority)
	}
}
