package main

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runTermWeight(t *testing.T, path string) {
	t.Helper()
	chunked := false
	switch path {
	case "reap known write", "interest stop", "interest delete", "known refresh":
		chunked = true
	}
	r := newTermWeightRig(t, path == "unchanged registration", chunked)
	ctx := testwait.Context(t)
	switch path {
	case "unchanged registration":
		r.register(t, "ses_weights")
		var largest int64
		for heartbeat := range 9 {
			r.stamp.Advance(90 * time.Second)
			before := r.writes.snapshot(t)
			r.register(t, "ses_weights")
			writes := termWriteDifference(r.writes.snapshot(t), before)
			largest = max(largest, termWriteTotal(writes))
			t.Logf("heartbeat %d: sessions=%d interests=%d known_sessions=%d",
				heartbeat+1, writes[0], writes[1], writes[2])
			if writes != ([3]int64{1, 0, 0}) {
				t.Errorf("unchanged registration heartbeat %d writes %v (sessions, interests, known_sessions), want [1 0 0]",
					heartbeat+1, writes)
			}
		}
		t.Logf("largest writes for one unchanged registration: %d; weight 1", largest)

	case "clean stop":
		r.register(t, "ses_weights")
		r.stamp.Advance(time.Minute)
		before := r.writes.snapshot(t)
		r.request(t, http.MethodDelete, "/v1/sessions/ses_weights", "")
		r.deps.consumers.awaitDeletes(ctx)
		writes := termWriteDifference(r.writes.snapshot(t), before)
		t.Logf("clean stop: sessions=%d interests=%d known_sessions=%d; entry delete weight 1", writes[0], writes[1], writes[2])
		if writes[0] != 1 {
			t.Errorf("clean stop writes %d session entries, want 1 delete", writes[0])
		}
		if _, err := r.sessions.Get("ses_weights"); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Errorf("clean stop left a session entry: %v", err)
		}

	case "role claim without takeover", "role claim with takeover":
		r.register(t, "ses_weights")
		if path == "role claim with takeover" {
			r.register(t, "ses_weights_former")
			r.claim(t, "ses_weights_former")
		}
		before := r.writes.snapshot(t)
		r.claim(t, "ses_weights")
		writes := termWriteDifference(r.writes.snapshot(t), before)
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; entry write weight 1", path, writes[0], writes[1], writes[2])
		if writes[0] != 1 {
			t.Errorf("%s writes %d session entries, want 1 PutClearingGap", path, writes[0])
		}
		holder, err := r.harness.registry.RoleHolder("weights-role")
		if err != nil || holder != "ses_weights" {
			t.Errorf("role holder = %q, %v; want ses_weights", holder, err)
		}

	case "session reap", "reap known write":
		if path == "reap known write" {
			r.seedKnown(t, true)
		}
		id := "ses_weights"
		if path == "reap known write" {
			id = "ses_counter"
		}
		r.stamp.Advance(time.Minute)
		if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatal(err)
		}
		_, gone := r.harness.sessions.Windows()
		r.stamp.Advance(gone + time.Millisecond)
		before := r.writes.snapshot(t)
		countBefore := termCounter(t, r.met, "envoy_known_session_reap_writes_total", "")
		r.reapSessions(t)
		writes := termWriteDifference(r.writes.snapshot(t), before)
		count := termCounter(t, r.met, "envoy_known_session_reap_writes_total", "") - countBefore
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; reap known counter rise=%d",
			path, writes[0], writes[1], writes[2], count)
		if path == "session reap" {
			if writes[0] != 1 {
				t.Errorf("session reap writes %d session entries, want 1 delete", writes[0])
			}
			return
		}
		if writes[2] <= 1 {
			t.Errorf("reap known write wrote %d known-bucket messages for a chunked record, want more than 1", writes[2])
		}
		if count == 0 {
			t.Error("reap known write counter did not move")
		}
		if count != writes[2] {
			t.Errorf("reap known write counter rose by %d, want %d bucket writes (weight 1 per write)", count, writes[2])
		}
		record, found, err := r.known.Read(ctx, id)
		want := r.start.Add(time.Minute).UnixMilli()
		if err != nil || !found || record.LastSeen != want {
			t.Errorf("reaped known record last_seen = %d, found %t, %v; want %d", record.LastSeen, found, err, want)
		}

	case "consumer repair rewrite":
		r.register(t, "ses_weights")
		entry, err := r.sessions.Get("ses_weights")
		if err != nil {
			t.Fatal(err)
		}
		if err := r.harness.sessions.Delete(ctx, "ses_weights"); err != nil {
			t.Fatal(err)
		}
		var before [3]int64
		var countBefore, sendsBefore int64
		repaired := false
		r.deps.consumers.beforeConsumerDelete = func(id string) {
			if _, err := r.sessions.Put(id, entry.Value()); err != nil {
				t.Fatal(err)
			}
			// The registration above is the race the repair answers. It is not part of the
			// repair rewrite being measured, and uses the unwrapped handle.
			before = r.writes.snapshot(t)
			countBefore = termCounter(t, r.met, "envoy_session_consumer_repair_rewrites_total", "")
			sendsBefore = r.sessionWrites.writes.Load()
		}
		r.deps.consumers.beforeDeleteRepair = func(id string) {
			if _, err := r.deps.consumers.consumers.Info(ctx, id); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
				t.Errorf("consumer before repair = %v, want missing", err)
			}
		}
		r.deps.consumers.afterDeleteRepairFence = func(string) { repaired = true }
		if !r.deps.consumers.deleteConsumer(ctx, r.deps, "ses_weights", nil, nil) || !repaired {
			t.Fatal("consumer delete did not reach its repair fence")
		}
		if _, err := r.deps.consumers.consumers.Info(ctx, "ses_weights"); err != nil {
			t.Fatalf("repair did not recreate the consumer: %v", err)
		}
		writes := termWriteDifference(r.writes.snapshot(t), before)
		count := termCounter(t, r.met, "envoy_session_consumer_repair_rewrites_total", "") - countBefore
		sends := r.sessionWrites.writes.Load() - sendsBefore
		t.Logf("consumer repair rewrite: sessions=%d interests=%d known_sessions=%d; compare-and-swaps sent=%d; counter rise=%d",
			writes[0], writes[1], writes[2], sends, count)
		if writes != ([3]int64{1, 0, 0}) {
			t.Errorf("consumer repair rewrite writes %v, want [1 0 0]", writes)
		}
		if count == 0 {
			t.Error("consumer repair rewrite counter did not move")
		}
		if count != sends {
			t.Errorf("consumer repair rewrite counter rose by %d, want %d compare-and-swaps sent", count, sends)
		}

	case "interest stop", "interest delete", "interest chunk collection", "known chunk collection", "known refresh":
		runExistingCounterTerm(t, r, path)

	case "edge renewal", "edge gap mark set", "edge gap mark clear":
		id := "ses_weights"
		if err := r.harness.sessions.Put(id, session.SessionEntry{
			MachineID: "test-machine", SelfSubscribed: true, Projects: []string{"WGT"},
		}); err != nil {
			t.Fatal(err)
		}
		hold := &edgeTopicHold{
			sessionID: id, projects: []string{"WGT"}, logger: logging.NewWithWriter("test", io.Discard),
			checkCounters: r.counters,
		}
		relays := &sessionRelays{
			sessions: r.harness.sessions, logger: hold.logger, clock: clocktest.New(r.start),
			checkCounters: r.counters,
		}
		mark := ""
		if path == "edge gap mark clear" {
			var err error
			mark, err = relays.noteRepositoryGap(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
		}
		kind := map[string]string{"edge renewal": "renewal", "edge gap mark set": "gap_mark_set", "edge gap mark clear": "gap_mark_clear"}[path]
		labels := `{kind="` + kind + `"}`
		countBefore := termCounter(t, r.met, "envoy_edge_session_writes_total", labels)
		before := r.writes.snapshot(t)
		r.stamp.Advance(time.Minute)
		switch path {
		case "edge renewal":
			hold.renewThroughOutage(ctx, r.harness.sessions, "test-machine")
		case "edge gap mark set":
			var err error
			mark, err = relays.noteRepositoryGap(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
		case "edge gap mark clear":
			relays.repositoryGapSent(ctx, id, mark)
		}
		writes := termWriteDifference(r.writes.snapshot(t), before)
		count := termCounter(t, r.met, "envoy_edge_session_writes_total", labels) - countBefore
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; counter rise=%d", path, writes[0], writes[1], writes[2], count)
		if writes != ([3]int64{1, 0, 0}) {
			t.Errorf("%s writes %v, want [1 0 0] for one send", path, writes)
		}
		if count == 0 {
			t.Errorf("%s counter did not move", path)
		}
		if count != writes[0] {
			t.Errorf("%s counter rose by %d, want %d session-bucket writes (weight 1 per send)", path, count, writes[0])
		}

	case "role-claim reap", "edge role release":
		r.register(t, "ses_weights")
		r.claim(t, "ses_weights")
		before := r.writes.snapshot(t)
		if path == "role-claim reap" {
			live, _ := r.harness.sessions.Windows()
			r.stamp.Advance(2 * live)
			sweep, err := r.harness.registry.ReapRoleClaims(ctx, func(string) bool { return false }, r.harness.sessions.TTL(), live)
			if err != nil || sweep.Reaped != 1 {
				t.Fatalf("role-claim reap = %+v, %v; want one freed claim", sweep, err)
			}
		} else {
			hold := &edgeTopicHold{sessionID: "ses_weights", projects: []string{"WGT"}, logger: logging.NewWithWriter("test", io.Discard)}
			released, err := hold.releaseRefusedRoles(ctx, r.harness.registry)
			if err != nil || !slices.Equal(released, []string{"weights-role"}) {
				t.Fatalf("edge role release = %v, %v; want weights-role released", released, err)
			}
		}
		writes := termWriteDifference(r.writes.snapshot(t), before)
		t.Logf("%s: sessions=%d interests=%d known_sessions=%d; weight 0", path, writes[0], writes[1], writes[2])
		if writes != ([3]int64{}) {
			t.Errorf("%s writes %v, want [0 0 0]", path, writes)
		}

	default:
		t.Fatalf("no weight row for %s", path)
	}
}

