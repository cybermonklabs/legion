package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	linkedMergeRoute = "/legion/v1/pull-requests/merge-dependency"
	linkedMergeIssue = "LEGION-622"
	linkedMergeRepo  = "acme/widgets"
	linkedMergeHead  = "5792000000000000000000000000000000000000"
	linkedMergePull  = 5792
)

func TestControllerRequestsALinkedMergeWhileTheDefaultTaskImplements(t *testing.T) {
	for _, tc := range []struct {
		name, review, check, route, refusal, word string
		unlinked, worker, operator                bool
		status                                    int
	}{
		{name: "eligible", review: "APPROVED", check: "SUCCESS", route: "queue", status: http.StatusOK},
		{name: "classic queue", review: "APPROVED", check: "SUCCESS", route: "classic", status: http.StatusOK},
		{name: "GitHub refuses a head that moved before enqueue", review: "APPROVED", check: "SUCCESS", route: "moved", status: http.StatusBadGateway, refusal: "GITHUB_LINKED_MERGE"},
		{name: "existing entry still names the same head and base", review: "APPROVED", check: "SUCCESS", route: "existing-current", status: http.StatusOK},
		{name: "existing entry cannot be read", review: "APPROVED", check: "SUCCESS", route: "existing-unreadable", status: http.StatusBadGateway, refusal: "GITHUB_LINKED_MERGE"},
		{name: "existing entry cannot acknowledge a failed record write", review: "APPROVED", check: "SUCCESS", route: "existing-record-fails", status: http.StatusServiceUnavailable, refusal: "RECORD_UNAVAILABLE"},
		{name: "provider head is not disclosed", review: "APPROVED", check: "SUCCESS", route: "live-head", status: http.StatusConflict, refusal: "HEAD_NOT_CURRENT"},
		{name: "provider workflow branch is not disclosed", review: "APPROVED", check: "SUCCESS", route: "live-task-branch", status: http.StatusConflict, refusal: "TASK_PULL_REQUEST"},
		{name: "existing entry no longer names the current head", review: "APPROVED", check: "SUCCESS", route: "existing-head-moved", status: http.StatusConflict, refusal: "LINKED_MERGE_STALE"},
		{name: "existing entry no longer names the current base", review: "APPROVED", check: "SUCCESS", route: "existing-base-moved", status: http.StatusConflict, refusal: "LINKED_MERGE_STALE"},
		{name: "existing entry disappeared", review: "APPROVED", check: "SUCCESS", route: "existing-removed", status: http.StatusConflict, refusal: "LINKED_MERGE_STALE"},
		{name: "existing entry was replaced", review: "APPROVED", check: "SUCCESS", route: "existing-replaced", status: http.StatusConflict, refusal: "LINKED_MERGE_STALE"},
		{name: "existing entry disappears while recording the dependency", review: "APPROVED", check: "SUCCESS", route: "existing-removed-during-mark", status: http.StatusConflict, refusal: "LINKED_MERGE_STALE"},
		{name: "changes requested with passing required checks", review: "CHANGES_REQUESTED", check: "SUCCESS", route: "queue", status: http.StatusConflict, refusal: "REQUIRED_REVIEW"},
		{name: "approved but a required check failed", review: "APPROVED", check: "FAILURE", route: "queue", status: http.StatusConflict, refusal: "REQUIRED_CHECK"},
		{name: "configured required check absent", review: "APPROVED", check: "SUCCESS", route: "missing-check", status: http.StatusConflict, refusal: "REQUIRED_CHECK"},
		{name: "required review decision absent", check: "SUCCESS", route: "queue", status: http.StatusConflict, refusal: "REQUIRED_REVIEW"},
		{name: "optional merge window held despite another App's success", review: "APPROVED", check: "SUCCESS", route: "held-window", status: http.StatusConflict, refusal: "MERGE_WINDOW_HELD"},
		{name: "merge window label holds before the check exists", review: "APPROVED", check: "SUCCESS", route: "held-label", status: http.StatusConflict, refusal: "MERGE_WINDOW_HELD"},
		{name: "base retargeted after rules were read", review: "APPROVED", check: "SUCCESS", route: "retargeted", status: http.StatusConflict, refusal: "LINKED_MERGE_STALE", word: "base"},
		{name: "merge bot owns submission", review: "APPROVED", check: "SUCCESS", route: "bot", status: http.StatusConflict, refusal: "NATIVE_QUEUE_REQUIRED", word: "merge-bot"},
		{name: "base has no native queue", review: "APPROVED", check: "SUCCESS", status: http.StatusConflict, refusal: "NATIVE_QUEUE_REQUIRED"},
		{name: "deployment owns submission", review: "APPROVED", check: "SUCCESS", route: "external", status: http.StatusConflict, refusal: "NATIVE_QUEUE_REQUIRED"},
		{name: "deployment branch in an opted-in repository owns submission", review: "APPROVED", check: "SUCCESS", route: "managed-base", status: http.StatusConflict, refusal: "NATIVE_QUEUE_REQUIRED"},
		{name: "repository also queues a deployment branch after the last read", review: "APPROVED", check: "SUCCESS", route: "unsafe-retarget", status: http.StatusConflict, refusal: "NATIVE_QUEUE_REQUIRED"},
		{name: "classic deployment queue outside the allowed branches", review: "APPROVED", check: "SUCCESS", route: "unsafe-classic", status: http.StatusConflict, refusal: "NATIVE_QUEUE_REQUIRED"},
		{name: "GitHub refuses retarget during enqueue to a branch without a native queue", review: "APPROVED", check: "SUCCESS", route: "provider-retarget", status: http.StatusBadGateway, refusal: "GITHUB_LINKED_MERGE"},
		{name: "unresolved link cannot be queued", review: "APPROVED", check: "SUCCESS", route: "unresolved", status: http.StatusConflict, refusal: "PULL_REQUEST_LINK_UNVERIFIED"},
		{name: "live head agrees with request but the recorded head is older", review: "APPROVED", check: "SUCCESS", route: "old-recorded-head", status: http.StatusConflict, refusal: "HEAD_NOT_RECORDED"},
		{name: "pull request is unlinked", review: "APPROVED", check: "SUCCESS", route: "queue", unlinked: true, status: http.StatusConflict, refusal: "PULL_REQUEST_NOT_LINKED"},
		{name: "architect lacks controller authority", review: "APPROVED", check: "SUCCESS", route: "queue", worker: true, status: http.StatusForbidden, refusal: "CONTROLLER_REQUIRED"},
		{name: "operator is not the registered controller", review: "APPROVED", check: "SUCCESS", route: "queue", operator: true, status: http.StatusForbidden, refusal: "CONTROLLER_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submissions atomic.Int32
			var entryRemoved atomic.Bool
			h := newHarness(t)
			github := linkedMergeGitHub(t, h, tc.review, tc.check, tc.route, &submissions, &entryRemoved)
			records := record.NewStore()
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(),
				Record: records, Tokens: linkedMergeTestTokens{t: t}, GitHubAPI: github,
				Served: func(repo ghrepo.Repository) bool { return repo.String() == linkedMergeRepo },
				NativeLinkedMerge: func(repo ghrepo.Repository, branch string) bool {
					return tc.route != "external" && repo.String() == linkedMergeRepo && branch == "main"
				},
				Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
			}).Handler
			recordtest.Seed(t, h.store.Pool(), record.Issue{
				Key: linkedMergeIssue, Tree: linkedMergeIssue, Project: testProject, Repo: linkedMergeRepo,
				GitHubRepo: linkedMergeRepo, DefaultBranch: "main", Status: "in_progress", Generation: 1, HandedOver: true,
			}, phase.Implementing)
			if !tc.unlinked {
				if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					if err := records.ReplacePullRequestLinks(ctx, tx, linkedMergeIssue, []record.PullRequestLink{{Issue: linkedMergeIssue, Repo: linkedMergeRepo, Number: linkedMergePull}}); err != nil {
						return err
					}
					if tc.route == "unresolved" {
						return nil
					}
					head, base := linkedMergeHead, "main"
					if tc.route == "old-recorded-head" {
						head = "1234567890123456789012345678901234567890"
					}
					if tc.route == "managed-base" {
						base = "release"
					}
					return records.PutPullRequest(ctx, tx, record.PullRequest{Repo: linkedMergeRepo, Number: linkedMergePull,
						Issue: linkedMergeIssue, Branch: "feature/fast-class", Base: base, HeadSHA: head,
						Generation: 1, State: record.PullRequestOpen, Linked: true})
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.route == "existing-record-fails" {
				if _, err := h.store.Pool().Exec(h.ctx, `alter table pull_request_merge_dependency_ids add constraint refuse_marker_test check (false) not valid`); err != nil {
					t.Fatal(err)
				}
			}
			assertLinkedMergeIssueStillImplements(t, h)
			var grant GrantResponse
			switch {
			case tc.worker:
				grant.GrantID = newLiveClaim(t, h, linkedMergeIssue, claim.RoleArchitect).grant(t)
			case tc.operator:
				grant = controllerGrant(t, h)
			default:
				const session = "ses_linked_merge_controller"
				registered := h.registeredController(h.mintedSecret(), session)
				minted := h.controllerSessionGrant(session, registered.Secret)
				if minted.Code != http.StatusOK {
					t.Fatalf("mint the controller grant: %d %s", minted.Code, minted.Body)
				}
				decodeInto(t, minted, &grant)
			}
			request := map[string]any{
				"grantId": grant.GrantID, "issue": linkedMergeIssue, "repo": linkedMergeRepo,
				"pullRequest": linkedMergePull, "head": linkedMergeHead,
			}
			var got *httptest.ResponseRecorder
			if tc.route == "existing-removed-during-mark" {
				got = linkedMergeWhileEntryDisappears(t, h, request, &entryRemoved)
			} else {
				got = h.request(http.MethodPost, linkedMergeRoute, request, nil)
			}
			if got.Code != tc.status {
				t.Fatalf("request dependency merge: got HTTP %d %s, want %d", got.Code, got.Body, tc.status)
			}
			if tc.refusal != "" {
				body := got.Body.String()
				refused(t, got, tc.status, tc.refusal)
				if !strings.Contains(body, tc.word) {
					t.Errorf("refusal %s must name %q", body, tc.word)
				}
				for _, private := range []string{"9999999999999999999999999999999999999999", "legion/PRIVATE-17", "private-provider-detail", "CHANGES_REQUESTED"} {
					if strings.Contains(body, private) {
						t.Errorf("refusal disclosed a GitHub detail: %s", body)
					}
				}
			}
			var wantWrites int32
			if tc.status == http.StatusOK && !strings.HasPrefix(tc.route, "existing-") || tc.route == "moved" || tc.route == "provider-retarget" {
				wantWrites = 1
			}
			if tc.status == http.StatusOK {
				if !strings.Contains(got.Body.String(), "queue-entry-5792") {
					t.Errorf("response does not include GitHub's queue entry: %s", got.Body)
				}
				var response struct {
					Head, QueueEntry, QueueEvidence string
					DependencyRecorded              bool
				}
				decodeInto(t, got, &response)
				evidence := "enqueue_confirmed"
				if strings.HasPrefix(tc.route, "existing-") {
					evidence = "observed_at_final_read"
				}
				if response.Head != linkedMergeHead || response.QueueEntry != "queue-entry-5792" ||
					response.QueueEvidence != evidence || !response.DependencyRecorded {
					t.Errorf("queue response = %+v, want %s evidence and a committed record", response, evidence)
				}
			}
			if writes := submissions.Load(); writes != wantWrites {
				t.Errorf("GitHub received %d merge submissions, want %d", writes, wantWrites)
			}
			if !tc.unlinked {
				var dependency bool
				err := h.store.Pool().QueryRow(h.ctx, `select exists (select 1 from pull_request_merge_dependency_ids
					where issue = $1 and repo = $2 and number = $3 and github_pull_id = 6054797979)`, linkedMergeIssue, linkedMergeRepo, linkedMergePull).Scan(&dependency)
				wantDependency := tc.status == http.StatusOK || wantWrites == 1 || tc.route == "existing-removed-during-mark"
				if err != nil || dependency != wantDependency {
					t.Errorf("persisted merge dependency = %t, %v, want %t", dependency, err, wantDependency)
				}
			}
			assertLinkedMergeIssueStillImplements(t, h)
		})
	}
}

