package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const runRoot, runMember = "ACME-1", "ACME-2"

func runIssue(key string) Issue {
	issue := Issue{Key: key, Tree: runRoot, Project: "ACME", Title: key, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if key != runRoot {
		parent := runRoot
		issue.Parent = &parent
	}
	return issue
}

func runGenerationOf(t *testing.T, st *store.Store, key string) uint64 {
	t.Helper()
	var generation int64
	if err := st.Pool().QueryRow(context.Background(), `select tree_generation from issues where key = $1`, key).Scan(&generation); err != nil {
		t.Fatalf("read the tree generation of %s: %v", key, err)
	}
	return uint64(generation)
}

func TestAWholeTreeRerunRaisesTheTreeGeneration(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	root := runIssue(runRoot)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		seedAt(t, tx, runIssue(runMember), phase.Implementing)
	})
	if _, err := st.OpenTreeLifecycle(ctx, "acme", runRoot, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", runRoot, err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issue_releases
		(project, issue, generation, first_row, boundary_row, last_row, started_row, role, suspended, marked_at)
		values ('acme', $1, 1, 5, 6, 10, 0, 'architect', '{}', now())`, runMember); err != nil {
		t.Fatalf("mark the release of %s: %v", runMember, err)
	}
	token, err := claim.NewToken("acme", runMember, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "acme", Tree: runRoot, Issue: runMember, Role: claim.RoleArchitect,
		TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased}); err != nil {
		t.Fatal(err)
	}
	release := func() store.ReleaseDecision {
		t.Helper()
		decision, err := st.IssueRelease(ctx, "acme", store.IssueReleased{Issue: runMember, Tree: runRoot, IssueGeneration: 1, TreeGeneration: 1, Row: 10},
			OutOfWorkflow)
		if err != nil {
			t.Fatalf("decide the release of %s: %v", runMember, err)
		}
		return decision
	}
	if decision := release(); decision.Act != store.ReleaseActs {
		t.Fatalf("the member's release before the rerun = %s (%s), want it to tear the pod down", decision.Act, decision.Cause)
	}

	root.Generation = 2
	inTx(t, st, func(tx pgx.Tx) { must(t, recordtest.WriteIssue(ctx, tx, records, root)) })
	if got := runGenerationOf(t, st, runRoot); got != 1 {
		t.Fatalf("the root's tree generation after its write at generation 2 = %d, want 1: only the clear of the whole tree raises it", got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.ClearTreeGeneration(ctx, tx, runRoot, 1, forgetNothing)
		must(t, err)
	})
	if got := runGenerationOf(t, st, runRoot); got != 2 {
		t.Fatalf("the root's tree generation after the clear of its tree = %d, want 2, the root's new generation", got)
	}
	if decision := release(); decision.Act != store.ReleaseCancel || decision.Cause != store.ReleaseCauseUnauthorized {
		t.Fatalf("the member's release after the rerun = %s (%s), want it cancelled as unauthorized: its tree's run is over", decision.Act, decision.Cause)
	}
}

func TestARootAHandOverMadeStartsItsTreeGenerationAtItsOwn(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	member := runIssue(runMember)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, runIssue(runRoot), phase.Implementing)
		seedAt(t, tx, member, member.Phase)
	})

	member.Tree, member.Generation, member.HandedOverFrom = runMember, 3, runRoot
	inTx(t, st, func(tx pgx.Tx) { must(t, recordtest.WriteIssue(ctx, tx, records, member)) })
	if got := runGenerationOf(t, st, runMember); got != 3 {
		t.Fatalf("the tree generation of %s as a root of its own at generation 3 = %d, want 3", runMember, got)
	}
	if got := runGenerationOf(t, st, runRoot); got != 1 {
		t.Fatalf("the tree generation of %s, which %s left = %d, want 1", runRoot, runMember, got)
	}

	member.Generation = 4
	inTx(t, st, func(tx pgx.Tx) { must(t, recordtest.WriteIssue(ctx, tx, records, member)) })
	if got := runGenerationOf(t, st, runMember); got != 3 {
		t.Fatalf("the tree generation of %s after its write at generation 4 in its own tree = %d, want 3", runMember, got)
	}
}

func TestAnIssueKeepsTheGenerationItsReadmissionOpened(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	read := func(key string) *Issue {
		t.Helper()
		var got *Issue
		inTx(t, st, func(tx pgx.Tx) {
			issue, err := records.Issue(ctx, tx, key)
			must(t, err)
			got = issue
		})
		return got
	}
	root, member := runIssue(runRoot), runIssue(runMember)
	root.Generation, root.ReadmittedGeneration, root.ReadmittedSeq = 2, 2, 17
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		seedAt(t, tx, member, member.Phase)
	})

	got := read(runRoot)
	if got.ReadmittedGeneration != 2 || got.ReadmittedSeq != 17 {
		t.Fatalf("%s read back the re-admitted generation %d at sequence %d, want 2 at 17", runRoot, got.ReadmittedGeneration, got.ReadmittedSeq)
	}
	if readmission := got.Readmitted(); readmission == nil || *readmission != (Readmission{Issue: runRoot, Seq: 17}) {
		t.Fatalf("%s reads its re-admission as %+v, want %s at sequence 17", runRoot, readmission, runRoot)
	}
	if readmission := read(runMember).Readmitted(); readmission != nil {
		t.Fatalf("%s, never re-admitted, reads the re-admission %+v, want none", runMember, readmission)
	}

	got.Generation = 3
	inTx(t, st, func(tx pgx.Tx) { must(t, recordtest.WriteIssue(ctx, tx, records, *got)) })
	if changed := read(runRoot); changed.ReadmittedGeneration != 2 || changed.ReadmittedSeq != 17 || changed.Readmitted() != nil {
		t.Fatalf("%s after its next change holds the re-admitted generation %d at sequence %d and reads %+v, want 2 at 17 kept and no re-admission of generation 3",
			runRoot, changed.ReadmittedGeneration, changed.ReadmittedSeq, changed.Readmitted())
	}
}
