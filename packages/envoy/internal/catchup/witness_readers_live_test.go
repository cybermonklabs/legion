//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func witnessReader(t *testing.T, endpoint string) {
	t.Helper()
	for _, mode := range []string{"24c second run", "24d"} {
		t.Run(mode, func(t *testing.T) {
			r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
			state := testWrittenResolution(t, r, mode, alphaTopic)
			c := state.c
			pair := *state.want.Pair
			request := removal(c.sid, newChangeID(), alphaTopic)
			change := newChangeID()
			h := r.writer.Head(c.sid, c.ctx)
			if endpoint != "texts" {
				value := *h.Value
				contextstate.NameRevisions(&value, h.Revision)
				kind := listenerwire.CatchupChangeFollow
				follows := true
				if endpoint == "dispatch" {
					change, kind, follows = derivedOf(t, request.Change, c), listenerwire.CatchupChangeUnfollow, false
					value.Follows = []string{}
				}
				value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: kind,
					Topics: []listenerwire.CatchupHeadTouch{{ContextManifestTopic: native.ContextManifestTopic{Digest: topicDigests(t, []string{alphaTopic})[0], Follows: follows}, B: true}}}
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, value, h.Revision))
				h = r.writer.Head(c.sid, c.ctx)
			}
			before := h.Revision
			var classifiedAfterWitness atomic.Bool
			config := replicaConfig{hooks: catchup.Hooks{Classified: func(_ context.Context, _, _ string, revision uint64, class catchup.Class) {
				if revision > before && class.Kind == catchup.ClassRegistered && !class.Confirms() {
					classifiedAfterWitness.Store(true)
				}
			}}}
			switch endpoint {
			case "dispatch":
				d := startDispatchCase(t, r, config)
				answer := d.remove(request)
				if answer.Result == nil || answer.Result.Contexts != 1 || answer.Result.Seq == nil {
					t.Fatalf("the found removal answered %+v, want its committed context and sequence", answer)
				}
			case "texts":
				a := r.start("a", 0, config)
				topicKey := topicSubjects(t, c, []string{alphaTopic})[0]
				witnessed := func() bool {
					cur := r.writer.Head(c.sid, c.ctx)
					return cur.Revision > before && cur.Value != nil && cur.Value.Registration.Witness != nil && cur.Value.Registration.Witness.ContextRetirementPair == pair
				}
				var witnessedBeforeRead atomic.Bool
				answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
					if read.Subject == topicKey && witnessed() {
						witnessedBeforeRead.Store(true)
					}
					return leader()
				})
				answer := textsOf(t, c, topicDigests(t, []string{alphaTopic})...)
				if answer.Refusal != nil && answer.Refusal.Code == listenerwire.CatchupRefusalUnavailable {
					if !witnessed() {
						t.Fatalf("the texts read was refused unavailable before it wrote the witness %+v", pair)
					}
					landedHead(t, r, c)
					answer = textsOf(t, c, topicDigests(t, []string{alphaTopic})...)
				}
				if answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
					t.Fatalf("the texts read answered %+v, want alpha's text", answer)
				}
				if !witnessedBeforeRead.Load() {
					t.Errorf("texts read %s before writing the witness %+v", topicKey, pair)
				}
			default:
				r.start("a", 0, config)
				var result *native.ContextCommitAnswer
				var refusal *native.ContextRefusal
				if endpoint == "manifest" {
					answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, manifestBody(t, change, native.ContextChangeFollow, 0, alphaTopic))
					result, refusal = answer.Result, answer.Refusal
				} else {
					result, refusal = c.followAs(change, alphaTopic)
				}
				stored(t, "the found follow", result, refusal)
				if result.RegistrationSeq != pair.Seq || result.RegistrationStream != pair.Stream {
					t.Errorf("the found follow answered %+v, want registration %+v", result, pair)
				}
			}
			after := r.writer.Head(c.sid, c.ctx)
			if after.Revision <= before || after.Value.Registration.Witness == nil || after.Value.Registration.Witness.ContextRetirementPair != pair {
				t.Fatalf("%s answered with head revision %d and witness %+v, want a witness of %+v written after %d", endpoint, after.Revision, after.Value.Registration.Witness, pair, before)
			}
			if after.Value.Change.ID != h.Value.Change.ID || endpoint != "texts" && !classifiedAfterWitness.Load() {
				t.Errorf("%s changed the logical change or did not classify again after writing its witness", endpoint)
			}
		})
	}
}

func TestAFoundFollowWritesItsWitnessBeforeItAnswers(t *testing.T) {
	witnessReader(t, "follow")
}

func TestAFoundManifestWritesItsWitnessBeforeItAnswers(t *testing.T) {
	witnessReader(t, "manifest")
}

func TestAFoundDispatchRemovalWritesItsWitnessBeforeItAnswers(t *testing.T) {
	witnessReader(t, "dispatch")
}

// A texts read that wrote the witness reads the head again without waiting for the witness to land,
// and answers unavailable where it has not. So the test takes one such answer, after the witness was
// written, and asks once more when it has landed.
func TestATextsReadWritesItsWitnessBeforeItAnswers(t *testing.T) {
	witnessReader(t, "texts")
}

