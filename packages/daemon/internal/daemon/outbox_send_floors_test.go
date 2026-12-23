package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func enqueueRoleAnswerRow(t *testing.T, rig roleRig, issue string, payload record.OutboxPayload, at time.Time) int64 {
	t.Helper()
	return enqueueRoleAnswerRowCreatedAt(t, rig, issue, payload, at, time.Time{})
}

func enqueueRoleAnswerRowCreatedAt(t *testing.T, rig roleRig, issue string, payload record.OutboxPayload, at, createdAt time.Time) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		row := mustOutboxRow(t, issue, payload, at)
		row.CreatedAt = createdAt
		var err error
		id, err = rig.runner.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("enqueue %s: %v", payload.OutboxKind(), err)
	}
	return id
}

func runKeptRoleSendFloorEnds(t *testing.T) {
	for _, flow := range roleFlows() {
		var role claim.Role
		switch flow.kind {
		case record.OutboxKindHookPrompt:
			role = claim.RoleImplementer
		case record.OutboxKindPhaseEnded:
			role = claim.RoleTester
		case record.OutboxKindCapPrompt:
			role = claim.RoleReviewer
		default:
			continue
		}
		for _, state := range []string{"exact-hour", "last-ready-extends-current-bound", "wake-coming-outlives-old-bound"} {
			t.Run(flow.name+"/"+state, func(t *testing.T) {
				base := time.Now().UTC().Truncate(time.Microsecond)
				keys := make(chan string, 8)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var request listenerwire.PublishRequest
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
						http.Error(w, err.Error(), 400)
						return
					}
					keys <- request.DedupeKey
					w.Header().Set("Content-Type", "application/json")
					if len(keys) == 1 {
						w.Header().Set("Retry-After", "7200")
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, `{"error":"too many access tokens checked"}`)
						return
					}
					_, _ = io.WriteString(w, `{"holder":"ses_live","holder_state":"live"}`)
				}))
				t.Cleanup(server.Close)
				rig, issue, payload := flow.rig(t, notify.NewWithTransport(server.URL, server.Client().Transport), quietLogger())
				id := enqueueRoleAnswerRowCreatedAt(t, rig, issue, payload, base, base)
				key := rig.keyOf(t, id)
				drainAtTime(t, rig.runner, base, "the first 429")
				floor, bound := base.Add(2*time.Hour), base.Add(time.Hour)
				assertSchedule := func(want time.Time) {
					t.Helper()
					var due time.Time
					var saved *time.Time
					if err := rig.pool.QueryRow(t.Context(), `select next_at,retry_after_at from outbox where id=$1`, id).Scan(&due, &saved); err != nil {
						t.Fatal(err)
					}
					if !due.Equal(want) || saved == nil || !saved.Equal(floor) {
						t.Fatalf("local evaluation/floor = %s/%v, want %s/%s", due, saved, want, floor)
					}
				}
				assertSchedule(bound)
				if len(keys) != 1 {
					t.Fatalf("first attempt sent %d requests, want one", len(keys))
				}
				if state == "last-ready-extends-current-bound" {
					// The current supervised claim changes between evaluations, as a newly read ready
					// does. Scheduling must use that state, not repeatedly reuse the now-inapplicable hour.
					if _, _, err := createPinnedForTest(t, rig.runner.supervisor, t.Context(), supervise.Claim{
						Token: mustClaimToken(t, issue, role), Project: "legion", Tree: issue, Issue: issue, Role: role,
						State: supervise.StateWorking, Session: "ses-" + string(role), LastReady: base.Add(30 * time.Minute),
					}, ""); err != nil {
						t.Fatal(err)
					}
					drainAtTime(t, rig.runner, bound, "the old bound after LastReady changed")
					bound = base.Add(90 * time.Minute)
					assertSchedule(bound)
				}
				if state == "wake-coming-outlives-old-bound" {
					clock := &heldClock{at: base}
					rig.runner.supervisor.deps.Clock = clock
					rig.runner.supervisor.deps.WakePace = parkedFor(clock, parkedTurn)
					machine := recordedReleasedClaim(t, rig.runner, role)
					clock.advance(time.Hour)
					rig.runner.now = clock.Now
					if err := rig.runner.RunOnce(t.Context()); err != nil {
						t.Fatal(err)
					}
					wake := machine.View().WakeWaiting
					if wake == nil || len(keys) != 1 || !outboxRowStands(t, rig.pool, id) {
						t.Fatal("a coming wake lost the floor-held message at its old hour")
					}
					clock.advance(wake.At.Sub(clock.Now()))
					if clock.fireAt(wake.At) != 1 {
						t.Fatal("the actual parked launch was not armed")
					}
					readyClaimOf(t, rig.runner.supervisor, machine.Claim().Token, role)
					if err := rig.runner.RunOnce(t.Context()); err != nil {
						t.Fatal(err)
					}
					if len(keys) != 2 || outboxRowStands(t, rig.pool, id) {
						t.Fatalf("the ready wake made %d sends and did not finish its row", len(keys))
					}
					first := testwait.Receive(t, "the original request key", keys)
					second := testwait.Receive(t, "the ready retry's key", keys)
					if first != key || second != first {
						t.Fatalf("ready retry keys = %q, %q", first, second)
					}
					return
				}
				drainAtTime(t, rig.runner, bound.Add(-time.Microsecond), "one tick before the applicable bound")
				if len(keys) != 1 {
					t.Fatal("the server floor allowed another HTTP request before local expiry")
				}
				drainAtTime(t, rig.runner, bound, "the exact applicable hour end")
				if len(keys) != 1 || outboxRowStands(t, rig.pool, id) {
					t.Fatal("the floor postponed the exact nonpublishing hour end")
				}
				if flow.kind == record.OutboxKindHookPrompt {
					var followUp int64
					var followUpAt time.Time
					var inherited *time.Time
					if err := rig.pool.QueryRow(t.Context(), `select id,created_at,retry_after_at from outbox where kind='notice' and payload->>'kind'=$1`, string(record.HookPromptUndeliveredNotice)).Scan(&followUp, &followUpAt, &inherited); err != nil {
						t.Fatal(err)
					}
					if inherited != nil || followUp == id {
						t.Fatalf("hook follow-up inherited its source's floor/key: %d/%v", followUp, inherited)
					}
					drainAtTime(t, rig.runner, bound, "the separate hook failure notice's own due time")
					if len(keys) != 2 || outboxRowStands(t, rig.pool, followUp) {
						t.Fatalf("the new-key hook follow-up made %d sends and did not finish", len(keys))
					}
					first := testwait.Receive(t, "the prompt request's key", keys)
					second := testwait.Receive(t, "the hook follow-up's key", keys)
					if first != key || second != record.OutboxPublishKey(followUp, followUpAt) || first == second {
						t.Fatalf("hook/follow-up keys = %q, %q", first, second)
					}
					if len(issueMessages(t, rig.pool)) != 1 {
						t.Fatal("the expired hook lost its issue message")
					}
				}
			})
		}
	}
}

