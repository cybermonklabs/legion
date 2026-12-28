package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestASettlementOfAChildTellsTheArchitectThatOwnsIt(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	token := func(issue string, role claim.Role) string {
		t.Helper()
		token, err := claim.NewToken("legion", issue, role)
		if err != nil {
			t.Fatalf("role token of %s's %s: %v", issue, role, err)
		}
		return string(token)
	}
	architectIn := func(t *testing.T, pool *pgxpool.Pool, issue string, state supervise.ClaimState, session string) {
		t.Helper()
		sessionFile := ""
		if session != "" {
			sessionFile = "/sessions/" + session + ".jsonl"
		}
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', $2, $3, 'architect', 1, $5, $6, $4, 0, 0, 0, 0)`,
			token(issue, claim.RoleArchitect), root, issue, string(state), session, sessionFile); err != nil {
			t.Fatalf("seed the architect claim of %s: %v", issue, err)
		}
	}
	for _, tc := range []struct {
		name        string
		state       supervise.ClaimState
		session     string
		startQueued bool
		at          phase.Phase
		status      string
		owner       string
		roles       []claim.Role
	}{
		{"its architect working", supervise.StateWorking, "ses", false, phase.Testing, "testing", child, []claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{"its architect working, in accepting", supervise.StateWorking, "ses", false, phase.Accepting, "needs_review", child, []claim.Role{claim.RoleImplementer}},
		{"its architect failed", supervise.StateFailed, "ses", false, phase.Testing, "testing", root, []claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{"its architect never started", "", "", false, phase.Testing, "testing", root, []claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{"its architect's session ended, no start of it queued", supervise.StateQueued, "ses", false, phase.Testing, "testing", root,
			[]claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{"its architect's session ended, a start of it queued", supervise.StateQueued, "ses", true, phase.Testing, "testing", child,
			[]claim.Role{claim.RoleTester, claim.RoleImplementer}},
		{"its architect queued, never launched", supervise.StateQueued, "", false, phase.Testing, "testing", child,
			[]claim.Role{claim.RoleTester, claim.RoleImplementer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root, Project: "LEGION", Title: "root",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root, Parent: new(root), Project: "LEGION", Title: "child",
				Phase: tc.at, Generation: 1, Status: tc.status, Rank: "V"}, tc.at)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: "sjawhar/legion", Number: 42, Branch: "legion/" + child, HeadSHA: "head"})
			seedPhase(t, pool, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: "implement-claim"})
			if role := recordtest.LineRole(tc.at); role != "" && role != claim.RoleImplementer {
				seedPhase(t, pool, record.PhaseRow{Issue: child, Role: role, Claim: claim.Token(string(role) + "-claim")})
			}
			architectIn(t, pool, root, supervise.StateWorking, "ses")
			if tc.state != "" {
				architectIn(t, pool, child, tc.state, tc.session)
			}
			if tc.startQueued {
				seedOutboxRow(t, pool, child, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect, Generation: 1, Task: "plan the child"})
			}

			applyRefusingNothing(t, pool, mergingEngine(), settledAt("head", 1, "unit"))
			body := toldBody("CI settled at head: \"build\" succeeded, \"unit\" failed")
			want := []record.RoleMessage{{Role: token(tc.owner, claim.RoleArchitect), Body: body}}
			for _, role := range tc.roles {
				want = append(want, record.RoleMessage{Role: token(child, role), Body: body})
			}
			assertRoleMessages(t, pool, child, want)
			assertRoleMessages(t, pool, root, nil)
		})
	}
}

func TestAChildNotRecordedIsToldOnItsRecordedParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, parent string
	}{
		{"under a child of the root", "LEGION-209"},
		{"under the root", "LEGION-208"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			openTree(t, pool)
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Parent: new("LEGION-208"),
				Project: "LEGION", Title: "child", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Planning)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("unserved-todo", intake.DispatchIssue{Key: "LEGION-210", Seq: 1, Type: "issue.updated", Status: "todo", Title: "unserved", Parent: tc.parent, Rank: "W", ResolvedRepo: "acme/gadgets"})
			if got := issueRecord(t, pool, "LEGION-210"); got != nil {
				t.Fatalf("LEGION-210 recorded as %#v, want none", got)
			}
			notices := outboxOf(t, pool, "notice")
			if len(notices) != 1 || notices[0].issue != tc.parent || notices[0].payload["kind"] != "child-not-recorded" {
				t.Fatalf("notices = %#v, want one child-not-recorded on %s, the child's recorded parent", notices, tc.parent)
			}
		})
	}
}
