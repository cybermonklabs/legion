package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// reviewGitHub is GitHub's REST API for acme/widgets as a review round reads and writes it: the
// open pull request #42 at headSHA that a completing implementer lists on its branch, and each pull
// request's reviews, which a submission creates (POST pulls/{number}/reviews) and a retry lists
// (GET). Each review it creates is the review App's (owedReviewApp). lose answers the next create
// 502 after GitHub took it, as a reply lost on its way back is; posted is called inside each
// create, before it answers.
type reviewGitHub struct {
	url      string
	mu       sync.Mutex
	reviews  map[string][]json.RawMessage
	comments map[int64][]ReviewComment
	created  []map[string]any
	lose     bool
	reject   int
	attempts int
	requests int
	listFail bool
	at       time.Time
	posted   func()
}

func newReviewGitHub(t *testing.T) *reviewGitHub {
	t.Helper()
	g := &reviewGitHub{reviews: map[string][]json.RawMessage{}, comments: map[int64][]ReviewComment{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.requests++
		g.mu.Unlock()
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets/")
		if !ok {
			path, ok = strings.CutPrefix(r.URL.Path, "/repos/"+sideReviewRepo+"/")
		}
		number, reviews := strings.CutSuffix(strings.TrimPrefix(path, "pulls/"), "/reviews")
		reviews = reviews && strings.HasPrefix(path, "pulls/")
		switch {
		case !ok:
			http.NotFound(w, r)
		case path == "pulls":
			_, _ = fmt.Fprintf(w, `[{"number":42,"state":"open","html_url":"https://github.com/acme/widgets/pull/42","body":"Dispatch: LEGION-208",`+
				`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":"acme/widgets"}},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"updated_at":"2026-09-23T00:00:00Z"}]`,
				headSHA)
		case len(strings.Split(path, "/")) == 5 && strings.HasSuffix(path, "/comments"):
			var id int64
			parts := strings.Split(path, "/")
			if _, err := fmt.Sscan(parts[3], &id); err != nil {
				t.Errorf("read the review id: %v", err)
			}
			g.mu.Lock()
			comments := append([]ReviewComment{}, g.comments[id]...)
			g.mu.Unlock()
			_ = json.NewEncoder(w).Encode(comments)
		case reviews && r.Method == http.MethodGet:
			g.mu.Lock()
			if g.listFail {
				g.mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"message":"reviews unavailable"}`)
				return
			}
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
	g.attempts++
	if status := g.reject; status != 0 {
		g.reject = 0
		g.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"message":"review create failed"}`)
		return
	}
	id := int64(4201 + len(g.created))
	var comments []ReviewComment
	if encoded, err := json.Marshal(asked["comments"]); err != nil {
		t.Errorf("encode the created inline findings: %v", err)
	} else if err := json.Unmarshal(encoded, &comments); err != nil {
		t.Errorf("read the created inline findings: %v", err)
	}
	for at := range comments {
		if comments[at].Side == "" {
			comments[at].Side = "RIGHT"
		}
	}
	g.comments[id] = comments
	at := g.at
	if at.IsZero() {
		at = time.Now().UTC().Truncate(time.Second)
	}
	review, err := json.Marshal(map[string]any{"id": id, "user": map[string]string{"login": owedReviewApp},
		"body": asked["body"], "state": state, "commit_id": asked["commit_id"], "submitted_at": at.Format(time.RFC3339)})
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

func (g *reviewGitHub) calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

// reviewTokens supplies the identity carried by a real review App lease.
type reviewTokens struct{ handoffTokens }

func (t reviewTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.handoffTokens.Token(ctx, role, owner)
	lease.Identity.Name = owedReviewApp
	return lease, err
}

func newReviewHarness(t *testing.T, clock ...func() time.Time) (*harness, *workflow.Engine, *reviewGitHub) {
	t.Helper()
	return reviewHarness(t, false, clock...)
}

func reviewHarness(t *testing.T, commentReviews bool, clock ...func() time.Time) (*harness, *workflow.Engine, *reviewGitHub) {
	t.Helper()
	h := newHarness(t)
	h.handoffs = &statusRecorder{}
	github := newReviewGitHub(t)
	var now func() time.Time
	if len(clock) > 0 {
		now = clock[0]
	}
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: owedReviewApp, CommentReviews: commentReviews}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.completions = workflowCompletions(h, records, engine)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Completions: h.completions, Dispatch: h.handoffs, Acceptance: engine, AcceptanceRetryWait: time.Millisecond,
		Tokens: reviewTokens{}, GitHubAPI: github.url, CommentReviews: commentReviews,
		Now: now,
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

func TestCommentModeRefusesAGitHubApprovalWithoutCallingGitHub(t *testing.T) {
	h, _, github := reviewHarness(t, true)
	reviewer := inReview(t, h)
	before := github.calls()
	if before == 0 {
		t.Fatal("the implementer did not read its pull request from the GitHub test server")
	}
	answer := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."})
	if got := github.calls() - before; got != 0 {
		t.Errorf("comment mode approval made %d GitHub calls; want zero", got)
	}
	refused(t, answer, http.StatusForbidden, "REVIEW_APPROVAL_FORBIDDEN")

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "The empty list is covered."}))
	if creates := github.creates(); len(creates) != 1 || creates[0]["event"] != "COMMENT" {
		t.Fatalf("GitHub create requests = %+v; want one COMMENT", creates)
	}
}

