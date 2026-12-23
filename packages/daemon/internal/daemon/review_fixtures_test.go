package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// reviewReadApp is the review App's bot login in these tests.
const reviewReadApp = "legion-reviewer[bot]"

// listedReview is one review as GitHub's GET /pulls/{number}/reviews lists it: submitted reviews
// carry submitted_at, a pending one (a draft) carries none.
func listedReview(id int64, login, state, commit, submitted string) string {
	when := ""
	if submitted != "" {
		when = fmt.Sprintf(`,"submitted_at":%q`, submitted)
	}
	return fmt.Sprintf(`{"id":%d,"user":{"login":%q},"body":%q,"state":%q,"commit_id":%q%s}`, id, login, fmt.Sprintf("review %d", id), state, commit, when)
}

// A review the reviewer submits decides a round only when the daemon posted it at the pull
// request's current head, and the daemon posts only at a head of 40 lowercase hexadecimal
// characters (record.SubmittedReview). seedCapture's own short name for CAPTURE-1's head names no
// commit, so every test whose review decides moves the record to captureHead first
// (captureHeadAt).
const captureHead = "1b9f4c2d8e7a6053f41c2b9d8e7a60534f1c2b9d"

// captureHeadAt moves CAPTURE-1's pull request to head, the head its checks settled on with it.
func captureHeadAt(t *testing.T, pool *store.Pool, head string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update pull_requests set head_sha = $1, checked_head = $1 where issue = 'CAPTURE-1'", head); err != nil {
		t.Fatalf("move CAPTURE-1's head to %s: %v", head, err)
	}
}

// reviewReadRuntime is a workflow runtime over pool whose GitHub reads go to api, with the review
// App's login set on the engine and the runtime as a boot sets both.
func reviewReadRuntime(pool *store.Pool, api string) *workflowRuntime {
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: reviewReadApp}, quietLogger(), workflowtest.Core)
	return &workflowRuntime{
		pool: pool, records: projectRecords{Store: record.NewStore(), project: "CAPTURE"}, engine: engine, handlers: []intake.Handler{engine},
		tokens: outboxTokens{}, dispatchProject: "CAPTURE", bootID: "test-boot", log: quietLogger(), githubAPI: api, reviewAppLogin: reviewReadApp, repositories: servedAcme(),
	}
}

// captureReviewClaim is CAPTURE-1's reviewer claim as the daemon names it (claim.NewToken of the
// issue's project, key and role): the claim the daemon starts the reviewer under, and the claim
// each of the reviewer's completions and submitted reviews carries.
const captureReviewClaim claim.Token = "legion-capture-capture-1-reviewer"

