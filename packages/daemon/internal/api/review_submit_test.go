package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type reviewGitHub struct {
	url      string
	mu       sync.Mutex
	reviews  map[string][]json.RawMessage
	comments map[int64][]ReviewComment
	created  []map[string]any
	lose     bool
	reject   int
	attempts int
	listFail bool
	at       time.Time
	listing  func()
	posted   func()
}

func newReviewGitHub(t *testing.T) *reviewGitHub {
	t.Helper()
	g := &reviewGitHub{reviews: map[string][]json.RawMessage{}, comments: map[int64][]ReviewComment{}}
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
			listing := g.listing
			g.mu.Unlock()
			if listing != nil {
				listing()
			}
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

func (g *reviewGitHub) creates() []map[string]any {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]map[string]any(nil), g.created...)
}

type reviewTokens struct{ handoffTokens }

func (t reviewTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.handoffTokens.Token(ctx, role, owner)
	lease.Identity.Name = owedReviewApp
	return lease, err
}

func newReviewHarness(t *testing.T, clock ...func() time.Time) (*harness, *workflow.Engine, *reviewGitHub) {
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
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: owedReviewApp}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	h.completions = workflowCompletions(h, records, engine)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(), Record: records,
		Handlers: []intake.Handler{engine}, Completions: h.completions, Dispatch: h.handoffs, Acceptance: engine, AcceptanceRetryWait: time.Millisecond,
		Tokens: reviewTokens{}, GitHubAPI: github.url,
		Now: now,
	}).Handler
	return h, engine, github
}

func inReview(t *testing.T, h *harness) liveClaim {
	t.Helper()
	owedIssue(t, h)
	_, tester := implemented(t, h)
	return tested(t, h, tester)
}

func submitReview(h *harness, body map[string]any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/reviews/submit", body, nil)
}

type submittedAnswer struct {
	ReviewID int64  `json:"reviewId"`
	Head     string `json:"head"`
}

func submitted(t *testing.T, recorder *httptest.ResponseRecorder) submittedAnswer {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("the review submission = %d %s, want 200", recorder.Code, recorder.Body)
	}
	var answer submittedAnswer
	decodeInto(t, recorder, &answer)
	return answer
}

func reviewerDecision(t *testing.T, h *harness) *record.ReviewDecision {
	t.Helper()
	row := phaseRowOf(t, h, "LEGION-208", claim.RoleReviewer)
	if row == nil {
		return nil
	}
	return row.Decision
}