func TestTheNewestChangesRetryUsesTheHeadsWitnessInsteadOfItsRecordsOldDescriptor(t *testing.T) {
	r := newRig(t, rigConfig{})
	state := testWrittenResolution(t, r, "24d", alphaTopic)
	c := state.c
	h := r.writer.Head(c.sid, c.ctx)
	value := *h.Value
	contextstate.NameRevisions(&value, h.Revision)
	change := newChangeID()
	value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	seq := r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, value, h.Revision))
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{EvidenceFirstRecord: storedAgo(72 * time.Hour)}})
	pair := *state.want.Pair
	if _, err := catchup.WitnessHeadForTest(testnats.Context(t), a.service, c.sid, c.ctx, pair); err != nil {
		t.Fatal(err)
	}
	result, refusal := c.followAs(change, alphaTopic)
	if got := stored(t, "the newest follow's retry after another reader wrote its witness", result, refusal); got != seq || result.RegistrationSeq != pair.Seq || result.RegistrationStream != pair.Stream {
		t.Errorf("the newest follow's retry answered %+v, want its own sequence %d under witness %+v", result, seq, pair)
	}
}

func unavailableFoundChange(t *testing.T, manifest bool) {
	t.Helper()
	for _, later := range []bool{false, true} {
		name := "newest_change"
		if later {
			name = "earlier_change"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			state := testWrittenResolution(t, r, "24d", alphaTopic)
			c := state.c
			writeFollowsIndexes(t, r, c.sid, c.ctx, alphaTopic)
			h := r.writer.Head(c.sid, c.ctx)
			value := *h.Value
			contextstate.NameRevisions(&value, h.Revision)
			change := newChangeID()
			value.Change = listenerwire.CatchupHeadChange{ID: change, Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
			seq := r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, value, h.Revision))
			if later {
				h = r.writer.Head(c.sid, c.ctx)
				value = *h.Value
				contextstate.NameRevisions(&value, h.Revision)
				value.Change.ID, value.Change.Identity.Revision = newChangeID(), nil
				r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, value, h.Revision))
			}
			a := r.start("a", 0, replicaConfig{})
			key, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
			if err != nil {
				t.Fatal(err)
			}
			var failed atomic.Int64
			restore := answerPinnedReads(t, a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Stream == "KV_"+native.ContextRecordsBucket && read.Subject == "$KV."+native.ContextRecordsBucket+"."+key {
					failed.Add(1)
					return bus.SubjectMessage{}, context.DeadlineExceeded
				}
				return leader()
			})
			send := func() (*native.ContextCommitAnswer, *native.ContextRefusal) {
				if manifest {
					answer := askContext[native.ContextCommitAnswer](c, listenerwire.CatchupVerbFollow, manifestBody(t, change, native.ContextChangeFollow, 0, alphaTopic))
					return answer.Result, answer.Refusal
				}
				return c.followAs(change, alphaTopic)
			}
			before := r.writer.Head(c.sid, c.ctx)
			last := r.streamInfo("KV_" + native.ContextRecordsBucket).State.LastSeq
			result, refusal := send()
			contextRefusedAs(t, "the found change whose classification could not read its generation key", native.ContextRefusalUnavailable, result, refusal)
			if refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
				t.Errorf("the unavailable answer has retry_after_ms %d, want %d", refusal.RetryAfterMs, listenerwire.CatchupUnavailableRetryAfterMs)
			}
			if failed.Load() == 0 {
				t.Fatal("the classification read no failed generation key")
			}
			if after := r.writer.Head(c.sid, c.ctx); after.Revision != before.Revision {
				t.Errorf("the unavailable found change moved the head from %d to %d", before.Revision, after.Revision)
			}
			if after := r.streamInfo("KV_" + native.ContextRecordsBucket).State.LastSeq; after != last {
				t.Errorf("the unavailable found change wrote the bucket at %d after %d", after, last)
			}
			restore()
			result, refusal = send()
			pair := *state.want.Pair
			if got := stored(t, "the found change after its generation key can be read", result, refusal); got != seq || result.RegistrationSeq != pair.Seq || result.RegistrationStream != pair.Stream {
				t.Errorf("the retry answered %+v, want its own sequence %d under %+v", result, seq, pair)
			}
			after := r.writer.Head(c.sid, c.ctx)
			if after.Revision <= before.Revision || after.Value.Change.ID != before.Value.Change.ID || after.Value.Registration.Witness == nil || after.Value.Registration.Witness.ContextRetirementPair != pair {
				t.Errorf("the retry left head %+v, want the newest change preserved and a new witness of %+v", after, pair)
			}
		})
	}
}

func TestAnUnavailableFoundFollowCannotBypassItsWitness(t *testing.T) {
	unavailableFoundChange(t, false)
}

func TestAnUnavailableFoundManifestCannotBypassItsWitness(t *testing.T) {
	unavailableFoundChange(t, true)
}
