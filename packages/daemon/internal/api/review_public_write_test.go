package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const reviewPrivateFixture = "zebracorn-fixture"

const reviewPrivateRules = `[[rules]]
id = "review-fixture"
regex = '''(?i)zebracorn[-]fixture'''
`

const reviewWriteHead = "2222222222222222222222222222222222222222"

type reviewWriteRig struct {
	h        *harness
	reviewer liveClaim
	repo     string
	writes   atomic.Int64
	posted   githubReviewCreate
	listed   []githubReview
	comments []ReviewComment
}

func newReviewWriteRig(t *testing.T, repo string, adjust ...func(*Options)) *reviewWriteRig {
	t.Helper()
	rig := &reviewWriteRig{repo: repo, listed: []githubReview{}}
	destination := repo
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			rig.writes.Add(1)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/" + destination:
			io.WriteString(w, `{"visibility":"public"}`)
		case "GET /repos/" + destination + "/pulls/42/reviews":
			json.NewEncoder(w).Encode(rig.listed)
		case "GET /repos/" + destination + "/pulls/42/reviews/4204/comments":
			json.NewEncoder(w).Encode(rig.comments)
		case "POST /repos/" + destination + "/pulls/42/reviews":
			if err := json.NewDecoder(r.Body).Decode(&rig.posted); err != nil {
				t.Errorf("decode the review GitHub received: %v", err)
				http.Error(w, "invalid review", http.StatusBadRequest)
				return
			}
			fmt.Fprintf(w, `{"id":4204,"user":{"login":"legion-reviewer[bot]"},"body":%q,"state":"COMMENTED","commit_id":%q,"submitted_at":"2026-12-29T00:00:00Z"}`,
				rig.posted.Body, rig.posted.CommitID)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}})
	rig.h, _, _ = newArchitectHarnessGating(t, nil, nil, nil, func(opts *Options) {
		opts.Tokens, opts.GitHubAPI = tokenSource{}, github
		for _, change := range adjust {
			change(opts)
		}
		if opts.Serving != nil {
			destination = opts.Serving(ghrepo.MustParse(repo)).String()
		}
	})
	seedIssueOn(t, rig.h, "LEGION-208", phase.Planning, repo)
	architect := newLiveClaim(t, rig.h, "LEGION-208", claim.RoleArchitect)
	rig.reviewer = untaskedClaim(t, rig.h, "LEGION-208", claim.RoleReviewer)
	rig.reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:review-write", Task: "Review the pull request.", Generation: 1,
		Phase: phase.Reviewing, Entry: 1, Role: claim.RoleReviewer, PlanTask: "default"})
	if err := store.TransactScoped(t.Context(), rig.h.store.Pool(), "seed a review write", treelock.ForIssues("LEGION-208"), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{Issue: "LEGION-208", Repo: repo, Number: 42,
			Branch: claim.IssueBranch("LEGION-208"), Base: "main", State: record.PullRequestOpen, HeadSHA: reviewWriteHead}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into step_starts (issue,generation,task,kind,attempt,claim,started_at,run,entry,branch,role,pr_repo,pr_number,start_commit)
			values ($1,1,'default','step',row(4,1)::retained_attempt,$2,now(),'open',1,$3,'reviewer',$4,42,$5)`, "LEGION-208", rig.reviewer.token, claim.IssueBranch("LEGION-208"), repo, reviewWriteHead); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into review_assignments (issue,generation,tree_generation,own_pull_request,repo,number,head,assigned_by,assigned_at)
			select key,generation,tree_generation,42,$2,42,$3,$4,now() from issues where key=$1`, "LEGION-208", repo, reviewWriteHead, architect.token)
		return err
	}); err != nil {
		t.Fatalf("seed the review write: %v", err)
	}
	return rig
}