// runExistingCounterTerm drives the five store-owned sent-write terms with the counter test's
// fixtures. A chunked rewrite has several writes, each with weight one; the chunk-collection rows
// delete one orphan and the delete row deletes a head and its chunks.
func runExistingCounterTerm(t *testing.T, r *termWeightRig, path string) {
	t.Helper()
	counter := map[string]string{
		"interest stop":             "envoy_interest_reaper_stopped_total",
		"interest delete":           "envoy_interest_reaper_deleted_total",
		"interest chunk collection": "envoy_interest_chunks_collected_total",
		"known chunk collection":    "envoy_known_session_chunks_collected_total",
		"known refresh":             "envoy_known_session_refreshes_total",
	}[path]
	switch path {
	case "interest stop", "interest delete":
		r.seedInterest(t, true)
	case "known refresh":
		r.seedKnown(t, true)
	case "interest chunk collection":
		r.seedOrphan(t, false)
	case "known chunk collection":
		r.seedOrphan(t, true)
	}
	countBefore := termCounter(t, r.met, counter, "")
	before := r.writes.snapshot(t)
	switch path {
	case "interest stop":
		r.stamp.Advance(store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond)
		r.reap(t)
	case "interest delete":
		r.stamp.Advance(store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond)
		r.reap(t)
	case "interest chunk collection":
		r.interestLoop(t)
		r.interestTimers.AwaitArmedAt(t, "the interest collection to finish", r.interestTimers.Now().Add(time.Hour))
	case "known chunk collection":
		r.knownPass(t)
	case "known refresh":
		r.stamp.Advance(25 * time.Hour)
		r.knownPass(t)
	}
	writes := termWriteDifference(r.writes.snapshot(t), before)
	count := termCounter(t, r.met, counter, "") - countBefore
	t.Logf("%s: sessions=%d interests=%d known_sessions=%d; %s rise=%d", path, writes[0], writes[1], writes[2], counter, count)
	if termWriteTotal(writes) == 0 {
		t.Errorf("%s made no bucket write, want an occurrence to measure", path)
	}
	if count != termWriteTotal(writes) {
		t.Errorf("%s counter rose by %d, want %d bucket writes (weight 1 per write)", path, count, termWriteTotal(writes))
	}
}
