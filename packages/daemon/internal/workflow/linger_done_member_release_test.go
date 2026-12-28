package workflow

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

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
// status is not done keeps the linger's end of session, as before. What Dispatch shows is its newest
// observation of the member (R41): the blockers mirror's done, newer than the issue row's testing,
// releases the member; an older done in the mirror under a newer open issue row does not. The close
// is the daemon's own, and with task sync on it is Dispatch's verified close, as the new daemon
// takes it.
func TestARootsDoneCloseReleasesTheClaimOfAMemberDispatchShowsDoneBeforeTheLingerExpires(t *testing.T) {
	t.Parallel()
	for _, taskSync := range []bool{false, true} {
		name := "the daemon's own close"
		if taskSync {
			name = "Dispatch's verified close with task sync on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rootDoneCloseReleasesDoneMembers(t, taskSync)
		})
	}
}

func rootDoneCloseReleasesDoneMembers(t *testing.T, taskSync bool) {
	pool := migratedPool(t)
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
	done := record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Kept done", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: record.DoneStatus, Rank: "V", LastDispatchSeq: 1}
	open := record.Issue{Key: "LEGION-3", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Still open", Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 1}
	mirrorAhead := record.Issue{Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Closed in the mirror", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "X", LastDispatchSeq: 4}
	rowAhead := record.Issue{Key: "LEGION-5", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Reopened since", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "Y", LastDispatchSeq: 5}
	for _, issue := range []record.Issue{root, done, open, mirrorAhead, rowAhead} {
		seedAt(t, pool, issue, issue.Phase)
	}
	mirrorChild(t, pool, mirrorAhead.Key, root.Key, record.DoneStatus, 5)
	mirrorChild(t, pool, rowAhead.Key, root.Key, record.DoneStatus, 4)
	seedTreeLifecycle(t, pool, root.Key)
	seedArchitectClaimIn(t, pool, root.Key, root.Key, root.Generation, supervise.StateWorking)
	for _, member := range []struct {
		issue string
		role  claim.Role
	}{{done.Key, claim.RoleTester}, {open.Key, claim.RolePlanner}, {mirrorAhead.Key, claim.RoleTester}, {rowAhead.Key, claim.RoleTester}} {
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
	closed := intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.closed", Status: record.DoneStatus, Title: root.Title, Rank: root.Rank, DaemonActor: true}
	if taskSync {
		engine.UseTaskSynchronize()
		verified := time.Now()
		closed.VerifiedCloseAt = &verified
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "closed", closed, engine, admissionStub{}); err != nil {
		t.Fatalf("apply Dispatch's close of %s: %v", root.Key, err)
	}
	after := issueRecord(t, pool, root.Key)
	if after.Phase != phase.Done || !after.Lingers() {
		t.Fatalf("after Dispatch's close the root = phase %s linger %v, want done and lingering", after.Phase, after.LingerUntil)
	}
	if taskSync && after.ClosedOnChecksAt == nil {
		t.Fatalf("after Dispatch's verified close the root records no verified close")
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
	released := func(key string) {
		t.Helper()
		closes := superviseRowsOf(t, pool, key, "issue_close")
		if got := roles(closes); got[claim.RoleTester] != 1 || len(closes) != len(got) {
			t.Fatalf("issue_close rows of %s, which Dispatch shows done, at its root's done close = %+v, want one for each role, its tester's among them: the root's close releases it", key, closes)
		}
		for _, release := range closes {
			if release.Tree != root.Key {
				t.Fatalf("issue_close row of %s = %+v, want it in the tree of %s", key, release, root.Key)
			}
		}
		if ends := superviseRowsOf(t, pool, key, "end_session"); len(ends) != 0 {
			t.Fatalf("%s got end_session rows %+v at its root's done close, want only its release", key, ends)
		}
	}
	lingers := func(key string, role claim.Role) {
		t.Helper()
		if got := superviseRowsOf(t, pool, key, "issue_close"); len(got) != 0 {
			t.Fatalf("issue_close rows of %s, which Dispatch shows open = %+v, want none: the linger ends its session", key, got)
		}
		ends := superviseRowsOf(t, pool, key, "end_session")
		if got := roles(ends); got[role] != 1 || len(ends) != len(got) {
			t.Fatalf("end_session rows of %s = %+v, want the linger's one for each role, its %s's among them", key, ends, role)
		}
		for _, end := range ends {
			if end.Release || end.Reason != "the tree of LEGION-1 lingers" {
				t.Fatalf("end_session row of %s = %+v, want the linger's, unreleased", key, end)
			}
		}
	}
	released(done.Key)
	released(mirrorAhead.Key)
	lingers(open.Key, claim.RolePlanner)
	lingers(rowAhead.Key, claim.RoleTester)
	assertOutboxCount(t, pool, "linger_close", 1)
}
