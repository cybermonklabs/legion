package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// openPull is one open pull request GitHub lists on a branch: its number and its base.
type openPull struct {
	number int
	base   string
}

// branchGitHub is GitHub's REST API for acme/widgets as an implementer's completion reads it: the
// list of the open pull requests on the branch the read asks for, each at headSHA and listed in
// the order given, which is GitHub's own when it is newest first. It answers no other path.
func branchGitHub(t *testing.T, branch string, listed ...openPull) *handoffGitHub {
	t.Helper()
	pulls := make([]string, len(listed))
	for i, pull := range listed {
		pulls[i] = fmt.Sprintf(`{"number":%d,"state":"open","html_url":"https://github.com/acme/widgets/pull/%d",`+
			`"head":{"ref":%q,"sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},`+
			`"updated_at":"2026-11-16T21:54:48Z"}`, pull.number, pull.number, branch, headSHA, pull.base)
	}
	url := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls" {
			githubtest.Unexpected(t, w, r)
			return
		}
		if query := r.URL.Query(); query.Get("head") != "acme:"+branch || query.Get("state") != "open" {
			t.Errorf("listed pull requests by %q, want the open ones on acme:%s", r.URL.RawQuery, branch)
		}
		_, _ = fmt.Fprint(w, "["+strings.Join(pulls, ",")+"]")
	}})
	return &handoffGitHub{url: url}
}

// Every read that has only a branch takes each open pull request on it
// (dispatch://INFRA-5910/spec#b-d1: "A push, which carries a branch and no number, applies to each
// open pull request on that branch, and so does each read that has only a branch"). This is the
// API's part of the inventory of those reads, row b10 of the plan's decision 20; the workflow's
// and the daemon's hold a test of this name in their own packages. The implementer's completion
// reads the open pull requests on its branch (implementationPullRequest) and takes the task's own
// pull request among them by the rule of decision 5 (taskPullRequest): of those open, the first
// opened whose base is the task's base, the issue's default branch, main. The issue's one task, a,
// works on legion/LEGION-276, and GitHub lists the open pull requests on it newest first.
//
//   - b10: the branch holds #3654 onto main and the draft #3955, opened after it, onto
//     legion/LEGION-276-ci-base, as INFRA-1276's branch in the deployment repository held them on
//     2026-11-16, and the record holds the draft alone, as an earlier daemon wrote it in place of
//     #3654. The completion is taken on #3654: the opened its webhook would have carried is
//     applied, an opened and no reopen, then the completion, and nothing names the draft, which
//     keeps its own record.
//   - The issue links the task's own #3654, and a pull request of another repository on a branch of
//     the same name (decision 5: a task's own pull request stays its own when the issue links it,
//     and a pull request of another repository is no task's). The record holds both open, so the
//     completion is taken on #3654 as the record holds it and applies nothing else.
//   - OSSV-1034's branch on 2026-12-03, while both its pull requests were open: #4582 onto main and
//     #4585, opened after it from the same branch, onto scratch/LEGION-1034-c-mergebase. The record
//     holds both open, so the completion is taken on #4582 as the record holds it and applies
//     nothing else.
//
// The fault it catches is the read that takes the first open pull request GitHub lists on the
// branch whatever its base: it takes the newest, the one onto the other base, so in b10 it applies
// no opened of #3654 (the record holds the draft open, and the read takes the draft as the record's
// own), and in each other row it applies the opened of the pull request onto the other base as the
// task's.
func TestEachReadByBranchTakesEveryOpenPullRequestOnIt(t *testing.T) {
	type row struct {
		name     string
		key      string
		listed   []openPull
		recorded []record.PullRequest
		links    []record.PullRequestLink
		// opened is the number of the pull request whose opened the completion applies before it,
		// 0 for none.
		opened int
	}
	open := func(key, repo string, number int, base string) record.PullRequest {
		return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo, Number: number,
			Branch: claim.IssueBranch(key), Base: base, HeadSHA: headSHA, Failing: []string{}}
	}
	const deployment, scratch = "LEGION-276", "LEGION-1034"
	ciBase := claim.IssueBranch(deployment) + "-ci-base"
	mergeBase := "scratch/" + scratch + "-c-mergebase"
	for _, tc := range []row{
		{name: "b10 the task's own pull request among two open on its branch", key: deployment,
			listed:   []openPull{{number: 3955, base: ciBase}, {number: 3654, base: "main"}},
			recorded: []record.PullRequest{open(deployment, "acme/widgets", 3955, ciBase)}, opened: 3654},
		{name: "the task's own pull request the issue links", key: deployment,
			listed:   []openPull{{number: 3955, base: ciBase}, {number: 3654, base: "main"}},
			recorded: []record.PullRequest{open(deployment, "acme/widgets", 3654, "main"), open(deployment, "acme/gadgets", 12, "main")},
			links: []record.PullRequestLink{{Issue: deployment, Repo: "acme/widgets", Number: 3654},
				{Issue: deployment, Repo: "acme/gadgets", Number: 12}}},
		{name: "OSSV-1034's two open pull requests onto two bases", key: scratch,
			listed:   []openPull{{number: 4585, base: mergeBase}, {number: 4582, base: "main"}},
			recorded: []record.PullRequest{open(scratch, "acme/widgets", 4582, "main"), open(scratch, "acme/widgets", 4585, mergeBase)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := claim.IssueBranch(tc.key)
			h, facts := newHandoffHarness(t, branchGitHub(t, branch, tc.listed...), nil, nil)
			seedIssueAt(t, h, tc.key, phase.Implementing)
			seedTaskPlan(t, h, tc.key, taskStanding{task: "a", state: record.TaskRunning, place: 1})
			if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				for _, pr := range tc.recorded {
					if err := records.PutPullRequest(ctx, tx, pr); err != nil {
						return err
					}
				}
				if len(tc.links) == 0 {
					return nil
				}
				return records.ReplacePullRequestLinks(ctx, tx, tc.key, tc.links)
			}); err != nil {
				t.Fatalf("record the pull requests of %s: %v", tc.key, err)
			}

			implementer := newLiveClaim(t, h, tc.key, claim.RoleImplementer)
			written := implementer.writeHandoff("implement", 1)
			completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: written, HandoffVersion: 1}))

			applied := facts.recorded()
			var opened []intake.PullRequestOpened
			for _, fact := range applied {
				if fact, ok := fact.(intake.PullRequestOpened); ok {
					opened = append(opened, fact)
				}
			}
			switch {
			case tc.opened == 0 && len(opened) != 0:
				t.Errorf("the completion applied %+v, want no opened: the record holds the task's own pull request open", opened)
			case tc.opened != 0 && (len(opened) != 1 || opened[0].Number != tc.opened || opened[0].Base != "main" ||
				opened[0].Branch != branch || opened[0].Reopened):
				t.Errorf("the completion applied the opened %+v, want one opened of #%d onto main on %s, and no reopen", opened, tc.opened, branch)
			}
			if fact := lastCompletion(t, facts); fact.Issue != tc.key || fact.Role != claim.RoleImplementer {
				t.Errorf("the completion applied %+v, want the implementer's completion of %s", fact, tc.key)
			}
			if len(applied) != len(opened)+1 {
				t.Errorf("the completion applied %#v, want the opened of the task's own pull request where the record lacks it, then the completion, and nothing else", applied)
			}
		})
	}
}
