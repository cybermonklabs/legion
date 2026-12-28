package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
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

func TestAnOwedWakeCopyAcknowledgedAfterTheDeadlineIsCountedLost(t *testing.T) {
	t.Parallel()
	for _, lane := range []string{"public", "private"} {
		for _, offset := range []time.Duration{-400 * time.Millisecond, 400 * time.Millisecond} {
			t.Run(lane+"/"+offset.String(), func(t *testing.T) {
				t.Parallel()
				rig := newWakeCopiesRig(t)
				h := rig.deps.handoff
				held := wakeRowProjectSubject
				if lane == "private" {
					routePrivateWakes(t, h, "ACME")
					held = owedPrivateLane
				}
				_, lost := watchOwedWakes(t, h)
				const target = "ses_owed_copy_deadline"
				rig.agentOf(t, target, wakeRowProject)
				ctx := testwait.Context(t)
				proxy := testnats.StartProxy(t, rig.url)
				// The client's own clocks wait until the test gives up, so only the wake's deadline can
				// end a publish still held at it.
				through, err := bus.ConnectOwningStream([]string{proxy.URL()}, bus.WithReplicas(1),
					bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { through.Conn.Close() })
				direct := h.client
				h.client = through
				clk := handoffClock(t, h)
				deadline := clk.Now().Add(h.bound())
				report := wakeReport{Kind: wakeKindAgent, Session: target, At: time.Now().UnixMilli()}
				if err := h.owe(ctx, owedWake{Key: agentWakeID(target, messageKeyOf("copy-deadline")), Report: report}); err != nil {
					t.Fatal(err)
				}
				// On the public lane the shared copy goes first, so the held publish is the second copy's.
				hold := proxy.Withhold(held, "")
				defer hold.Release()
				clk.Set(deadline.Add(-time.Second))
				done := make(chan struct{})
				go func() {
					defer close(done)
					h.settleLanded(ctx, target)
				}()
				testwait.Receive(t, "the publish of the copy on "+held+" to reach the hold", hold.Held())
				clk.Set(deadline.Add(offset))
				// Past the deadline the settlement must not wait for the held publish's acknowledgement.
				if offset < 0 {
					hold.Release()
				}
				testwait.Receive(t, "the settlement", done)
				hold.Release()
				// The broker stores the released publish whether or not the listener still waits for its acknowledgement.
				copies := testwait.Until(t, "the released copy on "+held, func() (map[string][]wakeCopy, bool) {
					copies := storedWakeCopies(t, direct, wakeKindAgent, target)
					return copies, len(copies[held]) == 1
				})
				want := map[string]int{held: 1}
				if lane == "public" {
					want[bus.LegionWakeTopic] = 1
				}
				for subject, n := range want {
					if len(copies[subject]) != n {
						t.Errorf("%s holds %d copies, want %d: %v", subject, len(copies[subject]), n, copies)
					}
				}
				if len(copies) != len(want) {
					t.Errorf("copies on %d subjects, want %d: %v", len(copies), len(want), copies)
				}
				var wantLost int64
				if offset > 0 {
					wantLost = 1
				}
				if got := lost(wakeLostExpiredUnstored); got != wantLost {
					t.Errorf("a copy acknowledged %s from the deadline counted %d lost_expired_unstored, want %d", offset, got, wantLost)
				}
				if left := owedWakesOf(t, h, report); left != 0 {
					t.Errorf("after settlement, %d records remain", left)
				}
			})
		}
	}
}

