package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// keepsReviewedHead is the head of the isolated pull request that the reviewer reviews.
const keepsReviewedHead = "beef0123456789abcdef0123456789abcdef0123"

// keepsReviewedPull is the number of that pull request in the issue's repository.
const keepsReviewedPull = 7

// TestAReviewerTheDaemonStartedPostsItsOwnReviewAndTheDaemonSendsNone has one daemon against a
// real Dispatch start the reviewer task of a plan. The architect assigns the reviewer an isolated
// pull request through the daemon's review route. The reviewer agent posts its review comment to
// GitHub from its own process with its role's review credential, the token of the review App, and
// records its report in Dispatch. The GitHub stand-in records each request with its sender, by
// the address it reached: the daemon process reaches GitHub only through the address it was given.
// The reviewer's review is on the pull request, and the daemon sent no GitHub write at all and no
// request of a review.
//
// The negative control OUTBOX_KEEPS_CONTROL=review-through-daemon sends the same review through the
// daemon's real POST /legion/v1/reviews/submit, which released plugins still use. The daemon then
// posts the review itself with the same credential, and the zero-write assertion fails on it.
func TestAReviewerTheDaemonStartedPostsItsOwnReviewAndTheDaemonSendsNone(t *testing.T) {
	r := newKeepsRig(t, "Outbox keeps a review")
	reviewerGitHub := r.github.address(t, "reviewer")
	r.github.servePull(liveRepo, keepsReviewedPull, keepsReviewedHead)
	issue := r.issue("A reviewer reviews an isolated pull request")
	r.plan(issue, dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review", Agent: "reviewer", Needs: []string{}, Merges: new(false)})
	r.boot()
	r.status(issue, "todo")
	architect := r.answerArchitect(issue)
	reviewer := r.startTask(issue, "review")

	if status, body := r.d.request(http.MethodPost, "/legion/v1/reviews/assign", api.ReviewAssignRequest{
		GrantID: sessionGrants(t, r.d, architect.session, architect.secret, issue)(), Issue: issue, Repo: liveRepo,
		PullRequest: keepsReviewedPull, Head: keepsReviewedHead,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect assigns %s#%d to the reviewer = %d %s, want 200", liveRepo, keepsReviewedPull, status, body)
	}
	lease, err := r.o.workflowTokens.Token(t.Context(), appauth.Review, "acme")
	if err != nil {
		t.Fatal(err)
	}
	const text = "The isolated change reads well."
	if keepsControl == "review-through-daemon" {
		status, body := r.d.request(http.MethodPost, "/legion/v1/reviews/submit", api.ReviewSubmitRequest{
			GrantID: sessionGrants(t, r.d, reviewer.session, reviewer.secret, issue)(), Event: "comment", Body: text,
			PullRequest: &api.ReviewPullRequest{Repo: liveRepo, Number: keepsReviewedPull},
		}, false)
		t.Logf("control review-through-daemon: the daemon's review route answered %d %s", status, body)
	} else {
		review, err := json.Marshal(map[string]string{"commit_id": keepsReviewedHead, "event": "COMMENT", "body": text})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
			reviewerGitHub+"/repos/"+liveRepo+"/pulls/"+strconv.Itoa(keepsReviewedPull)+"/reviews", bytes.NewReader(review))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+lease.Token)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		answer, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("the reviewer posts its review = %s %s, want 200", response.Status, answer)
		}
	}
	receipt, err := r.client.SubmitRunReport(t.Context(), issue, reviewer.launch.Attempt, report.Submission{
		Launch: reviewer.launch.Launch, BindingID: reviewer.launch.BindingID, Session: reviewer.session,
		Facts: report.Facts{Summary: "Reviewed " + liveRepo + "#" + strconv.Itoa(keepsReviewedPull) + ".", Verdict: "pass",
			Body: `{"review":"` + text + `"}`},
	})
	if err != nil || !receipt.ForLaunch(issue, reviewer.launch.Attempt, reviewer.launch.Launch, reviewer.session) {
		t.Fatalf("the reviewer records its report: receipt %+v, error %v", receipt, err)
	}
	testwait.Eventually(t, "Dispatch to hold the reviewer's report", func() bool {
		attempt := keepsAttempt(t, r.client, issue, reviewer.launch.Attempt)
		return attempt.Report != nil && attempt.Report.ID == receipt.ID
	})

	posted := r.github.reviewsOf(liveRepo, keepsReviewedPull)
	if len(posted) != 1 || !strings.HasPrefix(posted[0].body, text) || posted[0].token != lease.Token {
		t.Fatalf("the pull request holds the reviews %+v, want one comment %q made with the review App's token", posted, text)
	}
	time.Sleep(time.Second)
	var writes, reviews []string
	for _, request := range r.github.sentBy("daemon") {
		if request.write() {
			writes = append(writes, request.String())
		}
		if strings.Contains(request.path, "/reviews") {
			reviews = append(reviews, request.String())
		}
	}
	if len(writes) != 0 || len(reviews) != 0 {
		t.Fatalf("the daemon sent the GitHub writes %q and the review requests %q, want none: the reviewer agent posts its own review", writes, reviews)
	}
	if posted[0].sender != "reviewer" {
		t.Fatalf("the review came from %s, want the reviewer agent's own process", posted[0].sender)
	}
}

