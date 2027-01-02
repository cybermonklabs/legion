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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipheraddr"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheDaemonRefusesANewApprovalOfAnAssignedPull(t *testing.T) {
	cli := buildReviewApprovalCLI(t)
	reviewWriteEnvironment(t)
	const issue, repo = "LEGION-208", "acme/widgets"
	const head = "2222222222222222222222222222222222222222"
	for _, trial := range []string{"none", "repository", "pull request", "recover", "wrong reviewer", "wrong commit", "wrong direct credential", "missing credentials", "omitted head", "historical assignment", "lost instructions"} {
		t.Run(trial, func(t *testing.T) {
			var sawTarget atomic.Bool
			var writes, replacementWrites atomic.Int64
			var directWrites atomic.Int64
			var directRequests atomic.Int64
			var replaced atomic.Bool
			var review atomic.Pointer[string]
			const actor = "BOT_original"
			const directToken = cipheraddr.PlaceholderPrefix + "reviewer-fixture"
			var directReads atomic.Int64
			body := "Ship it." + "\n\n" + reviewFooter("ses_reviewer_"+issue, head, 1)
			provider := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/acme/widgets/pulls/42":
					if trial == "historical assignment" {
						sawTarget.Store(true)
						fmt.Fprintf(w, `{"number":42,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}}}`, head, repo, repo)
						return
					}
					repositoryID, pullID := 301, 420
					if sawTarget.Load() {
						switch trial {
						case "repository":
							repositoryID = 302
						case "pull request":
							pullID = 421
						}
					}
					sawTarget.Store(true)
					fmt.Fprintf(w, `{"id":%d,"node_id":"PR_%d","number":42,"state":"open","head":{"sha":%q,"repo":{"id":%d,"node_id":"R_%d","full_name":%q}},"base":{"repo":{"id":%d,"node_id":"R_%d","full_name":%q}}}`, pullID, pullID, head, repositoryID, repositoryID, repo, repositoryID, repositoryID, repo)
				case "GET /repos/acme/widgets/pulls/42/reviews":
					io.WriteString(w, `[]`)
				case "POST /repos/acme/widgets/pulls/42/reviews":
					writes.Add(1)
					if (trial == "repository" || trial == "pull request") && sawTarget.Load() {
						replacementWrites.Add(1)
					}
					var body githubReviewCreate
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Event != "APPROVE" || body.CommitID != head {
						t.Errorf("provider received %+v, %v; want an APPROVE at %s", body, err, head)
					}
					fmt.Fprintf(w, `{"id":4201,"user":{"login":"legion-reviewer[bot]"},"body":%q,"state":"APPROVED","commit_id":%q,"submitted_at":"2026-12-25T00:00:00Z"}`, body.Body, body.CommitID)
				case "POST /graphql":
					var call struct {
						Query     string            `json:"query"`
						Variables map[string]string `json:"variables"`
					}
					if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
						t.Error(err)
						http.Error(w, "invalid request", http.StatusBadRequest)
						return
					}
					if strings.Contains(call.Query, "mutation") {
						if !strings.Contains(call.Query, "addPullRequestReview") || !strings.Contains(call.Query, "event:APPROVE") {
							t.Errorf("unexpected direct GraphQL mutation: %s", call.Query)
							http.Error(w, "wrong mutation", http.StatusBadRequest)
							return
						}
						directRequests.Add(1)
						if !strings.HasSuffix(r.Header.Get("Authorization"), " "+directToken) || call.Variables["pull"] != "PR_420" ||
							call.Variables["head"] != head || call.Variables["body"] != body {
							t.Errorf("direct review did not use the original reviewer and target: %+v", call.Variables)
							http.Error(w, "wrong target or actor", http.StatusForbidden)
							return
						}
						if replaced.Load() {
							http.Error(w, "the original pull request no longer exists", http.StatusNotFound)
							return
						}
						directWrites.Add(1)
						reviewedHead, reviewedBy := head, actor
						switch trial {
						case "wrong reviewer":
							reviewedBy = "BOT_other"
						case "wrong commit":
							reviewedHead = strings.Repeat("3", 40)
						}
						review.Store(new(fmt.Sprintf(`{"fullDatabaseId":"4201","author":{"id":%q},"body":%q,"state":"APPROVED","commit":{"oid":%q},"submittedAt":%q,"comments":{"totalCount":0}}`,
							reviewedBy, body, reviewedHead, time.Now().UTC().Format(time.RFC3339Nano))))
						http.Error(w, "the provider took the approval and its reply was lost", http.StatusBadGateway)
						return
					}
					if strings.HasSuffix(r.Header.Get("Authorization"), " "+directToken) {
						directReads.Add(1)
						viewer := actor
						switch trial {
						case "repository", "pull request":
							replaced.Store(true)
						case "wrong direct credential":
							viewer = "BOT_other"
						}
						fmt.Fprintf(w, `{"data":{"viewer":{"id":%q},"node":{"id":"PR_420","headRefOid":%q,"state":"OPEN","repository":{"id":"R_301"}}}}`, viewer, head)
						return
					}
					if call.Variables["pull"] != "PR_420" {
						t.Errorf("provider read did not name the immutable pull request: %+v", call.Variables)
					}
					listed := ""
					if got := review.Load(); got != nil {
						listed = *got
					}
					repositoryNode, pullNode := "R_301", "PR_420"
					if replaced.Load() {
						switch trial {
						case "repository":
							repositoryNode = "R_302"
						case "pull request":
							pullNode = "PR_421"
						}
					}
					fmt.Fprintf(w, `{"data":{"viewer":{"id":%q,"login":"legion-reviewer[bot]"},"node":{"id":%q,"repository":{"id":%q},"number":42,"headRefOid":%q,"state":"OPEN","reviews":{"nodes":[%s],"pageInfo":{"hasNextPage":false}}}}}`, actor, pullNode, repositoryNode, head, listed)
				default:
					t.Errorf("unexpected provider request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			github := githubtest.Server(t, githubtest.Spec{Handle: provider})
			var serverOpts Options
			h, _, _ := newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
				opts.Tokens, opts.GitHubAPI = tokenSource{}, github
				serverOpts = *opts
			})
			seedTree(t, h, issue)
			architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
			reviewer := untaskedClaim(t, h, issue, claim.RoleReviewer)
			reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:review-1", Task: "Review the assigned pull.", Generation: 1,
				Phase: phase.Reviewing, Entry: 1, Role: claim.RoleReviewer, PlanTask: "default"})
			ctx, pool := t.Context(), h.store.Pool()
			if err := store.TransactScoped(ctx, pool, "seed the pull request and its reviewer", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
				if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo, Number: 42,
					Branch: claim.IssueBranch(issue), Base: "main", State: record.PullRequestOpen, HeadSHA: head}); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
					values ($1,1,'default','step',row(4,1)::retained_attempt,$2,now(),'open',1,$3,'reviewer',$4,42,$5)`, issue, reviewer.token, claim.IssueBranch(issue), repo, head)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			headers := http.Header{"Content-Type": {"application/json"}, pluginContractHeader: {"426"}}
			assigned := h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/assign", ReviewAssignRequest{
				GrantID: architect.grant(t), Issue: issue, Repo: repo, PullRequest: 42, Head: head,
			}, headers)
			if assigned.Code != http.StatusOK || !sawTarget.Load() {
				t.Fatalf("assignment status = %d %s; read provider identity = %t", assigned.Code, assigned.Body, sawTarget.Load())
			}
			if trial == "historical assignment" {
				err := store.TransactScoped(ctx, pool, "restore the predecessor's assignment row", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `update issues set retained_review_assignment_history='{}'::jsonb where key=$1`, issue)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			submit := func() *httptest.ResponseRecorder {
				reviewedHead := head
				if trial == "omitted head" {
					reviewedHead = ""
				}
				return h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/submit", ReviewSubmitRequest{
					GrantID: reviewer.grant(t), Event: record.ReviewApprove, Body: "Ship it.", Head: reviewedHead,
					PullRequest: &ReviewPullRequest{Repo: repo, Number: 42},
				}, headers)
			}
			if trial == "missing credentials" {
				withoutCredentials := serverOpts
				withoutCredentials.Tokens = nil
				h.handler = NewServer("127.0.0.1", 8437, withoutCredentials).Handler
			}
			answer := submit()
			var receipts, assignments int
			if err := pool.QueryRow(ctx, `select (select count(*) from submitted_reviews where issue=$1 and review_id is not null),
				(select count(*) from review_assignments where issue=$1 and number=42 and head=$2)`, issue, head).Scan(&receipts, &assignments); err != nil {
				t.Fatal(err)
			}
			t.Logf("approval status=%d provider writes=%d replacement writes=%d receipts=%d assignments=%d", answer.Code, writes.Load(), replacementWrites.Load(), receipts, assignments)
			if writes.Load() != 0 || replacementWrites.Load() != 0 || receipts != 0 || assignments != 1 {
				t.Errorf("approval changed provider or daemon state: %s", answer.Body)
			}
			message := refused(t, answer, http.StatusConflict, "REVIEW_APPROVAL_DIRECT_REQUIRED")
			if trial == "omitted head" || trial == "historical assignment" {
				var pending int
				if err := pool.QueryRow(ctx, `select count(*) from submitted_reviews where issue=$1`, issue).Scan(&pending); err != nil ||
					pending != 0 || strings.Contains(message, "gh approve-direct") {
					t.Fatalf("approval preparation recorded %d pending requests, error %v: %s", pending, err, message)
				}
				t.Logf("no instructions or pending authority for %s", trial)
			}
			if trial == "lost instructions" {
				if !strings.Contains(message, "gh approve-direct") {
					t.Fatalf("the lost response had no command: %s", message)
				}
				serverOpts.Now = func() time.Time { return time.Now().UTC().Add(3 * time.Minute) }
				h.handler = NewServer("127.0.0.1", 8437, serverOpts).Handler
				for range 2 {
					refused(t, submit(), http.StatusConflict, "REVIEW_APPROVAL_UNCERTAIN")
				}
				if err := pool.QueryRow(ctx, `select (select count(*) from submitted_reviews where issue=$1 and review_id is not null),
					(select count(*) from review_assignments where issue=$1)`, issue).Scan(&receipts, &assignments); err != nil ||
					writes.Load() != 0 || directRequests.Load() != 0 || receipts != 0 || assignments != 1 {
					t.Fatalf("the lost reply changed state: daemon writes=%d mutations=%d receipts=%d assignments=%d error=%v",
						writes.Load(), directRequests.Load(), receipts, assignments, err)
				}
				t.Log("both retries refused with zero provider writes and the assignment open")
			}
			switch trial {
			case "recover", "wrong reviewer", "wrong commit", "repository", "pull request", "wrong direct credential":
				for _, part := range []string{"R_301", "PR_420", head, actor} {
					if !strings.Contains(message, part) {
						t.Fatalf("direct approval instructions omit %q: %s", part, message)
					}
				}
				wantRequests, wantDirectWrites := int64(1), int64(1)
				switch trial {
				case "repository", "pull request":
					wantDirectWrites = 0
				case "wrong direct credential":
					wantRequests, wantDirectWrites = 0, 0
				}
				if err := cli.run(t, message, directToken, provider); err == nil ||
					directReads.Load() != 1 || directRequests.Load() != wantRequests || directWrites.Load() != wantDirectWrites {
					t.Fatalf("the managed command returned %v, confirmed %d identities, sent %d mutations and made %d writes; want an error, one identity query, %d mutations and %d writes",
						err, directReads.Load(), directRequests.Load(), directWrites.Load(), wantRequests, wantDirectWrites)
				}
				if trial == "recover" {
					down, err := migrations.WayBack(20270102054225)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := pool.Exec(ctx, down); err != nil {
						t.Fatalf("restore the compatible daemon with an interrupted direct approval: %v", err)
					}
				}
				serverOpts.Now = func() time.Time { return time.Now().UTC().Add(3 * time.Minute) }
				h.handler = NewServer("127.0.0.1", 8437, serverOpts).Handler
				for at := range 2 {
					answer := submit()
					if trial != "recover" {
						refused(t, answer, http.StatusConflict, "REVIEW_APPROVAL_UNCERTAIN")
						continue
					}
					if at == 0 {
						if applied, err := h.store.Migrate(ctx); err != nil || applied != 1 {
							t.Fatalf("reapply the review authority migration: %d, %v", applied, err)
						}
						h.handler = NewServer("127.0.0.1", 8437, serverOpts).Handler
					}
					var receipt ReviewSubmitResponse
					decodeInto(t, answer, &receipt)
					if answer.Code != http.StatusOK || receipt.ReviewID != 4201 || receipt.Head != head {
						t.Fatalf("recovery returned HTTP %d with receipt %+v: %s", answer.Code, receipt, answer.Body)
					}
				}
				if err := pool.QueryRow(ctx, `select (select count(*) from submitted_reviews where issue=$1 and review_id=4201),
					(select count(*) from review_assignments where issue=$1 and number=42 and head=$2)`, issue, head).Scan(&receipts, &assignments); err != nil {
					t.Fatal(err)
				}
				wantReceipts, wantAssignments := 0, 1
				if trial == "recover" {
					wantReceipts, wantAssignments = 1, 0
				}
				if writes.Load() != 0 || replacementWrites.Load() != 0 || directWrites.Load() != wantDirectWrites || receipts != wantReceipts || assignments != wantAssignments {
					t.Fatalf("recovery state: daemon writes=%d direct writes=%d receipts=%d assignments=%d", writes.Load(), directWrites.Load(), receipts, assignments)
				}
				t.Logf("direct command mutations=%d direct writes=%d replacement writes=%d recovered receipts=%d open assignments=%d",
					directRequests.Load(), directWrites.Load(), replacementWrites.Load(), receipts, assignments)
			}
		})
	}
}
