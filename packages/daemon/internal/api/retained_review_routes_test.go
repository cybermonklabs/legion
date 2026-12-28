package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAnOpenReviewerCompletesItsAssignedPullAcrossUpgrade(t *testing.T) {
	const issue, repo = "LEGION-208", "acme/widgets"
	const ownHead, assignedHead = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	var posted atomic.Int64
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/acme/widgets/pulls/77":
			fmt.Fprintf(w, `{"number":77,"state":"open","head":{"sha":%q,"repo":{"full_name":%q}},"base":{"repo":{"full_name":%q}}}`, assignedHead, repo, repo)
		case "GET /repos/acme/widgets/pulls/77/reviews":
			io.WriteString(w, `[]`)
		case "POST /repos/acme/widgets/pulls/77/reviews":
			var body struct {
				Head  string `json:"commit_id"`
				Event string `json:"event"`
				Body  string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Head != assignedHead || body.Event != "COMMENT" || body.Body != "Reviewed the assigned pull." {
				t.Errorf("GitHub review request = %+v, %v", body, err)
			}
			posted.Add(1)
			fmt.Fprintf(w, `{"id":4201,"user":{"login":"legion-reviewer[bot]"},"body":%q,"state":"COMMENTED","commit_id":%q,"submitted_at":"2026-12-25T00:00:00Z"}`, body.Body, body.Head)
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
	reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:review-1", Task: "Review the assigned pull.", Generation: 1,
		Phase: phase.Reviewing, Entry: 1, Role: claim.RoleReviewer, PlanTask: "default"})
	ctx, pool := t.Context(), h.store.Pool()
	const cut = 20261225235820
	wayBack, err := migrations.WaysBackAbove(cut - 1)
	if err != nil {
		t.Fatal(err)
	}
	var rollback string
	for _, entry := range wayBack {
		if entry.Version == cut {
			rollback = entry.Block
		}
	}
	if rollback == "" {
		t.Fatal("missing rollback for the GitHub read migration")
	}
	if _, err := pool.Exec(ctx, rollback); err != nil {
		t.Fatalf("prepare predecessor schema: %v", err)
	}
	if err := store.TransactScoped(ctx, pool, "seed an open reviewer", treelock.ForIssues(issue), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		own := record.PullRequest{Issue: issue, Repo: repo, Number: 42, Branch: claim.IssueBranch(issue), Base: "main", State: record.PullRequestOpen, HeadSHA: ownHead}
		if err := records.PutPullRequest(ctx, tx, own); err != nil {
			return err
		}
		started := time.Now().UTC()
		if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue, 1, "default"), record.TaskPlace{Kind: record.PlaceStep, Position: 4}, record.RunStart{
			Claim: reviewer.token, StartedAt: started, Entry: record.RunEntry{Entry: 1}, StartCommit: ownHead, PullRequestRead: true, PullRequest: &own,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: "default", Step: 4, Kind: record.PlaceStep, Role: string(claim.RoleReviewer),
					Agent: string(reviewer.token), Generation: 1, StartedAt: &started}
			}}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
			select key,generation,tree_generation,42,$2,77,$3,$4,now() from issues where key=$1`, issue, repo, assignedHead, architect.token)
		return err
	}); err != nil {
		t.Fatalf("seed a pending side review: %v", err)
	}
	assertOriginal := func() {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select concat_ws(' ',generation,task,place,starts,entry,run,pr_number,start_commit,role)
			from retained_runs where issue=$1 and claim=$2`, issue, reviewer.token).Scan(&got); err != nil || got != "1 default 4 1 1 open 42 "+ownHead+" reviewer" {
			t.Fatalf("original reviewer = %q, %v", got, err)
		}
	}
	assertCount := func(query string, want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, query, issue).Scan(&got); err != nil || got != want {
			t.Fatalf("%s read %d, %v; want %d", query, got, err, want)
		}
	}
	const pending = `select count(*) from review_assignments where issue=$1 and own_pull_request=42 and number=77`
	const submissions = `select count(*) from submitted_reviews where issue=$1`
	assertOriginal()
	assertCount(pending, 1)
	assertCount(submissions, 0)
	if applied, err := h.store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("apply upgrade: %d, %v", applied, err)
	}
	assertOriginal()
	assertCount(pending, 1)
	assertCount(submissions, 0)

	call := func(path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/"+path, body, http.Header{
			"Content-Type": {"application/json"}, pluginContractHeader: {"426"},
		})
	}
	for _, number := range []int{78, 77, 77} {
		submitted := call("submit", map[string]any{"grantId": reviewer.grant(t), "event": "comment",
			"body": "Reviewed the assigned pull.", "pullRequest": map[string]any{"repo": repo, "number": number}})
		if number == 78 {
			refused(t, submitted, http.StatusConflict, "REVIEW_PULL_REQUEST_NOT_ASSIGNED")
			assertCount(submissions, 0)
			if posted.Load() != 0 {
				t.Fatal("the unassigned pull caused a GitHub write")
			}
			continue
		}
		if submitted.Code != http.StatusOK {
			t.Fatalf("submit_review = %d %s", submitted.Code, submitted.Body)
		}
		var answer ReviewSubmitResponse
		decodeInto(t, submitted, &answer)
		if answer.ReviewID != 4201 || answer.Head != assignedHead {
			t.Fatalf("submit_review = %+v", answer)
		}
	}
	assertCount(pending, 0)
	assertCount(submissions, 1)
	var session, token string
	var entry int
	if err := pool.QueryRow(ctx, `select session,claim,entry from submitted_reviews where issue=$1 and number=77 and review_id=4201`, issue).Scan(&session, &token, &entry); err != nil || session != reviewer.session || token != string(reviewer.token) || entry != 1 {
		t.Fatalf("recorded submission identity = %q %q %d, %v; want original reviewer at entry 1", session, token, entry, err)
	}
	assertOriginal()
	if posted.Load() != 1 {
		t.Fatalf("GitHub review writes = %d, want one", posted.Load())
	}
	machine, ok := h.supervisor.Machine(reviewer.token)
	if !ok {
		t.Fatal("the original reviewer has no machine")
	}
	if err := machine.Handle(ctx, supervise.StreamTurnEnd{Claim: reviewer.token}); err != nil {
		t.Fatal(err)
	}
	h.runtime.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	boot := h.relaunch(reviewer.token)
	reviewer.session += "_replacement"
	reviewer.secret = h.registered(boot, reviewer.session).Secret
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: reviewer.token, Generation: machine.Claim().Generation, Session: reviewer.session}); err != nil {
		t.Fatal(err)
	}
	replacement := h.stored(reviewer.token)
	if _, entry := replacement.ServingAt(1, phase.Reviewing, claim.RoleReviewer); entry != 1 {
		t.Fatalf("the replacement session serves entry %d, want the original entry 1", entry)
	}
	replayed := call("submit", map[string]any{"grantId": reviewer.grant(t), "event": "comment",
		"body": "Reviewed the assigned pull.", "pullRequest": map[string]any{"repo": repo, "number": 77}})
	if replayed.Code != http.StatusOK {
		t.Fatalf("replacement session reply = %d %s", replayed.Code, replayed.Body)
	}
	var replay ReviewSubmitResponse
	decodeInto(t, replayed, &replay)
	if replay.ReviewID != 4201 || replay.Head != assignedHead || posted.Load() != 1 {
		t.Fatalf("replacement session replay = %+v, GitHub writes = %d; want review 4201 and one write", replay, posted.Load())
	}
	assertOriginal()
	assertCount(submissions, 1)
	assign := call("assign", map[string]any{"grantId": architect.grant(t), "issue": issue, "repo": repo, "pullRequest": 77, "head": assignedHead})
	if assign.Code != http.StatusOK || strings.TrimSpace(assign.Body.String()) != "{}" {
		t.Fatalf("assign_review = %d %s", assign.Code, assign.Body)
	}
	assertCount(pending, 1)
	t.Log("contract 426: assignment 200, unassigned submission 409 with no write, assigned submission and replay 200, one GitHub review and one receipt on the original entry")
}

