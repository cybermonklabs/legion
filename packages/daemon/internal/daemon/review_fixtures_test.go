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

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const reviewReadApp = "legion-reviewer[bot]"

func listedReview(id int64, login, state, commit, submitted string) string {
	when := ""
	if submitted != "" {
		when = fmt.Sprintf(`,"submitted_at":%q`, submitted)
	}
	return fmt.Sprintf(`{"id":%d,"user":{"login":%q},"body":%q,"state":%q,"commit_id":%q%s}`, id, login, fmt.Sprintf("review %d", id), state, commit, when)
}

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

func submittedFor(by claim.Token, head string, entry int64) *record.SubmittedReview {
	return &record.SubmittedReview{Claim: by, Head: head, Entry: entry}
}

func (d *daemon) submitReview(req api.ReviewSubmitRequest) api.ReviewSubmitResponse {
	d.t.Helper()
	status, answer := d.request(http.MethodPost, "/legion/v1/reviews/submit", req, false)
	var submitted api.ReviewSubmitResponse
	if status != http.StatusOK || json.Unmarshal(answer, &submitted) != nil || submitted.ReviewID == 0 {
		d.t.Fatalf("submit_review %s = %d %s, want 200 with GitHub's review id", req.Event, status, answer)
	}
	return submitted
}

type githubReviews struct {
	mu    sync.Mutex
	last  int64
	taken map[string][]githubReviewAnswer
}

const submittedReviewIDBase = 1 << 40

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

var githubReviewStates = map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}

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

const (
	reviewAppLogin   = "legion-review[bot]"
	implementerLogin = "legion-implementer[bot]"
)