func TestAPublisherReplaysNoOwedWakeTheDuplicateWindowNoLongerCovers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		window, age time.Duration
	}{
		{name: "window_covers"},
		{name: "window_shrunk", window: time.Second},
		// The window still holds the stored copy and covers the stream's new age, so only its
		// comparison with an owed wake's life refuses the replay.
		{name: "age_and_window_shrunk", window: 2 * time.Hour, age: 2 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeCopiesRig(t)
			h := rig.deps.handoff
			routePrivateWakes(t, h, "ACME")
			_, lost := watchOwedWakes(t, h)
			const target = "ses_owed_window_replay"
			rig.agentOf(t, target, wakeRowProject)
			ctx := testwait.Context(t)
			report := wakeReport{Kind: wakeKindAgent, Session: target, At: time.Now().UnixMilli()}
			if err := h.owe(ctx, owedWake{Key: agentWakeID(target, messageKeyOf("window-replay")), Report: report}); err != nil {
				t.Fatal(err)
			}
			// A publisher that stored the copy and stopped before it deleted the record.
			key := owedWakeKey(report)
			value, revision, err := h.owedStore.Get(ctx, key)
			if err != nil || revision == 0 {
				t.Fatalf("read the owed record: revision %d, error %v", revision, err)
			}
			item, built := h.readOwedRecord(key, value, revision).wake.envelope(h)
			if !built {
				t.Fatal("build the owed wake's envelope")
			}
			var stored []string
			if _, err := storeWakeCopies(ctx, clock.Real(), h.client, &item, h.wakeStore().route(projectWake(wakeRowProject)), report, &stored, time.Time{}); err != nil {
				t.Fatal(err)
			}
			published := time.Now()
			if row.window > 0 {
				js := rig.harness.client.JS()
				info, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
				if err != nil {
					t.Fatal(err)
				}
				cfg := info.Config
				cfg.Duplicates = row.window
				if row.age > 0 {
					cfg.MaxAge = row.age
				}
				if _, err := js.UpdateStream(&cfg, natsgo.Context(ctx)); err != nil {
					t.Fatal(err)
				}
				if row.age == 0 {
					testwait.Eventually(t, "the stored copy to pass the shrunk duplicate window", func() bool { return time.Since(published) > 2*row.window })
				}
			}
			settleLandedSession(t, h, target)
			if copies := storedWakeCopies(t, h.client, wakeKindAgent, target); len(copies) != 1 || len(copies[owedPrivateLane]) != 1 {
				t.Errorf("the stream holds %v, want the first publisher's copy alone", copies)
			}
			wantLeft := 0
			if row.window > 0 {
				wantLeft = 1
			}
			if left := owedWakesOf(t, h, report); left != wantLeft {
				t.Errorf("%d records remain, want %d", left, wantLeft)
			}
			if got := lost(wakeLostExpiredUnstored) + lost(wakeLostExpiredUnresolved); got != 0 {
				t.Errorf("counted %d lost wakes, want none", got)
			}
		})
	}
}

// shrinkWakeWindow cuts the notification stream's duplicate window under a copy already stored, the
// change an operator can make while a listener runs, and waits until that copy is outside it.
func shrinkWakeWindow(t *testing.T, client *bus.Client, published time.Time) {
	t.Helper()
	ctx := testwait.Context(t)
	js := client.JS()
	info, err := js.StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	cfg := info.Config
	cfg.Duplicates = time.Second
	current, err := js.UpdateStream(&cfg, natsgo.Context(ctx))
	if err != nil || current.Config.Duplicates != time.Second {
		t.Fatalf("shorten the duplicate window: %v, %v", current, err)
	}
	testwait.Eventually(t, "the first copy to outlive the shrunk duplicate window", func() bool { return time.Since(published) > 2*time.Second })
}

func wakeCopiesStored(t *testing.T, client *bus.Client, kind, target string) []uint64 {
	t.Helper()
	var seqs []uint64
	for _, copies := range storedWakeCopies(t, client, kind, target) {
		for _, c := range copies {
			seqs = append(seqs, c.seq)
		}
	}
	return seqs
}

