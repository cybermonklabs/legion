package admit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type forceFaultStore struct {
	record.Store
	fail string
}

func (s forceFaultStore) GrantRunPermit(ctx context.Context, tx pgx.Tx, key string, permit record.RunPermit) (bool, error) {
	if s.fail == "permit" {
		return false, errors.New("injected permit failure")
	}
	if s.fail == "fenced permit" {
		return false, nil
	}
	return s.Store.GrantRunPermit(ctx, tx, key, permit)
}
func (s forceFaultStore) PutSlot(ctx context.Context, tx pgx.Tx, slot record.Slot) error {
	if s.fail == "slot" {
		return errors.New("injected slot failure")
	}
	return s.Store.PutSlot(ctx, tx, slot)
}
func (s forceFaultStore) PutForceStartDecision(ctx context.Context, tx pgx.Tx, decision record.ForceStartDecision) error {
	if s.fail == "decision" {
		return errors.New("injected decision failure")
	}
	return s.Store.PutForceStartDecision(ctx, tx, decision)
}
func (s forceFaultStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if s.fail == "task" && row.Kind == record.OutboxKindSupervise {
		return errors.New("injected task failure")
	}
	if s.fail == "publication" && row.Kind == record.OutboxKindForceStartPublish {
		return errors.New("injected publication failure")
	}
	return s.Store.Enqueue(ctx, tx, row)
}
func (s forceFaultStore) EnqueueStart(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if s.fail == "task" && row.Kind == record.OutboxKindSupervise {
		return errors.New("injected task failure")
	}
	return s.Store.EnqueueStart(ctx, tx, row)
}

