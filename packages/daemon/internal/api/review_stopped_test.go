package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const stoppedReviewIssue = "LEGION-208"
const stoppedReviewRepo = "acme/widgets"

const stoppedReviewRead = "review-token-for-acme-read"
const stoppedReviewWrite = "review-write-for-acme/widgets"

type stoppedReviewTokens struct {
	handoffTokens
	renamedRepo string
}

func (tokens stoppedReviewTokens) RepositoryToken(_ context.Context, role appauth.RepositoryLeaseRole, repo ghrepo.Repository) (appauth.Lease, error) {
	if role.App != appauth.Review || role.Profile != "reviewer" || repo.String() != stoppedReviewRepo && repo.String() != tokens.renamedRepo {
		return appauth.Lease{}, fmt.Errorf("unexpected scoped review lease for %+v on %s", role, repo)
	}
	return appauth.Lease{Token: "review-write-for-" + repo.String(), Identity: appauth.GitIdentity{Name: owedReviewApp}}, nil
}

type stoppedReviewGitHub struct {
	mu          sync.Mutex
	listed      []githubReview
	posted      []githubReviewCreate
	bearers     []string
	renamedRepo string
	paths       []string
	lose        bool
	listFail    bool
}

func reviewFromApp(id int64, head, body string, at time.Time) githubReview {
	review := githubReview{ID: id, CommitID: head, Body: body, State: "APPROVED", SubmittedAt: at}
	review.User.Login = owedReviewApp
	return review
}

