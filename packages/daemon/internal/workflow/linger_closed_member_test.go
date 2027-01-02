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

// A child's own done close writes one issue close for each of its claims at its generation. A restart
// can leave those claims queued with their sessions kept, so the child's claims still stand when its
// root closes done. The root's close then writes no second issue close for them: one issue close for
// each claim at each generation, and no second suspension, since the child's own close wrote it.
func TestARootsDoneCloseWritesNoSecondIssueCloseForAChildItsOwnCloseClosed(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
	child := record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
		Project: "LEGION", Title: "Child", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "V", LastDispatchSeq: 1}
	for _, issue := range []record.Issue{root, child} {
		seedAt(t, pool, issue, issue.Phase)
	}
	seedTreeLifecycle(t, pool, root.Key)
	seedArchitectClaimIn(t, pool, root.Key, root.Key, root.Generation, supervise.StateWorking)
	token, err := claim.NewToken("legion", child.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, $4, 1, $5, '', $6, 0, 0, 0, 0)`,
		string(token), root.Key, child.Key, string(claim.RoleTester), "ses-"+child.Key, string(supervise.StateWorking)); err != nil {
		t.Fatalf("seed the tester claim of %s: %v", child.Key, err)
	}
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	closeOf := func(issue record.Issue) {
		t.Helper()
		fact := intake.DispatchIssue{Key: issue.Key, ResolvedRepo: "acme/widgets", Seq: 2,
			Type: "issue.closed", Status: record.DoneStatus, Title: issue.Title, Rank: issue.Rank, DaemonActor: true}
		if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "closed-"+issue.Key, fact, engine, admissionStub{}); err != nil {
			t.Fatalf("apply Dispatch's close of %s: %v", issue.Key, err)
		}
	}
	oneEach := func(when string) {
		t.Helper()
		rows := superviseRowsOf(t, pool, child.Key, "issue_close")
		roles := map[claim.Role]int{}
		for _, row := range rows {
			if row.Generation != child.Generation {
				t.Fatalf("issue_close row of %s %s = %+v, want it at generation %d", child.Key, when, row, child.Generation)
			}
			roles[row.Role]++
		}
		if roles[claim.RoleTester] != 1 || len(rows) != len(roles) {
			t.Fatalf("issue_close rows of %s %s = %+v, want one for each of its claims at generation %d, its tester's among them",
				child.Key, when, rows, child.Generation)
		}
	}
	closeOf(child)
	if left := issueRecord(t, pool, child.Key); left == nil || !ClosedHere(*left) {
		t.Fatalf("after its own close %s = %+v, want closed done here", child.Key, left)
	}
	oneEach("after its own done close")
	if _, err := pool.Exec(ctx, `update claims set state = $2 where token = $1`, string(token), string(supervise.StateQueued)); err != nil {
		t.Fatalf("leave the tester claim of %s queued as a restart leaves it: %v", child.Key, err)
	}
	mirrorChild(t, pool, child.Key, root.Key, record.DoneStatus, 2)
	if got := len(issueOutboxOf(t, pool, child.Key, string(record.OutboxKindIssueSuspend))); got != 1 {
		t.Fatalf("issue_suspend rows of %s = %d after its own done close, want 1", child.Key, got)
	}
	closeOf(root)
	if after := issueRecord(t, pool, root.Key); after.Phase != phase.Done || !after.Lingers() {
		t.Fatalf("after Dispatch's close the root = phase %s linger %v, want done and lingering", after.Phase, after.LingerUntil)
	}
	oneEach("after its root's done close, which must write no second")
	if ends := superviseRowsOf(t, pool, child.Key, "end_session"); len(ends) != 0 {
		t.Fatalf("%s got end_session rows %+v at its root's done close, want none: its own close closed its claims", child.Key, ends)
	}
	if got := len(issueOutboxOf(t, pool, child.Key, string(record.OutboxKindIssueSuspend))); got != 1 {
		t.Fatalf("issue_suspend rows of %s = %d after its root's done close, want the 1 of its own close", child.Key, got)
	}
	assertOutboxCount(t, pool, "linger_close", 1)
}

// A member whose done the daemon keeps in verifying can have a retro at work when its root closes done. The root's close
// ends the member's other workers, and leaves the worker of the open retro and the member's pod alone.
func TestARootsDoneCloseLeavesTheOpenRetroOfAMemberInVerifying(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{{"the retro is at work", false}, {"control: the retro ended", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			ctx := t.Context()
			root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
				Title: "Root", Phase: phase.Admitted, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
			child := record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root.Key, Parent: new(root.Key),
				Project: "LEGION", Title: "Child", Phase: phase.Verifying, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "V", LastDispatchSeq: 1}
			for _, issue := range []record.Issue{root, child} {
				seedAt(t, pool, issue, issue.Phase)
			}
			seedTreeLifecycle(t, pool, root.Key)
			seedArchitectClaimIn(t, pool, root.Key, root.Key, root.Generation, supervise.StateWorking)
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				token, err := claim.NewToken("legion", child.Key, role)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $3, $4, 1, $5, '', $6, 0, 0, 0, 0)`,
					string(token), root.Key, child.Key, string(role), "ses-"+string(role), string(supervise.StateWorking)); err != nil {
					t.Fatalf("seed the %s claim of %s: %v", role, child.Key, err)
				}
				if role != claim.RoleImplementer {
					continue
				}
				if _, err := pool.Exec(ctx, `insert into task_issue_custody (issue) values ($1)`, child.Key); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, session, process_generation, ended_at)
					select issue, $2, gen_random_uuid(), 1, $3, team_run, $4, 1, case when $5 then now() end from task_issue_custody where issue = $1`,
					child.Key, claim.RetroTaskPrefix+"1", string(token), "ses-"+string(role), row.ended); err != nil {
					t.Fatal(err)
				}
			}
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
			fact := intake.DispatchIssue{Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: record.DoneStatus,
				Title: root.Title, Rank: root.Rank, DaemonActor: true}
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "closed-"+root.Key, fact, engine, admissionStub{}); err != nil {
				t.Fatalf("apply Dispatch's close of %s: %v", root.Key, err)
			}
			if after := issueRecord(t, pool, root.Key); after.Phase != phase.Done || !after.Lingers() {
				t.Fatalf("after Dispatch's close the root = phase %s linger %v, want done and lingering", after.Phase, after.LingerUntil)
			}
			ended := map[claim.Role]int{}
			for _, op := range []string{"end_session", "issue_close"} {
				for _, end := range superviseRowsOf(t, pool, child.Key, op) {
					ended[end.Role]++
				}
			}
			suspended := len(issueOutboxOf(t, pool, child.Key, string(record.OutboxKindIssueSuspend)))
			if ended[claim.RoleReviewer] != 1 || (ended[claim.RoleImplementer] == 1) != row.ended || (suspended == 1) != row.ended {
				t.Fatalf("the root's close wrote the ends %v and %d suspensions of the member's pod; want its reviewer ended, and its retro's worker and pod stopped only where the retro ended", ended, suspended)
			}
		})
	}
}