// retainedReviewGitHub answers the review routes' GitHub calls for acme/widgets#42: the list of its
// reviews and the creation of one. Any other call fails the test. creates returns each created review's request.
func retainedReviewGitHub(t *testing.T) (url string, creates func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var created []map[string]any
	url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		const reviews = "/repos/acme/widgets/pulls/42/reviews"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == reviews:
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodPost && r.URL.Path == reviews:
			var asked map[string]any
			if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
				t.Errorf("decode the review create: %v", err)
			}
			mu.Lock()
			created = append(created, asked)
			id := 4200 + len(created)
			mu.Unlock()
			review, err := json.Marshal(map[string]any{"id": id, "user": map[string]string{"login": "legion-reviewer[bot]"},
				"body": asked["body"], "state": map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED",
					"COMMENT": "COMMENTED"}[fmt.Sprint(asked["event"])],
				"commit_id": asked["commit_id"], "submitted_at": time.Now().UTC().Truncate(time.Second).Format(time.RFC3339)})
			if err != nil {
				t.Errorf("encode the created review: %v", err)
			}
			_, _ = w.Write(review)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, reviews+"/") && strings.HasSuffix(r.URL.Path, "/comments"):
			_, _ = io.WriteString(w, `[]`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	return url, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return append([]map[string]any(nil), created...)
	}
}