type keepsReview struct {
	sender, token, body, head string
	id                        int
}

// servePull answers the isolated pull request: open at its head, from the same repository, and
// its reviews, which each sender may list and post.
func (g *keepsGitHub) servePull(repo string, number int, head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := fmt.Sprintf("pulls/%d", number)
	g.extra = func(w http.ResponseWriter, r *http.Request, sender, owner, name, tail string) bool {
		if !strings.EqualFold(owner+"/"+name, repo) {
			return false
		}
		switch {
		case r.Method == http.MethodGet && tail == "":
			_, _ = fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main","private":true,"visibility":"private"}`, owner+"/"+name)
		case r.Method == http.MethodGet && tail == pull:
			_, _ = fmt.Fprintf(w, `{"number":%d,"id":%d,"state":"open","merged":false,"user":{"login":"someone"},`+
				`"head":{"sha":%q,"ref":"isolated","repo":{"full_name":%q,"id":11}},"base":{"sha":%q,"ref":"main","repo":{"full_name":%q,"id":11}}}`,
				number, 7000+number, head, repo, keepsHead, repo)
		case r.Method == http.MethodGet && tail == pull+"/reviews":
			g.mu.Lock()
			listed := g.listed(repo, number)
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(listed)
		case r.Method == http.MethodPost && tail == pull+"/reviews":
			var body struct {
				CommitID string `json:"commit_id"`
				Event    string `json:"event"`
				Body     string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return true
			}
			g.mu.Lock()
			token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			key := strings.ToLower(repo) + "#" + strconv.Itoa(number)
			id := 4200 + len(g.reviews[key])
			g.reviews[key] = append(g.reviews[key], map[string]any{"id": id, "user": map[string]string{"login": "legion-review[bot]"},
				"body": body.Body, "state": "COMMENTED", "commit_id": body.CommitID, "submitted_at": time.Now().UTC().Format(time.RFC3339),
				"sender": sender, "token": token})
			review := g.reviews[key][len(g.reviews[key])-1]
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(review)
		default:
			return false
		}
		return true
	}
}

func (g *keepsGitHub) listed(repo string, number int) []map[string]any {
	listed := []map[string]any{}
	for _, review := range g.reviews[strings.ToLower(repo)+"#"+strconv.Itoa(number)] {
		shown := map[string]any{}
		for name, value := range review {
			if name != "sender" && name != "token" {
				shown[name] = value
			}
		}
		listed = append(listed, shown)
	}
	return listed
}

func (g *keepsGitHub) reviewsOf(repo string, number int) []keepsReview {
	g.mu.Lock()
	defer g.mu.Unlock()
	var found []keepsReview
	for _, review := range g.reviews[strings.ToLower(repo)+"#"+strconv.Itoa(number)] {
		found = append(found, keepsReview{sender: review["sender"].(string), token: review["token"].(string),
			body: review["body"].(string), head: review["commit_id"].(string), id: review["id"].(int)})
	}
	return found
}