func linkedMergeWhileEntryDisappears(t *testing.T, h *harness, request map[string]any, entryRemoved *atomic.Bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := h.store.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var holder int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid() from pull_request_links
		where issue = $1 and repo = $2 and number = $3 for update`, linkedMergeIssue, linkedMergeRepo, linkedMergePull).Scan(&holder); err != nil {
		t.Fatalf("lock the dependency link: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- h.requestUnsettled(http.MethodPost, linkedMergeRoute, request, nil)
	}()
	testwait.Eventually(t, "the dependency writer to wait on its link", func() bool {
		var waiting bool
		err := h.store.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&waiting)
		return err == nil && waiting
	})
	entryRemoved.Store(true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "the linked merge request to answer after the lock is released", answered)
}

type linkedMergeTestTokens struct {
	handoffTokens
	t *testing.T
}

func (s linkedMergeTestTokens) MergeQueueToken(_ context.Context, repo ghrepo.Repository) (appauth.Lease, error) {
	if repo.String() != linkedMergeRepo {
		s.t.Errorf("minting a write token for %s, want %s", repo, linkedMergeRepo)
	}
	return appauth.Lease{Token: "single-repository-token"}, nil
}

func assertLinkedMergeIssueStillImplements(t *testing.T, h *harness) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, linkedMergeIssue)
		if err != nil {
			return err
		}
		if issue == nil || issue.Phase != phase.Implementing || issue.Generation != 1 || issue.Merge.Merged() {
			return fmt.Errorf("issue standing after dependency request: %+v, want implementing at generation 1 with no merge", issue)
		}
		saved, err := records.Plan(ctx, tx, linkedMergeIssue, 1)
		if err != nil {
			return err
		}
		if saved == nil || saved.Version.Source == record.PlanSourceOwner {
			return fmt.Errorf("want the project's default task and no owner-registered plan, got %+v", saved)
		}
		runs, err := records.Runs(ctx, tx, []string{linkedMergeIssue})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Place().Kind == record.PlaceMerge || run.Role == claim.RoleMerger {
				return fmt.Errorf("dependency opened the issue's merge place: %+v", run)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func linkedMergeGitHub(t *testing.T, h *harness, review, check, route string, submissions *atomic.Int32, entryRemoved *atomic.Bool) string {
	t.Helper()
	base := "main"
	if route == "managed-base" {
		base = "release"
	}
	entry := "null"
	if strings.HasPrefix(route, "existing-") {
		entry = `{"id":"queue-entry-5792"}`
	}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/branches" && r.URL.Query().Get("protected") == "true":
			fmt.Fprint(w, `[{"name":"main"},{"name":"release"}]`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/rules/branches/"):
			checkName := "required-build"
			if route == "bot" {
				checkName = "merge-bot"
			}
			fmt.Fprintf(w, `[{"type":"pull_request","parameters":{"required_approving_review_count":1,"require_code_owner_review":true}},{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":%q}]}}`, checkName)
			if route != "" && route != "classic" {
				fmt.Fprint(w, `,{"type":"merge_queue"}`)
			}
			fmt.Fprint(w, `]`)
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var request struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch {
			case strings.Contains(request.Query, "query LinkedQueueRulesets"):
				refs := `["refs/heads/main"]`
				if route == "unsafe-retarget" {
					refs = `["refs/heads/main","refs/heads/release"]`
				}
				fmt.Fprintf(w, `{"data":{"repository":{"defaultBranchRef":{"name":"main"},"rulesets":{"pageInfo":{"hasNextPage":false},"nodes":[{"name":"submission policy","enforcement":"ACTIVE","conditions":{"refName":{"include":%s}},"rules":{"totalCount":1}}]}}}}`, refs)
				return
			case strings.Contains(request.Query, "query LinkedClassicQueues"):
				if request.Variables["base0"] != "release" {
					t.Errorf("GitHub's native queue should be checked for the protected deployment branch, got %+v", request.Variables)
				}
				queue := `null`
				if route == "unsafe-classic" {
					queue = `{"id":"classic-release-queue"}`
				}
				fmt.Fprintf(w, `{"data":{"repository":{"q0":%s}}}`, queue)
				return
			}
			if strings.Contains(request.Query, "query LinkedQueuePosition") {
				if !strings.Contains(request.Query, "mergeQueueEntry { id }") {
					t.Error("the final read must request the current queue entry")
				}
				if route == "existing-unreadable" {
					fmt.Fprint(w, `{"data":{"node":null}}`)
					return
				}
				target, head, currentEntry := base, linkedMergeHead, entry
				switch route {
				case "retargeted", "existing-base-moved":
					target = "release"
				case "existing-head-moved":
					head = "1234567890123456789012345678901234567890"
				case "existing-removed":
					currentEntry = "null"
				case "existing-replaced":
					currentEntry = `{"id":"queue-entry-replacement"}`
				}
				if entryRemoved.Load() {
					currentEntry = "null"
				}
				fmt.Fprintf(w, `{"data":{"node":{"id":"PR_5792","state":"OPEN","baseRefName":%q,"headRefOid":%q,"mergeQueueEntry":%s}}}`, target, head, currentEntry)
				return
			}
			if strings.Contains(request.Query, "enqueuePullRequest") {
				submissions.Add(1)
				if r.Header.Get("Authorization") != "Bearer single-repository-token" || request.Variables["id"] != "PR_5792" ||
					request.Variables["head"] != linkedMergeHead || !strings.Contains(request.Query, "expectedHeadOid: $head") ||
					strings.Contains(request.Query, "jump:") {
					t.Errorf("enqueue must name only the pull request and pinned head, got %+v", request)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var marked bool
				err := h.store.Pool().QueryRow(r.Context(), `select exists (select 1 from pull_request_merge_dependency_ids
					where issue = $1 and repo = $2 and number = $3 and github_pull_id = 6054797979)`, linkedMergeIssue, linkedMergeRepo, linkedMergePull).Scan(&marked)
				if err != nil || !marked {
					t.Errorf("the dependency must be recorded before the enqueue: %t, %v", marked, err)
				}
				if route == "moved" {
					fmt.Fprint(w, `{"errors":[{"message":"the pull request head has changed: private-provider-detail"}]}`)
					return
				}
				if route == "provider-retarget" {
					fmt.Fprint(w, `{"errors":[{"message":"release has no merge queue"}]}`)
					return
				}
				fmt.Fprint(w, `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"queue-entry-5792"}}}}`)
				return
			}
			if strings.Contains(request.Query, "mutation") {
				submissions.Add(1)
				t.Errorf("an unexpected GraphQL mutation reached GitHub: %s", request.Query)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			labels := `[]`
			if route == "held-label" {
				labels = `[{"name":"merge-window:held"}]`
			}
			checks := fmt.Sprintf(`{"__typename":"CheckRun","name":"required-build","status":"COMPLETED","conclusion":%q,"isRequired":true}`, check)
			switch route {
			case "missing-check":
				checks = `{"__typename":"CheckRun","name":"optional","status":"COMPLETED","conclusion":"SUCCESS","isRequired":false}`
			case "held-window":
				checks += `,{"__typename":"CheckRun","databaseId":50,"name":"merge-window","status":"COMPLETED","conclusion":"FAILURE","isRequired":false,"checkSuite":{"app":{"databaseId":1}}}`
				checks += `,{"__typename":"CheckRun","databaseId":51,"name":"merge-window","status":"COMPLETED","conclusion":"SUCCESS","isRequired":false,"checkSuite":{"app":{"databaseId":2}}}`
			}
			queue := "null"
			if route == "classic" {
				queue = `{"id":"classic-queue"}`
			}
			head, branch := linkedMergeHead, "feature/fast-class"
			switch route {
			case "live-head":
				head = "9999999999999999999999999999999999999999"
			case "live-task-branch":
				branch = "legion/PRIVATE-17"
			}
			fmt.Fprintf(w, `{"data":{"repository":{"pullRequest":{"id":"PR_5792","fullDatabaseId":"6054797979","number":5792,"state":"OPEN","isDraft":false,"isCrossRepository":false,"headRefName":%q,"headRefOid":%q,"baseRefName":%q,"reviewDecision":%q,"mergeStateStatus":"CLEAN","mergeQueue":%s,"mergeQueueEntry":%s,"labels":{"nodes":%s},"commits":{"nodes":[{"commit":{"oid":%q,"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":false},"nodes":[%s]}}}}]}}}}}`, branch, head, base, review, queue, entry, labels, head, checks)
		default:
			if r.Method != http.MethodGet {
				submissions.Add(1)
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	return github.URL
}
