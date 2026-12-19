package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reenteredChildKey is the child of the correction rig's live root that the test here takes out of
// the workflow and a person sets todo again, and reenteredChildTitle and reenteredChildRank are what
// Dispatch shows of it.
const (
	reenteredChildKey   = "LEGION-401"
	reenteredChildTitle = "the child"
	reenteredChildRank  = "B"
)

// A child out of the workflow on acme/widgets that Dispatch moves to acme/tools meanwhile, then set
// todo again by a person, starts its next run (generation 2) on acme/tools, with acme/widgets kept
// as the repository it left (workflow's ReenterChild). The record of that run says so, and so does
// its first worker launch, the planner's: its task names acme/tools at its default branch as the
// issue's repository, says the daemon changed the repository from acme/widgets and when, and says
// the work is on acme/tools now; and the launch itself works acme/tools at release/v7.1.
//
// The child leaves the workflow by a person's backlog in Dispatch and comes back by a person's todo,
// each delivered as the event consumer delivers a move with no session (intake.DispatchIssue). The
// consumer prepares each first, which for a recorded issue moving to another repository reads
// GitHub for it (prepareRecorded); the rig's reads stand in for that preparation. Each goes through
// the rig's engine then admission. The launch is built by the daemon's own specs over the
// workflow's own launch read (workflowRuntime.issueLaunchRepository) on the same database, as
// newLeftPullRequestRig builds it, so nothing between the record and the task is faked.
func TestRepositoryCorrectionFollowsAPersonsTodoOfAChildIntoTheFirstLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newCorrectionRig(t)
	// The project admits two issues, the root holds one slot and its spec gate is open, so the
	// child's next run is offered the other slot and the promotion in the todo's own fact starts its
	// planner.
	r.admission = admit.New(r.records, r.engine, 2, correctionProject, quietLogger())
	root := correctionKey
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, openSpecGate(correctionKey, 1)); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: reenteredChildKey, Tree: correctionKey, Parent: &root, Project: correctionProject,
			Title: reenteredChildTitle, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: reenteredChildRank,
			LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}, phase.Planning)
		return err
	}); err != nil {
		t.Fatalf("record the child of %s: %v", correctionKey, err)
	}

	// The child leaves the workflow by a backlog in Dispatch while Dispatch still resolves it to
	// acme/widgets.
	applyFact(t, r.pool, "dispatch", "child-backlog-3", r.prepared(intake.DispatchIssue{Key: reenteredChildKey, Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: reenteredChildTitle, Parent: correctionKey, Rank: reenteredChildRank, ResolvedRepo: "acme/widgets"}), r.engine, r.admission)
	out := recordOf(t, r.pool, r.records, reenteredChildKey)
	if out.Phase != phase.Done || out.Status != "backlog" || out.Generation != 1 || out.Repo != "acme/widgets" || out.RepoCorrection != nil {
		t.Fatalf("the child out of the workflow = %#v, want it at generation 1, backlog, on acme/widgets and corrected in nothing", out)
	}

	// Dispatch moves the child to acme/tools while it is out of the workflow, so the event of the
	// person's todo resolves it to acme/tools.
	applyFact(t, r.pool, "dispatch", "child-todo-4", r.prepared(intake.DispatchIssue{Key: reenteredChildKey, Seq: 4, Type: "issue.updated",
		Status: "todo", Title: reenteredChildTitle, Parent: correctionKey, Rank: reenteredChildRank, ResolvedRepo: "acme/tools"}), r.engine, r.admission)
	reentered := recordOf(t, r.pool, r.records, reenteredChildKey)
	r.correctedOn(reentered, "acme/tools", "release/v7.1", "acme/tools", "acme/widgets")
	if reentered.Generation != 2 || reentered.Phase != phase.Planning {
		t.Fatalf("the child a person set todo again is at generation %d in %s, want its next run (generation 2) planning on the corrected repository",
			reentered.Generation, reentered.Phase)
	}
	planners := 0
	for _, start := range sweptStarts(t, r.pool, reenteredChildKey) {
		if start.role == claim.RolePlanner && start.task != "" {
			planners++
		}
	}
	if planners != 1 {
		t.Fatalf("the child a person set todo again holds %d planner starts carrying a task, want the one its promotion queued: the planner is its first worker", planners)
	}

	// The planner's launch, built as the daemon builds it from the record as it stands now.
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const project = "legion"
	w := launchReadRuntime(r.pool, r.records, quietLogger(), "acme/widgets", "acme/tools")
	launches := specs{
		stateDir: t.TempDir(), project: project, prompts: composer,
		repository: w.issueLaunchRepository,
		appOwners:  func(appauth.AppRole, claim.Role) []string { return []string{"acme"} },
	}
	token, err := claim.NewToken(project, reenteredChildKey, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := launches.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: reenteredChildKey, Tree: correctionKey, Role: claim.RolePlanner})
	if err != nil {
		t.Fatalf("the launch of %s: %v", token, err)
	}
	addressing := spec.Prompt.Addressing
	for _, want := range []string{
		"Your issue's repository is acme/tools (default branch release/v7.1);",
		"The daemon changed your issue's repository from acme/widgets at 2026-11-12T09:30:00Z.",
		"Your issue's branch and your issue's pull request are on acme/widgets.",
		"Your work on this issue is on acme/tools now.",
	} {
		if !strings.Contains(addressing, want) {
			t.Errorf("the first launch of the child a person set todo again is told %q, want it to say %q", addressing, want)
		}
	}
	if spec.Repository.String() != "acme/tools" || spec.DefaultBranch != "release/v7.1" {
		t.Errorf("the first launch of the child a person set todo again works %s at %s, want acme/tools at release/v7.1", spec.Repository, spec.DefaultBranch)
	}
}
