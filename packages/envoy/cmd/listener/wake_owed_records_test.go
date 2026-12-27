package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const owedBucketStream = "KV_envoy_owed_wakes"

func TestARegistryLandingPublishesTwoHundredDistinctWakeRecords(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	routePrivateWakes(t, h, "ACME")
	follower, under := "ses_owed_records_"+id.New(), "notifications.team.owed-records-"+strings.ToLower(id.New())
	putStoppedFollower(t, rig.harness, follower, under+".>")
	before := owedBucketInfo(t, rig).State.LastSeq
	for i := range 200 {
		rig.deliverFollowed(t, rig.cfg(), fmt.Sprintf("%s.%d", under, i))
	}
	if got := owedWakesOf(t, h, wakeReport{Session: follower}); got != 200 {
		t.Fatalf("%d owed records, want 200", got)
	}
	if writes := owedBucketInfo(t, rig).State.LastSeq - before; writes != 200 {
		t.Fatalf("200 distinct obligations took %d writes, want 200", writes)
	}
	if copies := storedWakeCopies(t, h.client, wakeKindFollowed, follower); len(copies) != 0 {
		t.Fatalf("before resolving the session, found wakes on %v, want none", copies)
	}
	rig.agentOf(t, follower, wakeRowProject)
	settleLandedSession(t, h, follower)
	copies := storedWakeCopies(t, h.client, wakeKindFollowed, follower)
	if len(copies) != 1 || len(copies[owedPrivateLane]) != 200 {
		t.Fatalf("landing published %d private copies on %d subjects, want 200 private copies only", len(copies[owedPrivateLane]), len(copies))
	}
	seen := make(map[string]bool, 200)
	for _, copy := range copies[owedPrivateLane] {
		if seen[copy.report.Topic] {
			t.Fatalf("duplicate wake of %s", copy.report.Topic)
		}
		seen[copy.report.Topic] = true
	}
	for i := range 200 {
		if topic := fmt.Sprintf("%s.%d", under, i); !seen[topic] {
			t.Errorf("missing wake of %s", topic)
		}
	}
	if left := owedWakesOf(t, h, wakeReport{Session: follower}); left != 0 {
		t.Fatalf("%d records remain after landing, want none", left)
	}
}

func TestCoalescingKeepsTheNewerWakeAndTheEarliestDeadline(t *testing.T) {
	t.Parallel()
	for _, resolveBeforeExpiry := range []bool{false, true} {
		t.Run(fmt.Sprintf("resolve_before_expiry=%t", resolveBeforeExpiry), func(t *testing.T) {
			rig := newWakeCopiesRig(t)
			h := rig.deps.handoff
			routePrivateWakes(t, h, "ACME")
			setWakeStreamAge(t, rig, 4*time.Minute)
			sweepOwedWakes(t, h)
			_, lost := watchOwedWakes(t, h)
			met := metrics.New()
			h.owedWakes = newOwedWakesCounter(met)
			clk := handoffClock(t, h)
			first := clk.Now()
			report := wakeReport{Session: "ses_owed_coalesced", Kind: wakeKindAgent, At: first.UnixMilli()}
			owe := func(key string) {
				if err := h.owe(testwait.Context(t), owedWake{Key: agentWakeID(report.Session, messageKeyOf(key)), Report: report}); err != nil {
					t.Fatal(err)
				}
			}
			owe("older")
			before := owedBucketInfo(t, rig).State.LastSeq
			clk.Advance(time.Minute)
			report.At = clk.Now().UnixMilli()
			owe("newer")
			if writes := owedBucketInfo(t, rig).State.LastSeq - before; writes != 1 {
				t.Errorf("replacement took %d writes, want 1", writes)
			}
			if samples := registryBody(t, met); !strings.Contains(samples, `envoy_listener_owed_wakes_total{outcome="coalesced"} 1`+"\n") {
				t.Errorf("coalescing did not count one replaced wake: %s", samples)
			}
			if got := lost("lost_expired_unresolved"); got != 0 {
				t.Errorf("replacement lost %d wakes before expiry, want none", got)
			}
			if resolveBeforeExpiry {
				rig.agentOf(t, report.Session, wakeRowProject)
				settleLandedSession(t, h, report.Session)
				requirePrivateWakeAlone(t, "after replacing the older wake", storedWakeCopies(t, h.client, wakeKindAgent, report.Session),
					wakeRaised{kind: wakeKindAgent, name: report.Session, key: agentWakeKeyOf(report.Session, messageKeyOf("newer"))}, owedPrivateLane)
			} else {
				clk.Set(first.Add(4 * time.Minute))
				sweepOwedWakes(t, h)
				if got := lost("lost_expired_unresolved"); got != 1 {
					t.Errorf("at the older wake's deadline lost %d wakes, want one", got)
				}
			}
			if left := owedWakesOf(t, h, report); left != 0 {
				t.Errorf("%d records remain, want none", left)
			}
		})
	}
}

func TestAnExistingOwedBucketFollowsAnIncreaseInStreamAge(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	setWakeStreamAge(t, rig, 96*time.Hour)
	if got := owedBucketInfo(t, rig).Config.MaxAge; got >= 97*time.Hour {
		t.Fatalf("before refreshing, bucket age = %s, expected less than 97h", got)
	}
	sweepOwedWakes(t, rig.deps.handoff)
	if got := owedBucketInfo(t, rig).Config.MaxAge; got != 97*time.Hour {
		t.Fatalf("after raising the notifications stream to 96h, bucket age = %s, want 97h", got)
	}
	setWakeStreamAge(t, rig, 120*time.Hour)
	restartedHandoff(t, rig)
	if got := owedBucketInfo(t, rig).Config.MaxAge; got != 121*time.Hour {
		t.Fatalf("after reopening on a 120h stream, bucket age = %s, want 121h", got)
	}
}