func TestForceStartRollsBackPermitTaskDecisionAndPublicationOnFailure(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"permit", "fenced permit", "slot", "task", "decision", "publication"} {
		for _, child := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/child=%t", fault, child), func(t *testing.T) {
				pool, a, d := forceRig(t, child)
				before := issue(t, pool, forceTarget)
				faulty := forceFaultStore{Store: a.store, fail: fault}
				a.store = faulty
				a.engine = workflow.New(faulty, workflow.Config{Project: testProject, Repositories: testRepositories,
					Clock: func() time.Time { return fixedNow }}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
				fact := prepareForce(t, pool, a, d)
				_, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "force-test", "failed", fact, Handlers(a.store, testProject, a.engine, a)...)
				if err == nil {
					t.Fatal("atomic fault returned success")
				}
				assertForceUntouched(t, pool, before)
				if forceDecision(t, pool, fact.RequestID) != nil {
					t.Fatal("failed transaction committed a decision")
				}
				var effects int
				if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1`, forceTarget).Scan(&effects); err != nil {
					t.Fatal(err)
				}
				if effects != 0 {
					t.Fatalf("failed transaction left %d bootstrap/publication rows", effects)
				}
			})
		}
	}
}

func forceLostPlan(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		version := record.PlanVersion{Issue: forceTarget, Generation: 1, Version: 1, ArtifactID: "lost-role-plan", Source: record.PlanSourceOwner, GivenBy: architectClaim(t, forceRoot), GivenAt: fixedNow}
		tasks := []record.PlanTask{{Issue: forceTarget, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Check the widget.", State: record.TaskWaiting}}
		steps := []record.PlanStep{{Issue: forceTarget, Generation: 1, Task: "a", Position: 1, Role: "checker", Type: "testing"}, {Issue: forceTarget, Generation: 1, Task: "a", Position: 2, Role: "implementer", Type: "implementation"}}
		records := record.NewStore()
		if err := records.PutPlan(t.Context(), tx, version, tasks, steps); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPlanRoles(t.Context(), tx, forceTarget, 1, 1, []record.PlanRole{{
			Issue: forceTarget, Generation: 1, PlanVersion: 1, Role: "checker",
			Type: "testing", Model: "unlisted-model", Prompt: "Check the widget.",
		}}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestForceStartMissingRoleRollsBackBeforeOuterSettlement(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, true)
	forceLostPlan(t, pool)
	before := issue(t, pool, forceTarget)
	fact := prepareForce(t, pool, a, d)
	got := applyForce(t, pool, a, "missing-role", fact)
	if got.Refusal == nil || got.Refusal.Code != "FORCE_START_INITIAL_TASK_HELD" {
		t.Fatalf("missing-role refusal = %+v", got.Refusal)
	}
	assertForceUntouched(t, pool, before)
	inTx(t, pool, func(tx pgx.Tx) {
		plan, err := a.store.Plan(t.Context(), tx, forceTarget, 1)
		if err != nil || plan == nil || plan.Tasks[0].State != record.TaskWaiting {
			t.Fatalf("no-start rollback changed the plan: %+v, %v", plan, err)
		}
	})
	// ApplyFact above includes the engine's outer SettleFact after the refusal.
	// It must see none of the tentative child's write or task-stop bookkeeping.
	if forceStartCount(t, pool, forceRoot) != 0 || forceStartCount(t, pool, forceOther) != 0 {
		t.Fatal("outer settlement started another issue after rollback")
	}
}

func TestForceStartFencesRelationshipsAndTreeRunUnderTheFactLock(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"target parent", "target tree", "target generation", "root parent", "root generation", "root tree run"} {
		t.Run(change, func(t *testing.T) {
			pool, a, d := forceRig(t, true)
			if change == "root tree run" {
				// A next change raises the root's generation without rerunning its tree.
				// Complete the tree rerun after preparation to isolate the tree-run fence.
				root := issue(t, pool, forceRoot)
				root.Generation++
				putIssue(t, pool, root)
			}
			fact := prepareForce(t, pool, a, d)
			key := forceTarget
			if strings.HasPrefix(change, "root ") {
				key = forceRoot
			}
			moved := issue(t, pool, key)
			switch change {
			case "target parent", "root parent":
				parent := "LEGION-999"
				moved.Parent = &parent
			case "target tree":
				moved.Tree = forceOther
			case "target generation", "root generation":
				moved.Generation++
			case "root tree run":
				inTx(t, pool, func(tx pgx.Tx) {
					if err := a.engine.ClearTreeGeneration(t.Context(), tx, moved.Key, moved.Generation-1, fixedNow); err != nil {
						t.Fatal(err)
					}
				})
				current := issue(t, pool, forceRoot)
				if current.TreeRun() == fact.Root.TreeRun || current.Generation != fact.Root.Generation {
					t.Fatalf("tree rerun changed generation %d/run %d from fence %+v; want only the persisted tree run changed",
						current.Generation, current.TreeRun(), fact.Root)
				}
			}
			putIssue(t, pool, moved)
			before := issue(t, pool, forceTarget)
			got := applyForce(t, pool, a, "raced", fact)
			if got.Refusal == nil || got.Refusal.Code != "FORCE_START_SUPERSEDED" {
				t.Fatalf("race refusal = %+v", got.Refusal)
			}
			assertForceUntouched(t, pool, before)
		})
	}
}

func TestForceStartDistinguishesLifecycleEventsFromUnrelatedEdits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, payload, kind string
		refuse              bool
	}{
		{"status", `{"changed":["status"],"labels":["legion"]}`, "issue.updated", true},
		{"parent", `{"changed":["parent"],"labels":["legion"]}`, "issue.updated", true},
		{"closed", `{"labels":["legion"]}`, "issue.closed", true},
		{"label removed", `{"changed":["labels"],"labels":[]}`, "issue.updated", true},
		{"unrelated labels", `{"changed":["labels"],"labels":["other","LEGION"]}`, "issue.updated", false},
		{"label order", `{"changed":["labels"],"labels":["other","legion"]}`, "issue.updated", false},
		{"comment", `{"body":"an unrelated comment"}`, "comment.created", false},
		{"title", `{"changed":["title"],"labels":["legion"]}`, "issue.updated", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, a, d := forceRig(t, false)
			d.events = []json.RawMessage{json.RawMessage(fmt.Sprintf(`{"seq":4,"type":%q,"actor":{"kind":"session","id":"legion-daemon:LEGION"},"payload":%s}`, tc.kind, tc.payload))}
			fact := prepareForce(t, pool, a, d)
			got := applyForce(t, pool, a, "event", fact)
			if tc.refuse != (got.Refusal != nil) {
				t.Fatalf("lifecycle %s refusal = %+v", tc.name, got.Refusal)
			}
		})
	}
}

func TestForceStartRejectsFabricatedForeignAndUnscopedAuthorization(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unprepared event", "foreign project", "wrong issue", "wrong request", "unscoped", "missing"} {
		t.Run(mode, func(t *testing.T) {
			pool, a, d := forceRig(t, false)
			wanted := d.request.RequestID
			before := issue(t, pool, forceTarget)
			var fact intake.ForceStart
			switch mode {
			case "foreign project":
				d.request.Project = "OTHER"
			case "wrong issue":
				d.request.Issue = forceOther
			case "wrong request":
				d.request.RequestID = "a812db76-195c-432d-a076-389a9ce25b14"
			case "unscoped":
				d.request.Scopes = []string{"person"}
			case "missing":
				d.err = &dispatch.Error{Status: 404, Code: "FORCE_START_REQUEST_NOT_FOUND"}
			}
			fact = intake.ForceStart{Issue: forceTarget, RequestID: wanted, RequestSeq: 3}
			if mode != "unprepared event" {
				var err error
				fact, err = intake.PrepareForceStart(t.Context(), pool, a.store, d, testProject, fact)
				if err != nil {
					t.Fatal(err)
				}
			}
			got := applyForce(t, pool, a, "invalid", fact)
			if got.Refusal == nil {
				t.Fatal("fabricated authorization was accepted")
			}
			assertForceUntouched(t, pool, before)
			if forceDecision(t, pool, fact.RequestID) != nil {
				t.Fatal("invalid identity occupied an immutable request decision")
			}
		})
	}
}

func TestForceStartConcurrentDeliveriesCommitOneDecisionAndOneTask(t *testing.T) {
	t.Parallel()
	pool, a, d := forceRig(t, false)
	fact := prepareForce(t, pool, a, d)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, id := range []string{"one", "two"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "concurrent", id, fact, Handlers(a.store, testProject, a.engine, a)...)
			errs <- err
		}(id)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if forceStartCount(t, pool, forceTarget) != 1 || forceDecision(t, pool, fact.RequestID) == nil {
		t.Fatal("concurrent delivery did not commit one task and one decision")
	}
}
