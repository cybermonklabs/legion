package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type branchOpenPull struct {
	number int
	base   string
}

func branchGitHub(t *testing.T, branch string, listed ...branchOpenPull) *handoffGitHub {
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

func TestEachReadByBranchTakesEveryOpenPullRequestOnIt(t *testing.T) {
	t.Parallel()
	type row struct {
		name     string
		key      string
		listed   []branchOpenPull
		recorded []record.PullRequest
		links    []record.PullRequestLink
		opened   int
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
			listed:   []branchOpenPull{{number: 3955, base: ciBase}, {number: 3654, base: "main"}},
			recorded: []record.PullRequest{open(deployment, "acme/widgets", 3955, ciBase)}, opened: 3654},
		{name: "the task's own pull request the issue links", key: deployment,
			listed:   []branchOpenPull{{number: 3955, base: ciBase}, {number: 3654, base: "main"}},
			recorded: []record.PullRequest{open(deployment, "acme/widgets", 3654, "main"), open(deployment, "acme/gadgets", 12, "main")},
			links: []record.PullRequestLink{{Issue: deployment, Repo: "acme/widgets", Number: 3654},
				{Issue: deployment, Repo: "acme/gadgets", Number: 12}}, opened: 3955},
		{name: "OSSV-1034's two open pull requests onto two bases", key: scratch,
			listed:   []branchOpenPull{{number: 4585, base: mergeBase}, {number: 4582, base: "main"}},
			recorded: []record.PullRequest{open(scratch, "acme/widgets", 4582, "main"), open(scratch, "acme/widgets", 4585, mergeBase)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			branch := claim.IssueBranch(tc.key)
			var consume ReportCompleter
			h, facts := newHandoffHarnessWith(t, branchGitHub(t, branch, tc.listed...), nil, nil, func(o *Options) { consume = NewReportCompleter(*o) })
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
			written := implementer.report("implement", 1)
			launch := portALaunch(t, h, implementer)
			receipt := portAReceipt(launch, "3e5a7c9b-2d4f-4b6a-9c8e-1f3a5c7e9b07", HandoffCompleteRequest{Summary: "implemented", Commit: headSHA, Report: written})
			if status, reason, err := consume(t.Context(), launch, receipt); status != report.Applied || reason != "" || err != nil {
				t.Fatalf("the implementer's report = %q, %q, %v; want applied", status, reason, err)
			}

			applied := facts.recorded()
			var opened []intake.PullRequestOpened
			for _, fact := range applied {
				if fact, ok := fact.(intake.PullRequestOpened); ok {
					opened = append(opened, fact)
				}
			}
			base, own := "", 0
			for _, pull := range tc.listed {
				if pull.number == tc.opened {
					base = pull.base
				}
				if pull.base == "main" {
					own = pull.number
				}
			}
			switch {
			case tc.opened == 0 && len(opened) != 0:
				t.Errorf("the completion applied %+v, want no opened: the record holds the task's own pull request open", opened)
			case tc.opened != 0 && (len(opened) != 1 || opened[0].Number != tc.opened || opened[0].Base != base ||
				opened[0].Branch != branch || opened[0].Reopened):
				t.Errorf("the completion applied the opened %+v, want one opened of #%d onto %s on %s, and no reopen", opened, tc.opened, base, branch)
			}
			for _, fact := range opened {
				if fact.ForCompletion != (fact.Number == own) {
					t.Errorf("the opened of #%d is marked for the completion: %t, want %t, since the task's own pull request is #%d", fact.Number, fact.ForCompletion, fact.Number == own, own)
				}
			}
			if fact := lastCompletion(t, facts); fact.Issue != tc.key || fact.Role != claim.RoleImplementer {
				t.Errorf("the completion applied %+v, want the implementer's completion of %s", fact, tc.key)
			}
			if len(applied) != len(opened)+1 {
				t.Errorf("the completion applied %#v, want the opened of each listed pull request the record lacks, then the completion, and nothing else", applied)
			}
		})
	}
}