func TestAnInvalidGitHubReviewEventIsRefusedWithoutCallingGitHub(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	before := github.calls()
	refused(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "dismiss", "body": "Review the widget."}),
		http.StatusBadRequest, "REVIEW_EVENT_INVALID")
	if got := github.calls() - before; got != 0 {
		t.Fatalf("invalid review event made %d GitHub calls; want zero", got)
	}
}

func TestASubmittedApprovalRecordsAReceiptWithoutDecidingItsRound(t *testing.T) {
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
	assertIssuePhase(t, h, phase.Reviewing)
	if decision := reviewerDecision(t, h); decision != nil {
		t.Fatalf("posting the review set the round's decision to %+v, want no decision before completion", decision)
	}

	completion(t, h.complete(HandoffCompleteRequest{
		GrantID: reviewer.grant(t), Summary: "Approved after review.", Verdict: "approve", Commit: headSHA,
		Report: reviewer.report("review", 1),
	}))
	if decision := reviewerDecision(t, h); decision == nil || decision.State != "approved" || decision.Head != headSHA {
		t.Fatalf("completion left the reviewer's decision at %+v, want approved at %s", decision, headSHA)
	}
}

// reviewerRerunAtTheMerge records LEGION-208 at its merge with #42 approved at headSHA, moves #42 to
// pushedSHA with new work, which makes the tester's and the reviewer's steps run again in place, and
// passes the tester's rerun (oweReviewerRerunAfterHeadMove). It answers the reviewer's queued rerun
// start with its outbox row, and the reviewer's claim, launched and ready with no task.
func reviewerRerunAtTheMerge(t *testing.T, h *harness, engine *workflow.Engine) (int64, record.SuperviseRequest, liveClaim) {
	t.Helper()
	const key = "LEGION-208"
	seedIssueAt(t, h, key, phase.Merging)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
			Number: 42, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: headSHA, Approval: &record.Approval{Yes: true, Head: headSHA}})
	})
	oweReviewerRerunAfterHeadMove(t, h, engine, key)
	row, start := queuedStart(t, h, key, claim.RoleReviewer)
	if start.Phase != phase.Reviewing || start.Entry == 0 {
		t.Fatalf("a stale head queued %+v, want a reviewing entry while the task stays at its merge", start)
	}
	return row, start, untaskedClaim(t, h, key, claim.RoleReviewer)
}