func runDroppedInFlightNoticeFloor(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Microsecond)
	entered, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	var mu sync.Mutex
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		mu.Lock()
		keys = append(keys, request.DedupeKey)
		first := len(keys) == 1
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if first {
			close(entered)
			<-release
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":"too many requests"}`)
			return
		}
		_, _ = io.WriteString(w, `{"holder":"ses_live","holder_state":"live"}`)
	}))
	t.Cleanup(server.Close)
	rig, issue, payload := noticeFlowRig(t, notify.NewWithTransport(server.URL, server.Client().Transport), quietLogger())
	id := enqueueRoleAnswerRow(t, rig, issue, payload, base)
	key := rig.keyOf(t, id)
	rig.runner.now = func() time.Time { return base }
	done := make(chan error, 1)
	joined := make(chan struct{})
	go func() { defer close(joined); done <- rig.runner.RunOnce(t.Context()) }()
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		testwait.Receive(t, "the joined in-flight outbox run", joined)
	})
	testwait.Receive(t, "the actual HTTP request before the delayed 429", entered)
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.runner.records.DropOutboxRows(ctx, tx, []int64{id})
	}); err != nil {
		t.Fatal(err)
	}
	releaseOnce.Do(func() { close(release) })
	if err := testwait.Receive(t, "the delayed 429's leased settlement", done); err != nil {
		t.Fatal(err)
	}
	if outboxRowStands(t, rig.pool, id) {
		t.Fatal("a delayed response revived the deleted row")
	}
	notice, _ := payload.(record.Notice).Published(id)
	if err := rig.runner.reholdNotice(t.Context(), reportedNotice{issue: issue, notice: notice, row: id, architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect)}, "delivery_failed", "ses_live"); err != nil {
		t.Fatal(err)
	}
	var copies int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where kind='notice'`).Scan(&copies); err != nil {
		t.Fatal(err)
	}
	if copies != 0 {
		t.Fatalf("the ended logical key %s queued %d delayed exception copies", key, copies)
	}
	fresh := enqueueRoleAnswerRow(t, rig, issue, payload, base.Add(time.Second))
	freshKey := rig.keyOf(t, fresh)
	drainAtTime(t, rig.runner, base.Add(time.Second), "a genuinely new key before the old floor")
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || keys[0] != key || keys[1] != freshKey || outboxRowStands(t, rig.pool, fresh) {
		t.Fatalf("logical end leaked into the new key's delivery: %v", keys)
	}
	fmt.Printf("dropped in-flight notice %s stayed ended; new key %s delivered\n", key, freshKey)
}

// Both a previously floored StoppedBy/route transition and a ClearGeneration deleting
// superseding gates while an HTTP 429 is in flight record the logical terminal end so neither
// delayed responses nor delayed exceptions revive the old key, while a new key still delivers.
func runFlooredTerminalNoticeCases(t *testing.T) {
	t.Run("stopped-by-route-transition", func(t *testing.T) {
		base := time.Now().UTC().Truncate(time.Microsecond)
		var mu sync.Mutex
		var keys []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req listenerwire.PublishRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			mu.Lock()
			keys = append(keys, req.DedupeKey)
			n := len(keys)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				w.Header().Set("Retry-After", "600")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":"too many requests"}`)
				return
			}
			_, _ = io.WriteString(w, `{"holder":"ses_live","holder_state":"live"}`)
		}))
		t.Cleanup(server.Close)
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_root")
		architectClaimOn(t, sup, "LEGION-2", supervise.StateWorking, "ses_sub")
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
			notices: notify.NewWithTransport(server.URL, server.Client().Transport), supervisor: sup, project: "legion", now: func() time.Time { return base }}
		rootArch := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
		notice := record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: phase.Testing, StoppedBy: rootArch, Reason: "stopped by root"}
		id := enqueueRoleAnswerRow(t, roleRig{runner: runner, pool: pool}, "LEGION-2", notice, base)
		key := rowKey(t, pool, id)
		// First attempt routes to sub-architect LEGION-2 (not StoppedBy), gets 429 with 10m floor.
		drainAtTime(t, runner, base, "first 429 to sub-architect")
		if !outboxRowStands(t, pool, id) {
			t.Fatal("429 ended the task-stopped notice")
		}
		// Sub-architect retires; LEGION-2's notices now route to LEGION-1 == StoppedBy.
		subArch := mustClaimToken(t, "LEGION-2", claim.RoleArchitect)
		subMachine, _ := sup.Machine(subArch)
		if err := subMachine.Handle(t.Context(), supervise.RequestStop{Claim: subArch, By: supervise.SuspendedByOperator}); err != nil {
			t.Fatalf("retire sub-architect: %v", err)
		}
		subMachine.Wait()
		drainAtTime(t, runner, base.Add(10*time.Minute), "route transition to StoppedBy architect")
		if outboxRowStands(t, pool, id) {
			t.Fatal("StoppedBy transition did not end the floored notice")
		}
		published, _ := notice.Published(id)
		if err := runner.reholdNotice(t.Context(), reportedNotice{issue: "LEGION-2", notice: published, row: id, architect: rootArch}, "delivery_failed", "ses_root"); err != nil {
			t.Fatal(err)
		}
		if n := outboxRows(t, pool); n != 0 {
			t.Fatalf("delayed exception after StoppedBy terminal end queued %d rows, want 0", n)
		}
		fresh := enqueueRoleAnswerRow(t, roleRig{runner: runner, pool: pool}, "LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "new"}, base.Add(10*time.Minute+time.Second))
		freshKey := rowKey(t, pool, fresh)
		drainAtTime(t, runner, base.Add(10*time.Minute+time.Second), "new key after StoppedBy end")
		mu.Lock()
		defer mu.Unlock()
		if len(keys) != 2 || keys[0] != key || keys[1] != freshKey {
			t.Fatalf("keys = %v, want [%s %s]", keys, key, freshKey)
		}
	})
	t.Run("clear-generation-while-429-in-flight", func(t *testing.T) {
		base := time.Now().UTC().Truncate(time.Microsecond)
		entered, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		var mu sync.Mutex
		var keys []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req listenerwire.PublishRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			mu.Lock()
			keys = append(keys, req.DedupeKey)
			first := len(keys) == 1
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if first {
				close(entered)
				<-release
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":"too many requests"}`)
				return
			}
			_, _ = io.WriteString(w, `{"holder":"ses_live","holder_state":"live"}`)
		}))
		t.Cleanup(server.Close)
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		steps := config.DesignGateRootIssues.Steps()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: func() time.Time { return base }}, quietLogger(), workflowtest.Core)
		noticeTree(t, pool, records, false)
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 3})
		}); err != nil {
			t.Fatal(err)
		}
		changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactChangesRequested, Version: 3,
			Reason: "fix it", Actor: alice, Mark: record.EventMark{Seq: 10, At: base}}
		applyFacts(t, pool, engine, []intake.Fact{changes})
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, gatedSteps: steps,
			notices: notify.NewWithTransport(server.URL, server.Client().Transport), supervisor: sup, project: "legion", now: func() time.Time { return base }}
		var id int64
		var rawPayload []byte
		if err := pool.QueryRow(t.Context(), `select id, payload from outbox where kind='notice' and payload->>'kind'='design-changes-requested'`).Scan(&id, &rawPayload); err != nil {
			t.Fatalf("read changes-requested notice: %v", err)
		}
		var notice record.Notice
		if err := json.Unmarshal(rawPayload, &notice); err != nil {
			t.Fatal(err)
		}
		key := rowKey(t, pool, id)
		done := make(chan error, 1)
		joined := make(chan struct{})
		go func() { defer close(joined); done <- runner.RunOnce(t.Context()) }()
		t.Cleanup(func() {
			releaseOnce.Do(func() { close(release) })
			testwait.Receive(t, "joined clear-generation in-flight run", joined)
		})
		testwait.Receive(t, "in-flight changes-requested publish", entered)
		// Apply the superseding approval, then ClearGeneration drops the superseded notice and
		// deletes the superseding gate before the in-flight 429 returns.
		approved := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1", Kind: intake.DispatchArtifactApproved, Version: 3,
			Actor: alice, Mark: record.EventMark{Seq: 11, At: base.Add(time.Second)}}
		applyFacts(t, pool, engine, []intake.Fact{approved})
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			iss, err := records.Issue(ctx, tx, "LEGION-1")
			if err != nil {
				return err
			}
			return engine.ClearGeneration(ctx, tx, *iss, base)
		}); err != nil {
			t.Fatalf("ClearGeneration: %v", err)
		}
		releaseOnce.Do(func() { close(release) })
		if err := testwait.Receive(t, "in-flight 429 settlement after ClearGeneration", done); err != nil {
			t.Fatal(err)
		}
		if outboxRowStands(t, pool, id) {
			t.Fatal("delayed 429 revived notice dropped by ClearGeneration")
		}
		published, _ := notice.Published(id)
		if err := runner.reholdNotice(t.Context(), reportedNotice{issue: "LEGION-1", notice: published, row: id, architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect)}, "delivery_failed", "ses_arch"); err != nil {
			t.Fatal(err)
		}
		var remaining int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind='notice' and (id=$1 or (payload->>'resend_of')::bigint=$1)`, id).Scan(&remaining); err != nil {
			t.Fatal(err)
		}
		if remaining != 0 {
			t.Fatalf("ClearGeneration-dropped key %s revived with %d rows", key, remaining)
		}
		fresh := enqueueRoleAnswerRow(t, roleRig{runner: runner, pool: pool}, "LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "fresh"}, base.Add(time.Second))
		freshKey := rowKey(t, pool, fresh)
		drainAtTime(t, runner, base.Add(time.Second), "new key after ClearGeneration")
		mu.Lock()
		defer mu.Unlock()
		oldCount, freshSeen := 0, false
		for _, k := range keys {
			if k == key {
				oldCount++
			}
			if k == freshKey {
				freshSeen = true
			}
		}
		if oldCount != 1 || !freshSeen || outboxRowStands(t, pool, fresh) {
			t.Fatalf("keys = %v (oldCount=%d, freshSeen=%t, freshQueued=%t), want old key %s once and fresh key %s delivered",
				keys, oldCount, freshSeen, outboxRowStands(t, pool, fresh), key, freshKey)
		}
	})
}

// A surviving continuation holding kept decisions and a live floor is not deleted when its
// source ends; it reads the terminal marker, publishes nothing before or after F, hands its kept
// decisions over to a fresh catch-up, and finishes under its own lease.
func runSurvivingKeptClaimsSibling(t *testing.T) {
	base := time.Now().UTC().Truncate(time.Microsecond)
	floor := base.Add(time.Hour)
	var mu sync.Mutex
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		mu.Lock()
		keys = append(keys, req.DedupeKey)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"holder":"ses_arch","holder_state":"live"}`)
	}))
	t.Cleanup(server.Close)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	steps := config.DesignGateRootIssues.Steps()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: func() time.Time { return base }}, quietLogger(), workflowtest.Core)
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, engine: engine, gatedSteps: steps,
		notices: notify.NewWithTransport(server.URL, server.Client().Transport), supervisor: sup, project: "legion", now: func() time.Time { return base }}
	ref := "dispatch://LEGION-1/ask/ask-f9"
	kept := record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: base, Issue: "LEGION-1"}}}
	var sourceID, sibID int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: ref, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: base}); err != nil {
			return err
		}
		srcRow, err := record.NewOutboxRow("LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
			CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, base)
		if err != nil {
			return err
		}
		srcRow.RetryAfterAt = &floor
		if sourceID, err = records.EnqueueID(ctx, tx, srcRow); err != nil {
			return err
		}
		sibRow, err := record.NewOutboxRow("LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
			ResendOf: sourceID, Resends: 1, CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, floor)
		if err != nil {
			return err
		}
		sibRow.RetryAfterAt = &floor
		if sibID, err = records.EnqueueID(ctx, tx, sibRow); err != nil {
			return err
		}
		return records.ClaimKeptDecisions(ctx, tx, "LEGION-1", kept, sibID)
	}); err != nil {
		t.Fatal(err)
	}
	// End the source telling: sibID holds kept claims so it must NOT be deleted and must become due
	// for its own nonpublishing terminal hand-over even before F.
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.DropOutboxRows(ctx, tx, []int64{sourceID})
	}); err != nil {
		t.Fatal(err)
	}
	if !outboxRowStands(t, pool, sibID) {
		t.Fatal("source drop deleted the surviving kept-claims sibling")
	}
	var claimedBy int64
	if err := pool.QueryRow(t.Context(), `select coalesce(claimed_by, 0) from parked_decisions where issue='LEGION-1' and ref=$1`, ref).Scan(&claimedBy); err != nil {
		t.Fatal(err)
	}
	if claimedBy != sibID {
		t.Fatalf("kept decision claimed_by = %d before sibling ran, want %d", claimedBy, sibID)
	}
	// Run BEFORE F: sibling reads terminal marker, publishes NOTHING under sourceID's key, hands
	// its kept decision over to a fresh catch-up, and finishes itself.
	drainAtTime(t, runner, base.Add(time.Minute), "surviving kept sibling before floor")
	if outboxRowStands(t, pool, sibID) {
		t.Fatal("surviving kept sibling stayed queued after local terminal evaluation")
	}
	mu.Lock()
	for _, k := range keys {
		if row, _, ok := record.ParseOutboxKey(k); ok && row == sourceID {
			mu.Unlock()
			t.Fatalf("ended key %s was published by surviving sibling: %v", k, keys)
		}
	}
	mu.Unlock()
	// Confirm the kept decision was handed over (either claimed by a fresh catch-up or delivered by it).
	var freshClaim int64
	if err := pool.QueryRow(t.Context(), `select coalesce(claimed_by, 0) from parked_decisions where issue='LEGION-1' and ref=$1`, ref).Scan(&freshClaim); err != nil && err != pgx.ErrNoRows {
		t.Fatal(err)
	}
	if freshClaim == sibID {
		t.Fatalf("kept decision still claimed by ended sibling %d", sibID)
	}
	// Even after F elapses, nothing publishes under the ended key.
	drainAtTime(t, runner, floor.Add(time.Minute), "after floor elapsed")
	mu.Lock()
	defer mu.Unlock()
	for _, k := range keys {
		if row, _, ok := record.ParseOutboxKey(k); ok && row == sourceID {
			t.Fatalf("ended key %s was published after floor: %v", k, keys)
		}
	}
}