func (g *stoppedReviewGitHub) serve(t *testing.T) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		old := "/repos/" + stoppedReviewRepo + "/pulls/42/reviews"
		renamed := "/repos/" + g.renamedRepo + "/pulls/42/reviews"
		path := r.URL.Path
		if path != old && (g.renamedRepo == "" || path != renamed) &&
			path != old+"/4201/comments" && (g.renamedRepo == "" || path != renamed+"/4201/comments") {
			t.Errorf("unexpected GitHub route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		g.bearers = append(g.bearers, r.Method+" "+r.Header.Get("Authorization"))
		g.paths = append(g.paths, path)
		if r.Method == http.MethodGet && strings.HasSuffix(path, "/4201/comments") {
			_ = json.NewEncoder(w).Encode([]ReviewComment{})
			return
		}
		switch r.Method {
		case http.MethodGet:
			if g.listFail {
				http.Error(w, "reviews unavailable", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(append([]githubReview{}, g.listed...))
		case http.MethodPost:
			var create githubReviewCreate
			if err := json.NewDecoder(r.Body).Decode(&create); err != nil {
				t.Errorf("decode GitHub review: %v", err)
				http.Error(w, "invalid review", http.StatusBadRequest)
				return
			}
			review := reviewFromApp(int64(4201+len(g.posted)), create.CommitID, create.Body, time.Now().UTC())
			g.posted = append(g.posted, create)
			g.listed = append(g.listed, review)
			if g.lose {
				g.lose = false
				http.Error(w, "review response lost", http.StatusBadGateway)
				return
			}
			_ = json.NewEncoder(w).Encode(review)
		default:
			t.Errorf("unexpected review method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}})
}

func stoppedReviewerRound(t *testing.T, github *stoppedReviewGitHub) (*harness, liveClaim, int64) {
	t.Helper()
	url := github.serve(t)
	h, _, _ := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ReviewAppLogin: owedReviewApp}, func(opts *Options) {
		opts.Tokens, opts.GitHubAPI = stoppedReviewTokens{renamedRepo: github.renamedRepo}, url
		if github.renamedRepo != "" {
			opts.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(stoppedReviewRepo, github.renamedRepo))
			opts.Served = servesOneOf(ghrepo.MustParse(stoppedReviewRepo), ghrepo.MustParse(github.renamedRepo))
		}
	})
	seedIssueAt(t, h, stoppedReviewIssue, phase.Reviewing)
	seedPullRequest(t, h, stoppedReviewIssue, headSHA)
	reviewer := untaskedClaim(t, h, stoppedReviewIssue, claim.RoleReviewer)
	const entry = 1
	run := seedEntryRun(t, h, stoppedReviewIssue, claim.RoleReviewer, record.RunEntry{Entry: entry, Task: "Review the pull request."})
	if run.Mark != record.RunOpen || run.Claim != reviewer.token || !run.PullRequest.Names(stoppedReviewRepo, 42) {
		t.Fatalf("stopped-review fixture did not retain the reviewer's open run on the pull request: %+v", run)
	}
	row := record.PhaseRow{
		Issue: stoppedReviewIssue, Role: claim.RoleReviewer, Claim: reviewer.token, HandoffSession: reviewer.session,
		StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position(), HandoffCommit: headSHA, CompletedAt: time.Now().UTC(),
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutPhase(ctx, tx, row)
	})
	c := h.stored(reviewer.token)
	c.State, c.Locator = supervise.StateQueued, nil
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	return h, reviewer, entry
}

func stoppedApprovalRequest() ReviewSubmitRequest {
	return ReviewSubmitRequest{Head: headSHA, Event: record.ReviewApprove, Body: "Approved.",
		PullRequest: &ReviewPullRequest{Repo: stoppedReviewRepo, Number: 42}}
}

func TestStoppedReviewersApprovalCommitsItsExactReceipt(t *testing.T) {
	github := &stoppedReviewGitHub{}
	h, reviewer, entry := stoppedReviewerRound(t, github)
	ctx := t.Context()
	started := time.Now().UTC()
	req := stoppedApprovalRequest()
	body := req.Body + "\n\n" + reviewFooter(reviewer.session, headSHA, entry)
	service := h.handler.(StoppedApprovalSubmitter)
	assertUnknown := func() {
		t.Helper()
		answer, err := service.LookupStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req, started)
		if err != nil || answer.ReviewID != 0 {
			t.Fatalf("lookup = %+v, %v, want no recorded approval", answer, err)
		}
		assertIssuePhase(t, h, phase.Reviewing)
	}
	const unrecordedReview, wrongClaimReview = 7001, 7002
	github.mu.Lock()
	github.listed = append(github.listed, reviewFromApp(unrecordedReview, headSHA, body, started))
	github.mu.Unlock()
	assertUnknown()

	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutSubmittedReview(ctx, tx, record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: stoppedReviewIssue,
			Repo: stoppedReviewRepo, Number: 42, Head: headSHA, Event: record.ReviewApprove, Claim: "another-claim", Session: reviewer.session,
			Entry: entry, RecordedAt: started, ReviewID: wrongClaimReview, SubmittedAt: started})
	})
	assertUnknown()
	if _, err := service.SubmitStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, "another-session", req); err == nil {
		t.Fatal("approval accepted a session other than the stopped reviewer")
	}
	answer, err := service.SubmitStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req)
	if err != nil || answer.ReviewID != 4201 || answer.Head != headSHA {
		t.Fatalf("approval = %+v, %v, want review 4201 at %s", answer, err, headSHA)
	}
	github.mu.Lock()
	posted, bearers := slices.Clone(github.posted), slices.Clone(github.bearers)
	github.mu.Unlock()
	if len(posted) != 1 || posted[0].Event != "APPROVE" || posted[0].CommitID != headSHA || posted[0].Body != body {
		t.Fatalf("GitHub reviews = %+v, want one approval with the canonical footer and exact head", posted)
	}
	if want := []string{"GET Bearer " + stoppedReviewRead, "POST Bearer " + stoppedReviewWrite}; !slices.Equal(bearers, want) {
		t.Fatalf("GitHub credentials = %v, want %v", bearers, want)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		got, err := records.SubmittedReviewOf(ctx, tx, stoppedReviewRepo, answer.ReviewID)
		if err != nil {
			return err
		}
		if got == nil || got.Claim != reviewer.token || got.Session != reviewer.session || got.Entry != entry ||
			got.Head != headSHA || got.Issue != stoppedReviewIssue || got.Number != 42 || got.Event != record.ReviewApprove {
			t.Fatalf("recorded approval = %+v, want the stopped reviewer's claim, session, entry, issue, pull request and exact head", got)
		}
		return nil
	})
}