// seedReviewerSession records the reviewer claim of project's issue with session, under the
// reviewer role's own token (claim.NewToken of the project's token), as a registration records
// it: the session and its transcript. A claim already recorded takes the session given.
func seedReviewerSession(t *testing.T, pool *store.Pool, project, issue, session string) {
	t.Helper()
	projectToken, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(projectToken, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	sessionFile := ""
	if session != "" {
		sessionFile = "/sessions/" + session + ".jsonl"
	}
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $3, 'reviewer', 1, $4, $5, 'working', 0, 0, 0, 0)
		on conflict (token) do update set session = excluded.session, session_file = excluded.session_file`,
		string(token), project, issue, session, sessionFile); err != nil {
		t.Fatalf("seed the reviewer's claim session: %v", err)
	}
}

// completedReviewer is CAPTURE-1's reviewer having completed its round naming handoff record
// handoff, no review recorded as deciding it. Its row names the claim its completion carried, the
// claim the daemon starts the reviewer under (captureReviewClaim).
func completedReviewer(handoff string) record.PhaseRow {
	return record.PhaseRow{Issue: "CAPTURE-1", Role: claim.RoleReviewer, Claim: captureReviewClaim, HandoffRecord: handoff, HandoffVersion: 1,
		Summary: "reviewed", CompletedAt: time.Date(2026, 10, 8, 22, 16, 6, 0, time.UTC)}
}

// reviewerDecision is the state of CAPTURE-1's recorded review decision, "" for none.
func reviewerDecision(t *testing.T, pool *store.Pool) string {
	t.Helper()
	state, _ := reviewerDecisionOf(t, pool, "CAPTURE-1")
	return state
}

// reviewerDecisionOf reads the state and GitHub review ID the reviewer row displays.
func reviewerDecisionOf(t *testing.T, pool *store.Pool, issue string) (string, int64) {
	t.Helper()
	var state string
	var id int64
	if err := pool.QueryRow(context.Background(), `
		select coalesce(decision->>'state', ''), coalesce((decision->>'reviewId')::bigint, 0)
		from (select (select decision from phases where issue = $1 and role = 'reviewer') as decision) as reviewer`,
		issue).Scan(&state, &id); err != nil {
		t.Fatalf("read %s's review decision: %v", issue, err)
	}
	return state, id
}

// storedReviewFacts reads the review inputs, not the reviewer's projected decision.
func storedReviewFacts(t *testing.T, pool *store.Pool, repo string, number int) []record.ReviewFact {
	t.Helper()
	var facts []record.ReviewFact
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		facts, err = record.NewStore().ReviewFacts(ctx, tx, []record.StepPullRequest{{Repo: repo, Number: number}})
		return err
	}); err != nil {
		t.Fatalf("read stored reviews of %s#%d: %v", repo, number, err)
	}
	return facts
}

// seedAppReview records the provenance the real submission route would have written before
// applying its review. The recount reads it from submitted_reviews, not from the fact's pointer.
func seedAppReview(t *testing.T, pool *store.Pool, issue string, by claim.Token, entry int64, at time.Time, fact intake.PullRequestReview) intake.PullRequestReview {
	t.Helper()
	event := record.ReviewApprove
	if strings.EqualFold(fact.State, "changes_requested") {
		event = record.ReviewRequestChanges
	}
	submitted := record.SubmittedReview{
		Request: fmt.Sprintf("%064x", fact.ID), Issue: issue, Repo: fact.Repo, Number: fact.Number,
		Head: fact.CommitID, Event: event, Claim: by, Session: "ses-reviewer", Entry: entry,
		ReviewID: fact.ID, SubmittedAt: at, RecordedAt: at,
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSubmittedReview(ctx, tx, submitted)
	}); err != nil {
		t.Fatalf("seed GitHub review %d of %s: %v", fact.ID, issue, err)
	}
	fact.SubmittedAt = at
	return fact
}

// submitReview is a role submitting req through the daemon's route (`POST /legion/v1/reviews/submit`),
// as its submit_review does: the daemon posts the review as the review App on the pull request of
// the role's task, or the one req names, at the head the record holds, and applies it with its
// record. It answers the route's answer, and fails the test on any other.
func (d *daemon) submitReview(req api.ReviewSubmitRequest) api.ReviewSubmitResponse {
	d.t.Helper()
	status, answer := d.request(http.MethodPost, "/legion/v1/reviews/submit", req, false)
	var submitted api.ReviewSubmitResponse
	if status != http.StatusOK || json.Unmarshal(answer, &submitted) != nil || submitted.ReviewID == 0 {
		d.t.Fatalf("submit_review %s = %d %s, want 200 with GitHub's review id", req.Event, status, answer)
	}
	return submitted
}

// githubReviews is GitHub's reviews of the pull requests a stand-in serves, as the daemon's review
// submission route lists and creates them: a create (`POST /repos/{owner}/{repo}/pulls/{number}/reviews`)
// is taken as the review App's, which is the one identity the route posts as, at the commit it
// names, and a list of a pull request's reviews answers each one taken there.
type githubReviews struct {
	mu    sync.Mutex
	last  int64
	taken map[string][]githubReviewAnswer
}

// submittedReviewIDBase is the id below the first review githubReviews creates. GitHub's review ids
// grow with time, and the engine orders two reviews submitted in the same second by id
// (intake.PullRequestReview.Order, workflow's reviewFresh), as GitHub's submitted_at holds whole
// seconds. The rigs number a person's review from its pull request's number (number*10 + its count,
// as stepRecordsRig.publishReview does), so a review the daemon submits after it must take a
// larger id; a base below those would order the reviewer's approval before the person's earlier
// review of the same second, and the engine would take it as already seen.
const submittedReviewIDBase = 1 << 40

// githubReviewAnswer is a review as GitHub answers its create and its list.
type githubReviewAnswer struct {
	ID   int64 `json:"id"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	CommitID    string    `json:"commit_id"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// githubReviewStates is the state GitHub gives a review created with each event.
var githubReviewStates = map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}

// serve answers r where it lists or creates the reviews of a pull request, and says whether it did.
func (g *githubReviews) serve(w http.ResponseWriter, r *http.Request) bool {
	pull, ok := strings.CutSuffix(r.URL.Path, "/reviews")
	if !ok || !strings.HasPrefix(pull, "/repos/") || !strings.Contains(pull, "/pulls/") ||
		r.Method != http.MethodGet && r.Method != http.MethodPost {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := any(append([]githubReviewAnswer{}, g.taken[pull]...))
	if r.Method == http.MethodPost {
		var create struct {
			CommitID string `json:"commit_id"`
			Event    string `json:"event"`
			Body     string `json:"body"`
		}
		state, known := "", false
		if json.NewDecoder(r.Body).Decode(&create) == nil {
			state, known = githubReviewStates[create.Event]
		}
		if !known || create.CommitID == "" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"Unprocessable Entity"}`))
			return true
		}
		g.last++
		review := githubReviewAnswer{ID: submittedReviewIDBase + g.last, Body: create.Body, State: state, CommitID: create.CommitID, SubmittedAt: time.Now().UTC().Truncate(time.Second)}
		review.User.Login = reviewAppLogin
		if g.taken == nil {
			g.taken = map[string][]githubReviewAnswer{}
		}
		g.taken[pull] = append(g.taken[pull], review)
		answer = review
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(answer)
	return true
}
