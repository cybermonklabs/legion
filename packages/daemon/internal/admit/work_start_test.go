package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func designCompletion(t *testing.T, projectName, key string, generation uint64) intake.DesignCompleted {
	t.Helper()
	project, err := claim.ProjectToken(projectName)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	return intake.DesignCompleted{Issue: key, Generation: generation, Start: record.WorkStart{
		At: fixedNow, Generation: generation, Claim: owner, Session: "design-session-" + key,
		Summary: "Use the issue plan.", Report: `{"summary":"Use the issue plan."}`,
	}}
}

func completeDesign(t *testing.T, pool *pgxpool.Pool, a *Admission, key string) {
	t.Helper()
	generation := issue(t, pool, key).Generation
	applyOwnersCall(t, pool, a, "design-complete-"+key, designCompletion(t, a.project, key, generation))
}

// completeDesignBeforePass leaves the worker starts to the single admission pass under test.
func completeDesignBeforePass(t *testing.T, pool *pgxpool.Pool, a *Admission, key string) {
	t.Helper()
	fact := designCompletion(t, a.project, key, issue(t, pool, key).Generation)
	result, err := applyRankedFact(t, t.Context(), pool, "api", "design-complete-"+key, fact, a.engine)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		t.Fatalf("complete design of %s = %+v (%v), want it taken", key, result, err)
	}
}

func seedLegacyWorkStart(t *testing.T, pool *pgxpool.Pool, keys ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		for _, key := range keys {
			got, err := records.Issue(ctx, tx, key)
			if err != nil || got == nil {
				t.Fatalf("read previously started issue %s: %v (%v)", key, got, err)
			}
			if got.WorkStart != nil {
				continue
			}
			if err := records.RecordWorkStart(ctx, tx, key, got.Generation, record.WorkStart{At: fixedNow}); err != nil {
				t.Fatalf("seed earlier work start of %s: %v", key, err)
			}
		}
	})
}

func TestAdmissionStartsWorkOnlyAfterTheIssuesOwnerCompletesDesign(t *testing.T) {
	t.Parallel()
	const root, child, other, spec = "LEGION-100", "LEGION-101", "LEGION-200", "root-spec"
	pool := migratedPool(t)
	a := quiet(t, 3)
	apply(t, pool, a, "root-todo", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 1,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed}, a.engine)
	seedSlottedInPhase(t, pool, testProject, other, "B", phase.Testing, nil)
	seedLegacyWorkStart(t, pool, other)

	applyOwnersCall(t, pool, a, "root-plan", intake.PlanGiven{Issue: root, Generation: 1, GivenBy: architectClaim(t, root),
		Plan: plan.Plan{ArtifactID: "root-plan", Version: 1, Tasks: []plan.Task{{ID: "a", Text: "Build the widget.", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}}}}})
	view := &dispatch.Issue{Key: root, Project: testProject, Status: "in_progress", PrimaryArtifactID: spec}
	applyFact(t, pool, a, "root-approved-spec", intake.DispatchArtifact{Key: root, Issue: view, ArtifactID: spec,
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 2, At: reviewedAt}, Actor: alice})
	applyFact(t, pool, a, "root-draft-spec", intake.DispatchArtifact{Key: root, Issue: view, ArtifactID: spec,
		Kind: intake.DispatchArtifactVersion, Version: 2, Mark: seqMark(3)})
	inTx(t, pool, func(tx pgx.Tx) {
		if approved, _, err := record.NewStore().DesignApproved(t.Context(), tx, root, spec, ""); err != nil || !approved {
			t.Fatalf("root spec approval after the draft = %t, %v; want the recorded approval retained", approved, err)
		}
	})
	if got := issue(t, pool, root); got.Phase != phase.Admitted || got.WorkStart != nil {
		t.Fatalf("root with an owner plan, an approval and a later draft = %s with receipt %v; want admitted without a receipt", got.Phase, got.WorkStart)
	}
	if starts := startsOf(t, pool, root); len(starts) != 1 || starts[0].role != claim.RoleArchitect {
		t.Fatalf("root starts after the approval and draft = %+v; want the original architect and no worker start", starts)
	}

	applyMirrored(t, pool, a, "release-child", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: child}, a.engine)
	if got := issue(t, pool, child); got.Tree != root || got.Phase != phase.Admitted || got.WorkStart != nil {
		t.Fatalf("child before design completion = %s in %s with receipt %v; want admitted in %s without a receipt", got.Phase, got.Tree, got.WorkStart, root)
	}
	if got := startsOf(t, pool, child); len(got) != 1 || got[0].role != claim.RoleArchitect || got[0].needsSlot {
		t.Fatalf("child starts before design completion = %+v; want only its own architect, with no worker slot requirement", got)
	}
	assertRowHolders(t, pool, root, other)

	completion := designCompletion(t, testProject, child, 1)
	wrongOwner := completion
	wrongOwner.Start.Claim = architectClaim(t, root)
	result, err := applyRankedFact(t, t.Context(), pool, "api", "wrong-owner", wrongOwner, a.engine, a)
	if err != nil || !result.Unspent || result.Refusal == nil || result.Refusal.Code != "DESIGN_OWNER_REQUIRED" {
		t.Fatalf("parent architect completing child's design = %+v (%v); want DESIGN_OWNER_REQUIRED", result, err)
	}
	if got := startsOf(t, pool, child); len(got) != 1 || got[0].role != claim.RoleArchitect {
		t.Fatalf("child starts after refused completion = %+v; want only its architect", got)
	}

	applyOwnersCall(t, pool, a, "complete-child", completion)
	got := issue(t, pool, child)
	if got.Phase != phase.Planning || got.WorkStart == nil || *got.WorkStart != completion.Start {
		t.Fatalf("child after design completion = %s with receipt %+v; want planning with %+v", got.Phase, got.WorkStart, completion.Start)
	}
	if got := startsOf(t, pool, child); len(got) != 2 || got[0].role != claim.RoleArchitect || got[1].role != claim.RolePlanner ||
		!strings.Contains(got[1].task, completion.Start.Report) {
		t.Fatalf("child starts after completion = %+v; want its original architect and exactly one planner with the report", got)
	}
	applyOwnersCall(t, pool, a, "retry-child", completion)
	tick(t, pool, a, "tick-after-child-start")
	if starts := startsOf(t, pool, child); len(starts) != 2 || starts[0].role != claim.RoleArchitect || starts[1].role != claim.RolePlanner {
		t.Fatalf("child starts after retry and tick = %+v; want the same architect and planner", starts)
	}
	if got := issue(t, pool, root); got.Phase != phase.Admitted || got.WorkStart != nil {
		t.Fatalf("root after its child's completion = %s with receipt %v; want admitted without a receipt", got.Phase, got.WorkStart)
	}
	if starts := startsOf(t, pool, root); len(starts) != 1 || starts[0].role != claim.RoleArchitect {
		t.Fatalf("root starts after the child's completion = %+v; want the original architect and no worker start", starts)
	}
	if got := issue(t, pool, other); got.Phase != phase.Testing || got.Generation != 1 || len(startsOf(t, pool, other)) != 0 {
		t.Fatalf("unrelated issue after completion = %s in generation %d; want its existing testing phase without a new start", got.Phase, got.Generation)
	}
}
