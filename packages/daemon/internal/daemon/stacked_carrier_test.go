package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A child's own merge into its parent's branch ends the child's task and stands it in verifying,
// where its close waits for its own checks and for a merge out of other issues' branches that
// contains its merge commit (R22, R28). The close read asks GitHub whether a later merge contains
// it, so neither a later merge time nor a pull request's record is that route: a carrier that
// diverged from the child's merge leaves the child open, until a replacement that contains it
// merges; a comparison GitHub cannot answer fails the read, so the outbox reads again, and grants
// nothing until it answers; a carrier whose merge event arrives before the child's merge carries it
// all the same; a redelivered merge changes nothing. A carrier that contains the merge closes the
// child, after its production check on that carrier's merge where the project runs one. No actor
// writes done on the child.
//
// The fault it catches is a stacked child's merge that moves nothing, which leaves its close to an
// actor's done (its control: ownMergeTakes reading a child's merge into another issue's branch as
// no merge, under which the child stays in merging), and a carrier read by time (its control:
// readCarriers proving every candidate, under which the diverged carrier closes the child).
func TestAStackedChildClosesOnlyOnACarrierThatContainsItsMerge(t *testing.T) {
	t.Parallel()
	const root, child, repoName = "LEGION-300", "LEGION-301", "acme/widgets"
	rootBranch, childBranch := claim.IssueBranch(root), claim.IssueBranch(child)
	for _, tc := range []struct {
		name       string
		carrier    string
		production bool
		early      bool
	}{
		{"containing_without_production", "containing", false, false},
		{"containing_with_production", "containing", true, false},
		{"divergent_without_production", "divergent", false, false},
		{"divergent_with_production", "divergent", true, false},
		{"unavailable_without_production", "unavailable", false, false},
		{"unavailable_with_production", "unavailable", true, false},
		{"carrier_event_before_the_childs_merge", "containing", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			repo := githubtest.GitRepository(t, "acme", "widgets", "main")
			git := func(method, path string, body any, want int) map[string]any {
				t.Helper()
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				recorder := httptest.NewRecorder()
				request := httptest.NewRequest(method, "/repos/acme/widgets"+path, strings.NewReader(string(encoded)))
				if !repo.Handler(recorder, request) || recorder.Code != want {
					t.Fatalf("%s %s = %d %s, want %d", method, path, recorder.Code, recorder.Body, want)
				}
				var answer map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
					t.Fatalf("decode %s %s: %v", method, path, err)
				}
				return answer
			}
			merge := func(base, head string) string {
				t.Helper()
				sha, _ := git(http.MethodPost, "/merges", map[string]string{"base": base, "head": head}, http.StatusCreated)["sha"].(string)
				if sha == "" {
					t.Fatalf("the merge of %s into %s answered no commit", head, base)
				}
				return sha
			}
			rootTip := repo.Commit(t, rootBranch, map[string]string{"root.txt": "root\n"}, "root work")
			git(http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/stale-root", "sha": rootTip}, http.StatusCreated)
			childHead := repo.Commit(t, childBranch, map[string]string{"child.txt": "child\n"}, "child work")
			childMerge := merge(rootBranch, childBranch)
			assertContains := func(candidate, want string) {
				t.Helper()
				answer := git(http.MethodGet, "/compare/"+childMerge+"..."+candidate+"?per_page=1", nil, http.StatusOK)
				if got := answer["status"]; got != want {
					t.Fatalf("fixture comparison %s...%s = %v, want %s", childMerge, candidate, got, want)
				}
			}

			now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			clock := func() time.Time { return now }
			cfg := workflow.Config{Project: "LEGION", Repositories: testRepositories, Clock: clock}
			if tc.production {
				cfg.ProductionCheckRole = claim.RoleTester
			}
			engine := workflow.New(records, cfg, quietLogger(), workflowtest.Core)
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: repoName, GitHubRepo: repoName,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			putOutboxIssue(t, pool, records, record.Issue{Key: child, Parent: new(root), Tree: root, Project: "LEGION", Repo: repoName,
				GitHubRepo: repoName, DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"})
			putPull := func(pr record.PullRequest) {
				t.Helper()
				pr.Repo, pr.State, pr.Failing, pr.MergeState = repoName, record.PullRequestOpen, []string{}, record.MergeStateClean
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error { return records.PutPullRequest(ctx, tx, pr) }); err != nil {
					t.Fatalf("put pull request #%d: %v", pr.Number, err)
				}
			}
			putPull(record.PullRequest{Issue: root, Number: 42, Branch: rootBranch, Base: "main", HeadSHA: rootTip})
			putPull(record.PullRequest{Issue: child, Number: 43, Branch: childBranch, Base: rootBranch, HeadSHA: childHead})
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(ctx, pool, "test", id, fact, engine); err != nil || result.Refusal != nil {
					t.Fatalf("apply %s = %+v, %v", id, result, err)
				}
			}

			var down atomic.Bool
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if down.Load() && strings.Contains(r.URL.Path, "/compare/") {
					http.Error(w, `{"message":"Service unavailable"}`, http.StatusServiceUnavailable)
					return
				}
				if !repo.Handler(w, r) {
					githubtest.Unexpected(t, w, r)
				}
			}})
			runner := &outbox{log: quietLogger(), pool: pool, records: records,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: child}},
				handlers: []intake.Handler{engine}, now: clock, tokens: roleTokens{}, githubAPI: api}
			reads := int64(0)
			read := func(when string) {
				t.Helper()
				now = now.Add(time.Minute)
				reads++
				row := mustOutboxRow(t, child, record.CloseRead{Generation: 1}, now)
				row.ID = 900 + reads
				err := runner.execute(ctx, row)
				if !down.Load() {
					if err != nil {
						t.Fatalf("the read %s: %v", when, err)
					}
					return
				}
				if err == nil || permanentRefusal(row, err) {
					t.Fatalf("the read %s while GitHub cannot compare = %v, want a failure the outbox reads again on", when, err)
				}
			}
			stands := func(when string, want phase.Phase) {
				t.Helper()
				if issue := readIssue(t, pool, child); issue == nil || issue.Phase != want {
					t.Fatalf("%s %s = %+v, want it in %s", child, when, issue, want)
				}
			}
			noCheck := func(when string) {
				t.Helper()
				var checks []record.ProductionCheck
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					checks, err = records.ProductionChecksOfIssue(ctx, tx, child)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if len(checks) != 0 {
					t.Fatalf("production checks of %s %s = %+v, want none", child, when, checks)
				}
			}
			noDoneWritten := func(when string) {
				t.Helper()
				var written int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'dispatch_status' and payload->>'status' = 'done'`,
					child).Scan(&written); err != nil {
					t.Fatal(err)
				}
				if written != 0 {
					t.Fatalf("done writes of %s %s = %d, want none", child, when, written)
				}
			}

			carrier, carrierHead, carrierMerge := 42, childMerge, ""
			carrierMerged := func() {
				t.Helper()
				if tc.carrier == "divergent" {
					carrierHead, carrierMerge = rootTip, merge("main", "stale-root")
				} else {
					carrierMerge = merge("main", rootBranch)
				}
				wantComparison := "ahead"
				if tc.carrier == "divergent" {
					wantComparison = "diverged"
				}
				assertContains(carrierMerge, wantComparison)
				now = now.Add(time.Minute)
				apply("carrier-merged", intake.PullRequestMerged{Repo: repoName, Number: carrier, HeadSHA: carrierHead, MergeSHA: carrierMerge,
					Base: "main", MergedAt: now})
			}
			childMerged := func(id string) {
				t.Helper()
				apply(id, intake.PullRequestMerged{Repo: repoName, Number: 43, HeadSHA: childHead, MergeSHA: childMerge, Base: rootBranch,
					MergedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)})
			}

			if tc.early {
				carrierMerged()
				childMerged("child-merged")
				stands("at its merge after its carrier's", phase.Verifying)
				read("after both merges")
				stands("after a merge that contains its merge commit", phase.Done)
				noDoneWritten("before its close on its checks")
				return
			}
			childMerged("child-merged")
			stands("at its merge into its parent's branch", phase.Verifying)
			childMerged("child-merged-again")
			stands("after its merge was delivered again", phase.Verifying)
			read("before any carrier")
			stands("before any merge carries its change on", phase.Verifying)
			noCheck("before any merge carries its change on")
			noDoneWritten("before any merge carries its change on")

			carrierMerged()
			down.Store(tc.carrier == "unavailable")
			read("after the first carrier merged")
			switch tc.carrier {
			case "unavailable":
				stands("while GitHub cannot compare its carrier", phase.Verifying)
				noCheck("while GitHub cannot compare its carrier")
				down.Store(false)
				read("after GitHub compares again")
			case "divergent":
				stands("after a later merge that does not contain its merge commit", phase.Verifying)
				noCheck("after a later merge that does not contain its merge commit")
				putPull(record.PullRequest{Issue: root, Number: 44, Branch: rootBranch, Base: "main", HeadSHA: childMerge})
				carrier, carrierMerge = 44, merge("main", rootBranch)
				assertContains(carrierMerge, "ahead")
				now = now.Add(time.Minute)
				apply("replacement-merged", intake.PullRequestMerged{Repo: repoName, Number: carrier, HeadSHA: childMerge,
					MergeSHA: carrierMerge, Base: "main", MergedAt: now})
				read("after a replacement that contains its merge commit merged")
			}
			if !tc.production {
				stands("after a merge that contains its merge commit", phase.Done)
				return
			}
			stands("with the production check of its carrier owed", phase.Verifying)
			check := readProductionCheck(t, pool, records, child)
			if !check.Open() || check.Number != carrier || check.MergeSHA != carrierMerge {
				t.Fatalf("production check of %s = %+v, want it open on #%d at %s, the merge that contains %s", child, check, carrier, carrierMerge, childMerge)
			}
			now = now.Add(time.Minute)
			apply("production-passed", intake.CheckReport{Issue: child, Look: check.Looks, OpenedAt: check.OpenedAt, Verdict: "pass",
				Summary: "seen in production"})
			read("after its production check passed")
			stands("after the production check of the merge that contains it passed", phase.Done)
		})
	}
}
