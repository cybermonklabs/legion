package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// closeRun is one run of a close row: when it runs, after the first, and what it answers.
type closeRun struct {
	after time.Duration
	// answers is "error" (a failure that is no wait), "wait" (a wait until the stored attempt and
	// the settle wait, and no request after the read of the pull request), "refusal" (the rules'
	// refusal) or "nil".
	answers string
}

// A task pull request's close comment is written once, whatever answer of GitHub's was lost: the
// row keys the comment before it sends it, ends the comment with the key's hidden marker, and a run
// after a send whose outcome is not known waits closeCommentSettle from that send, then reads the
// pull request's comments for the marker before it sends again. The pull request #1 is open and
// the row closes it with `Merged in #2.`. A comment GitHub refused (422) is no unknown outcome, and
// a comment the private-name rules refuse is checked before the key is admitted, so it reads and
// sends nothing and keeps no row. A pull request a person closed after a send whose answer was
// lost gets no further comment, no read and no close.
func TestACloseCommentWhoseAnswerWasLostIsWrittenOnce(t *testing.T) {
	t.Parallel()
	settled := closeCommentSettle + time.Second
	for _, tc := range []struct {
		name         string
		commentFault *closingFault
		closeFault   *closingFault
		// behind is how far GitHub's clock is behind the runner's.
		behind time.Duration
		// rules runs the fixture's private-name rules, and the comment names the fixture's host.
		rules bool
		// closedByAPerson closes #1 before the last run.
		closedByAPerson bool
		runs            []closeRun
		comments        int
		posts, lists    int
		patches         int
	}{
		{
			name:         "taken, answer lost",
			commentFault: &closingFault{taken: true},
			runs:         []closeRun{{0, "error"}, {10 * time.Second, "wait"}, {settled, "nil"}},
			comments:     1, posts: 1, lists: 1, patches: 1,
		},
		{
			name:         "taken, answer lost, GitHub's clock 50 s behind",
			commentFault: &closingFault{taken: true},
			behind:       50 * time.Second,
			runs:         []closeRun{{0, "error"}, {10 * time.Second, "wait"}, {settled, "nil"}},
			comments:     1, posts: 1, lists: 1, patches: 1,
		},
		{
			name:         "taken late",
			commentFault: &closingFault{taken: true, lag: 20 * time.Second},
			runs:         []closeRun{{0, "error"}, {10 * time.Second, "wait"}, {settled, "nil"}},
			comments:     1, posts: 1, lists: 1, patches: 1,
		},
		{
			name:         "not taken",
			commentFault: &closingFault{status: http.StatusBadGateway},
			runs:         []closeRun{{0, "error"}, {settled, "nil"}},
			comments:     1, posts: 2, lists: 1, patches: 1,
		},
		{
			name:       "comment written, close answered 502",
			closeFault: &closingFault{status: http.StatusBadGateway},
			runs:       []closeRun{{0, "error"}, {10 * time.Second, "nil"}},
			comments:   1, posts: 1, lists: 0, patches: 2,
		},
		{
			name:         "comment refused 422",
			commentFault: &closingFault{status: http.StatusUnprocessableEntity},
			runs:         []closeRun{{0, "error"}, {10 * time.Second, "nil"}},
			comments:     1, posts: 2, lists: 0, patches: 1,
		},
		{
			name:            "closed by a person after the lost answer",
			commentFault:    &closingFault{taken: true},
			closedByAPerson: true,
			runs:            []closeRun{{0, "error"}, {10 * time.Second, "wait"}, {settled, "nil"}},
			comments:        1, posts: 1, lists: 0, patches: 0,
		},
		{
			name:     "a comment the rules refuse",
			rules:    true,
			runs:     []closeRun{{0, "refusal"}, {settled, "refusal"}},
			comments: 0, posts: 0, lists: 0, patches: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "a"})
			t0 := time.Now().UTC().Truncate(time.Second)
			clock := clocktest.New(t0)
			closing := &closingGitHub{now: clock.Now, behind: tc.behind, commentFault: tc.commentFault, closeFault: tc.closeFault}
			rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"))
			rig.runner.now = clock.Now
			comment := "Merged in #2."
			if tc.rules {
				rules, err := leakguard.LoadRules([]byte(leakguardtest.Rules))
				if err != nil {
					t.Fatalf("compile the fixture rules: %v", err)
				}
				rig.runner.privateNameRules = rules
				comment = "Merged in " + leakguardtest.RulesHost
			}
			key := record.CloseCommentKey("acme/widgets", 1, comment)
			row := mustOutboxRow(t, taskBranchIssue.Key, record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation, Numbers: []int{1}, Comment: comment}, t0)

			for i, run := range tc.runs {
				clock.Set(t0.Add(run.after))
				if tc.closedByAPerson && i == len(tc.runs)-1 {
					person := githubrest.Client{Token: "a-person", API: githubrest.RepositoryAPI(rig.runner.githubAPI, ghrepo.MustParse("acme/widgets"))}
					if err := person.Patch(context.Background(), "/pulls/1", map[string]string{"state": "closed"}, nil); err != nil {
						t.Fatalf("a person closes #1: %v", err)
					}
				}
				before := len(closing.requests())

				err := rig.runner.execute(context.Background(), row)

				during := closing.requests()[before:]
				var refused *leakguard.Refusal
				until, waits := wait.UntilAt(err)
				switch run.answers {
				case "nil":
					if err != nil {
						t.Fatalf("run %d, at t0+%v = %v, want nil", i+1, run.after, err)
					}
				case "error":
					if err == nil || errors.Is(err, wait.ErrWaiting) {
						t.Fatalf("run %d, at t0+%v = %v, want a failure that is no wait", i+1, run.after, err)
					}
				case "refusal":
					if !errors.As(err, &refused) {
						t.Fatalf("run %d, at t0+%v = %v, want the rules' refusal", i+1, run.after, err)
					}
				case "wait":
					if !waits || !until.Equal(t0.Add(closeCommentSettle)) {
						t.Fatalf("run %d, at t0+%v = %v (until %v, %t), want a wait until the first send and %v, %v", i+1, run.after, err, until, waits, closeCommentSettle, t0.Add(closeCommentSettle))
					}
					if want := []string{"GET /repos/acme/widgets/pulls/1"}; !slices.Equal(during, want) {
						t.Fatalf("run %d, at t0+%v, asked GitHub for %q, want only the read of the pull request: %q", i+1, run.after, during, want)
					}
				default:
					t.Fatalf("run %d names the answer %q, which the test does not know", i+1, run.answers)
				}
			}

			var bodies []string
			for range tc.comments {
				bodies = append(bodies, comment+ghbranch.CommentMarker(key[:16]))
			}
			if got := closing.bodies(1); !slices.Equal(got, bodies) {
				t.Errorf("the comments on #1 = %q, want %q", got, bodies)
			}
			posts, patches := 0, 0
			for _, call := range closing.calls() {
				if strings.HasPrefix(call, "comment ") {
					posts++
				}
				if call == "close #1 with implement-app-token-for-acme" {
					patches++
				}
			}
			if posts != tc.posts || closing.listed() != tc.lists || patches != tc.patches {
				t.Errorf("GitHub received %d comments, %d reads of the comments and %d closes by the row, want %d, %d and %d: %q",
					posts, closing.listed(), patches, tc.posts, tc.lists, tc.patches, closing.calls())
			}
			if refused := closing.refusedSinces(); len(refused) != 0 {
				t.Errorf("the reads of the comments named the since %q, which is no RFC 3339 time", refused)
			}
			if state := rig.pullRequestStates()[1]; tc.rules != (state == "open") {
				t.Errorf("#1 on GitHub stands %s, want it closed unless the rules refused its comment", state)
			}
			var rows int
			if err := rig.pool.QueryRow(context.Background(), `select count(*) from close_comments where key = $1`, key).Scan(&rows); err != nil {
				t.Fatalf("read the close comment's row: %v", err)
			}
			if wantRows := map[bool]int{true: 0, false: 1}[tc.rules]; rows != wantRows {
				t.Errorf("close_comments holds %d rows of the comment's key, want %d", rows, wantRows)
			}
		})
	}
}