func TestASubmittedReviewKeepsTheEntryOfAnUnconfirmedRerunAtTheMerge(t *testing.T) {
	const key = "LEGION-208"
	h, engine, _ := newReviewHarness(t)
	row, start, reviewer := reviewerRerunAtTheMerge(t, h, engine)
	deliverPhaseTask(t, h, reviewer.token, fmt.Sprintf("outbox:%d", row), start.Task, start.Phase, start.Entry, start.Generation)
	c := h.stored(reviewer.token)
	if p := c.Pending; c.ServingGeneration != 0 || p == nil || p.Entry != start.Entry || !p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
		t.Fatalf("claim serves generation %d with delivery %+v, want only the unconfirmed rerun entry %d", c.ServingGeneration, p, start.Entry)
	}

	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "I reviewed the rerun."}))
	if answer.Head != pushedSHA {
		t.Fatalf("the submission answered %+v, want the head the rerun reviewed, %s", answer, pushedSHA)
	}

	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		recorded, err := records.SubmittedReviewsOf(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		reviews := recorded[key]
		if len(reviews) != 1 || reviews[0].ReviewID != answer.ReviewID || reviews[0].Claim != reviewer.token ||
			reviews[0].Entry != start.Entry || reviews[0].Head != pushedSHA {
			return fmt.Errorf("submitted reviews = %+v, want review %d from %s at rerun entry %d and head %s",
				reviews, answer.ReviewID, reviewer.token, start.Entry, pushedSHA)
		}
		return nil
	})
}

func TestASubmittedReviewOfARerunItsClaimServesNoEntryOfIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name    string
		deliver bool
		offset  int64
	}{
		{name: "no delivery"},
		{name: "a delivery of another entry", deliver: true, offset: 1},
		{name: "control: the rerun's own delivery", deliver: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			h, engine, github := newReviewHarness(t)
			row, start, reviewer := reviewerRerunAtTheMerge(t, h, engine)
			if tc.deliver {
				deliverPhaseTask(t, h, reviewer.token, fmt.Sprintf("outbox:%d", row), start.Task, start.Phase, start.Entry+tc.offset, start.Generation)
			}
			posts := tc.deliver && tc.offset == 0
			want := 0
			if posts {
				want = 1
			}

			response := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "I reviewed the rerun."})

			var failure Failure
			if posts {
				submitted(t, response)
			} else if response.Code != http.StatusConflict || json.Unmarshal(response.Body.Bytes(), &failure) != nil ||
				failure.Code != "REVIEW_RERUN_ENTRY_NOT_SERVED" || failure.Error == "" {
				t.Errorf("the submission = %d %s, want 409 REVIEW_RERUN_ENTRY_NOT_SERVED: the claim serves no entry of the rerun %d",
					response.Code, response.Body, start.Entry)
			}
			if creates := github.creates(); len(creates) != want {
				t.Errorf("GitHub was asked to create %+v, want %d reviews", creates, want)
			}
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				recorded, err := records.SubmittedReviewsOf(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				pr, err := records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 42)
				if err != nil {
					return err
				}
				if reviews := recorded[key]; len(reviews) != want {
					t.Errorf("the record holds the submissions %+v, want %d", reviews, want)
				}
				if pr == nil {
					t.Error("pull request #42 is missing after the submission")
				} else if pr.Approval != nil && pr.Approval.Yes && pr.Approval.Head == pushedSHA {
					t.Errorf("the GitHub submission set #42's approval at %s; only the rerun's completion can do that", pushedSHA)
				}
				return nil
			})
		})
	}
}

func TestALegacyRequestForChangesPostsFindingsWithoutDecidingItsRound(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)

	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes", "body": "The empty list is not covered.",
		"comments": []map[string]any{{"path": "src/main.go", "line": 7, "side": "RIGHT", "body": "Cover the empty list here."}}}))

	creates := github.creates()
	if len(creates) != 1 || creates[0]["event"] != "COMMENT" || creates[0]["body"] != "The empty list is not covered." {
		t.Fatalf("GitHub was asked to create %+v, want one COMMENT with the findings", creates)
	}
	want := []ReviewComment{{Path: "src/main.go", Line: 7, Side: "RIGHT", Body: "Cover the empty list here."}}
	if got := github.comments[answer.ReviewID]; !reflect.DeepEqual(got, want) {
		t.Fatalf("GitHub received inline findings %+v, want %+v", got, want)
	}
	assertIssuePhase(t, h, phase.Reviewing)
	if decision := reviewerDecision(t, h); decision != nil {
		t.Fatalf("posting findings set the round's decision to %+v, want no decision before completion", decision)
	}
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

