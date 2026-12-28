package workflow

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A root's done close lingers its tree. A member that Dispatch already shows done, here a done the
// daemon kept in verifying, has no work left: its claim is released by the root's close itself, as
// its own done close would release it, not left to the linger's expiry. A member whose Dispatch
// status is not done keeps the linger's end of session, as before.
func TestARootsDoneCloseReleasesTheClaimOfAMemberDispatchShowsDoneBeforeTheLingerExpires(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
	done := record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Kept done", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 1}
	open := record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Still open", Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1}
	for _, issue := range []record.Issue{root, done, open} {
		seedAt(t, pool, issue, issue.Phase)
	}
	seedTreeLifecycle(t, pool, root.Key)
	seedArchitectClaimIn(t, pool, root.Key, root.Key, root.Generation, supervise.StateWorking)
	for _, member := range []struct {
		issue string
		role  claim.Role
	}{{done.Key, claim.RoleTester}, {open.Key, claim.RolePlanner}} {
		token, err := claim.NewToken("legion", member.issue, member.role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, $4, 1, $5, '', $6, 0, 0, 0, 0)`,
			string(token), root.Key, member.issue, string(member.role), "ses-"+member.issue, string(supervise.StateWorking)); err != nil {
			t.Fatalf("seed the %s claim of %s: %v", member.role, member.issue, err)
		}
	}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "closed", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.closed", Status: record.DoneStatus, Title: root.Title, Rank: root.Rank, DaemonActor: true}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply Dispatch's close of %s: %v", root.Key, err)
	}
	if after := issueRecord(t, pool, root.Key); after.Phase != phase.Done || !after.Lingers() {
		t.Fatalf("after Dispatch's close the root = phase %s linger %v, want done and lingering", after.Phase, after.LingerUntil)
	}
	// The fold's claimTargets names one target per role of an issue, so each request below is one
	// row per role: the tester's is the seeded claim, the rest are the issue's other role tokens.
	roles := func(rows []record.SuperviseRequest) map[claim.Role]int {
		got := map[claim.Role]int{}
		for _, row := range rows {
			got[row.Role]++
		}
		return got
	}
	closes := superviseRowsOf(t, pool, done.Key, "issue_close")
	if got := roles(closes); got[claim.RoleTester] != 1 || len(closes) != len(got) {
		t.Fatalf("issue_close rows of %s, which Dispatch shows done, at its root's done close = %+v, want one for each role, its tester's among them: the root's close releases it", done.Key, closes)
	}
	for _, release := range closes {
		if release.Tree != root.Key {
			t.Fatalf("issue_close row of %s = %+v, want it in the tree of %s", done.Key, release, root.Key)
		}
	}
	if ends := superviseRowsOf(t, pool, done.Key, "end_session"); len(ends) != 0 {
		t.Fatalf("%s got end_session rows %+v at its root's done close, want only its release", done.Key, ends)
	}
	if got := superviseRowsOf(t, pool, open.Key, "issue_close"); len(got) != 0 {
		t.Fatalf("issue_close rows of %s, which Dispatch shows open = %+v, want none: the linger ends its session", open.Key, got)
	}
	ends := superviseRowsOf(t, pool, open.Key, "end_session")
	if got := roles(ends); got[claim.RolePlanner] != 1 || len(ends) != len(got) {
		t.Fatalf("end_session rows of %s = %+v, want the linger's one for each role, its planner's among them", open.Key, ends)
	}
	for _, end := range ends {
		if end.Release || end.Reason != "the tree of LEGION-1 lingers" {
			t.Fatalf("end_session row of %s = %+v, want the linger's, unreleased", open.Key, end)
		}
	}
	assertOutboxCount(t, pool, "linger_close", 1)
}