// A configured rename moves the name the daemon writes to before the rename pass writes the issue,
// so a close retried in that gap must key its comment as it did before the rename: the key names
// the repository the issue's record names, which the pass rewrites together with the key. #1 is
// open; the first run writes its comment and its close answers 502. A rename of acme/widgets to
// acme/gadgets is configured, the pass has not run, and the fake serves the new name as the old
// one. The retry finds the comment written and closes #1, so #1 holds one comment. The fault it
// catches is a key of the served name, under which the retry admits a new key and writes again.
func TestACloseCommentRetriedUnderARenameIsWrittenOnce(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	closing := &closingGitHub{closeFault: &closingFault{status: http.StatusBadGateway}}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"))
	moved := func(r *http.Request) {
		r.URL.Path = strings.Replace(r.URL.Path, "/repos/acme/gadgets/", "/repos/acme/widgets/", 1)
	}
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) { moved(r); closing.closed(r) },
		Handle: func(w http.ResponseWriter, r *http.Request) {
			moved(r)
			if !closing.handle(w, r) && !rig.github.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
		}})
	row := mustOutboxRow(t, taskBranchIssue.Key, record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation,
		Numbers: []int{1}, Comment: "Merged in #2."}, time.Now())
	if err := rig.runner.execute(context.Background(), row); err == nil {
		t.Fatal("the run whose close answered 502 = nil, want its failure")
	}
	rig.runner.repositories = newRepositories("LEGION", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gadgets")))

	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the retry under the configured rename: %v", err)
	}

	if got := closing.bodies(1); len(got) != 1 {
		t.Errorf("the comments on #1 = %q, want one", got)
	}
	if state := rig.pullRequestStates()[1]; state != "closed" {
		t.Errorf("#1 on GitHub stands %s, want closed", state)
	}
}