// The pre-create list and receipt cover lost replies from both the daemon and GitHub.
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
	for _, name := range []string{"GitHub's reply lost", "GitHub's reply lost before the event changed"} {
		t.Run(name, func(t *testing.T) {
			h, _, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			github.lose = true
			request := map[string]any{"event": "request_changes", "body": "Rename the widget.", "grantId": reviewer.grant(t)}

			refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
			assertIssuePhase(t, h, phase.Reviewing)
			if name == "GitHub's reply lost before the event changed" {
				first := github.reviews["42"][0]
				github.reviews["42"][0] = json.RawMessage(strings.Replace(string(first), `"COMMENTED"`, `"CHANGES_REQUESTED"`, 1))
			}
			request["grantId"] = reviewer.grant(t)
			again := submitted(t, submitReview(h, request))

			if creates := github.creates(); len(creates) != 1 {
				t.Fatalf("GitHub was asked for %d reviews, want 1", len(creates))
			}
			if again.ReviewID != 4201 || again.Head != headSHA {
				t.Fatalf("the retry answered %+v, want the review GitHub took, 4201 at %s", again, headSHA)
			}
			assertIssuePhase(t, h, phase.Reviewing)
			if decision := reviewerDecision(t, h); decision != nil {
				t.Fatalf("retrying a posting set the round's decision to %+v", decision)
			}
		})
	}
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

func recordWrite(t *testing.T, pool *store.Pool, fn func(ctx context.Context, tx pgx.Tx, records record.Store) error) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, records)
	}); err != nil {
		t.Fatalf("write the record: %v", err)
	}
}

const (
	sideReviewRepo = "sjawhar/legion"
	sideReviewHead = "7777777777777777777777777777777777777777"
)

func recordSideReviewLinks(t *testing.T, h *harness) {
	t.Helper()
	const issue = "LEGION-208"
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, issue, []record.PullRequestLink{
			{Repo: sideReviewRepo, Number: 77}, {Repo: sideReviewRepo, Number: 78},
		}); err != nil {
			return err
		}
		for i, branch := range []string{claim.IssueBranch(issue), "fix/person"} {
			if err := records.PutPullRequest(ctx, tx, record.PullRequest{
				Issue: issue, Repo: sideReviewRepo, Number: 77 + i, State: record.PullRequestOpen,
				Branch: branch, Base: "main", HeadSHA: sideReviewHead, Failing: []string{},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestASubmittedReviewPostsOnlyToTheLinkedPullRequestNamedByTheRun(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	recordSideReviewLinks(t, h)
	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "The side change reads well.",
		"pullRequest": map[string]any{"repo": strings.ToUpper(sideReviewRepo), "number": 77}}))
	if answer.Head != sideReviewHead || answer.ReviewID == 0 {
		t.Fatalf("the submission answered %+v, want a review id and head %s", answer, sideReviewHead)
	}
	creates := github.creates()
	if len(creates) != 1 || creates[0]["pull"] != "77" || creates[0]["commit_id"] != sideReviewHead {
		t.Fatalf("GitHub was asked to create %+v, want one review of #77 at %s", creates, sideReviewHead)
	}
	refused := submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "Another side change.",
		"pullRequest": map[string]any{"repo": sideReviewRepo, "number": 78}})
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "REVIEW_PULL_REQUEST_NOT_ASSIGNED") {
		t.Fatalf("the review of #78 = %d %s, want 409 REVIEW_PULL_REQUEST_NOT_ASSIGNED", refused.Code, refused.Body)
	}
	if creates := github.creates(); len(creates) != 1 {
		t.Fatalf("GitHub was asked for %d reviews, want the one of #77: a refused review posts nothing", len(creates))
	}
}