// keptSettlementState is every kept decision and readmitted approval with its claim and its hold,
// every outbox row but its lease, every processed-event mark, and every step run with the marks of
// its owner-steps, one line each: what an ended notice's finish may change. It leaves out the keys
// a notice's publish goes out under (store.KeepPublishedNoticeKey), which each attempt keeps before
// its publish, whatever the answer and the finish.
func keptSettlementState(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var state string
	if err := pool.QueryRow(t.Context(), `select concat_ws(E'\n',
		(select string_agg(concat_ws(' ', issue, ref, coalesce(claimed_by, 0), held_by_claim, held_by_delivery), E'\n' order by issue, ref) from parked_decisions),
		(select string_agg(concat_ws(' ', id, kind, attempts, next_at, retry_after_at, last_error, payload), E'\n' order by id) from outbox),
		(select string_agg(concat_ws(' ', source, event_id), E'\n' order by source, event_id) from processed_events
			where source <> 'outbox-notice-published'),
		(select string_agg(concat_ws(' ', 'approval', issue, step, nullif(artifact, ''), approved_version, latest_version, coalesce(claimed_by, 0),
			held_by_claim, held_by_delivery), E'\n' order by issue) from readmitted_approvals),
		(select string_agg(concat_ws(' ', 'run', issue, generation, task, kind, place, starts, run, owner_told_launch, nullif(owner_told_session, ''),
			owner_notice_ended_at), E'\n' order by issue, generation, task, kind, place, starts) from step_starts))`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// A stale lease changes no decision, claim, marker or row: while a surviving kept continuation's
// ended-notice finish waits for the decisions its row claims, another run takes the row's lease.
// The finish that then resumes under the old lease neither forgets a told decision (settleTold)
// nor hands an untold one over to a fresh catch-up (supersededKeptIn), and publishes nothing.
func runStaleLeaseEndedNoticeChangesNothing(t *testing.T) {
	for _, told := range []bool{false, true} {
		t.Run(fmt.Sprintf("told-%t", told), func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Microsecond)
			floor := base.Add(time.Hour)
			var mu sync.Mutex
			var keys []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req listenerwire.PublishRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					http.Error(w, err.Error(), 400)
					return
				}
				mu.Lock()
				keys = append(keys, req.DedupeKey)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"holder":"ses_arch","holder_state":"live"}`)
			}))
			t.Cleanup(server.Close)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: func() time.Time { return base }}, quietLogger(), workflowtest.Core)
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_arch")
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, engine: engine, gatedSteps: steps,
				notices: notify.NewWithTransport(server.URL, server.Client().Transport), supervisor: sup, project: "legion",
				now: func() time.Time { return base.Add(time.Minute) }}
			ref := "dispatch://LEGION-1/ask/ask-stale-lease"
			kept := record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: base, Issue: "LEGION-1"}}}
			var sourceID, sibID int64
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: ref, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: base}); err != nil {
					return err
				}
				source, err := record.NewOutboxRow("LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
					CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, base)
				if err != nil {
					return err
				}
				source.RetryAfterAt = &floor
				if sourceID, err = records.EnqueueID(ctx, tx, source); err != nil {
					return err
				}
				sib, err := record.NewOutboxRow("LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
					ResendOf: sourceID, Resends: 1, CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, floor)
				if err != nil {
					return err
				}
				sib.RetryAfterAt = &floor
				if sibID, err = records.EnqueueID(ctx, tx, sib); err != nil {
					return err
				}
				if told {
					if _, err := records.MarkProcessed(ctx, tx, record.KeptToldSource, record.OutboxKey(sourceID)); err != nil {
						return err
					}
				}
				return records.ClaimKeptDecisions(ctx, tx, "LEGION-1", kept, sibID)
			}); err != nil {
				t.Fatal(err)
			}
			// The source's drop ends the logical telling; the sibling survives on its kept claim and
			// is due for its own nonpublishing terminal evaluation.
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.DropOutboxRows(ctx, tx, []int64{sourceID})
			}); err != nil {
				t.Fatal(err)
			}
			before := keptSettlementState(t, pool)
			hold, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback(context.Background()) }()
			if _, err := hold.Exec(t.Context(), `select 1 from parked_decisions where claimed_by = $1 for update`, sibID); err != nil {
				t.Fatal(err)
			}
			pid := floorRunnerBackend(t, runner)
			ran, runCtx := make(chan error, 1), testwait.Context(t)
			go func() { ran <- runner.RunOnce(runCtx) }()
			awaitFloorRunnerLock(t, hold, pid, "the ended notice's finish to wait for the decisions its row claims", ran)
			replaced, err := hold.Exec(t.Context(), `update outbox set lease_token = 'replaced', lease_until = now() + interval '1 hour'
				where id = $1 and lease_token <> ''`, sibID)
			if err != nil {
				t.Fatal(err)
			}
			if replaced.RowsAffected() != 1 {
				t.Fatalf("replaced %d leases of row %d, want the one the waiting run holds", replaced.RowsAffected(), sibID)
			}
			if err := hold.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the run that resumes under the replaced lease", ran); err != nil {
				t.Fatal(err)
			}
			if after := keptSettlementState(t, pool); after != before {
				t.Fatalf("the finish under a replaced lease changed the kept settlement:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			var token string
			if err := pool.QueryRow(t.Context(), `select lease_token from outbox where id = $1`, sibID).Scan(&token); err != nil {
				t.Fatal(err)
			}
			if token != "replaced" {
				t.Fatalf("row %d lease = %q after the stale finish, want the replacing run's", sibID, token)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(keys) != 0 {
				t.Fatalf("the stale run published %v, want nothing", keys)
			}
		})
	}
}

// endsLocally is whether err is a Notice's local terminal end (noticeEndedLocally): the run's own
// pre-end action committed, and settle records the logical end and finishes the row under its
// lease (finishEndedNotice).
func endsLocally(err error) bool {
	var local noticeEndedLocally
	return errors.As(err, &local)
}

// runUnderReplacedLease drains runner while hold, a database barrier taken in a transaction of
// the test's own, keeps the run's settlement of row rowID waiting. Once the run waits, another
// run's lease replaces the row's, then the barrier is rolled back. It answers the kept
// settlement as it stood while the run waited and as the run left it, and the row's lease after
// the run ("" for a row gone), which its callers check after the settlement.
func runUnderReplacedLease(t *testing.T, pool *store.Pool, runner *outbox, rowID int64,
	hold func(context.Context, pgx.Tx) error) (atBarrier, after, lease string) {
	t.Helper()
	barrier, err := pool.BeginTx(t.Context(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = barrier.Rollback(context.Background()) }()
	if err := hold(t.Context(), barrier); err != nil {
		t.Fatal(err)
	}
	pid := floorRunnerBackend(t, runner)
	ran, runCtx := make(chan error, 1), testwait.Context(t)
	go func() { ran <- runner.RunOnce(runCtx) }()
	awaitFloorRunnerLock(t, barrier, pid, "the run's settlement to wait on the barrier", ran)
	atBarrier = keptSettlementState(t, pool)
	replaced, err := pool.Exec(t.Context(), `update outbox set lease_token = 'replaced', lease_until = now() + interval '1 hour'
		where id = $1 and lease_token <> ''`, rowID)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.RowsAffected() != 1 {
		t.Fatalf("replaced %d leases of row %d, want the one the waiting run holds", replaced.RowsAffected(), rowID)
	}
	if err := barrier.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the run that resumes under the replaced lease", ran); err != nil {
		t.Fatal(err)
	}
	after = keptSettlementState(t, pool)
	if err := pool.QueryRow(t.Context(), `select coalesce((select lease_token from outbox where id = $1), '')`, rowID).Scan(&lease); err != nil {
		t.Fatal(err)
	}
	return atBarrier, after, lease
}

// checkUnchangedUnderReplacedLease is the first two assertions of every stale-lease settlement
// case: the kept settlement is as it stood while the run waited, and the replacing lease holds the
// row.
func checkUnchangedUnderReplacedLease(t *testing.T, rowID int64, atBarrier, after, lease string) {
	t.Helper()
	if after != atBarrier {
		t.Fatalf("%s: the run under a replaced lease changed the kept settlement:\nat the barrier:\n%s\nafter:\n%s", t.Name(), atBarrier, after)
	}
	if lease != "replaced" {
		t.Fatalf("row %d lease = %q after the stale run, want the replacing run's", rowID, lease)
	}
}

// enqueueNoticeRow enqueues notice on issue at at, unleased, for the runner's drain to claim.
func enqueueNoticeRow(t *testing.T, pool *store.Pool, records record.Store, issue string, notice record.Notice, at time.Time) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = records.EnqueueID(ctx, tx, mustOutboxRow(t, issue, notice, at))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// A notice run writes on its leased row's behalf only under that lease: each settlement a run
// writes before the row's end — the hand-over of a superseded catch-up's decisions, the
// controller's copy of a disk notice nobody will hear, the parked decision of a stopped tree, and
// the telling of a published catch-up — commits only in a transaction that holds the row for
// update under the lease that ran it. Here another run takes the row's lease while the
// settlement waits on a barrier; the settlement that resumes under the old lease changes no
// decision, claim, mark or row.
func runStaleLeaseNoticeSettlements(t *testing.T) {
	t.Run("superseded_catch_up_hand_over", func(t *testing.T) {
		t.Parallel()
		base := time.Now().UTC().Truncate(time.Microsecond)
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		steps := config.DesignGateRootIssues.Steps()
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: func() time.Time { return base }}, quietLogger(), workflowtest.Core)
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
			Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
			State: supervise.StateReady, Session: "ses_arch", Generation: 3,
		}, ""); err != nil {
			t.Fatalf("create the architect claim: %v", err)
		}
		publisher := &holderPublisher{}
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, engine: engine, gatedSteps: steps,
			notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return base }}
		ref := "dispatch://LEGION-1/ask/ask-superseded"
		kept := record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: base, Issue: "LEGION-1"}}}
		// Launch 2's catch-up, which the architect's ready launch 3 supersedes (catchUpSuperseded):
		// it never published, so the run hands the decision it claims over to a fresh catch-up.
		var rowID int64
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: ref, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: base}); err != nil {
				return err
			}
			row, err := record.NewOutboxRow("LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "launch 2",
				CatchUp: &record.CatchUp{Generation: 1, Launch: 2, Decided: ref, Kept: &kept}}, base)
			if err != nil {
				return err
			}
			if rowID, err = records.EnqueueID(ctx, tx, row); err != nil {
				return err
			}
			return records.ClaimKeptDecisions(ctx, tx, "LEGION-1", kept, rowID)
		}); err != nil {
			t.Fatal(err)
		}
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from parked_decisions where claimed_by = $1 for update`, rowID)
			return err
		})
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
		if _, delivered := publisher.snapshot(); len(delivered) != 0 {
			t.Fatalf("the superseded catch-up published %+v, want nothing", delivered)
		}
	})
	t.Run("architect_ended_controller_copy", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateFailed)
		publisher := &holderPublisher{}
		publisher.setAbsent(architectTopic(t, "LEGION-1"))
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: time.Now}
		kept := record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect,
			Reason: "The daemon did not delete the pod of LEGION-1 (pod pod-a)."}
		rowID := enqueueNoticeRow(t, pool, records, "LEGION-1", kept, time.Now())
		// The barrier holds the notice's logical key and an uncommitted mark of its controller
		// copy, so the run waits before it writes the copy, whichever lock it reaches first.
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, func(ctx context.Context, tx pgx.Tx) error {
			if err := record.LockNoticeSend(ctx, tx, rowID); err != nil {
				return err
			}
			_, err := records.MarkProcessed(ctx, tx, keptPodControllerSource, record.OutboxKey(rowID))
			return err
		})
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
	})
	t.Run("stopped_tree_parked_decision", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, true)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
		publisher := &holderPublisher{}
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: time.Now}
		decision := record.Notice{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec"}
		rowID := enqueueNoticeRow(t, pool, records, "LEGION-1", decision, time.Now())
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, func(ctx context.Context, tx pgx.Tx) error {
			if err := record.LockNoticeSend(ctx, tx, rowID); err != nil {
				return err
			}
			_, err := records.MarkProcessed(ctx, tx, parkedDecisionSource, record.OutboxKey(rowID))
			return err
		})
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
		if _, delivered := publisher.snapshot(); len(delivered) != 0 {
			t.Fatalf("the stopped tree's notice published %+v, want nothing", delivered)
		}
	})
	t.Run("published_catch_up_told", func(t *testing.T) {
		t.Parallel()
		spec, at := "dispatch://LEGION-1/spec", time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: spec,
				Decision: record.DecisionDesignApproved, Actor: "user:alice", At: at})
		}); err != nil {
			t.Fatal(err)
		}
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
		publisher := &holderPublisher{}
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: time.Now}
		catchUp := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of LEGION-1", CatchUp: &record.CatchUp{
			Generation: 1, Launch: 1, Decided: "a person decided on the tree",
			Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: spec, At: at}}}}}
		rowID := enqueueNoticeRow(t, pool, records, "LEGION-1", catchUp, time.Now())
		// The catch-up publishes and marks its key told before the barrier; the telling's forget of
		// the decision it named waits on the decision's lock.
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from parked_decisions where issue = 'LEGION-1' and ref = $1 for update`, spec)
			return err
		})
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
		if _, delivered := publisher.snapshot(); len(delivered) != 1 {
			t.Fatalf("the catch-up published %d times, want the one publish before the barrier", len(delivered))
		}
	})
}

// The 504 receipt_timeout answer of a listener older than this release re-holds the notice from
// the run that sent it (noticeAnswered, reholdNotice): the copy and the claims it takes over, the
// logical end and hand-over of a superseded or spent catch-up, a stopped tree's parked decision and
// the end of a stopped tree's catch-up all commit only under the lease that ran the row. Here
// another run takes the row's lease while the re-hold waits on a barrier; the re-hold that resumes
// under the old lease changes no decision, claim, mark or row.
func runStaleLeaseReceiptTimeoutRehold(t *testing.T) {
	receiptTimeout := fmt.Errorf("publish notice: listener returned 504 Gateway Timeout: %w",
		notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses-architect"})
	// keptCatchUpRun queues the catch-up a ready writes for LEGION-1, which claims the one kept
	// decision, with LEGION-1's architect claim in architect, and answers the pool, a runner
	// publishing through publisher, the catch-up's row and a barrier that holds that decision.
	keptCatchUpRun := func(t *testing.T, publisher *hookPublisher, architect supervise.ClaimState) (*store.Pool, *outbox, int64, func(context.Context, pgx.Tx) error) {
		t.Helper()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", architect)
		ask := "dispatch://LEGION-1/ask/ask-receipt"
		now := time.Now()
		keepDecision(t, pool, records, "LEGION-1", ask, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
		keptCatchUp(t, pool, records, "LEGION-1", 1, now)
		rows := catchUpRows(t, pool, "LEGION-1")
		if len(rows) != 1 {
			t.Fatalf("%d catch-ups of LEGION-1, want the one the ready wrote", len(rows))
		}
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: func() time.Time { return now }, engine: wakeEngine(records, nil, func() time.Time { return now })}
		hold := func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select 1 from parked_decisions where issue = 'LEGION-1' and ref = $1 for update`, ask)
			return err
		}
		return pool, runner, rows[0].ID, hold
	}
	t.Run("copy", func(t *testing.T) {
		t.Parallel()
		publisher := &hookPublisher{answer: receiptTimeout}
		pool, runner, rowID, hold := keptCatchUpRun(t, publisher, supervise.StateWorking)
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, hold)
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
	})
	t.Run("superseded", func(t *testing.T) {
		t.Parallel()
		publisher := &hookPublisher{answer: receiptTimeout}
		pool, runner, rowID, hold := keptCatchUpRun(t, publisher, supervise.StateWorking)
		records := runner.records
		// The root is re-admitted while the catch-up publishes, so the re-hold finds it superseded.
		publisher.hook = func() error {
			return store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Issue(ctx, tx, "LEGION-1")
				if err != nil {
					return err
				}
				stored.Generation = 2
				return recordtest.WriteIssue(ctx, tx, records, *stored)
			})
		}
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, hold)
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
		publisher.ranHook(t)
	})
	t.Run("spent", func(t *testing.T) {
		t.Parallel()
		publisher := &hookPublisher{answer: receiptTimeout}
		pool, runner, rowID, hold := keptCatchUpRun(t, publisher, supervise.StateWorking)
		// The catch-up is the last copy the re-hold queues, so its claims are handed over instead.
		if _, err := pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{resends}', to_jsonb($1::int))
			where id = $2`, len(noticeReholdDelays), rowID); err != nil {
			t.Fatal(err)
		}
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, hold)
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
	})
	t.Run("stopped_tree", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, "LEGION-1", supervise.StateFailed)
		// The tree starts to linger while the notice publishes, so the re-hold finds its architect
		// stopped with it and relays the person's decision instead.
		publisher := &hookPublisher{answer: receiptTimeout, hook: func() error {
			return store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Issue(ctx, tx, "LEGION-1")
				if err != nil {
					return err
				}
				until := time.Now().Add(time.Hour)
				stored.Phase, stored.Status, stored.LingerUntil = phase.Done, "done", &until
				return recordtest.WriteIssue(ctx, tx, records, *stored)
			})
		}}
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", now: time.Now}
		decision := record.Notice{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec"}
		rowID := enqueueNoticeRow(t, pool, records, "LEGION-1", decision, time.Now())
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, func(ctx context.Context, tx pgx.Tx) error {
			if err := record.LockNoticeSend(ctx, tx, rowID); err != nil {
				return err
			}
			_, err := records.MarkProcessed(ctx, tx, parkedDecisionSource, record.OutboxKey(rowID))
			return err
		})
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
		publisher.ranHook(t)
	})
	t.Run("stopped_tree_kept_catch_up", func(t *testing.T) {
		t.Parallel()
		publisher := &hookPublisher{answer: receiptTimeout}
		pool, runner, rowID, hold := keptCatchUpRun(t, publisher, supervise.StateFailed)
		records := runner.records
		// The tree starts to linger while the catch-up publishes, so the re-hold finds its architect
		// stopped with it and ends the notice there, under the row's lease.
		publisher.hook = func() error {
			return rewriteIssue(context.Background(), pool, records, "LEGION-1", func(issue *record.Issue) {
				until := time.Now().Add(time.Hour)
				issue.Status, issue.LingerUntil = "done", &until
			})
		}
		atBarrier, after, lease := runUnderReplacedLease(t, pool, runner, rowID, hold)
		checkUnchangedUnderReplacedLease(t, rowID, atBarrier, after, lease)
		publisher.ranHook(t)
	})
}

// floorRunnerBackend gives this run one backend, separate from the test's lock holder and reads,
// in a pool that names the runner's project, since a pool that names none takes no project
// barrier (treelock.ErrNoHeld).
func floorRunnerBackend(t *testing.T, runner *outbox) uint32 {
	t.Helper()
	config, err := pg.PoolConfig(runner.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	raw, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(raw)
	pool.UseProject(runner.pool.Project())
	t.Cleanup(pool.Close)
	conn, err := raw.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	runner.pool = pool
	return pid
}

// awaitFloorRunnerLock reads this run's wait behind the test's own barrier.
func awaitFloorRunnerLock(t *testing.T, holder pgx.Tx, pid uint32, what string, answered <-chan error) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		select {
		case err := <-answered:
			t.Fatalf("%s: backend %d answered before queuing behind the barrier: %v", what, pid, err)
		default:
		}
		var waiting bool
		if err := holder.QueryRow(t.Context(), `select exists (select 1 from pg_stat_activity
			where pid = $1 and `+lockwaittest.Waiting+`
			and pg_backend_pid() = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
}
