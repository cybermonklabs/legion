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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
// carries its merge commit on (R22, R28). The close read asks GitHub whether the carrier's final
// head holds the child's merge commit, so neither a later merge time nor a pull request's record is
// that route: a carrier that diverged from the child's merge leaves the child open, until a
// replacement that holds it merges; a squash landing, a new commit on main whose only parent is
// main's tip, carries it, since its pull request's final head holds it; a comparison GitHub cannot
// answer fails the read, so the outbox reads again, and grants nothing until it answers; a carrier
// whose merge event arrives before the child's merge carries it all the same; a redelivered merge
// changes nothing; and the child's merge event under the other name of a configured rename finds
// the same pull request and its carrier. A carrier that holds the merge closes the child, after
// its production check on that carrier's merge where the project runs one. No actor writes done
// on the child.
// The intermediate-row case clears the parent's merge before the carrier lands. The final-row
// case clears the child's own row and then the carrier's, between its merge and the queued read.
// With only the tests applied at 3a928e75 (Job daemon-go-pwkjd), the first got no read and the
// second read still left the child in verifying.
//
// The faults it catches are a stacked child's merge that moves nothing, which leaves its close to
// an actor's done (its control: ownMergeTakes reading a child's merge into another issue's branch
// as no merge, under which the child stays in merging); a carrier read by time (its control:
// readCarriers proving every candidate, under which the diverged carrier closes the child); a
// carrier's merge commit compared in place of its final head, under which a squash landing is
// never proven; and a close read that finds the stacked pull request under the merge event's name
// alone, under which a rename leaves it uncarried.
func TestAStackedChildClosesOnlyOnACarrierThatContainsItsMerge(t *testing.T) {
	t.Parallel()
	const root, child, served, legacy = "LEGION-300", "LEGION-301", "acme/widgets", "acme/widgets-legacy"
	rootBranch, childBranch := claim.IssueBranch(root), claim.IssueBranch(child)
	for _, tc := range []struct {
		name       string
		carrier    string
		production bool
		early      bool
		rename     bool
		clear      string
	}{
		{name: "containing_without_production", carrier: "containing"},
		{name: "containing_with_production", carrier: "containing", production: true},
		{name: "squash_landing_without_production", carrier: "squash"},
		{name: "squash_landing_with_production", carrier: "squash", production: true},
		{name: "divergent_without_production", carrier: "divergent"},
		{name: "divergent_with_production", carrier: "divergent", production: true},
		{name: "unavailable_without_production", carrier: "unavailable"},
		{name: "unavailable_with_production", carrier: "unavailable", production: true},
		{name: "two_merges_into_the_same_intermediate_base", carrier: "converging"},
		{name: "carrier_event_before_the_childs_merge", carrier: "containing", early: true},
		{name: "merge_event_under_the_partner_name", carrier: "containing", rename: true},
		{name: "carrier_and_child_merge_rows_cleared", carrier: "containing", clear: "final"},
		{name: "intermediate_merge_row_cleared", carrier: "containing", clear: "intermediate"},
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
			parent, childBase := root, rootBranch
			if tc.clear == "intermediate" {
				parent, childBase = "LEGION-303", claim.IssueBranch("LEGION-303")
				repo.Commit(t, childBase, map[string]string{"middle.txt": "middle\n"}, "middle work")
			}
			childMerge := merge(childBase, childBranch)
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
			// Under a rename the record keeps the old name, while GitHub sends the child's merge under
			// the name it serves.
			repoName, childEventRepo := served, served
			repositories := newRepositories("LEGION", ghrepo.Renames{})
			if tc.rename {
				cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(legacy, served))
				repositories = newRepositories("LEGION", cfg.RepositoryRenames)
				repositories.fill(ghrepo.MustParse(served))
				repoName = legacy
			}
			engine := workflow.New(records, cfg, quietLogger(), workflowtest.Core)
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: repoName, GitHubRepo: repoName,
				DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "A"})
			if tc.clear == "intermediate" {
				putOutboxIssue(t, pool, records, record.Issue{Key: parent, Parent: new(root), Tree: root, Project: "LEGION", Repo: repoName, GitHubRepo: repoName,
					DefaultBranch: "main", Title: "intermediate child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"})
			}
			putOutboxIssue(t, pool, records, record.Issue{Key: child, Parent: &parent, Tree: root, Project: "LEGION", Repo: repoName,
				GitHubRepo: repoName, DefaultBranch: "main", Title: "child", Phase: phase.Merging, Status: "retro", Generation: 1, Rank: "B"})
			putPull := func(pr record.PullRequest) {
				t.Helper()
				pr.Repo, pr.State, pr.Failing, pr.MergeState = repoName, record.PullRequestOpen, []string{}, record.MergeStateClean
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error { return records.PutPullRequest(ctx, tx, pr) }); err != nil {
					t.Fatalf("put pull request #%d: %v", pr.Number, err)
				}
			}
			putPull(record.PullRequest{Issue: root, Number: 42, Branch: rootBranch, Base: "main", HeadSHA: rootTip})
			putPull(record.PullRequest{Issue: child, Number: 43, Branch: childBranch, Base: childBase, HeadSHA: childHead})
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
			runner := &outbox{log: quietLogger(), pool: pool, records: records, dispatchProject: "LEGION",
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: child}},
				handlers: []intake.Handler{engine}, now: clock, tokens: roleTokens{}, githubAPI: api, repositories: repositories}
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
				wantComparison := "ahead"
				switch tc.carrier {
				case "converging":
					const middle = "LEGION-302"
					middleBranch := claim.IssueBranch(middle)
					middleTip := repo.Commit(t, middleBranch, map[string]string{"middle.txt": "middle\n"}, "middle work")
					putOutboxIssue(t, pool, records, record.Issue{Key: middle, Tree: middle, Project: "LEGION", Repo: repoName, GitHubRepo: repoName,
						DefaultBranch: "main", Title: "middle", Phase: phase.Implementing, Status: "in_progress", Generation: 1, Rank: "C"})

					// The earlier merge into middle holds the child's merge. The later merge into the
					// same base comes from a version of the root branch without the child's work.
					putPull(record.PullRequest{Issue: root, Number: 44, Branch: rootBranch, Base: middleBranch, HeadSHA: childMerge})
					good := merge(middleBranch, rootBranch)
					assertContains(good, "ahead")
					now = now.Add(time.Minute)
					apply("first-hop-merged", intake.PullRequestMerged{Repo: repoName, Number: 44, HeadSHA: childMerge, MergeSHA: good,
						Base: middleBranch, MergedAt: now})
					carrier, carrierHead = 46, good
					putPull(record.PullRequest{Issue: middle, Number: carrier, Branch: middleBranch, Base: "main", HeadSHA: middleTip})
					carrierMerge = repo.Commit(t, "main", map[string]string{"root.txt": "root\n", "child.txt": "child\n", "middle.txt": "middle\n"}, "middle work (#46)")
					wantComparison = "diverged"

					git(http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/stale-middle", "sha": middleTip}, http.StatusCreated)
					badHead := repo.Commit(t, "stale-root", map[string]string{"other.txt": "other\n"}, "unrelated root work")
					bad := merge("stale-middle", "stale-root")
					assertContains(badHead, "diverged")
					putPull(record.PullRequest{Issue: root, Number: 45, Branch: rootBranch, Base: middleBranch, HeadSHA: badHead})
					now = now.Add(time.Minute)
					apply("other-hop-merged", intake.PullRequestMerged{Repo: repoName, Number: 45, HeadSHA: badHead, MergeSHA: bad,
						Base: middleBranch, MergedAt: now})
				case "divergent":
					carrierHead, carrierMerge, wantComparison = rootTip, merge("main", "stale-root"), "diverged"
				case "squash":
					// The squash lands one new commit on main, whose only parent is main's tip, with the
					// tree of the root's branch: it descends from no commit of that branch.
					carrierMerge = repo.Commit(t, "main", map[string]string{"root.txt": "root\n", "child.txt": "child\n"}, "root work (#42)")
					wantComparison = "diverged"
				default:
					carrierMerge = merge("main", rootBranch)
				}
				assertContains(carrierMerge, wantComparison)
				now = now.Add(time.Minute)
				apply("carrier-merged", intake.PullRequestMerged{Repo: repoName, Number: carrier, HeadSHA: carrierHead, MergeSHA: carrierMerge,
					Base: "main", MergedAt: now})
			}
			childMerged := func(id string) {
				t.Helper()
				apply(id, intake.PullRequestMerged{Repo: childEventRepo, Number: 43, HeadSHA: childHead, MergeSHA: childMerge, Base: childBase,
					MergedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)})
			}

			if tc.early {
				carrierMerged()
				childMerged("child-merged")
				stands("at its merge after its carrier's", phase.Verifying)
				noDoneWritten("before the read of its checks")
				read("after both merges")
				stands("after a merge that contains its merge commit", phase.Done)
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

			clearMergeRow := func(issue string, number int) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := records.ClearChangeGeneration(ctx, tx, issue, 1); err != nil {
						return err
					}
					pr, err := records.PullRequestByNumber(ctx, tx, repoName, number)
					if err != nil {
						return err
					}
					if pr != nil {
						t.Fatalf("premise: #%d's merge row still exists after clear: %+v", number, pr)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.clear != "" {
				if tc.clear == "intermediate" {
					putPull(record.PullRequest{Issue: parent, Number: 44, Branch: childBase, Base: rootBranch, HeadSHA: childMerge})
					carrierHead = merge(rootBranch, childBase)
					now = now.Add(time.Minute)
					apply("intermediate-merged", intake.PullRequestMerged{Repo: repoName, Number: 44, HeadSHA: childMerge,
						MergeSHA: carrierHead, Base: rootBranch, MergedAt: now})
					clearMergeRow(parent, 44)
				} else {
					clearMergeRow(child, 43)
				}
				if _, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind = $2", child, record.OutboxKindCloseRead); err != nil {
					t.Fatal(err)
				}
			}
			carrierMerged()
			down.Store(tc.carrier == "unavailable")
			if tc.clear != "" {
				if tc.clear == "final" {
					clearMergeRow(root, carrier)
				}
				due, err := runner.listDue(ctx, child, []record.OutboxKind{record.OutboxKindCloseRead}, now)
				if err != nil || len(due) != 1 {
					t.Fatalf("the carrier's merge left %+v due reads for %s, want one: %v", due, child, err)
				}
				if err := runner.execute(ctx, due[0]); err != nil {
					t.Fatalf("run the read queued by the carrier's merge: %v", err)
				}
			} else {
				read("after the first carrier merged")
			}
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