// A fresh request posts its own review even when GitHub already holds a review with the same
// words. Neither an account's review nor another review-App session's unrecorded review proves a
// lost create by this request. Each case used to adopt review 4100 without posting anything.
func TestAReviewSubmissionNeverAdoptsAPreexistingReview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		author string
		head   string
		inline []ReviewComment
	}{
		{name: "a person's review", author: "a-maintainer", head: headSHA},
		{name: "an unrecorded review-App review", author: owedReviewApp, head: headSHA},
		{name: "another head", author: owedReviewApp, head: pushedSHA},
		{name: "different inline findings", author: owedReviewApp, head: headSHA,
			inline: []ReviewComment{{Path: "main.go", Line: 8, Side: "RIGHT", Body: "A different finding."}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			existing, err := json.Marshal(map[string]any{"id": 4100, "user": map[string]string{"login": tc.author},
				"body": "Please cover this.", "state": "COMMENTED", "commit_id": tc.head,
				"submitted_at": time.Now().UTC().Format(time.RFC3339)})
			if err != nil {
				t.Fatal(err)
			}
			github.reviews["42"] = []json.RawMessage{existing}
			github.comments[4100] = tc.inline
			answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "Please cover this.",
				"comments": []ReviewComment{{Path: "main.go", Line: 7, Side: "RIGHT", Body: "Cover the empty list."}}}))
			if creates := github.creates(); len(creates) != 1 || answer.ReviewID != 4201 {
				t.Fatalf("submission = %+v, creates = %+v; want this request's new review 4201, not preexisting review 4100", answer, creates)
			}
		})
	}
}

// A lost create may be recovered only once and only with the same inline findings. A second
// indistinguishable new review is not evidence for either candidate's owner.
func TestALostReviewCreateRefusesAmbiguousRecovery(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		t.Run(fmt.Sprint("two candidates=", duplicate), func(t *testing.T) {
			h, _, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			request := map[string]any{"event": "comment", "body": "Please cover this.",
				"comments": []ReviewComment{{Path: "main.go", Line: 7, Side: "RIGHT", Body: "Cover the empty list."}}}
			github.lose = true
			request["grantId"] = reviewer.grant(t)
			refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
			if duplicate {
				var other map[string]any
				if err := json.Unmarshal(github.reviews["42"][0], &other); err != nil {
					t.Fatal(err)
				}
				other["id"] = 4202
				encoded, err := json.Marshal(other)
				if err != nil {
					t.Fatal(err)
				}
				github.reviews["42"] = append(github.reviews["42"], encoded)
				github.comments[4202] = append([]ReviewComment(nil), github.comments[4201]...)
			} else {
				github.comments[4201][0].Line = 8
			}
			request["grantId"] = reviewer.grant(t)
			message := refused(t, submitReview(h, request), http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS")
			if !strings.Contains(message, "may already be posted") {
				t.Fatalf("ambiguous recovery = %q, want it to state that the review may already be posted", message)
			}
			if creates := github.creates(); len(creates) != 1 {
				t.Fatalf("ambiguous retry created %d reviews, want the first create alone", len(creates))
			}
		})
	}
}

func TestALostReviewCreateRecoversItsExactInlineFindings(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	request := map[string]any{"event": "comment", "body": "Please cover this.",
		"comments": []ReviewComment{{Path: "main.go", Line: 7, Body: "Cover the empty list."}}}
	github.lose = true
	request["grantId"] = reviewer.grant(t)
	refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
	request["grantId"] = reviewer.grant(t)
	answer := submitted(t, submitReview(h, request))
	if creates := github.creates(); len(creates) != 1 || answer.ReviewID != 4201 {
		t.Fatalf("retry = %+v, creates = %+v; want the exact lost review 4201, posted once", answer, creates)
	}
}