func TestAnUnchangedRetryRenewsTheRecordButDoesNotMoveTheDeadline(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	routePrivateWakes(t, h, "ACME")
	setWakeStreamAge(t, rig, 3*time.Minute)
	sweepOwedWakes(t, h)
	cfg := owedBucketInfo(t, rig).Config
	cfg.MaxAge, cfg.Duplicates = 3*time.Second, time.Second
	if _, err := h.client.JS().UpdateStream(&cfg, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	_, lost := watchOwedWakes(t, h)
	clk := handoffClock(t, h)
	first := clk.Now()
	report := wakeReport{Session: "ses_owed_renewal", Kind: wakeKindAgent, At: time.Now().UnixMilli()}
	if err := h.owe(testwait.Context(t), owedWake{Key: agentWakeID(report.Session, messageKeyOf("renew")), Report: report}); err != nil {
		t.Fatal(err)
	}
	revision := owedBucketInfo(t, rig).State.LastSeq
	written := time.Now()
	testwait.Eventually(t, "two seconds since the initial write", func() bool { return time.Since(written) >= 2*time.Second })
	clk.Advance(time.Minute)
	h.sweepOwed(testwait.Context(t), false)
	if got := owedBucketInfo(t, rig).State.LastSeq; got <= revision {
		t.Fatalf("retry did not advance the owed bucket's write sequence: before %d, after %d", revision, got)
	}
	testwait.Eventually(t, "the original record's server retention to pass", func() bool { return time.Since(written) > cfg.MaxAge })
	if got := owedWakesOf(t, h, report); got != 1 {
		t.Fatalf("after the original record's retention, %d records remain, want one renewed record", got)
	}
	clk.Set(first.Add(3 * time.Minute))
	h.sweepOwed(testwait.Context(t), false)
	if got, left := lost("lost_expired_unresolved"), owedWakesOf(t, h, report); got != 1 || left != 0 {
		t.Fatalf("at the original deadline, %d wakes lost and %d records remain, want one lost and none remaining", got, left)
	}
}

func setWakeStreamAge(t *testing.T, rig *wakeCopiesRig, age time.Duration) {
	t.Helper()
	js := rig.harness.client.JS()
	info, err := js.StreamInfo("ENVOY_NOTIFICATIONS", natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	cfg.MaxAge, cfg.Duplicates = age, age
	if _, err := js.UpdateStream(&cfg, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
}

func owedBucketInfo(t *testing.T, rig *wakeCopiesRig) *natsgo.StreamInfo {
	t.Helper()
	info, err := rig.harness.client.JS().StreamInfo(owedBucketStream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestAnOwedWakeChecksItsDeadlineAfterTheRegistryLookup(t *testing.T) {
	t.Parallel()
	for _, offset := range []time.Duration{-400 * time.Millisecond, 400 * time.Millisecond} {
		t.Run(offset.String(), func(t *testing.T) {
			t.Parallel()
			rig := newWakeCopiesRig(t)
			h := rig.deps.handoff
			routePrivateWakes(t, h, "ACME")
			_, lost := watchOwedWakes(t, h)
			const target = "ses_owed_lookup_crossing"
			rig.agentOf(t, target, wakeRowProject)
			ctx := testwait.Context(t)
			proxy := testnats.StartProxy(t, rig.url)
			registry, err := legionagents.Open(ctx, testnats.Connect(t, proxy.URL()), legionagents.WithReplicas(1),
				legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
			if err != nil {
				t.Fatal(err)
			}
			h.agents = newLegionAgentRegistry(registry)
			clk := handoffClock(t, h)
			first := clk.Now()
			deadline := first.Add(h.bound())
			report := wakeReport{Kind: wakeKindAgent, Session: target, At: time.Now().UnixMilli()}
			key := agentWakeID(target, messageKeyOf("lookup-crossing"))
			if err := h.owe(ctx, owedWake{Key: key, Report: report}); err != nil {
				t.Fatal(err)
			}
			hold := proxy.Withhold("$JS.API.DIRECT.GET.KV_"+bus.LegionAgentBucket+".$KV."+bus.LegionAgentBucket+".session."+target, "")
			defer hold.Release()
			clk.Set(deadline.Add(-time.Second))
			done := make(chan struct{})
			go func() {
				defer close(done)
				h.settleLanded(ctx, target)
			}()
			testwait.Receive(t, "the in-flight registry request to reach the hold", hold.Held())
			clk.Set(deadline.Add(offset))
			hold.Release()
			testwait.Receive(t, "the settlement after releasing the registry", done)
			copies := storedWakeCopies(t, h.client, wakeKindAgent, target)
			if offset < 0 {
				requirePrivateWakeAlone(t, "registry released before expiry", copies, wakeRaised{kind: wakeKindAgent, name: target, key: key}, owedPrivateLane)
				if got := lost("lost_expired_unresolved"); got != 0 {
					t.Errorf("counted %d losses before expiry", got)
				}
			} else if got := lost("lost_expired_unresolved"); len(copies) != 0 || got != 1 {
				t.Errorf("registry released after expiry: %v, %d unresolved losses; want no copies and one unresolved loss", copies, got)
			}
			if left := owedWakesOf(t, h, report); left != 0 {
				t.Fatalf("after settlement, %d records remain", left)
			}
		})
	}
}
