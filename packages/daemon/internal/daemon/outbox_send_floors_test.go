package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
					if _, _, err := rig.runner.supervisor.Create(t.Context(), supervise.Claim{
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
					if first != record.OutboxKey(id) || second != first {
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
					var inherited *time.Time
					if err := rig.pool.QueryRow(t.Context(), `select id,retry_after_at from outbox where kind='notice' and payload->>'kind'=$1`, string(record.HookPromptUndeliveredNotice)).Scan(&followUp, &inherited); err != nil {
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
					if first != record.OutboxKey(id) || second != record.OutboxKey(followUp) || first == second {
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
	notice, key := payload.(record.Notice).Published(id)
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
	drainAtTime(t, rig.runner, base.Add(time.Second), "a genuinely new key before the old floor")
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || keys[0] != key || keys[1] != record.OutboxKey(fresh) || outboxRowStands(t, rig.pool, fresh) {
		t.Fatalf("logical end leaked into the new key's delivery: %v", keys)
	}
	fmt.Printf("dropped in-flight notice %s stayed ended; new key %s delivered\n", key, record.OutboxKey(fresh))
}

// F8: both a previously floored StoppedBy/route transition and a ClearGeneration deleting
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
		key := record.OutboxKey(id)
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
		fresh := enqueueRoleAnswerRow(t, roleRig{runner: runner, pool: pool}, "LEGION-1", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "new"}, base.Add(10*time.Minute+time.Second))
		drainAtTime(t, runner, base.Add(10*time.Minute+time.Second), "new key after StoppedBy end")
		mu.Lock()
		defer mu.Unlock()
		if len(keys) != 2 || keys[0] != key || keys[1] != record.OutboxKey(fresh) {
			t.Fatalf("keys = %v, want [%s %s]", keys, key, record.OutboxKey(fresh))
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
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: func() time.Time { return base }}, quietLogger())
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
		key := record.OutboxKey(id)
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
		fresh := enqueueRoleAnswerRow(t, roleRig{runner: runner, pool: pool}, "LEGION-1", record.Notice{Kind: "pr-blocked", Role: claim.RoleArchitect, Reason: "fresh"}, base.Add(time.Second))
		drainAtTime(t, runner, base.Add(time.Second), "new key after ClearGeneration")
		mu.Lock()
		defer mu.Unlock()
		oldCount, freshSeen := 0, false
		for _, k := range keys {
			if k == key {
				oldCount++
			}
			if k == record.OutboxKey(fresh) {
				freshSeen = true
			}
		}
		if oldCount != 1 || !freshSeen || outboxRowStands(t, pool, fresh) {
			t.Fatalf("keys = %v (oldCount=%d, freshSeen=%t, freshQueued=%t), want old key %s once and fresh key %s delivered",
				keys, oldCount, freshSeen, outboxRowStands(t, pool, fresh), key, record.OutboxKey(fresh))
		}
	})
}

// F9: a surviving continuation holding kept decisions and a live floor is not deleted when its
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
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: steps, Clock: func() time.Time { return base }}, quietLogger())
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
		if k == record.OutboxKey(sourceID) {
			mu.Unlock()
			t.Fatalf("ended key %s was published by surviving sibling: %v", record.OutboxKey(sourceID), keys)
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
		if k == record.OutboxKey(sourceID) {
			t.Fatalf("ended key %s was published after floor: %v", record.OutboxKey(sourceID), keys)
		}
	}
}