func newRetainedReviewHarness(t *testing.T, github string) *harness {
	t.Helper()
	h, _, _ := newArchitectHarnessGating(t, config.DesignGateRootIssues.Steps(), nil, nil, func(opts *Options) {
		opts.Tokens, opts.GitHubAPI = tokenSource{}, github
		opts.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	})
	return h
}

func TestAPlansReviewStepSubmitsItsReviewOfItsMergedPullRequest(t *testing.T) {
	t.Parallel()
	const key, critic = "LEGION-208", claim.Role("critic")
	github, creates := retainedReviewGitHub(t)
	h := newRetainedReviewHarness(t, github)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-" + key + "-architect"}
		task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(critic), Type: plan.TypeReview},
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, 1, 1, []record.PlanRole{
			{Issue: key, Generation: 1, Role: string(critic), PlanVersion: 1, Type: plan.TypeReview, Prompt: "# Critic"},
		})
	}); err != nil {
		t.Fatalf("seed the plan with its review step: %v", err)
	}
	seedIssueAt(t, h, key, phase.Step)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + key, HeadSHA: headSHA})
	}); err != nil {
		t.Fatalf("seed the merged pull request: %v", err)
	}
	seedEntry(t, h, key, critic, 1)
	worker := newLiveClaim(t, h, key, critic)
	takeTask(t, h, worker.token, "outbox:77", "review "+key, 1, 1)

	submitted := h.request(http.MethodPost, "/legion/v1/reviews/submit",
		map[string]any{"grantId": worker.grant(t), "event": "approve", "body": "Sound.", "head": headSHA}, nil)

	if submitted.Code != http.StatusOK {
		t.Fatalf("the review submission = %d %s, want 200", submitted.Code, submitted.Body)
	}
	var answer ReviewSubmitResponse
	decodeInto(t, submitted, &answer)
	if created := creates(); answer.Head != headSHA || len(created) != 1 || created[0]["commit_id"] != headSHA {
		t.Fatalf("the submission answered %+v and asked GitHub for %+v, want one review of the merged head %s", answer, created, headSHA)
	}
}

func TestAReviewNamingNoHeadIsRefusedWhereTheMergeLeftTheAssignedHead(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name  string
		named bool
	}{{"naming the pull request", true}, {"naming none", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github, creates := retainedReviewGitHub(t)
			h := newRetainedReviewHarness(t, github)
			seedIssueAt(t, h, key, phase.Reviewing)
			seedEntry(t, h, key, claim.RoleReviewer, 1)
			reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
			takeTask(t, h, reviewer.token, "outbox:77", "review "+key, 1, 1)
			// The assignment names the head the reviewer was given; the pull request then merged at a later head.
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var generation, treeGeneration int64
				if err := tx.QueryRow(ctx, `select i.generation, r.tree_generation from issues i join issues r on r.key = i.tree where i.key = $1`, key).
					Scan(&generation, &treeGeneration); err != nil {
					return err
				}
				records := record.NewStore()
				if err := records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: key, Generation: uint64(generation),
					TreeGeneration: uint64(treeGeneration), OwnPullRequest: 42, Repo: "acme/widgets", Number: 42, Head: headSHA,
					AssignedBy: "legion-legion-legion-208-architect", AssignedAt: time.Now().UTC()}); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "acme/widgets",
					Number: 42, Branch: "legion/" + key, HeadSHA: pushedSHA})
			}); err != nil {
				t.Fatalf("seed the assignment and the later merge: %v", err)
			}
			request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}
			if tc.named {
				request["pullRequest"] = map[string]any{"repo": "acme/widgets", "number": 42}
			}

			message := refused(t, h.request(http.MethodPost, "/legion/v1/reviews/submit", request, nil), http.StatusConflict, "REVIEW_HEAD_MOVED")

			if !strings.Contains(message, headSHA) || !strings.Contains(message, pushedSHA) {
				t.Fatalf("the refusal = %q, want both the assigned head %s and the merged head %s", message, headSHA, pushedSHA)
			}
			if created := creates(); len(created) != 0 {
				t.Fatalf("a review of a head nobody read posted %+v", created)
			}
			assertIssuePhase(t, h, phase.Reviewing)
		})
	}
}