func TestAnOwedReplayReadsTheDuplicateWindowBeforeEachPublish(t *testing.T) {
	t.Parallel()
	for _, earlierReplay := range []bool{false, true} {
		name := "first_replay_of_its_pass"
		if earlierReplay {
			name = "after_an_earlier_replay_in_the_same_pass"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeCopiesRig(t)
			h := rig.deps.handoff
			routePrivateWakes(t, h, "ACME")
			ctx := testwait.Context(t)
			target := "ses_owed_window_" + strings.ToLower(id.New())
			rig.agentOf(t, target, wakeRowProject)
			pass := newOwedPass(true)
			report := wakeReport{Kind: wakeKindAgent, Session: target, At: time.Now().UnixMilli()}
			if err := h.owe(ctx, owedWake{Key: agentWakeID(target, messageKeyOf("window")), Report: report}); err != nil {
				t.Fatal(err)
			}
			storedKey := owedWakeKey(report)
			value, revision, err := h.owedStore.Get(ctx, storedKey)
			if err != nil || revision == 0 {
				t.Fatalf("read the owed record: revision %d: %v", revision, err)
			}
			record := h.readOwedRecord(storedKey, value, revision)
			item, built := record.wake.envelope(h)
			if !built {
				t.Fatal("could not build the owed wake")
			}
			route := h.wakeStore().route(projectWake(wakeRowProject))
			if earlierReplay {
				if err := pass.replayable(ctx, h, route, nil); err != nil {
					t.Fatalf("the deployed window did not cover an owed replay: %v", err)
				}
			}
			// A publisher stores the copy and stops before deleting the record.
			var stored []string
			if _, err := storeWakeCopies(ctx, clock.Real(), h.client, &item, route, record.wake.Report, &stored, time.Time{}); err != nil {
				t.Fatal(err)
			}
			shrinkWakeWindow(t, h.client, time.Now())
			if seqs := wakeCopiesStored(t, h.client, wakeKindAgent, target); len(seqs) != 1 {
				t.Fatalf("before the replay the stream holds %v; want the first copy alone", seqs)
			}
			pending := h.settleOwed(ctx, record, pass)
			seqs := wakeCopiesStored(t, h.client, wakeKindAgent, target)
			if owed := owedWakesOf(t, h, report); len(seqs) != 1 || owed != 1 || !pending {
				t.Errorf("copies %v, owed records %d, still owed %v; a replay outside the duplicate window must store nothing and keep the wake owed",
					seqs, owed, pending)
			}
		})
	}
}

func TestARevisitedSourceStoresNoSecondWakeOutsideTheDuplicateWindow(t *testing.T) {
	t.Parallel()
	for _, revisit := range []bool{true, false} {
		t.Run(fmt.Sprintf("revisit=%v", revisit), func(t *testing.T) {
			t.Parallel()
			rig := newWakeCopiesRig(t)
			h := rig.deps.handoff
			ctx := testwait.Context(t)
			target := "ses_revisit_window_" + strings.ToLower(id.New())
			report := wakeReport{Kind: wakeKindAgent, Session: target, At: time.Now().UnixMilli()}
			key := agentWakeID(target, messageKeyOf("revisit"))
			project := wakeProject{cause: wakeCauseNoEntry}
			if err := h.wakeStore().storeKeyedWake(ctx, clock.Real(), h.client, h.logger, report, key, project, false); err != nil {
				t.Fatalf("store the first delivery's wake: %v", err)
			}
			shrinkWakeWindow(t, h.client, time.Now())
			err := h.wakeStore().storeKeyedWake(ctx, clock.Real(), h.client, h.logger, report, key, project, revisit)
			seqs := wakeCopiesStored(t, h.client, wakeKindAgent, target)
			if revisit && len(seqs) != 1 {
				t.Errorf("a redelivered source stored %v (error %v); want the first copy alone", seqs, err)
			}
			// Without the gate the same publish is a second copy: the hazard the gate closes.
			if !revisit && len(seqs) != 2 {
				t.Errorf("an ungated second publish stored %v (error %v); want two copies, or this test cannot see the hazard", seqs, err)
			}
		})
	}
}
