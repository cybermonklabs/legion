//go:build natslive

package catchup_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func followersResolveEach(t *testing.T, cases []resolutionCase) {
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
			state := testWrittenResolution(t, r, row.name, alphaTopic+".>")
			c := state.c
			writeFollowsIndexes(t, r, c.sid, c.ctx, alphaTopic+".>")
			config := recoveryReplicaConfig()
			if state.unlanded {
				config = unlandedReplicaConfig()
			}
			d := startDispatchCase(t, r, config)
			before := d.bucketLast()
			priorRevision := headRevision(t, r, c)
			answer := inRow(t, r, d.a, c, row.name, "followers", func() func() listenerwire.CatchupDispatchFollowsAnswer {
				ch := requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, followsRequest(alphaTopic)))
				return func() listenerwire.CatchupDispatchFollowsAnswer {
					got := testwait.Receive(t, "followers resolution answer", ch)
					if got.err != nil {
						t.Fatal(got.err)
					}
					return got.answer
				}
			})
			if state.want.Outcome == listenerwire.CatchupResolutionUnavailable {
				followsUnavailable(t, answer)
			} else {
				page := followsPage(t, answer)
				paired := state.want.Outcome == listenerwire.CatchupResolutionPair
				if (len(page.Followers) == 1) != paired || len(page.Followers) > 1 {
					t.Fatalf("followers of %s = %+v, want listed %v", row.name, page, paired)
				}
			}
			writes := state.want.Outcome == listenerwire.CatchupResolutionPair && (state.want.Row == 3 || state.want.Row == 4)
			afterRevision := headRevision(t, r, c)
			if !writes {
				if state.unlanded {
					onlyLandingSyncs(t, r, "followers of "+row.name, before)
				} else if d.bucketLast() != before {
					t.Fatalf("followers of %s wrote the bucket: %d -> %d", row.name, before, d.bucketLast())
				}
				if afterRevision != priorRevision {
					t.Fatalf("followers of %s changed head %d -> %d", row.name, priorRevision, afterRevision)
				}
				return
			}
			after := r.writer.Head(c.sid, c.ctx)
			if after.Value == nil || after.Value.Registration.Witness == nil || after.Value.Registration.Witness.ContextRetirementPair != *state.want.Pair || after.Revision == priorRevision {
				t.Fatalf("followers of %s left %+v, want witness %+v", row.name, after, state.want.Pair)
			}
			found := false
			for _, record := range r.writer.Records(c.sid, c.ctx) {
				if record.Revision == after.Revision {
					found = true
				}
			}
			if !found {
				t.Fatalf("followers answered before witness revision %d landed", after.Revision)
			}
		})
	}
}

func TestAFollowsWitnessLandsBeforeItsAnswer(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	state := testWrittenResolution(t, r, "24d", alphaTopic+".>")
	writeFollowsIndexes(t, r, state.c.sid, state.c.ctx, alphaTopic+".>")
	held := make(chan struct{}, 1)
	config := recoveryReplicaConfig()
	config.hooks.BucketWriting = func(_ context.Context, subject string) {
		if subject != catchuptest.HeadKey(t, state.c.sid, state.c.ctx) {
			return
		}
		pauseHeadSource(t, r, 2)
		held <- struct{}{}
	}
	d := startDispatchCase(t, r, config)
	answer := requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, followsRequest(alphaTopic)))
	testwait.Receive(t, "followers witness write", held)
	followsUnavailable(t, func() listenerwire.CatchupDispatchFollowsAnswer {
		got := testwait.Receive(t, "unlanded witness answer", answer)
		if got.err != nil {
			t.Fatal(got.err)
		}
		return got.answer
	}())
	resumeHeadSource(t, r, 2)
}

func TestAFollowsWitnessHeldAcrossARestoreKeepsLost(t *testing.T) {
	r := newRig(t, rigConfig{dispatchIdentities: []string{dispatchIdentity}})
	state := testWrittenResolution(t, r, "24d", alphaTopic+".>")
	writeFollowsIndexes(t, r, state.c.sid, state.c.ctx, alphaTopic+".>")
	logs := &logtest.Recorder{}
	hold := newBucketHold()
	t.Cleanup(hold.end)
	a := r.start("reader", 0, replicaConfig{hooks: catchup.Hooks{BucketWriting: hold.writing}, logger: slog.New(logs)})
	d := &dispatchCase{t: t, r: r, a: a, dispatch: r.cluster.Connect(t, 2, r.cluster.Dispatch(t, dispatchIdentity))}
	head := r.writer.Head(state.c.sid, state.c.ctx)
	h := &holdRun{t: t, r: r, a: a, c: state.c, logs: logs, hold: hold, head: head}
	h.arm(catchuptest.HeadKey(t, state.c.sid, state.c.ctx))
	answer := requestAsync[listenerwire.CatchupDispatchFollowsAnswer](t, d.dispatch, followsEndpoint(t), encode(t, followsRequest(alphaTopic)))
	h.writerHold()
	got := testwait.Receive(t, "held followers witness answer", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	followsUnavailable(t, got.answer)
	h.ended(0, false)
	h.offTheReconnectingConnection()
	if after := r.writer.Head(state.c.sid, state.c.ctx); after.Value == nil || after.Value.Lost == "" {
		t.Fatalf("held follows witness cleared lost: %+v", after)
	}
}

func TestAFollowersReadSkipsCollectedAndExpiredMarkers(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	for n, kind := range []string{"head absent", "head marker", "index marker", "expired index"} {
		sid := "ses_collected_" + strings.ReplaceAll(kind, " ", "_")
		cid := followsFixture(t, d.r, sid, followsForms[0]+".>")
		ckey, _ := native.ContextCkey(sid, cid)
		digest, _ := native.TopicDigest(followsForms[0] + ".>")
		key, _ := listenerwire.CatchupFollowerIndexKey(digest, ckey)
		switch n {
		case 0:
			loseKey(t, d.r, "h."+sid+"."+cid)
		case 1:
			markIndex(t, d.r, "h."+sid+"."+cid)
		case 2:
			markIndex(t, d.r, key)
		case 3:
			subject := "$KV.envoy_context_records." + key
			restore := answerPinnedReads(t, d.a, func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if read.Subject == subject {
					loseKey(t, d.r, key)
					return bus.SubjectMessage{}, bus.ErrNoMessage
				}
				return leader()
			})
			t.Cleanup(restore)
		}
	}
	page := followsPage(t, followers(t, d, followsRequest(followsForms...)))
	if len(page.Followers) != 0 {
		t.Fatalf("collected followers counted: %+v", page)
	}
	if got := counter(t, d.a.service, catchup.FollowsRefusalsSeries+`{reason="bad_value"}`); got != 0 {
		t.Fatalf("markers counted %d bad values", got)
	}
}
