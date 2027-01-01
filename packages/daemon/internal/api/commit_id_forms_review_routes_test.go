package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

// The review routes kept for released plugins, POST /legion/v1/reviews/submit and
// /legion/v1/reviews/assign (contract 20261224203006 sha256-review-heads), take the whole head of
// either width: 40 hex digits in a SHA-1 repository and 64 in a SHA-256 one. The review is posted
// to GitHub and recorded at the whole head, and an assignment records the whole head. A part of
// the head, a head of the other width, upper case and one digit too many or too few are refused
// before anything is posted or recorded.
func TestCommitIDFormsRetainedReviewRoutesTakeTheWholeHeadOfEitherWidth(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			head := strings.Repeat("2", width-2) + "4b"
			other := strings.Repeat("2", 104-width-2) + "4b"
			wrong := []string{head[:width-1], head + "0", strings.ToUpper(head), other}
			if width == 64 {
				wrong = append(wrong, head[:40])
			}
			wantBody := "Reviewed the whole head.\n\n" + reviewFooter("ses_reviewer_"+issue, head, 1)
			var requests, posted atomic.Int64
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/acme/widgets/pulls/42":
					fmt.Fprintf(w, `{"number":42,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}}}`, head, repo, repo)
				case "GET /repos/acme/widgets/pulls/42/reviews":
					io.WriteString(w, `[]`)
				case "POST /repos/acme/widgets/pulls/42/reviews":
					var body struct {
						Head  string `json:"commit_id"`
						Event string `json:"event"`
						Body  string `json:"body"`
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Head != head || body.Event != "COMMENT" || body.Body != wantBody {
						t.Errorf("GitHub review request = %+v, %v, want a comment at the whole %d-digit head %s with body %q", body, err, width, head, wantBody)
					}
					posted.Add(1)
					fmt.Fprintf(w, `{"id":4203,"user":{"login":"legion-reviewer[bot]"},"body":%q,"state":"COMMENTED","commit_id":%q,"submitted_at":"2026-12-28T00:00:00Z"}`, body.Body, body.Head)
				default:
					t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}})
			h, _, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
				opts.Tokens, opts.GitHubAPI = tokenSource{}, github
			})
			seedTree(t, h, issue)
			architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
			reviewer := untaskedClaim(t, h, issue, claim.RoleReviewer)
			reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:review-1", Task: "Review the pull request.", Generation: 1,
				Phase: phase.Reviewing, Entry: 1, Role: claim.RoleReviewer, PlanTask: "default"})
			ctx, pool := t.Context(), h.store.Pool()
			if err := store.TransactScoped(ctx, pool, "seed an open pull request and its assignment", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
				if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo, Number: 42,
					Branch: claim.IssueBranch(issue), Base: "main", State: record.PullRequestOpen, HeadSHA: head}); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
					values ($1,1,'default','step',row(4,1)::retained_attempt,$2,now(),'open',1,$3,'reviewer',$4,42,$5)`, issue, reviewer.token, claim.IssueBranch(issue), repo, head); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
					select key,generation,tree_generation,42,$2,42,$3,$4,now() from issues where key=$1`, issue, repo, head, architect.token)
				return err
			}); err != nil {
				t.Fatalf("seed the %d-digit pull request: %v", width, err)
			}
			count := func(query string, args ...any) int {
				t.Helper()
				var got int
				if err := pool.QueryRow(ctx, query, append([]any{issue}, args...)...).Scan(&got); err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				return got
			}
			const assignedAt = `select count(*) from review_assignments where issue=$1 and number=42 and head=$2`
			const assignments = `select count(*) from review_assignments where issue=$1 and number=42`
			const submittedAt = `select count(*) from submitted_reviews where issue=$1 and number=42 and head=$2`
			const submissions = `select count(*) from submitted_reviews where issue=$1`
			call := func(path string, body map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/"+path, body, http.Header{
					"Content-Type": {"application/json"}, pluginContractHeader: {"426"},
				})
			}
			review := func(named string) *httptest.ResponseRecorder {
				t.Helper()
				request := map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "Reviewed the whole head.",
					"pullRequest": map[string]any{"repo": repo, "number": 42}}
				if named != "" {
					request["head"] = named
				}
				return call("submit", request)
			}

			for _, named := range wrong {
				if submitted := review(named); submitted.Code == http.StatusOK {
					t.Fatalf("a review naming head %q of a pull request at the %d-digit head %s = %d %s, want a refusal", named, width, head, submitted.Code, submitted.Body)
				}
			}
			if n := requests.Load(); n != 0 || count(submissions) != 0 {
				t.Fatalf("the refused reviews made %d GitHub requests and recorded %d submissions, want none", n, count(submissions))
			}
			submitted := review(head)
			if submitted.Code != http.StatusOK {
				t.Fatalf("a review naming the whole %d-digit head = %d %s, want 200", width, submitted.Code, submitted.Body)
			}
			var answer ReviewSubmitResponse
			decodeInto(t, submitted, &answer)
			if answer.ReviewID != 4203 || answer.Head != head || posted.Load() != 1 {
				t.Fatalf("submit_review = %+v with %d GitHub writes; want review 4203 at the whole head %s, posted once", answer, posted.Load(), head)
			}
			if got := count(submittedAt, head); got != 1 {
				t.Fatalf("submissions recorded at the whole %d-digit head = %d, want one", width, got)
			}
			if got := count(assignments); got != 0 {
				t.Fatalf("assignments after the review completed its assignment = %d, want none", got)
			}

			assign := func(named string) *httptest.ResponseRecorder {
				t.Helper()
				return call("assign", map[string]any{"grantId": architect.grant(t), "issue": issue, "repo": repo, "pullRequest": 42, "head": named})
			}
			for _, named := range wrong {
				if assigned := assign(named); assigned.Code == http.StatusOK {
					t.Fatalf("an assignment at head %q of a pull request at the %d-digit head %s = %d %s, want a refusal", named, width, head, assigned.Code, assigned.Body)
				}
			}
			if got := count(assignments); got != 0 {
				t.Fatalf("the refused assignments recorded %d assignments, want none", got)
			}
			if assigned := assign(head); assigned.Code != http.StatusOK || strings.TrimSpace(assigned.Body.String()) != "{}" {
				t.Fatalf("the assignment at the whole %d-digit head = %d %s, want 200 {}", width, assigned.Code, assigned.Body)
			}
			if got := count(assignedAt, head); got != 1 {
				t.Fatalf("assignments recorded at the whole %d-digit head = %d, want one", width, got)
			}
			if posted.Load() != 1 {
				t.Fatalf("GitHub review writes = %d, want one", posted.Load())
			}
		})
	}
}