func reviewWriteEnvironment(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, name := range []string{leakguard.CheckVar, leakguard.CheckerVar, leakguard.BytecodeCheckerVar, leakguard.RulesFileVar} {
		t.Setenv(name, "")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	bin := filepath.Join(home, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	path := filepath.Join(home, "private-names.toml")
	if err := os.WriteFile(path, []byte(reviewPrivateRules), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(leakguard.PrivateNamesConfigVar, path)
}

func (rig *reviewWriteRig) request(body string, comments []ReviewComment) ReviewSubmitRequest {
	return ReviewSubmitRequest{GrantID: rig.reviewer.grant(rig.h.t), Head: reviewWriteHead, Event: record.ReviewComment,
		Body: body, Comments: comments, PullRequest: &ReviewPullRequest{Repo: rig.repo, Number: 42}}
}

func (rig *reviewWriteRig) submit(req ReviewSubmitRequest) *httptest.ResponseRecorder {
	rig.h.t.Helper()
	return rig.h.requestUnsettled(http.MethodPost, "/legion/v1/reviews/submit", req, http.Header{
		"Content-Type": {"application/json"}, pluginContractHeader: {"426"},
	})
}

func (rig *reviewWriteRig) retry(t *testing.T, req ReviewSubmitRequest) record.SubmittedReview {
	t.Helper()
	attempted := time.Now().UTC().Add(-3 * time.Minute)
	submitted := record.SubmittedReview{Issue: "LEGION-208", Repo: rig.repo, Number: 42, Head: req.Head, Event: req.Event,
		Claim: rig.reviewer.token, Session: rig.reviewer.session, Entry: 1, RecordedAt: attempted, AttemptedAt: &attempted, Before: []int64{}}
	submitted.Request = reviewRequestKey(submitted, req)
	if err := store.TransactScoped(t.Context(), rig.h.store.Pool(), "seed a retried review write", treelock.ForIssues("LEGION-208"), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := record.NewStore().StartSubmittedReview(ctx, tx, submitted); err != nil {
			return err
		}
		return record.NewStore().SetSubmittedReviewAttempt(ctx, tx, submitted)
	}); err != nil {
		t.Fatalf("seed the retried review: %v", err)
	}
	return submitted
}

func (rig *reviewWriteRig) refuses(t *testing.T, req ReviewSubmitRequest, status int, code, field, reason string) {
	t.Helper()
	answer := rig.submit(req)
	t.Logf("submit_review status=%d GitHub writes=%d", answer.Code, rig.writes.Load())
	if got := rig.writes.Load(); got != 0 {
		t.Fatalf("refused review made %d GitHub writes, want zero", got)
	}
	message := refused(t, answer, status, code)
	if !strings.Contains(message, field) || !strings.Contains(message, reason) {
		t.Fatalf("refusal = %q, want field %s and reason %s", message, field, reason)
	}
	if strings.Contains(message, reviewPrivateFixture) {
		t.Fatalf("the refusal echoed the private-name fixture: %q", message)
	}
}

func TestReviewPublicWritePrivateNames(t *testing.T) {
	reviewWriteEnvironment(t)
	for _, repo := range []string{"cybermonklabs/legion", "sjawhar/legion"} {
		for _, retry := range []bool{false, true} {
			for _, field := range []string{"body", "comments[0].body", "comments[1].body"} {
				t.Run(fmt.Sprintf("%s/retry=%t/%s", repo, retry, field), func(t *testing.T) {
					rig := newReviewWriteRig(t, repo)
					body := "Reviewed the requested head."
					comments := []ReviewComment{{Path: "example.go", Line: 1, Body: "First finding."}, {Path: "example.go", Line: 2, Side: "RIGHT", Body: "Second finding."}}
					switch field {
					case "body":
						body = "Do not publish " + reviewPrivateFixture
					case "comments[0].body":
						comments[0].Body = reviewPrivateFixture
					case "comments[1].body":
						comments[1].Body = reviewPrivateFixture
					}
					req := rig.request(body, comments)
					if retry {
						rig.retry(t, req)
					}
					rig.refuses(t, req, http.StatusUnprocessableEntity, "REVIEW_TEXT_REFUSED", field, "private-name rules match")
				})
			}
		}
	}
	for _, retry := range []bool{false, true} {
		for _, field := range []string{"body", "comments[0].body", "comments[1].body", "footer"} {
			t.Run(fmt.Sprintf("configured shared checker/retry=%t/%s", retry, field), func(t *testing.T) {
				const marker = "shared-review-fixture"
				refuses := marker
				body := "Reviewed the requested head."
				comments := []ReviewComment{{Path: "example.go", Line: 1, Body: "First finding."}, {Path: "example.go", Line: 2, Body: "Second finding."}}
				switch field {
				case "body":
					body = marker
				case "comments[0].body":
					comments[0].Body = marker
				case "comments[1].body":
					comments[1].Body = marker
				case "footer":
					refuses = "<!-- legion:"
				}
				checker := filepath.Join(t.TempDir(), "public-leak-check.sh")
				script := "#!/bin/sh\ncase \"$*\" in *'" + refuses + "'*) echo 'LEAK CHECK: refusing: shared fixture'; exit 3 ;; esac\nexit 0\n"
				if err := os.WriteFile(checker, []byte(script), 0o700); err != nil {
					t.Fatal(err)
				}
				t.Setenv(leakguard.CheckVar, checker)
				rig := newReviewWriteRig(t, "cybermonklabs/legion")
				req := rig.request(body, comments)
				if retry {
					rig.retry(t, req)
				}
				refusedField := field
				if field == "footer" {
					refusedField = "body"
				}
				rig.refuses(t, req, http.StatusUnprocessableEntity, "REVIEW_TEXT_REFUSED", refusedField, "shared fixture")
			})
		}
	}
}

func TestReviewPublicWriteKeepsDestinationAndReplay(t *testing.T) {
	reviewWriteEnvironment(t)
	for _, tc := range []struct {
		name, repo, body string
	}{
		{"valid Legion review with no shared check", "cybermonklabs/legion", "Reviewed the requested head."},
		{"private-name policy does not cover another repository", "acme/widgets", reviewPrivateFixture},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repository := ghrepo.MustParse(tc.repo)
			if !ghrepo.IsLegion(repository.Owner(), repository.Name()) {
				t.Setenv(leakguard.PrivateNamesConfigVar, filepath.Join(t.TempDir(), "missing"))
			}
			rig := newReviewWriteRig(t, tc.repo)
			comments := []ReviewComment{{Path: "example.go", Line: 2, Side: "LEFT", Body: "A public inline finding."}}
			req := rig.request(tc.body, comments)
			for range 2 {
				answer := rig.submit(req)
				if answer.Code != http.StatusOK {
					t.Fatalf("submit_review = %d %s, want 200", answer.Code, answer.Body)
				}
				var response ReviewSubmitResponse
				decodeInto(t, answer, &response)
				if response.ReviewID != 4204 || response.Head != reviewWriteHead || rig.writes.Load() != 1 {
					t.Fatalf("submit_review = %+v with %d GitHub writes, want review 4204 at %s written once", response, rig.writes.Load(), reviewWriteHead)
				}
			}
			if rig.posted.CommitID != reviewWriteHead || rig.posted.Event != "COMMENT" || !strings.HasPrefix(rig.posted.Body, tc.body+"\n\n<!-- legion: ") || !reflect.DeepEqual(rig.posted.Comments, comments) {
				t.Fatalf("GitHub received %+v, want the reviewed head, comment event, body with its footer and unchanged inline comments", rig.posted)
			}
			var assigned int
			if err := rig.h.store.Pool().QueryRow(t.Context(), `select count(*) from review_assignments where issue=$1`, "LEGION-208").Scan(&assigned); err != nil || assigned != 0 {
				t.Fatalf("assignments after the confirmed review = %d, %v; want zero", assigned, err)
			}
		})
	}
}