func TestStoppedApprovalRetryRecoversThenReplayUsesOnlyRecordedReview(t *testing.T) {
	github := &stoppedReviewGitHub{lose: true}
	h, reviewer, _ := stoppedReviewerRound(t, github)
	service := h.handler.(StoppedApprovalSubmitter)
	ctx := t.Context()
	started := time.Now().UTC()
	req := stoppedApprovalRequest()
	if _, err := service.SubmitStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req); err == nil {
		t.Fatal("GitHub took the approval but lost the response; want an uncertain outcome")
	}
	if pending, err := service.LookupStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req, started); err != nil || pending.ReviewID != 0 {
		t.Fatalf("lookup without committed provenance = %+v, %v, want no recorded approval", pending, err)
	}
	answer, err := service.SubmitStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req)
	if err != nil || answer.ReviewID != 4201 || answer.Head != headSHA {
		t.Fatalf("retry = %+v, %v, want GitHub's first approval 4201 at %s", answer, err, headSHA)
	}
	github.mu.Lock()
	github.listFail = true
	github.mu.Unlock()
	again, err := service.LookupStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req, started)
	if err != nil || again != answer {
		t.Fatalf("lookup after commit = %+v, %v, want recorded approval %+v", again, err, answer)
	}
	req.Body = "Another approval"
	if other, err := service.LookupStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req, started); err != nil || other.ReviewID != 0 {
		t.Fatalf("lookup with another body = %+v, %v, want no recorded approval", other, err)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if len(github.posted) != 1 {
		t.Fatalf("GitHub took %d approvals, want one", len(github.posted))
	}
}

func TestStoppedApprovalRecoversAcrossRepositoryRename(t *testing.T) {
	const renamed = "other-org/widgets"
	github := &stoppedReviewGitHub{lose: true, renamedRepo: renamed}
	h, reviewer, _ := stoppedReviewerRound(t, github)
	service := h.handler.(StoppedApprovalSubmitter)
	ctx := t.Context()
	started := time.Now().UTC()
	req := stoppedApprovalRequest()
	if _, err := service.SubmitStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req); err == nil {
		t.Fatal("GitHub took the approval but lost the response")
	}
	github.mu.Lock()
	first := slices.Clone(github.listed)
	github.mu.Unlock()
	if len(first) != 1 || first[0].ID != 4201 {
		t.Fatalf("GitHub listed %+v, want the accepted approval 4201", first)
	}
	var originalKey string
	var attemptedAt time.Time
	if err := h.store.Pool().QueryRow(ctx, `select request, attempted_at from submitted_reviews where issue = $1 and review_id is null`,
		stoppedReviewIssue).Scan(&originalKey, &attemptedAt); err != nil || originalKey == "" || attemptedAt.IsZero() {
		t.Fatalf("the lost response left no pending attempt: %v", err)
	}
	recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		written, err := record.RenameIssueRepository(ctx, tx, stoppedReviewIssue, stoppedReviewRepo, renamed)
		if err == nil && (written.Rows[record.RenameTableIssues] != 1 || written.Rows[record.RenameTablePullRequests] == 0) {
			return fmt.Errorf("the rename did not move the issue and its pull request: %v", written.Rows)
		}
		return err
	})
	req.PullRequest.Repo = renamed
	answer, err := service.SubmitStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req)
	github.mu.Lock()
	posted, paths := len(github.posted), slices.Clone(github.paths)
	github.listFail = true
	github.mu.Unlock()
	if posted != 1 {
		t.Fatalf("GitHub accepted %d approvals across the rename, want one", posted)
	}
	if err != nil || answer.ReviewID != 4201 || answer.Head != headSHA {
		t.Fatalf("retry = %+v, %v, want the first approval 4201 at %s", answer, err, headSHA)
	}
	wantPaths := []string{
		"/repos/acme/widgets/pulls/42/reviews",
		"/repos/acme/widgets/pulls/42/reviews",
		"/repos/other-org/widgets/pulls/42/reviews",
		"/repos/other-org/widgets/pulls/42/reviews/4201/comments",
	}
	if !slices.Equal(paths, wantPaths) {
		t.Fatalf("GitHub routes = %v, want %v", paths, wantPaths)
	}
	var count, original int
	if err := h.store.Pool().QueryRow(ctx, `select count(*), count(*) filter (where request = $2 and repo = $3 and review_id = $4 and attempted_at = $5)
		from submitted_reviews where issue = $1`, stoppedReviewIssue, originalKey, stoppedReviewRepo, answer.ReviewID, attemptedAt).
		Scan(&count, &original); err != nil || count != 1 || original != 1 {
		t.Fatalf("stored approvals = %d total, %d under the original attempt, %v", count, original, err)
	}
	for _, repo := range []string{stoppedReviewRepo, renamed} {
		req.PullRequest.Repo = repo
		got, err := service.LookupStoppedApproval(ctx, stoppedReviewIssue, reviewer.token, reviewer.session, req, started)
		if err != nil || got != answer {
			t.Fatalf("lookup under %s = %+v, %v, want recorded approval %+v", repo, got, err, answer)
		}
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	if !slices.Equal(github.paths, wantPaths) {
		t.Fatalf("reading the committed receipt called GitHub: %v", github.paths)
	}
}
