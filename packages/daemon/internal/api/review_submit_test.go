package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// reviewGitHub is GitHub's REST API for acme/widgets as a review round reads and writes it: the
// open pull request #42 at headSHA that a completing implementer lists on its branch, and each pull
// request's reviews, which a submission creates (POST pulls/{number}/reviews) and a retry lists
// (GET). Each review it creates is the review App's (owedReviewApp). lose answers the next create
// 502 after GitHub took it, as a reply lost on its way back is; posted is called inside each
// create, before it answers.
type reviewGitHub struct {
	url     string
	mu      sync.Mutex
	reviews map[string][]json.RawMessage
	created []map[string]any
	lose    bool
	posted  func()
}

func newReviewGitHub(t *testing.T) *reviewGitHub {
	t.Helper()
	g := &reviewGitHub{reviews: map[string][]json.RawMessage{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/")
		number, reviews := strings.CutSuffix(strings.TrimPrefix(path, "pulls/"), "/reviews")
		reviews = reviews && strings.HasPrefix(path, "pulls/")
		switch {
		case !ok:
			http.NotFound(w, r)
		case path == "pulls":
			_, _ = fmt.Fprintf(w, `[{"number":42,"state":"open","html_url":"https://github.com/acme/widgets/pull/42","body":"Dispatch: LEGION-208",`+
				`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"updated_at":"2026-09-23T00:00:00Z"}]`,
				headSHA)
		case reviews && r.Method == http.MethodGet:
			g.mu.Lock()
			listed, err := json.Marshal(append([]json.RawMessage{}, g.reviews[number]...))
			g.mu.Unlock()
			if err != nil {
				t.Errorf("encode the listed reviews: %v", err)
			}
			_, _ = w.Write(listed)
		case reviews && r.Method == http.MethodPost:
			g.create(t, w, r, number)
		default:
			http.NotFound(w, r)
		}
	}})
	return g
}

// create is GitHub's create of a review on pull request number: it keeps the review, with the next
// id, the review App as its author and the state its event submits, and answers it, or answers 502
// where lose stands. The body it was asked with is kept with the pull request's number as "pull".
func (g *reviewGitHub) create(t *testing.T, w http.ResponseWriter, r *http.Request, number string) {
	var asked map[string]any
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		t.Errorf("decode the review create: %v", err)
	}
	state := map[string]string{"APPROVE": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}[fmt.Sprint(asked["event"])]
	g.mu.Lock()
	review, err := json.Marshal(map[string]any{"id": 4201 + len(g.created), "user": map[string]string{"login": owedReviewApp},
		"body": asked["body"], "state": state, "commit_id": asked["commit_id"], "submitted_at": time.Now().UTC().Format(time.RFC3339Nano)})
	if err != nil {
		t.Errorf("encode the review: %v", err)
	}
	asked["pull"] = number
	g.created = append(g.created, asked)
	g.reviews[number] = append(g.reviews[number], review)
	lose, posted := g.lose, g.posted
	g.lose = false
	g.mu.Unlock()
	if posted != nil {
		posted()
	}
	if lose {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = io.WriteString(w, `{"message":"Server Error"}`)
		return
	}
	_, _ = w.Write(review)
}

// creates is every review create GitHub was asked for, its body as sent.
func (g *reviewGitHub) creates() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.created...)
}

// newReviewHarness serves the daemon's routes with the workflow deciding every fact they apply, a
// completion through the workflow core's runner over the same engine, the review App named
// owedReviewApp, over reviewGitHub.
func newReviewHarness(t *testing.T) (*harness, *workflow.Engine, *reviewGitHub) {
	t.Helper()
	h := newHarness(t)
	h.handoffs = &statusRecorder{}
	github := newReviewGitHub(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, ReviewAppLogin: owedReviewApp}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.completions = workflowCompletions(h, records, engine)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Completions: h.completions, Dispatch: h.handoffs, Acceptance: engine, AcceptanceRetryWait: time.Millisecond,
		Tokens: handoffTokens{}, GitHubAPI: github.url,
	}).Handler
	return h, engine, github
}

// inReview records LEGION-208 with its open pull request #42 at headSHA, takes the implementer's
// and the tester's completions there, and answers the reviewer, which has taken its task.
func inReview(t *testing.T, h *harness) liveClaim {
	t.Helper()
	owedIssue(t, h)
	_, tester := implemented(t, h)
	return tested(t, h, tester)
}

// submitReview posts body to the review route, written as a map so a daemon without the route's
// request type is asked it too.
func submitReview(h *harness, body map[string]any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/reviews/submit", body, nil)
}

// submittedAnswer is the route's 200 answer.
type submittedAnswer struct {
	ReviewID int64  `json:"reviewId"`
	Head     string `json:"head"`
}