func TestAReviewSubmissionHoldsTheHeadTheReviewerRead(t *testing.T) {
	for _, head := range []string{"", headSHA, pushedSHA} {
		t.Run("read "+head, func(t *testing.T) {
			h, _, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}
			if head != "" {
				request["head"] = head
			}
			response := submitReview(h, request)
			if head != pushedSHA {
				submitted(t, response)
				return
			}
			message := refused(t, response, http.StatusConflict, "REVIEW_HEAD_MOVED")
			if !strings.Contains(message, pushedSHA) || !strings.Contains(message, headSHA) {
				t.Fatalf("moved-head refusal = %q, want both the read and recorded head", message)
			}
			if creates := github.creates(); len(creates) != 0 {
				t.Fatalf("a review of an old head posted %+v", creates)
			}
			var count int
			if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from submitted_reviews`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("a refused review recorded %d submissions, want none", count)
			}
		})
	}
}

// The lost create remains recoverable when a different account or a different head contributes
// otherwise identical words after the first list. Neither review may be adopted or make the
// request appear ambiguous.
func TestALostReviewCreateExcludesAnotherAuthorOrHead(t *testing.T) {
	for _, field := range []string{"author", "head", "another claim"} {
		t.Run(field, func(t *testing.T) {
			h, _, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			request := map[string]any{"event": "comment", "body": "A review."}
			github.lose = true
			request["grantId"] = reviewer.grant(t)
			refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
			var stranger map[string]any
			if err := json.Unmarshal(github.reviews["42"][0], &stranger); err != nil {
				t.Fatal(err)
			}
			stranger["id"] = 4202
			switch field {
			case "author":
				stranger["user"] = map[string]string{"login": "a-maintainer"}
			case "head":
				stranger["commit_id"] = pushedSHA
			case "another claim":
				recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
					return records.PutSubmittedReview(ctx, tx, record.SubmittedReview{
						Request: strings.Repeat("e", 64), Issue: "LEGION-208", Repo: "acme/widgets", Number: 42,
						Head: headSHA, Event: record.ReviewComment, Claim: "another-review-claim", Session: "another-review-session",
						ReviewID: 4202, SubmittedAt: time.Now().UTC(), RecordedAt: time.Now().UTC(),
					})
				})
			}
			encoded, err := json.Marshal(stranger)
			if err != nil {
				t.Fatal(err)
			}
			github.reviews["42"] = append(github.reviews["42"], encoded)
			request["grantId"] = reviewer.grant(t)
			answer := submitted(t, submitReview(h, request))
			if creates := github.creates(); len(creates) != 1 || answer.ReviewID != 4201 {
				t.Fatalf("retry = %+v, creates = %+v; want this request's one review 4201, not 4202", answer, creates)
			}
		})
	}
}

func TestASideReviewReceiptDoesNotDecideTheRound(t *testing.T) {
	h, engine, _ := newReviewHarness(t)
	reviewer := inReview(t, h)
	recordSideReviewLinks(t, h)
	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "The side change reads well.",
		"head": sideReviewHead, "pullRequest": map[string]any{"repo": sideReviewRepo, "number": 77}}))
	var recorded record.SubmittedReview
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		owned, err := records.SubmittedReviewOf(ctx, tx, sideReviewRepo, answer.ReviewID)
		if err != nil {
			return err
		}
		if owned == nil {
			t.Fatal("the route posted no submission record")
		}
		recorded = *owned
		return nil
	})
	review := intake.PullRequestReview{Repo: sideReviewRepo, Number: 77, ID: answer.ReviewID, SubmittedAt: recorded.SubmittedAt,
		State: "approved", CommitID: sideReviewHead, HeadSHA: sideReviewHead, Author: owedReviewApp, Body: "The side change reads well."}
	now := time.Now().UTC()
	stream := intake.StreamPoint{Created: now.Add(-time.Hour), Seq: 10}
	ctx := intake.WithStreamPositionForTests(t.Context(), testProject, stream, now)
<<<<<<< HEAD
	if _, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "side-review-submitted", review, engine); err != nil {
||||||| merged common ancestors
	if _, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "side-review-before-recording", review, engine); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from kept_pull_request_facts where number = 77`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("kept side reviews = %d, %v; want one before its pull request is recorded", kept, err)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 77}})
	})
	opened := intake.PullRequestLinkReadDone{Issue: "LEGION-208", Repo: "acme/widgets", Number: 77, State: record.PullRequestOpen,
		HeadSHA: assignedSideHead, Branch: "fix/side", Base: "main", HeadRepo: "acme/widgets", BaseRepo: "acme/widgets",
		StreamAt: intake.StreamPoint{Created: stream.Created, Seq: 11}}
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "test", "record-side-pull-request", opened, engine); err != nil {
=======
	if _, err := intake.ApplyFact(ctx, h.store.Pool(), "github", "side-review-before-recording", review, engine); err != nil {
		t.Fatal(err)
	}
	var kept int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from kept_pull_request_facts where number = 77`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("kept side reviews = %d, %v; want one before its pull request is recorded", kept, err)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 77}})
	})
	opened := intake.PullRequestLinkReadDone{Issue: "LEGION-208", PullRequestObservation: intake.PullRequestObservation{
		Repo: "acme/widgets", Number: 77, State: record.PullRequestOpen, HeadSHA: assignedSideHead, Branch: "fix/side", Base: "main",
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", StreamAt: intake.StreamPoint{Created: stream.Created, Seq: 11}}}
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "test", "record-side-pull-request", opened, engine); err != nil {
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
		t.Fatal(err)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		pr, err := records.PullRequestRowByNumber(ctx, tx, sideReviewRepo, 77)
		if err != nil {
			return err
		}
		if pr == nil || pr.ReviewDecision != nil || pr.ReviewSeen.ID != 0 {
			t.Fatalf("the side pull request after submission = %+v; want no decision from its GitHub review", pr)
		}
		return nil
	})
	assertSubmittedWebhookDoesNothing(t, h, engine, review)
}

func assertSubmittedWebhookDoesNothing(t *testing.T, h *harness, engine *workflow.Engine, review intake.PullRequestReview) {
	t.Helper()
	var before, after int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer)
	var prior *record.PullRequest
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		var err error
		prior, err = records.PullRequestRowByNumber(ctx, tx, review.Repo, review.Number)
		return err
	})
	review.Body = "A duplicate webhook must not replace the recorded decision."
	if _, err := intake.ApplyFact(t.Context(), h.store.Pool(), "github", fmt.Sprintf("duplicate-submitted-review-%d", review.ID), review, engine); err != nil {
		t.Fatal(err)
	}
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("duplicate webhook queued %d rows, want no new row", after-before)
	}
	got := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer)
	if !reflect.DeepEqual(got.Decision, row.Decision) || got.ReviewedHead != row.ReviewedHead {
		t.Fatalf("duplicate webhook changed the reviewer from %+v to %+v", row, got)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		current, err := records.PullRequestRowByNumber(ctx, tx, review.Repo, review.Number)
		if err != nil {
			return err
		}
		if current == nil || prior == nil || !reflect.DeepEqual(current.ReviewDecision, prior.ReviewDecision) || current.ReviewSeen != prior.ReviewSeen {
			t.Fatalf("duplicate webhook changed the pull request's review from %+v to %+v", prior, current)
		}
		return nil
	})
}

func TestASubmittedReviewsDuplicateWebhookDoesNothing(t *testing.T) {
	h, engine, _ := newReviewHarness(t)
	reviewer := inReview(t, h)
	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}))
	var recorded *record.SubmittedReview
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		var err error
		recorded, err = records.SubmittedReviewOf(ctx, tx, "acme/widgets", answer.ReviewID)
		return err
	})
	if recorded == nil {
		t.Fatal("no submitted review was recorded")
	}
	assertSubmittedWebhookDoesNothing(t, h, engine, intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: answer.ReviewID,
		SubmittedAt: recorded.SubmittedAt, State: "approved", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, Body: "Ship it."})
}

func TestAReviewRetryAfterADefiniteRefusalPostsAgain(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	request := map[string]any{"event": "comment", "body": "A review.", "grantId": reviewer.grant(t)}
	github.reject = http.StatusUnprocessableEntity
	refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
	request["grantId"] = reviewer.grant(t)
	submitted(t, submitReview(h, request))
	if github.attempts != 2 || len(github.creates()) != 1 {
		t.Fatalf("definite refusal: %d attempts, %d created; want two attempts and one review", github.attempts, len(github.creates()))
	}
}

func TestAnUnknownReviewCreateWaitsBeforePostingAgain(t *testing.T) {
	now := time.Now().UTC()
	h, _, github := newReviewHarness(t, func() time.Time { return now })
	reviewer := inReview(t, h)
	request := map[string]any{"event": "comment", "body": "A review.", "grantId": reviewer.grant(t)}
	github.reject = http.StatusBadGateway
	refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
	now = now.Add(119 * time.Second)
	request["grantId"] = reviewer.grant(t)
	message := refused(t, submitReview(h, request), http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS")
	if github.attempts != 1 || !strings.Contains(message, "same review") {
		t.Fatalf("unknown write retried before its bound: attempts=%d, refusal=%q", github.attempts, message)
	}
	now = now.Add(time.Second)
	request["grantId"] = reviewer.grant(t)
	submitted(t, submitReview(h, request))
	if github.attempts != 2 || len(github.creates()) != 1 {
		t.Fatalf("past the retry policy bound: %d attempts, %d created; want two attempts and one review", github.attempts, len(github.creates()))
	}
}

func TestAReviewVisiblePastTheRetryBoundIsRecoveredBeforePosting(t *testing.T) {
	now := time.Now().UTC()
	h, _, github := newReviewHarness(t, func() time.Time { return now })
	reviewer := inReview(t, h)
	request := map[string]any{"event": "comment", "body": "A review.", "grantId": reviewer.grant(t)}
	github.lose = true
	refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
	listed := github.reviews["42"]
	github.reviews["42"] = nil
	request["grantId"] = reviewer.grant(t)
	refused(t, submitReview(h, request), http.StatusConflict, "REVIEW_SUBMISSION_AMBIGUOUS")
	now = now.Add(2 * time.Minute)
	github.reviews["42"] = listed
	request["grantId"] = reviewer.grant(t)
	answer := submitted(t, submitReview(h, request))
	if github.attempts != 1 || answer.ReviewID != 4201 {
		t.Fatalf("visible review after the bound: %d attempts, answer %+v; want the first review without a second POST", github.attempts, answer)
	}
}

func TestARecordedSubmissionRetriesWithoutGitHub(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	request := map[string]any{"event": "comment", "body": "A review.", "grantId": reviewer.grant(t)}
	first := submitted(t, submitReview(h, request))
	github.listFail = true
	request["grantId"] = reviewer.grant(t)
	again := submitted(t, submitReview(h, request))
	if again != first || github.attempts != 1 {
		t.Fatalf("retry during GitHub outage = %+v after %d attempts; want %+v and one POST", again, github.attempts, first)
	}
}

func TestTwoReviewSubmissionsInOneSecondKeepSeparateReceipts(t *testing.T) {
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	github.at = time.Now().UTC().Truncate(time.Second)
	first := submitted(t, submitReview(h, map[string]any{"event": "approve", "body": "Ship it.", "grantId": reviewer.grant(t)}))
	second := submitted(t, submitReview(h, map[string]any{"event": "request_changes", "body": "The last row is missing.", "grantId": reviewer.grant(t)}))
	if first.ReviewID == second.ReviewID || len(github.creates()) != 2 {
		t.Fatalf("two reviews in one second = %+v, %+v; want distinct review IDs and two creates", first, second)
	}
	assertIssuePhase(t, h, phase.Reviewing)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		for _, posted := range []submittedAnswer{first, second} {
			receipt, err := records.SubmittedReviewOf(ctx, tx, "acme/widgets", posted.ReviewID)
			if err != nil {
				return err
			}
			if receipt == nil || receipt.ReviewID != posted.ReviewID || receipt.Head != headSHA {
				t.Fatalf("receipt for %+v = %+v, want its own GitHub id and head", posted, receipt)
			}
		}
		return nil
	})
}
