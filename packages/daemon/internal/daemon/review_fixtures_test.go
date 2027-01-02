package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
)

const reviewReadApp = "legion-reviewer[bot]"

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