// A send whose outcome is not known, whose row the rename pass moves to the new name before the read,
// is found by the marker it was sent with: the row keeps that marker across the pass, and the read
// looks for it, not for the new key's. #1 is open; GitHub takes the first comment and its answer is
// lost. The repository is renamed from acme/widgets to acme/gadgets, and the pass writes the issue
// and its close comment. The next run, after the settle wait, finds the comment and closes #1, so
// #1 holds one comment. The fault it catches is a read for the new key's marker, which misses the
// comment sent under the old one and sends it again.
func TestAnUnresolvedCloseCommentMovedByTheRenamePassIsFoundByItsMarker(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, plannedTask{id: "a"})
	t0 := time.Now().UTC().Truncate(time.Second)
	clock := clocktest.New(t0)
	closing := &closingGitHub{now: clock.Now, commentFault: &closingFault{taken: true}}
	rig.pullRequestsOnGitHub(t, closing, rig.branch(t, "a"))
	rig.runner.now = clock.Now
	moved := func(r *http.Request) {
		r.URL.Path = strings.Replace(r.URL.Path, "/repos/acme/gadgets/", "/repos/acme/widgets/", 1)
	}
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{
		Record: func(r *http.Request) { moved(r); closing.closed(r) },
		Handle: func(w http.ResponseWriter, r *http.Request) {
			moved(r)
			if !closing.handle(w, r) && !rig.github.Handler(w, r) {
				githubtest.Unexpected(t, w, r)
			}
		}})
	row := mustOutboxRow(t, taskBranchIssue.Key, record.TaskPullRequestsClose{Generation: taskBranchIssue.Generation,
		Numbers: []int{1}, Comment: "Merged in #2."}, t0)
	if err := rig.runner.execute(context.Background(), row); err == nil || errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the run whose comment's answer was lost = %v, want a failure that is no wait", err)
	}
	rig.runner.repositories = newRepositories("LEGION", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gadgets")))
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		written, err := record.RenameIssueRepository(ctx, tx, taskBranchIssue.Key, "acme/widgets", "acme/gadgets")
		if err == nil && written.Rows[record.RenameTableCloseComments] != 1 {
			t.Errorf("the rename pass moved %d close comments of %s, want 1", written.Rows[record.RenameTableCloseComments], taskBranchIssue.Key)
		}
		return err
	}); err != nil {
		t.Fatalf("the rename pass writes %s: %v", taskBranchIssue.Key, err)
	}
	clock.Set(t0.Add(closeCommentSettle + time.Second))

	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the run after the settle wait and the rename pass: %v", err)
	}

	if got := closing.bodies(1); len(got) != 1 {
		t.Errorf("the comments on #1 = %q, want one", got)
	}
	if state := rig.pullRequestStates()[1]; state != "closed" {
		t.Errorf("#1 on GitHub stands %s, want closed", state)
	}
}

// An outcome is unknown only where the request may have reached GitHub and GitHub's answer says
// nothing of it: a 5xx or a 408, or no answer at all. A 4xx is GitHub's refusal, and a refusal or a
// setup failure of the private-name rules sent nothing, so neither is unknown, however it is wrapped.
func TestWriteOutcomeUnknown(t *testing.T) {
	t.Parallel()
	refusal := &leakguard.Refusal{What: "the write", Lines: []string{"a private name"}}
	setup := &leakguard.SetupFailure{What: "the write", Why: "the rule engine failed", Err: context.DeadlineExceeded}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"502", &githubrest.Answer{Method: http.MethodPost, Status: http.StatusBadGateway}, true},
		{"408", &githubrest.Answer{Method: http.MethodPost, Status: http.StatusRequestTimeout}, true},
		{"422", &githubrest.Answer{Method: http.MethodPost, Status: http.StatusUnprocessableEntity}, false},
		{"403 rate limit", &githubrest.Answer{Method: http.MethodPost, Status: http.StatusForbidden, RateLimited: true, Budget: githubrest.BudgetSecondary}, false},
		{"no answer", fmt.Errorf("POST /issues/1/comments: %w", context.DeadlineExceeded), true},
		{"a rules refusal", refusal, false},
		{"a rules setup failure", setup, false},
		{"a wrapped rules refusal", fmt.Errorf("comment on #1: %w", refusal), false},
		{"a wrapped rules setup failure", fmt.Errorf("comment on #1: %w", setup), false},
	} {
		if got := writeOutcomeUnknown(tc.err); got != tc.want {
			t.Errorf("writeOutcomeUnknown(%s) = %t, want %t", tc.name, got, tc.want)
		}
	}
}