func TestASubmittedApprovalDecidesItsRoundWithNoFooter(t *testing.T) {
	t.Parallel()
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

func TestACompletedNamedReviewerCanSubmitTheCurrentEntryDecision(t *testing.T) {
	t.Parallel()
	const issue, task, repo = "LEGION-208", "runner", "acme/widgets"
	const pull, siblingPull = 51, 52
	const oldBody = "I approve the head reviewed at entry 6."
	raised := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	oldSubmittedAt := raised.Add(-4 * time.Minute)
	h, engine, github := newReviewHarness(t)
	github.at = oldSubmittedAt
	seedIssueAt(t, h, issue, phase.Admitted)
	token, err := claim.AgentToken(testProject, issue, "reviewer-5")
	if err != nil {
		t.Fatal(err)
	}
	token, boot := h.launchAs(issue, issue, claim.RoleReviewer, token)
	session := "ses_" + string(token)
	registration := h.registered(boot, session)
	reviewer := liveClaim{h: h, token: token, session: session, secret: registration.Secret, tree: issue, issue: issue}
	working(t, h, token, issue)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	var prior record.Run
	var taskID record.TaskID
	var own record.PullRequest
	var branch string
	start := func(ctx context.Context, tx pgx.Tx, records record.Store, entry int64, at time.Time) (record.Run, error) {
		text := fmt.Sprintf("Review runner at entry %d.", entry)
		return records.StartRun(ctx, tx, taskID, place, record.RunStart{Claim: token, StartedAt: at, PullRequest: &own, PullRequestRead: true,
			Entry: record.RunEntry{Entry: entry, Task: text, Given: text}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(issue, 1, ref.Place(), ref.Starts()),
					Task: task, Step: 2, Kind: record.PlaceStep, Role: string(claim.RoleReviewer), Type: string(plan.TypeReview),
					Agent: string(token), Generation: 1, StartedAt: &at}
			}})
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-review-recovery",
			Source: record.PlanSourceOwner, GivenBy: "owner", GivenAt: raised}
		tasks := []record.PlanTask{
			{Issue: issue, Generation: 1, Task: task, PlanVersion: 1, DoesNotMerge: true, State: record.TaskRunning, Place: place},
			{Issue: issue, Generation: 1, Task: "difftests", PlanVersion: 1, DoesNotMerge: true, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: issue, Generation: 1, Task: task, Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "impl-runner"},
			{Issue: issue, Generation: 1, Task: task, Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer-5"},
			{Issue: issue, Generation: 1, Task: "difftests", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "impl-diff"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issue, 1, issue, raised.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issue, 1, task, headSHA); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, issue, 1, task, headSHA, nil); err != nil {
			return err
		}
		taskID = storedTaskID(t, tx, records, issue, 1, task)
		var err error
		branch, err = records.AssignTaskBranch(ctx, tx, taskID)
		if err != nil {
			return err
		}
		sibling, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, issue, 1, "difftests"))
		if err != nil {
			return err
		}
		requests := 4
		own = record.PullRequest{Issue: issue, Task: task, Repo: repo, Number: pull, Branch: branch, Base: "main",
			State: record.PullRequestOpen, HeadSHA: headSHA, MergeState: record.MergeStateBlocked, Mergeability: record.MergeabilityMergeable,
			ReviewsRequested: &requests, HeadChecks: record.HeadChecksConcluded, StateReadAt: raised, EvidenceReadAt: raised}
		if err := records.PutPullRequest(ctx, tx, own); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Task: "difftests", Repo: repo, Number: siblingPull,
			Branch: sibling, Base: "main", State: record.PullRequestOpen, HeadSHA: headSHA}); err != nil {
			return err
		}
		prior, err = start(ctx, tx, records, 6, oldSubmittedAt.Add(-time.Minute))
		return err
	})
	seedIssueAt(t, h, issue, phase.Reviewing)
	deliver := func(entry int64) {
		t.Helper()
		reviewer.worksTask(t, supervise.RequestDeliver{ID: fmt.Sprintf("outbox:runner-review-%d", entry),
			Task: fmt.Sprintf("Review runner at entry %d.", entry), Phase: phase.Reviewing,
			Generation: 1, Entry: entry, Role: claim.RoleReviewer, PlanTask: task})
	}
	read := func() (taskRow record.PlanTask, reviewRow record.PhaseRow) {
		t.Helper()
		recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			stored, err := records.Plan(ctx, tx, issue, 1)
			if err != nil {
				return err
			}
			taskRow, _ = stored.TaskOf(task)
			rows, err := records.Phases(ctx, tx, issue)
			if err == nil {
				reviewRow, _ = record.StepRowOf(rows, claim.RoleReviewer, task, place.Position)
			}
			return err
		})
		return taskRow, reviewRow
	}
	request := func(head string, number int, body string) *httptest.ResponseRecorder {
		t.Helper()
		return submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "head": head, "body": body,
			"pullRequest": map[string]any{"repo": repo, "number": number}})
	}
	deliver(6)
	type newEntry struct {
		run record.Run
		err error
	}
	raisedDuringPost := make(chan newEntry, 1)
	github.posted = func() {
		var next newEntry
		next.err = store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			if _, _, err := records.EndRun(ctx, tx, prior.Ref, headSHA); err != nil {
				return err
			}
			var err error
			next.run, err = start(ctx, tx, records, 7, raised)
			return err
		})
		raisedDuringPost <- next
	}
	old := submitted(t, request(headSHA, pull, oldBody))
	if creates := github.creates(); len(creates) != 1 || old.Head != headSHA || old.ReviewID == 0 {
		t.Fatalf("entry 6 returned %+v and posted %+v, want one saved approval of %s", old, creates, headSHA)
	}
	next := <-raisedDuringPost
	if next.err != nil {
		t.Fatalf("raise entry 7 while GitHub returns entry 6's review: %v", next.err)
	}
	github.posted = nil
	for _, retry := range []*httptest.ResponseRecorder{
		request(headSHA, pull, oldBody),
		submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "head": headSHA, "body": oldBody}),
	} {
		if got := submitted(t, retry); got != old {
			t.Fatalf("the exact stale-entry retry = %+v, want the saved receipt %+v", got, old)
		}
	}
	refused(t, request(headSHA, pull, oldBody+" I changed the report."), http.StatusConflict, "REVIEW_STALE_ENTRY")
	refused(t, request(headSHA, pull, "A stale entry must post nothing."), http.StatusConflict, "REVIEW_STALE_ENTRY")
	var requests int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from submitted_reviews where issue = $1`, issue).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if creates := github.creates(); len(creates) != 1 || requests != 1 {
		t.Fatalf("the stale entry left %d requests and posted %+v, want only the original submission", requests, creates)
	}
	deliver(7)
	completion(t, h.complete(completionOf(t, reviewer, "review", headSHA, 1)))
	reviewer.betweenTurns(t)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		_, _, err := records.EndRun(ctx, tx, next.run.Ref, headSHA)
		return err
	})
	applyEntryFact(t, h, engine, "historical-runner-review", intake.PullRequestReview{Repo: repo, Number: pull, ID: old.ReviewID,
		SubmittedAt: oldSubmittedAt, State: "approved", Author: owedReviewApp, HeadSHA: headSHA, CommitID: headSHA})
	standing, technical := read()
	if standing.State != record.TaskRunning || !technical.Completed() || technical.Decision != nil {
		t.Fatalf("after entry 7's report and entry 6's webhook, runner is %+v with review %+v; want its finished report held for an entry 7 decision", standing, technical)
	}
	refused(t, request(headSHA, siblingPull, "A sibling pull request must be refused."), http.StatusConflict, "REVIEW_PULL_REQUEST_NOT_ASSIGNED")
	refused(t, request(pushedSHA, pull, "Another head must be refused."), http.StatusConflict, "REVIEW_HEAD_MOVED")
	if creates := github.creates(); len(creates) != 1 {
		t.Fatalf("a replay or refused review posted to GitHub: %+v", creates)
	}
	const body = "I reread runner at the unchanged head for entry 7. The current technical evidence passes."
	github.at = technical.CompletedAt.Add(time.Minute).Truncate(time.Second)
	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "head": headSHA, "body": body}))
	if creates := github.creates(); len(creates) != 2 || creates[1]["pull"] != "51" || creates[1]["commit_id"] != headSHA ||
		creates[1]["event"] != "APPROVE" || creates[1]["body"] != body || answer.ReviewID == old.ReviewID || answer.Head != headSHA {
		t.Fatalf("the new approval returned %+v and posted %+v; want one additional review of #51 at %s", answer, creates, headSHA)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		historical, err := records.SubmittedReviewOf(ctx, tx, repo, old.ReviewID)
		if err != nil {
			return err
		}
		fresh, err := records.SubmittedReviewOf(ctx, tx, repo, answer.ReviewID)
		if err != nil {
			return err
		}
		if historical == nil || historical.Entry != 6 || fresh == nil || fresh.Entry != 7 || fresh.Issue != issue ||
			fresh.Number != pull || fresh.Claim != token || fresh.Session != reviewer.session || fresh.Head != headSHA {
			t.Fatalf("the historical and current receipts are %+v and %+v; want entry 6 retained and the new entry 7 decision bound to runner's reviewer and pull request", historical, fresh)
		}
		return nil
	})
	passed, row := read()
	if passed.State != record.TaskPassed || row.Decision == nil || row.Decision.ReviewID != answer.ReviewID || row.Decision.Head != headSHA ||
		row.HandoffRecord != technical.HandoffRecord {
		t.Fatalf("runner after its new decision is %+v with review %+v; want the pass and review %d", passed, row, answer.ReviewID)
	}
	applyEntryFact(t, h, engine, "runner-attestation-read", intake.TaskJoined{Issue: issue, Generation: 1, Task: task,
		Branch: branch, Attempt: passed.JoinAttempt, Head: headSHA, Inputs: map[string]string{record.HeadReadKey(task): headSHA},
		ReadAttestations: true, AttestationPosition: place.Position, AttestationEntry: next.run.Entry.Entry})
	if standing, _ := read(); standing.State != record.TaskDone || standing.Place != place {
		t.Fatalf("runner after its head was read is %+v, want done at its review step", standing)
	}
	if keys := completionKeys(t, h, issue); len(keys) != 1 {
		t.Fatalf("review recovery wrote %d technical handoffs, want the original one", len(keys))
	}
}

func TestASubmittedRequestForChangesEndsItsRound(t *testing.T) {
	t.Parallel()
	h, _, _ := newReviewHarness(t)
	reviewer := inReview(t, h)

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes", "body": "The empty list is not covered.",
		"comments": []map[string]any{{"path": "src/main.go", "line": 7, "side": "RIGHT", "body": "Cover the empty list here."}}}))

	assertIssuePhase(t, h, phase.Implementing)
}

func TestAFooterWithNoRecordDecidesNothing(t *testing.T) {
	t.Parallel()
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

func TestARetryOfASubmissionPostsOnce(t *testing.T) {
	t.Parallel()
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

func TestAReviewSubmittedAtAHeadThePullRequestLeftDecidesNothing(t *testing.T) {
	t.Parallel()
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

const assignedSideHead = "7777777777777777777777777777777777777777"

func TestASubmittedReviewOfTheAssignedSidePullRequestIsPostedAtTheAssignedHead(t *testing.T) {
	t.Parallel()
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

func TestSubmittingAnAssignedReviewLeavesItsReplacementUntilReplay(t *testing.T) {
	t.Parallel()
	h, _, github := newReviewHarness(t)
	const issue = "LEGION-208"
	seedTree(t, h, issue)
	reviewer := newLiveClaim(t, h, issue, claim.RoleReviewer)
	first := record.ReviewAssignment{Issue: issue, Generation: treeGeneration, TreeGeneration: treeGeneration,
		Repo: "acme/widgets", Number: 77, Head: assignedSideHead,
		AssignedBy: "legion-legion-legion-208-architect", AssignedAt: time.Now().UTC().Truncate(time.Microsecond)}
	records := record.NewStore()
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutReviewAssignment(ctx, tx, first)
	})
	replacement := first
	replacement.AssignedAt = first.AssignedAt.Add(time.Second)
	github.posted = func() {
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return records.PutReviewAssignment(ctx, tx, replacement)
		}); err != nil {
			t.Errorf("replace the assignment during the GitHub create: %v", err)
		}
	}
	submit := func() submittedAnswer {
		t.Helper()
		return submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "comment",
			"body": "I reviewed the first assignment.", "pullRequest": map[string]any{"repo": first.Repo, "number": first.Number}}))
	}
	answer := submit()
	if answer.ReviewID == 0 || answer.Head != first.Head {
		t.Fatalf("the first submission = %+v, want a review ID at %s", answer, first.Head)
	}
	if got := reviewAssignmentOf(t, h, issue); got == nil || !reflect.DeepEqual(*got, replacement) {
		t.Fatalf("the assignment after the first submission = %+v, want the replacement %+v", got, replacement)
	}
	if got := submit(); got != answer {
		t.Fatalf("replaying the submission = %+v, want the existing review %+v", got, answer)
	}
	if got := reviewAssignmentOf(t, h, issue); got != nil {
		t.Fatalf("the exact replay left the matching replacement active: %+v", got)
	}
	if creates := github.creates(); len(creates) != 1 {
		t.Fatalf("GitHub creates = %+v, want only the original create", creates)
	}
}

func TestRepeatingAnOwnApprovalCompletesTheReplacementAssignment(t *testing.T) {
	t.Parallel()
	h, _, github := newReviewHarness(t)
	const issue, repo = "LEGION-208", "acme/widgets"
	const number = 42
	seedTree(t, h, issue)
	reviewer := newLiveClaim(t, h, issue, claim.RoleReviewer)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo, Number: number,
			State: record.PullRequestOpen, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headSHA, Failing: []string{}})
	})
	approve := func() submittedAnswer {
		t.Helper()
		return submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "head": headSHA}))
	}
	first := approve()
	if first.Head != headSHA || first.ReviewID == 0 {
		t.Fatalf("ordinary own-PR approval = %+v, want a review ID at %s", first, headSHA)
	}
	if retried := approve(); retried != first {
		t.Fatalf("retry of the earlier approval = %+v, want %+v", retried, first)
	}
	assign := func(number int, head string) {
		t.Helper()
		recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: treeGeneration,
				TreeGeneration: treeGeneration, OwnPullRequest: 42, Repo: repo, Number: number, Head: head,
				AssignedBy: string(rootArchitect208), AssignedAt: time.Now().UTC()})
		})
	}
	for _, other := range []struct {
		number int
		head   string
	}{
		{number: number, head: pushedSHA},
		{number: 77, head: headSHA},
	} {
		assign(other.number, other.head)
		if reused := approve(); reused != first {
			t.Fatalf("replaying the approval = %+v, want the existing review %+v", reused, first)
		}
		recovered := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "head": headSHA,
			"pullRequest": map[string]any{"repo": repo, "number": number}}))
		if recovered != first {
			t.Fatalf("recovering the named approval = %+v, want the existing review %+v", recovered, first)
		}
		if got := reviewAssignmentOf(t, h, issue); got == nil || got.Number != other.number || got.Head != other.head {
			t.Fatalf("the replay left %+v, want the unmatched assignment for #%d at %s", got, other.number, other.head)
		}
	}
	assign(77, assignedSideHead)
	assign(number, headSHA)
	if got := reviewAssignmentOf(t, h, issue); got == nil || got.Number != number || got.Head != headSHA {
		t.Fatalf("the replacement assignment = %+v, want %s#%d at %s", got, repo, number, headSHA)
	}
	replacement := approve()
	if replacement != first || len(github.creates()) != 1 {
		t.Fatalf("the replacement approval = %+v, want the earlier review %+v with no new GitHub create", replacement, first)
	}
	if got := reviewAssignmentOf(t, h, issue); got != nil {
		t.Fatalf("the replacement approval = %+v (earlier approval %+v), but left the assignment %+v active",
			replacement, first, got)
	}
}

func TestANamedReviewSubmissionUsesTheActiveAssignmentHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		assign    bool
		own       int
		openOwn   bool
		targetOwn bool
		unnamed   bool
		wantPull  string
		wantHead  string
	}{
		{name: "active assignment", assign: true, wantPull: "77", wantHead: assignedSideHead},
		{name: "no assignment", wantPull: "77", wantHead: pushedSHA},
		{name: "different own pull request", assign: true, own: 42, wantPull: "77", wantHead: pushedSHA},
		{name: "active assignment while own pull request is open", assign: true, own: 42, openOwn: true, wantPull: "77", wantHead: assignedSideHead},
		{name: "unnamed submission while own pull request is open", assign: true, own: 42, openOwn: true, unnamed: true, wantPull: "42", wantHead: headSHA},
		{name: "named own pull request with an active assignment", assign: true, own: 42, openOwn: true, targetOwn: true, wantPull: "42", wantHead: assignedSideHead},
		{name: "named own pull request with no assignment", own: 42, openOwn: true, targetOwn: true, wantPull: "42", wantHead: headSHA},
		{name: "unnamed submission with an assignment of the own pull request", assign: true, own: 42, openOwn: true, targetOwn: true, unnamed: true, wantPull: "42", wantHead: headSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, github := newReviewHarness(t)
			const issue, repo, linked = "LEGION-208", "acme/widgets", 77
			number := linked
			if tc.targetOwn {
				number = tc.own
			}
			seedTree(t, h, issue)
			reviewer := newLiveClaim(t, h, issue, claim.RoleReviewer)
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := records.ReplacePullRequestLinks(ctx, tx, issue, []record.PullRequestLink{{Repo: repo, Number: linked}}); err != nil {
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo, Number: linked,
					State: record.PullRequestOpen, Branch: "fix/side", Base: "main", HeadSHA: pushedSHA, Failing: []string{}}); err != nil {
					return err
				}
				if tc.openOwn {
					if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue, Repo: repo, Number: tc.own,
						State: record.PullRequestOpen, Branch: "legion/LEGION-208", Base: "main", HeadSHA: headSHA, Failing: []string{}}); err != nil {
						return err
					}
				}
				if !tc.assign {
					return nil
				}
				return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: issue, Generation: treeGeneration,
					TreeGeneration: treeGeneration, OwnPullRequest: tc.own, Repo: repo, Number: number, Head: assignedSideHead,
					AssignedBy: "legion-legion-legion-208-architect", AssignedAt: time.Now().UTC()})
			})

			request := map[string]any{"grantId": reviewer.grant(t), "event": "comment", "body": "A review."}
			if !tc.unnamed {
				request["pullRequest"] = map[string]any{"repo": repo, "number": number}
			}
			answer := submitted(t, submitReview(h, request))
			creates := github.creates()
			if len(creates) != 1 || creates[0]["pull"] != tc.wantPull || creates[0]["commit_id"] != tc.wantHead {
				t.Fatalf("GitHub review creates = %+v, want one for #%s at %s", creates, tc.wantPull, tc.wantHead)
			}
			if answer.Head != tc.wantHead || answer.ReviewID == 0 {
				t.Fatalf("answer = %+v, want a review id and head %s", answer, tc.wantHead)
			}
		})
	}
}

func TestAReviewSubmissionNeverAdoptsAPreexistingReview(t *testing.T) {
	t.Parallel()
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

func TestALostReviewCreateRefusesAmbiguousRecovery(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestALostReviewCreateExcludesAnotherAuthorOrHead(t *testing.T) {
	t.Parallel()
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

func TestAKeptSubmittedReviewDecidesOnceItsSidePullRequestIsRecorded(t *testing.T) {
	t.Parallel()
	h, engine, _ := newReviewHarness(t)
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
	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "The side change reads well.",
		"head": assignedSideHead, "pullRequest": map[string]any{"repo": "acme/widgets", "number": 77}}))
	var recorded record.SubmittedReview
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		owned, err := records.SubmittedReviewOf(ctx, tx, "acme/widgets", answer.ReviewID)
		if err != nil {
			return err
		}
		if owned == nil {
			t.Fatal("the route posted no submission record")
		}
		recorded = *owned
		return nil
	})
	review := intake.PullRequestReview{Repo: "acme/widgets", Number: 77, ID: answer.ReviewID, SubmittedAt: recorded.SubmittedAt,
		State: "approved", CommitID: assignedSideHead, HeadSHA: assignedSideHead, Author: owedReviewApp, Body: "The side change reads well."}
	now := time.Now().UTC()
	stream := intake.StreamPoint{Created: now.Add(-time.Hour), Seq: 10}
	ctx := intake.WithStreamPositionForTests(t.Context(), testProject, stream, now)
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
		t.Fatal(err)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		pr, err := records.PullRequestRowByNumber(ctx, tx, "acme/widgets", 77)
		if err != nil {
			return err
		}
		if pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.State != "approved" || pr.ReviewDecision.Head != assignedSideHead ||
			pr.ReviewSeen.ID != answer.ReviewID {
			t.Fatalf("the side pull request after kept replay = %+v; want its submitted approval seen and decided", pr)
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestTwoReviewSubmissionsInOneSecondKeepTheirOwnDecisions(t *testing.T) {
	t.Parallel()
	h, _, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	github.at = time.Now().UTC().Truncate(time.Second)
	first := submitted(t, submitReview(h, map[string]any{"event": "approve", "body": "Ship it.", "grantId": reviewer.grant(t)}))
	second := submitted(t, submitReview(h, map[string]any{"event": "request_changes", "body": "The last row is missing.", "grantId": reviewer.grant(t)}))
	if first.ReviewID == second.ReviewID || len(github.creates()) != 2 {
		t.Fatalf("two reviews in one second = %+v, %+v; want distinct review IDs and two creates", first, second)
	}
	assertIssuePhase(t, h, phase.Implementing)
}

func mergeReviewedPullRequest(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	applyEntryFact(t, h, engine, "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: headSHA,
		MergeSHA: strings.Repeat("c", 40), MergedAt: time.Now()})
}

func reviewCompletion(t *testing.T, reviewer liveClaim) HandoffCompleteRequest {
	t.Helper()
	return HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Report: reviewer.report("review", 1)}
}

func defectsOfTheReviewedIssue(t *testing.T, h *harness) []record.Defect {
	t.Helper()
	var defects []record.Defect
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		var err error
		defects, err = records.OpenDefects(ctx, tx, "LEGION-208")
		return err
	})
	return defects
}

func TestAnApprovalOfAMergedPullRequestEndsTheReviewRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		completedFirst bool
	}{{"before the reviewer completes", false}, {"after the reviewer completed with no review", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			mergeReviewedPullRequest(t, h, engine)
			if tc.completedFirst {
				completion(t, h.complete(reviewCompletion(t, reviewer)))
				assertIssuePhase(t, h, phase.Reviewing)
			}

			answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.",
				"head": headSHA}))

			creates := github.creates()
			if answer.Head != headSHA || len(creates) != 1 || creates[0]["commit_id"] != headSHA || creates[0]["event"] != "APPROVE" {
				t.Fatalf("the submission answered %+v and asked GitHub for %+v, want one APPROVE of the merged head %s", answer, creates, headSHA)
			}
			assertIssuePhase(t, h, phase.Accepting)
		})
	}
}

func TestARequestForChangesOnAMergedPullRequestRecordsADefectAndEndsTheReviewRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		completedFirst bool
	}{{"before the reviewer completes", false}, {"after the reviewer completed with no review", true}} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, _ := newReviewHarness(t)
			reviewer := inReview(t, h)
			mergeReviewedPullRequest(t, h, engine)
			if tc.completedFirst {
				completion(t, h.complete(reviewCompletion(t, reviewer)))
			}
			submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes",
				"body": "The empty list is not covered.", "head": headSHA}))
			told := capPrompts(t, h, "LEGION-208")
			if len(told) != 1 || strings.Contains(told[0].Body, "naming those tasks") || !strings.Contains(told[0].Body, "Send no failed_tasks") {
				t.Fatalf("the reviewer is told %+v, want one prompt that asks for no failed_tasks, which this completion is refused with", told)
			}
			assertIssuePhase(t, h, phase.Reviewing)

			completion(t, h.complete(reviewCompletion(t, reviewer)))

			assertIssuePhase(t, h, phase.Accepting)
			defects := defectsOfTheReviewedIssue(t, h)
			if len(defects) != 1 || defects[0].Kind != record.DefectKindDefect || defects[0].Role != claim.RoleReviewer || defects[0].Head != headSHA {
				t.Fatalf("the open defects = %+v, want the reviewer's one at the merged head %s", defects, headSHA)
			}
			refused(t, h.complete(reviewCompletion(t, reviewer)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			if again := defectsOfTheReviewedIssue(t, h); len(again) != 1 {
				t.Fatalf("the open defects after the retried completion = %+v, want the first alone", again)
			}
		})
	}
}

func TestAReviewOfAMergedPullRequestKeepsTheOtherRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		closed, other bool
		extra         map[string]any
		status        int
		code          string
	}{
		{name: "closed without merging", closed: true, status: http.StatusConflict, code: "REVIEW_NO_PULL_REQUEST"},
		{name: "another head", extra: map[string]any{"head": pushedSHA}, status: http.StatusConflict, code: "REVIEW_HEAD_MOVED"},
		{name: "another pull request", extra: map[string]any{"pullRequest": map[string]any{"repo": "acme/widgets", "number": 77}},
			status: http.StatusConflict, code: "REVIEW_PULL_REQUEST_NOT_ASSIGNED"},
		{name: "another role", other: true, status: http.StatusForbidden, code: "REVIEW_ROLE_FORBIDDEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			owedIssue(t, h)
			_, tester := implemented(t, h)
			submitter := tested(t, h, tester)
			if tc.other {
				submitter = tester
			}
			if tc.closed {
				applyEntryFact(t, h, engine, "closed", intake.PullRequestClosed{Repo: "acme/widgets", Number: 42, HeadSHA: headSHA,
					UpdatedAt: time.Now(), ClosedAt: time.Now()})
			} else {
				mergeReviewedPullRequest(t, h, engine)
			}
			request := map[string]any{"grantId": submitter.grant(t), "event": "approve", "body": "Ship it."}
			maps.Copy(request, tc.extra)

			refused(t, submitReview(h, request), tc.status, tc.code)

			if creates := github.creates(); len(creates) != 0 {
				t.Fatalf("a refused review posted %+v", creates)
			}
			assertIssuePhase(t, h, phase.Reviewing)
		})
	}
}

func TestAnEarlierRoundsApprovalOfAMergedHeadDoesNotDecideTheCurrentRound(t *testing.T) {
	t.Parallel()
	h, engine, github := newReviewHarness(t)
	owedIssue(t, h)
	implementer, tester := implemented(t, h)
	reviewer := tested(t, h, tester)
	applyEntryFact(t, h, engine, "clean-head", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: headSHA,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Now()})
	request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA}
	first := submitted(t, submitReview(h, request))
	assertIssuePhase(t, h, phase.Accepting)

	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	if back := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: architect.grant(t), Issue: "LEGION-208",
		To: phase.Implementing, Reason: "the empty list is not covered"}, nil); back.Code != http.StatusOK {
		t.Fatalf("the move back to implementing = %d %s", back.Code, back.Body)
	}
	takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)))
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	completion(t, h.complete(completionOf(t, tester, "test", headSHA, 2)))
	assertIssuePhase(t, h, phase.Reviewing)
	takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
	mergeReviewedPullRequest(t, h, engine)
	completion(t, h.complete(reviewCompletion(t, reviewer)))

	var earlier githubReview
	if err := json.Unmarshal(github.reviews["42"][0], &earlier); err != nil {
		t.Fatal(err)
	}
	applyEntryFact(t, h, engine, "earlier-approval-redelivered", intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: first.ReviewID,
		SubmittedAt: earlier.SubmittedAt, State: "approved", CommitID: headSHA, HeadSHA: headSHA, Author: owedReviewApp, Body: "Ship it."})
	assertIssuePhase(t, h, phase.Reviewing)

	request["grantId"] = reviewer.grant(t)
	second := submitted(t, submitReview(h, request))

	if second.ReviewID == first.ReviewID || len(github.creates()) != 2 {
		t.Fatalf("the current round's submission answered %+v after %+v, want a review of its own", second, first)
	}
	assertIssuePhase(t, h, phase.Accepting)
}

func TestAPlansReviewStepSubmitsItsReviewOfItsMergedPullRequest(t *testing.T) {
	t.Parallel()
	const key, critic = "LEGION-208", claim.Role("critic")
	h, _, github := newReviewHarness(t)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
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
	})
	seedIssueAt(t, h, key, phase.Step)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "acme/widgets",
			Number: 42, Branch: "legion/" + key, HeadSHA: headSHA})
	})
	seedEntry(t, h, key, critic, 1)
	worker := newLiveClaim(t, h, key, critic)
	takeTask(t, h, worker.token, "outbox:77", "review "+key, 1, 1)

	answer := submitted(t, submitReview(h, map[string]any{"grantId": worker.grant(t), "event": "approve", "body": "Sound.", "head": headSHA}))

	if creates := github.creates(); answer.Head != headSHA || len(creates) != 1 || creates[0]["commit_id"] != headSHA {
		t.Fatalf("the submission answered %+v and asked GitHub for %+v, want one review of the merged head %s", answer, creates, headSHA)
	}
}

func TestASubmissionStillInFlightWhenItsTaskEntersReviewingAgainDoesNotDecideTheNewRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		merged bool
		queued bool
	}{
		{name: "the pull request merged meanwhile", merged: true},
		{name: "the pull request still open"},
		{name: "not yet posted, the pull request merged meanwhile", merged: true, queued: true},
		{name: "not yet posted, the pull request still open", queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			owedIssue(t, h)
			implementer, tester := implemented(t, h)
			reviewer := tested(t, h, tester)
			held, release := make(chan struct{}), make(chan struct{})
			var first sync.Once
			hold := func() {
				first.Do(func() {
					close(held)
					<-release
				})
			}
			if tc.queued {
				github.listing = hold
			} else {
				github.posted = hold
			}
			request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- submitReview(h, request) }()
			<-held

			movesBack(t, h, reviewer, phase.Implementing)
			takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
			completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)))
			takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
			completion(t, h.complete(completionOf(t, tester, "test", headSHA, 2)))
			takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
			if tc.merged {
				mergeReviewedPullRequest(t, h, engine)
			}
			close(release)

			submitted(t, <-answered)
			assertIssuePhase(t, h, phase.Reviewing)
			if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
				t.Fatalf("the second round holds %+v, want no decision from the first round's submission", decision)
			}

			request["grantId"] = reviewer.grant(t)
			second := submitted(t, submitReview(h, request))
			if tc.merged {
				assertIssuePhase(t, h, phase.Accepting)
				return
			}
			if decision := reviewerDecision(t, h); decision == nil || decision.ReviewID != second.ReviewID {
				t.Fatalf("the second round holds %+v, want its own submission's review %d", decision, second.ReviewID)
			}
		})
	}
}

func assignThenMergeLater(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		var generation, treeGeneration int64
		if err := tx.QueryRow(ctx, `select i.generation, r.tree_generation from issues i join issues r on r.key = i.tree where i.key = 'LEGION-208'`).
			Scan(&generation, &treeGeneration); err != nil {
			return err
		}
		return records.PutReviewAssignment(ctx, tx, record.ReviewAssignment{Issue: "LEGION-208", Generation: uint64(generation),
			TreeGeneration: uint64(treeGeneration), OwnPullRequest: 42, Repo: "acme/widgets", Number: 42, Head: headSHA,
			AssignedBy: "legion-legion-legion-208-architect", AssignedAt: time.Now().UTC()})
	})
	applyEntryFact(t, h, engine, "pushed", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208",
		Base: "main", HeadSHA: pushedSHA, Before: headSHA, Sender: "legion-implementer[bot]"})
	applyEntryFact(t, h, engine, "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: pushedSHA,
		MergeSHA: strings.Repeat("c", 40), MergedAt: time.Now()})
}

func TestAnAssignmentFromBeforeTheMergeDoesNotMoveAReviewOffTheMergedHead(t *testing.T) {
	t.Parallel()
	h, engine, _ := newReviewHarness(t)
	reviewer := inReview(t, h)
	assignThenMergeLater(t, h, engine)

	answer := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.",
		"head": pushedSHA, "pullRequest": map[string]any{"repo": "acme/widgets", "number": 42}}))

	if answer.Head != pushedSHA {
		t.Fatalf("the submission answered head %s, want the merged head %s", answer.Head, pushedSHA)
	}
}

func TestAReviewNamingNoHeadIsRefusedWhereTheMergeLeftTheAssignedHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		named bool
	}{{"naming the pull request", true}, {"naming none", false}} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			reviewer := inReview(t, h)
			assignThenMergeLater(t, h, engine)
			request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it."}
			if tc.named {
				request["pullRequest"] = map[string]any{"repo": "acme/widgets", "number": 42}
			}

			message := refused(t, submitReview(h, request), http.StatusConflict, "REVIEW_HEAD_MOVED")

			if !strings.Contains(message, headSHA) || !strings.Contains(message, pushedSHA) {
				t.Fatalf("the refusal = %q, want both the assigned head %s and the merged head %s", message, headSHA, pushedSHA)
			}
			if creates := github.creates(); len(creates) != 0 {
				t.Fatalf("a review of a head nobody read posted %+v", creates)
			}
			assertIssuePhase(t, h, phase.Reviewing)
		})
	}
}

type heldBody struct {
	*io.PipeReader
	once    sync.Once
	reading chan struct{}
}

func (b *heldBody) Read(p []byte) (int, error) {
	b.once.Do(func() { close(b.reading) })
	return b.PipeReader.Read(p)
}

func TestAnApprovalAskedForBeforeItsRoundBeganDoesNotDecideIt(t *testing.T) {
	t.Parallel()
	t.Run("while its claim served no step", func(t *testing.T) {
		h, engine, github := newReviewHarness(t)
		owedIssue(t, h)
		_, tester := implemented(t, h)
		mergeReviewedPullRequest(t, h, engine)
		reviewer := newLiveClaim(t, h, "LEGION-208", claim.RoleReviewer)
		held, release := make(chan struct{}), make(chan struct{})
		github.listing = func() { close(held); <-release }
		request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() { answered <- submitReview(h, request) }()
		<-held

		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 1)))
		takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
		close(release)

		submitted(t, <-answered)
		assertIssuePhase(t, h, phase.Reviewing)
		if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
			t.Fatalf("the round holds %+v, want no decision from a submission asked for before it began", decision)
		}
	})
	t.Run("its body still arriving when the task entered reviewing again", func(t *testing.T) {
		h, engine, _ := newReviewHarness(t)
		owedIssue(t, h)
		implementer, tester := implemented(t, h)
		reviewer := tested(t, h, tester)
		reader, writer := io.Pipe()
		body := &heldBody{PipeReader: reader, reading: make(chan struct{})}
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			h.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/reviews/submit", body))
			answered <- recorder
		}()
		<-body.reading

		movesBack(t, h, reviewer, phase.Implementing)
		takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
		completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)))
		takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
		completion(t, h.complete(completionOf(t, tester, "test", headSHA, 2)))
		takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
		mergeReviewedPullRequest(t, h, engine)
		if err := json.NewEncoder(writer).Encode(map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.",
			"head": headSHA}); err != nil {
			t.Fatal(err)
		}
		writer.Close()

		submitted(t, <-answered)
		assertIssuePhase(t, h, phase.Reviewing)
		if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
			t.Fatalf("the second round holds %+v, want no decision from a request begun in the first", decision)
		}
	})
}

func TestARetriedReviewCountsFromTheRetryOnlyWhereNoEarlierPostLanded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lost    bool
		becomes phase.Phase
	}{
		{name: "GitHub refused the first post", becomes: phase.Accepting},
		{name: "GitHub took the first post and its answer was lost", lost: true, becomes: phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			owedIssue(t, h)
			implementer, tester := implemented(t, h)
			reviewer := tested(t, h, tester)
			request := map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA}
			if tc.lost {
				github.lose = true
			} else {
				github.reject = http.StatusUnprocessableEntity
			}
			refused(t, submitReview(h, request), http.StatusBadGateway, "GITHUB_WRITE_FAILED")
			movesBack(t, h, reviewer, phase.Implementing)
			takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
			completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)))
			takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
			completion(t, h.complete(completionOf(t, tester, "test", headSHA, 2)))
			applyEntryFact(t, h, engine, "clean-head", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main",
				HeadSHA: headSHA, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Now()})

			request["grantId"] = reviewer.grant(t)
			submitted(t, submitReview(h, request))

			assertIssuePhase(t, h, tc.becomes)
			if creates := github.creates(); len(creates) != 1 {
				t.Fatalf("GitHub was asked to create %+v, want the one review", creates)
			}
		})
	}
}

func TestAReviewAskedForAfterItsRoundBeganDecidesItWhereGitHubsClockRunsBehind(t *testing.T) {
	t.Parallel()
	h, engine, github := newReviewHarness(t)
	owedIssue(t, h)
	implementer, tester := implemented(t, h)
	reviewer := tested(t, h, tester)
	movesBack(t, h, reviewer, phase.Implementing)
	takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)))
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	completion(t, h.complete(completionOf(t, tester, "test", headSHA, 2)))
	applyEntryFact(t, h, engine, "clean-head", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main",
		HeadSHA: headSHA, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Now()})
	github.at = time.Now().UTC().Add(-time.Minute)

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA}))

	assertIssuePhase(t, h, phase.Accepting)
}

func TestARelaunchOnAnotherProfileKeepsTheReviewItsRoundAskedFor(t *testing.T) {
	t.Parallel()
	h, engine, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	applyEntryFact(t, h, engine, "clean-head", intake.PullRequestMergeability{Repo: "acme/widgets", Number: 42, Base: "main",
		HeadSHA: headSHA, Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: time.Now()})
	reviewerRuns := func() (runs int) {
		if err := h.store.Pool().QueryRow(context.Background(),
			`select count(*) from step_starts where issue = 'LEGION-208' and role = 'reviewer' and entry > 0`).Scan(&runs); err != nil {
			t.Errorf("count the reviewer's runs: %v", err)
		}
		return runs
	}
	github.posted = func() {
		if _, err := h.store.Pool().Exec(context.Background(), `update claims set generation = 2 where token = $1`, string(reviewer.token)); err != nil {
			t.Errorf("raise the reviewer's claim to its next launch: %v", err)
		}
		result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "test", "relaunch",
			intake.ClaimLaunched{Issue: "LEGION-208", Claim: reviewer.token, Generation: 2, Profile: "relaunched"}, engine)
		if err != nil || result.Refusal != nil {
			t.Errorf("apply the relaunch on another role profile = %+v, %v", result.Refusal, err)
		}
	}
	before := reviewerRuns()

	submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.", "head": headSHA}))

	if after := reviewerRuns(); after != before+1 {
		t.Fatalf("premise: the relaunch left %d reviewer runs after %d, want its step started again", after, before)
	}
	assertIssuePhase(t, h, phase.Accepting)
}

func TestAKeptSubmittedReviewComesBackWithItsHeadWhereGitHubsClockRunsBehind(t *testing.T) {
	t.Parallel()
	h, engine, github := newReviewHarness(t)
	reviewer := inReview(t, h)
	github.at = time.Now().UTC().Add(-time.Minute)
	first := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.",
		"head": headSHA}))
	push := func(id, before, head string) {
		applyEntryFact(t, h, engine, id, intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208",
			Base: "main", HeadSHA: head, Before: before, Sender: "legion-implementer[bot]"})
	}
	push("pushed", headSHA, pushedSHA)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 77}})
	})
	applyEntryFact(t, h, engine, "linked", intake.PullRequestLinkReadDone{Issue: "LEGION-208", Repo: "acme/widgets", Number: 77,
		State: record.PullRequestOpen, HeadSHA: pushedSHA, Branch: "fix/side", Base: "main", HeadRepo: "acme/widgets", BaseRepo: "acme/widgets"})
	linked := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "The side change.",
		"head": pushedSHA, "pullRequest": map[string]any{"repo": "acme/widgets", "number": 77}}))
	if decision := reviewerDecision(t, h); decision == nil || decision.ReviewID != linked.ReviewID {
		t.Fatalf("premise: the round holds %+v, want the linked approval %d copied onto the task's pull request", decision, linked.ReviewID)
	}

	push("pushed-back", pushedSHA, headSHA)

	if decision := reviewerDecision(t, h); decision == nil || decision.ReviewID != first.ReviewID {
		t.Fatalf("the round holds %+v, want its own approval %d of %s back with that head", decision, first.ReviewID, headSHA)
	}
}

func TestACompletionRepeatedAfterItsRejectionWasDismissedIsNotTakenAgain(t *testing.T) {
	t.Parallel()
	h, engine, _ := newReviewHarness(t)
	reviewer := inReview(t, h)
	mergeReviewedPullRequest(t, h, engine)
	rejected := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "request_changes",
		"body": "The empty list is not covered.", "head": headSHA}))
	h.handoffs.beforeHandoff = func() {
		applyEntryFact(t, h, engine, "dismissed", intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: rejected.ReviewID,
			SubmittedAt: time.Now(), State: "dismissed", HeadSHA: headSHA, CommitID: headSHA, Author: owedReviewApp})
	}
	completion(t, h.complete(reviewCompletion(t, reviewer)))
	assertIssuePhase(t, h, phase.Reviewing)
	if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
		t.Fatalf("premise: the round holds %+v, want the dismissal taken while the report was written", decision)
	}
	written := handoffRecordsWritten(t, h)

	refused(t, h.complete(reviewCompletion(t, reviewer)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")

	if again := handoffRecordsWritten(t, h); again != written {
		t.Fatalf("the repeated completion wrote %d reports, want the first's %d alone", again, written)
	}
}

func TestAKeptApprovalOfAnEarlierEntryIsNotAppliedAgainWhenItsHeadComesBack(t *testing.T) {
	t.Parallel()
	h, engine, _ := newReviewHarness(t)
	owedIssue(t, h)
	implementer, tester := implemented(t, h)
	reviewer := tested(t, h, tester)
	first := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "Ship it.",
		"head": headSHA}))

	movesBack(t, h, reviewer, phase.Implementing)
	takeStart(t, h, implementer.token, "LEGION-208", claim.RoleImplementer)
	completion(t, h.complete(completionOf(t, implementer, "implement", headSHA, 2)))
	takeStart(t, h, tester.token, "LEGION-208", claim.RoleTester)
	completion(t, h.complete(completionOf(t, tester, "test", headSHA, 2)))
	takeStart(t, h, reviewer.token, "LEGION-208", claim.RoleReviewer)
	push := func(id, before, head string) {
		applyEntryFact(t, h, engine, id, intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208",
			Base: "main", HeadSHA: head, Before: before, Sender: "legion-implementer[bot]"})
	}
	push("pushed", headSHA, pushedSHA)
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 77}})
	})
	applyEntryFact(t, h, engine, "linked", intake.PullRequestLinkReadDone{Issue: "LEGION-208", Repo: "acme/widgets", Number: 77,
		State: record.PullRequestOpen, HeadSHA: pushedSHA, Branch: "fix/side", Base: "main", HeadRepo: "acme/widgets", BaseRepo: "acme/widgets"})
	linked := submitted(t, submitReview(h, map[string]any{"grantId": reviewer.grant(t), "event": "approve", "body": "The side change.",
		"head": pushedSHA, "pullRequest": map[string]any{"repo": "acme/widgets", "number": 77}}))
	if decision := reviewerDecision(t, h); decision == nil || decision.ReviewID != linked.ReviewID {
		t.Fatalf("the second round holds %+v, want the linked approval %d copied onto the task's pull request", decision, linked.ReviewID)
	}

	push("pushed-back", pushedSHA, headSHA)

	if decision := reviewerDecision(t, h); decision != nil && decision.ReviewID == first.ReviewID {
		t.Fatalf("the second round holds %+v, the first round's approval", decision)
	}
	assertIssuePhase(t, h, phase.Reviewing)
}