// submitted holds recorder to the route's 200 and answers its body.
func submitted(t *testing.T, recorder *httptest.ResponseRecorder) submittedAnswer {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the review submission = %d %s, want 200", recorder.Code, recorder.Body)
	}
	var answer submittedAnswer
	decodeInto(t, recorder, &answer)
	return answer
}

// reviewerDecision is the decision LEGION-208's reviewer row holds, nil for none.
func reviewerDecision(t *testing.T, h *harness) *record.ReviewDecision {
	t.Helper()
	row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer)
	if row == nil {
		return nil
	}
	return row.Decision
}

// The reviewer's approval through submit_review decides its round with no Legion footer in its
// body: the review App posts it at the head the record holds, and the daemon's record of the
// submission names the reviewer's claim and session, that head and the entry the claim served, so
// the round holds the approval of that head.
func TestASubmittedApprovalDecidesItsRoundWithNoFooter(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)

	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}))

	if answer.Head != headSHA || answer.ReviewID == 0 {
		t.Fatalf("the submission answered %+v, want a review id and head %s", answer, headSHA)
	}
	creates := github.creates()
	if len(creates) != 1 || creates[0]["commit_id"] != headSHA || creates[0]["event"] != "APPROVE" || creates[0]["body"] != "Ship it." {
		t.Fatalf("GitHub was asked to create %+v, want one APPROVE of %s with the body as sent", creates, headSHA)
	}
	if body := fmt.Sprint(creates[0]["body"]); strings.Contains(body, "legion:") {
		t.Fatalf("the review posted carries a footer: %q", body)
	}
	decision := reviewerDecision(t, h)
	if decision == nil || decision.State != "approved" || decision.Head != headSHA {
		t.Fatalf("the reviewer's round holds %+v, want the approval of %s", decision, headSHA)
	}
	var recorded map[string][]record.SubmittedReview
	if err := store.TransactWith(context.Background(), h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = record.NewStore().SubmittedReviewsOf(ctx, tx, []string{"LEGION-208"})
		return err
	}); err != nil {
		t.Fatalf("read the submitted reviews: %v", err)
	}
	if got := recorded["LEGION-208"]; len(got) != 1 || got[0].ReviewID != answer.ReviewID || got[0].Claim != reviewer.token ||
		got[0].Session != reviewer.session || got[0].Head != headSHA || got[0].Entry != roleEntry(t, h, "LEGION-208", claim.RoleReviewer) {
		t.Fatalf("the daemon recorded %+v, want review %d of the reviewer's claim %s and session %s at %s and its entry", got, answer.ReviewID,
			reviewer.token, reviewer.session, headSHA)
	}
}

// The reviewer's request for changes through submit_review ends its round at once, as the
// reviewer's own deciding review does: the issue goes back to implementing.
func TestASubmittedRequestForChangesEndsItsRound(t *testing.T) {
	h, _, _ := newReviewHarness(t)
	reviewer := inReview(t, h)

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes", "body": "The empty list is not covered.",
		"comments": []map[string]any{{"path": "src/main.go", "line": 7, "side": "RIGHT", "body": "Cover the empty list here."}}}))

	assertIssuePhase(t, h, phase.Implementing)
}

// A review the review App submitted whose Legion footer names the reviewer's session, its head
// and its entry, with no record of the daemon's beside it, is nobody's: it decides no round,
// whatever its footer says.
func TestAFooterWithNoRecordDecidesNothing(t *testing.T) {
	h, engine := newOwedHarness(t)
	reviewer := inReview(t, h)
	footer := fmt.Sprintf(`<!-- legion: {"session":%q,"phase":"review","head":%q,"entry":"%d"} -->`,
		reviewer.session, headSHA, roleEntry(t, h, "LEGION-208", claim.RoleReviewer))

	applyEntryFact(t, h, engine, "review-with-a-footer", intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 77, SubmittedAt: time.Now(),
		State: "changes_requested", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, Body: "The empty list is not covered.\n\n" + footer})

	assertIssuePhase(t, h, phase.Reviewing)
	if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
		t.Fatalf("the round holds %+v, want no decision from a review the daemon has no record of", decision)
	}
}

