package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	rerunChildKey   = "LEGION-401"
	rerunChildTitle = "the child"
	rerunChildRank  = "B"
)

// childStatusWrite applies a Dispatch status at the fact boundary. It supplies the repository
// read on the observed row, but the delivered status fact drives the recorded child's move.
// Keeping the two on separate facts tests that the repository read survives that substitution.
func (r *correctionRig) childStatusWrite(seq int64, status, resolved string) {
	r.t.Helper()
	parent := correctionKey
	written := dispatch.Issue{Key: rerunChildKey, Project: correctionProject, Title: rerunChildTitle, Status: status, Parent: &parent,
		Rank: rerunChildRank, LastSeq: seq, ResolvedRepo: resolved}
	event := intake.OwnStatusWrite(written, claim.RoleArchitect, "")
	fact := r.prepared(intake.ObservedIssue(written))
	fact.Delivered = &event
	applyFact(r.t, r.pool, "api", fmt.Sprintf("status/own-write-%d", seq), fact, r.engine, r.admission)
}

// A repository correction learned when the child returns to Todo must be visible to its
// first worker launch. The test reads the launch spec, not just the record, because the task
// and checkout could still use the old repository even when the record is correct.
func TestRepositoryCorrectionFollowsAChildsTodoIntoItsFirstLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newCorrectionRig(t)
	// The open gate and second slot keep admission from masking a bad launch repository.
	r.admission = admit.New(r.records, r.engine, 2, correctionProject, quietLogger())
	root := correctionKey
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, openSpecGate(correctionKey, 1)); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: rerunChildKey, Tree: correctionKey, Parent: &root, Project: correctionProject,
			Title: rerunChildTitle, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: rerunChildRank,
			LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}, phase.Planning)
		return err
	}); err != nil {
		t.Fatalf("record the child of %s: %v", correctionKey, err)
	}

	// The child leaves the workflow by a backlog in Dispatch while Dispatch still resolves it to
	// acme/widgets.
	applyFact(t, r.pool, "dispatch", "child-backlog-3", r.prepared(intake.DispatchIssue{Key: rerunChildKey, Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: rerunChildTitle, Parent: correctionKey, Rank: rerunChildRank, ResolvedRepo: "acme/widgets"}), r.engine, r.admission)
	out := recordOf(t, r.pool, r.records, rerunChildKey)
	if out.Phase != phase.Done || out.Status != "backlog" || out.Generation != 1 || out.Repo != "acme/widgets" || out.RepoCorrection != nil {
		t.Fatalf("the child out of the workflow = %#v, want it at generation 1, backlog, on acme/widgets and corrected in nothing", out)
	}

	// The current Dispatch row resolves to acme/tools; the parked record still names acme/widgets.
	r.childStatusWrite(4, "todo", "acme/tools")
	rerun := recordOf(t, r.pool, r.records, rerunChildKey)
	r.correctedOn(rerun, "acme/tools", "release/v7.1", "acme/tools", "acme/widgets")
	if rerun.Generation != 2 || rerun.Phase != phase.Planning {
		t.Fatalf("the rerun child is at generation %d in %s, want its next run (generation 2) planning on the corrected repository",
			rerun.Generation, rerun.Phase)
	}
	planners := 0
	for _, start := range sweptStarts(t, r.pool, rerunChildKey) {
		if start.role == claim.RolePlanner && start.task != "" {
			planners++
		}
	}
	if planners != 1 {
		t.Fatalf("the rerun child holds %d planner starts carrying a task, want the one its promotion queued: the planner is its first worker", planners)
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
	token, err := claim.NewToken(project, rerunChildKey, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := launches.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: rerunChildKey, Tree: correctionKey, Role: claim.RolePlanner})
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
			t.Errorf("the first launch of the rerun child is told %q, want it to say %q", addressing, want)
		}
	}
	if spec.Repository.String() != "acme/tools" || spec.DefaultBranch != "release/v7.1" {
		t.Errorf("the first launch of the rerun child works %s at %s, want acme/tools at release/v7.1", spec.Repository, spec.DefaultBranch)
	}
}