func TestReviewPublicWriteSetupFailure(t *testing.T) {
	reviewWriteEnvironment(t)
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			t.Setenv(leakguard.PrivateNamesConfigVar, filepath.Join(t.TempDir(), "missing"))
			rig := newReviewWriteRig(t, "cybermonklabs/legion")
			req := rig.request("Reviewed the requested head.", nil)
			if retry {
				rig.retry(t, req)
			}
			rig.refuses(t, req, http.StatusServiceUnavailable, "REVIEW_TEXT_CHECK_FAILED", "body", "is missing")
		})
		t.Run(fmt.Sprintf("configured shared checker/retry=%t", retry), func(t *testing.T) {
			t.Setenv(leakguard.CheckVar, filepath.Join(t.TempDir(), "missing"))
			rig := newReviewWriteRig(t, "cybermonklabs/legion")
			req := rig.request("Reviewed the requested head.", nil)
			if retry {
				rig.retry(t, req)
			}
			rig.refuses(t, req, http.StatusServiceUnavailable, "REVIEW_TEXT_CHECK_FAILED", "body", "")
		})
	}
}

func TestReviewPublicWriteUsesServingRepository(t *testing.T) {
	reviewWriteEnvironment(t)
	rig := newReviewWriteRig(t, "acme/previous", func(opts *Options) {
		opts.Serving = func(ghrepo.Repository) ghrepo.Repository {
			return ghrepo.MustParse("cybermonklabs/legion")
		}
	})
	req := rig.request(reviewPrivateFixture, nil)
	rig.refuses(t, req, http.StatusUnprocessableEntity, "REVIEW_TEXT_REFUSED", "body", "private-name rules match")
}

func TestReviewPublicWriteRecoversWithoutWriting(t *testing.T) {
	reviewWriteEnvironment(t)
	rig := newReviewWriteRig(t, "cybermonklabs/legion")
	req := rig.request("Reviewed the requested head.", []ReviewComment{{Path: "example.go", Line: 1, Body: "A public inline finding."}})
	submitted := rig.retry(t, req)
	review := githubReview{ID: 4204, CommitID: reviewWriteHead, Body: reviewPostBody(submitted, req.Body), State: "COMMENTED",
		SubmittedAt: time.Now().UTC()}
	review.User.Login = "legion-reviewer[bot]"
	rig.listed, rig.comments = []githubReview{review}, req.Comments
	t.Setenv(leakguard.PrivateNamesConfigVar, filepath.Join(t.TempDir(), "missing"))
	for range 2 {
		answer := rig.submit(req)
		if answer.Code != http.StatusOK {
			t.Fatalf("recovered review = %d %s, want 200", answer.Code, answer.Body)
		}
		var response ReviewSubmitResponse
		decodeInto(t, answer, &response)
		if response.ReviewID != review.ID || response.Head != reviewWriteHead || rig.writes.Load() != 0 {
			t.Fatalf("recovered review = %+v with %d GitHub writes, want review %d at %s without a write", response, rig.writes.Load(), review.ID, reviewWriteHead)
		}
	}
}