// A retry of a submission whose reply was lost posts no second review: once on the daemon's way
// back (the daemon recorded the review, and answers the retry from that record), and once on
// GitHub's (GitHub took the review and its answer never came, and the retry finds it among #42's
// reviews). Each retry answers the one review, and the round holds it.
func TestARetryOfASubmissionPostsOnce(t *testing.T) {
	t.Run("the daemon's reply lost", func(t *testing.T) {
		h, _, github := newReviewHarness(t)
		reviewer := inReview(t, h)
		request := map[string]any{"event": "request_changes", "body": "Rename the widget."}

		request["grantId"] = reviewer.grant(t)
		first := submitted(t, submitReview(h, request))
		request["grantId"] = reviewer.grant(t)
		again := submitted(t, submitReview(h, request))

		if creates := github.creates(); len(creates) != 1 {
			t.Fatalf("GitHub was asked for %d reviews, want 1", len(creates))
		}
		if again != first {
			t.Fatalf("the retry answered %+v, want the first answer %+v", again, first)
		}
	})
	t.Run("GitHub's reply lost", func(t *testing.T) {
		h, _, github := newReviewHarness(t)
		reviewer := inReview(t, h)
		github.lose = true
		request := map[string]any{"event": "request_changes", "body": "Rename the widget."}

		request["grantId"] = reviewer.grant(t)
		refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
		assertIssuePhase(t, h, phase.Reviewing)
		request["grantId"] = reviewer.grant(t)
		again := submitted(t, submitReview(h, request))

		if creates := github.creates(); len(creates) != 1 {
			t.Fatalf("GitHub was asked for %d reviews, want 1", len(creates))
		}
		if again.ReviewID != 4201 || again.Head != headSHA {
			t.Fatalf("the retry answered %+v, want the review GitHub took, 4201 at %s", again, headSHA)
		}
		assertIssuePhase(t, h, phase.Implementing)
	})
}

// A review submitted at the head the record held, whose pull request moved to another head before
// the review was judged, decides nothing: the review read code the pull request has left.
func TestAReviewSubmittedAtAHeadThePullRequestLeftDecidesNothing(t *testing.T) {
	h, engine, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	github.posted = func() {
		result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "test", "pushed", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42,
			Branch: "legion/LEGION-208", Base: "main", HeadSHA: pushedSHA, Before: headSHA, Sender: "legion-implementer[bot]"}, engine)
		if err != nil || result.Refusal != nil {
			t.Errorf("apply the push to %s = %+v, %v", pushedSHA, result.Refusal, err)
		}
	}

	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}))

	if answer.Head != headSHA {
		t.Fatalf("the submission answered head %s, want %s, the head the record held when it posted", answer.Head, headSHA)
	}
	if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
		t.Fatalf("the round holds %+v, want no decision from a review of a head the pull request left", decision)
	}
	assertIssuePhase(t, h, phase.Reviewing)
}

// assignedSideHead is the head a review assignment records for acme/widgets#77, a side pull
// request no record of an issue names.
const assignedSideHead = "7777777777777777777777777777777777777777"

// A review assignment of the issue (#9389's assign_review) records a side pull request for its
// reviewer, and the reviewer reviews it through submit_review naming it: the daemon posts the
// review on that pull request at the assigned head, its repository matched without case. A pull
// request the assignment does not record, nor the task's own nor a link of the issue, is refused
// REVIEW_PULL_REQUEST_NOT_ASSIGNED and nothing is posted. Its control is assignedReview answering
// no assignment, under which the assigned pull request is refused too.
func TestASubmittedReviewOfTheAssignedSidePullRequestIsPostedAtTheAssignedHead(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		var generation, treeGeneration int64
		if err := tx.QueryRow(ctx, `select i.generation, r.tree_generation from issues i join issues r on r.key = i.tree where i.key = 'LEGION-208'`).
			Scan(&generation, &treeGeneration); err != nil {
			return err
		}
		return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: "LEGION-208", Generation: uint64(generation),
			TreeGeneration: uint64(treeGeneration), OwnPullRequest: 42, Repo: "acme/widgets", Number: 77, Head: assignedSideHead,
			AssignedBy: "legion-legion-legion-208-architect", AssignedAt: time.Now().UTC()})
	})

	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "The side change reads well.",
		"pullRequest": map[string]any{"repo": "ACME/widgets", "number": 77}}))
	if answer.Head != assignedSideHead || answer.ReviewID == 0 {
		t.Fatalf("the submission answered %+v, want a review id and the assigned head %s", answer, assignedSideHead)
	}
	creates := github.creates()
	if len(creates) != 1 || creates[0]["pull"] != "77" || creates[0]["commit_id"] != assignedSideHead {
		t.Fatalf("GitHub was asked to create %+v, want one review of #77 at %s", creates, assignedSideHead)
	}

	refused := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "Another side change.",
		"pullRequest": map[string]any{"repo": "acme/widgets", "number": 78}})
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "REVIEW_PULL_REQUEST_NOT_ASSIGNED") {
		t.Fatalf("the review of #78 = %d %s, want 409 REVIEW_PULL_REQUEST_NOT_ASSIGNED", refused.Code, refused.Body)
	}
	if creates := github.creates(); len(creates) != 1 {
		t.Fatalf("GitHub was asked for %d reviews, want the one of #77: a refused review posts nothing", len(creates))
	}
}
