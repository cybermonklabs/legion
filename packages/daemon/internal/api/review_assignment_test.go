package api

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// reviewAssignRoute is the route an architect assigns its tree's reviewer a pull request on.
const reviewAssignRoute = "/legion/v1/reviews/assign"

// The heads GitHub's stand-in answers, pull request 42 at sideHead, 43 at nextSideHead and 46, of
// a SHA-256 repository, at sha256SideHead, and a head it answers for neither.
const (
	sideHead       = "51de000000000000000000000000000000000042"
	nextSideHead   = "51de000000000000000000000000000000000043"
	movedOnHead    = "51de0000000000000000000000000000000000ff"
	sha256SideHead = "51de000000000000000000000000000000000000000000000000000000000046"
)

// reviewAssignGitHub answers acme/widgets' pull requests 42, 43 and 46 at their heads, and the pull
// requests the harness's records name (50 and 51), acme/gadgets' 42 and the fork pull requests 44
// (its head in outsider/widgets) and 45 (its head in a fork GitHub no longer has) at sideHead, so
// that only the route's own checks refuse those; each to the review App's token for acme alone
// (handoffTokens' lease), and every other request with a 404. Every other head lives in the base
// repository. It runs during, where it is not nil, once, inside the first read it answers: after
// the route's checks of the record, before its write.
func reviewAssignGitHub(t *testing.T, during func()) string {
	t.Helper()
	var once sync.Once
	heads := map[string]string{"/repos/acme/widgets/pulls/42": sideHead, "/repos/acme/widgets/pulls/43": nextSideHead,
		"/repos/acme/widgets/pulls/46": sha256SideHead,
		"/repos/acme/widgets/pulls/50": sideHead, "/repos/acme/widgets/pulls/51": sideHead, "/repos/acme/gadgets/pulls/42": sideHead,
		"/repos/acme/widgets/pulls/44": sideHead, "/repos/acme/widgets/pulls/45": sideHead}
	forks := map[string]string{"/repos/acme/widgets/pulls/44": `{"full_name":"outsider/widgets"}`, "/repos/acme/widgets/pulls/45": "null"}
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		head, known := heads[r.URL.Path]
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if r.Method != http.MethodGet || !known || !bearer || token != string(appauth.Review)+"-token-for-acme" {
			http.NotFound(w, r)
			return
		}
		if during != nil {
			once.Do(during)
		}
		base, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/pulls/")
		headRepo, fork := forks[r.URL.Path]
		if !fork {
			headRepo = fmt.Sprintf(`{"full_name":%q}`, base)
		}
		number := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{"number":%s,"state":"open","head":{"sha":%q,"repo":%s},"base":{"ref":"main","repo":{"full_name":%q}}}`, number, head, headRepo, base)
	}))
	t.Cleanup(github.Close)
	return github.URL
}

// newReviewAssignHarness is a server over the tree LEGION-208 with its child LEGION-209, whose
// root records its own pull request 50 of acme/widgets and whose child links pull request 51 of
// it, and whose GitHub is reviewAssignGitHub.
func newReviewAssignHarness(t *testing.T) *harness {
	t.Helper()
	return newReviewAssignHarnessDuring(t, nil)
}

// newReviewAssignHarnessDuring is newReviewAssignHarness whose GitHub runs during with the
// harness's pool, once, inside the route's GitHub read (reviewAssignGitHub).
func newReviewAssignHarnessDuring(t *testing.T, during func(pool *store.Pool)) *harness {
	t.Helper()
	return reviewAssignHarness(t, during, context.Background())
}

// newReviewAssignHarnessStopping is newReviewAssignHarness whose daemon's stop is stopping
// (Options.Stopping): the test begins the stop by cancelling it.
func newReviewAssignHarnessStopping(t *testing.T, stopping context.Context) *harness {
	t.Helper()
	return reviewAssignHarness(t, nil, stopping)
}

// reviewAssignHarness is newReviewAssignHarness whose GitHub runs during, where it is not nil, and
// whose daemon's stop is stopping.
func reviewAssignHarness(t *testing.T, during func(pool *store.Pool), stopping context.Context) *harness {
	t.Helper()
	h := newHarness(t)
	var hook func()
	if during != nil {
		hook = func() { during(h.store.Pool()) }
	}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(),
		Record: record.NewStore(), Tokens: handoffTokens{}, GitHubAPI: reviewAssignGitHub(t, hook), Stopping: stopping,
		Log: slog.New(slog.NewTextHandler(h.serverLog, nil)),
	}).Handler
	seedTree(t, h, "LEGION-208", "LEGION-209")
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 50, Branch: "legion/LEGION-208", HeadSHA: strings.Repeat("5", 40), Failing: []string{}, Generation: 1}); err != nil {
			return err
		}
		return records.ReplacePullRequestLinks(ctx, tx, "LEGION-209", []record.PullRequestLink{{Repo: "acme/widgets", Number: 51}})
	}); err != nil {
		t.Fatalf("record the tree's pull requests: %v", err)
	}
	return h
}

// reviewAssignmentOf is issue's assignment as the record holds it, nil where it holds none.
func reviewAssignmentOf(t *testing.T, h *harness, issue string) *record.ReviewAssignment {
	t.Helper()
	var assigned *record.ReviewAssignment
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		assigned, err = record.NewStore().ReviewAssignmentOf(ctx, tx, issue)
		return err
	}); err != nil {
		t.Fatalf("read the review assignment of %s: %v", issue, err)
	}
	return assigned
}

// An architect of the reviewer's tree assigns the reviewer a pull request of the issue's
// repository at a head GitHub answers for it, and a second assignment replaces the first. The
// reviewer's own grant and an architect of another tree are refused, and so is a pull request a
// record names, a head that is no full commit ID or that GitHub does not answer, a pull request
// GitHub does not know, another repository, and a request that names no pull request: each refusal
// records nothing, so the assignment standing is the last one taken.
func TestAnArchitectOfTheTreeAssignsItsReviewerAPullRequest(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func(grant string, body map[string]any) *httptest.ResponseRecorder {
		request := map[string]any{"grantId": grant, "issue": "LEGION-209", "repo": "acme/widgets", "pullRequest": 42, "head": sideHead}
		for key, value := range body {
			if value == nil {
				delete(request, key)
			} else {
				request[key] = value
			}
		}
		return h.request(http.MethodPost, reviewAssignRoute, request, nil)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
		t.Fatalf("LEGION-209's assignment before any = %+v, want none", got)
	}

	recorder := assign(architect.grant(t), nil)
	if recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("the tree architect's assignment = %d %s, want 200 {}", recorder.Code, recorder.Body)
	}
	got := reviewAssignmentOf(t, h, "LEGION-209")
	if got == nil || got.Repo != "acme/widgets" || got.Number != 42 || got.Head != sideHead || got.AssignedBy != string(architect.token) || got.AssignedAt.IsZero() {
		t.Fatalf("LEGION-209's assignment = %+v, want acme/widgets#42 at %s by %s", got, sideHead, architect.token)
	}
	recorder = assign(architect.grant(t), map[string]any{"pullRequest": 43, "head": nextSideHead})
	if recorder.Code != http.StatusOK {
		t.Fatalf("the second assignment = %d %s, want 200", recorder.Code, recorder.Body)
	}
	standing := reviewAssignmentOf(t, h, "LEGION-209")
	if standing == nil || standing.Number != 43 || standing.Head != nextSideHead {
		t.Fatalf("LEGION-209's assignment after the second = %+v, want acme/widgets#43 at %s", standing, nextSideHead)
	}

	reviewer := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleReviewer)
	foreign := newLiveClaim(t, h, "LEGION-999", claim.RoleArchitect)
	for _, tc := range []struct {
		name   string
		grant  func() string
		body   map[string]any
		status int
		code   string
	}{
		{name: "the reviewer's own grant", grant: func() string { return reviewer.grant(t) }, status: http.StatusForbidden, code: "ARCHITECT_REQUIRED"},
		{name: "an architect of another tree", grant: func() string { return foreign.grant(t) }, status: http.StatusForbidden, code: "ISSUE_OUTSIDE_TREE"},
		{name: "a pull request an issue records", body: map[string]any{"pullRequest": 50}, status: http.StatusConflict, code: "PULL_REQUEST_RECORDED"},
		{name: "a pull request an issue links", body: map[string]any{"pullRequest": 51}, status: http.StatusConflict, code: "PULL_REQUEST_RECORDED"},
		{name: "a short head", body: map[string]any{"head": sideHead[:12]}, status: http.StatusBadRequest, code: "INVALID_HEAD"},
		{name: "a head GitHub does not answer", body: map[string]any{"head": movedOnHead}, status: http.StatusConflict, code: "HEAD_NOT_CURRENT"},
		{name: "a pull request GitHub does not know", body: map[string]any{"pullRequest": 77}, status: http.StatusNotFound, code: "PULL_REQUEST_NOT_FOUND"},
		{name: "another repository", body: map[string]any{"repo": "acme/gadgets"}, status: http.StatusConflict, code: "REVIEW_REPOSITORY_MISMATCH"},
		{name: "a pull request from a fork", body: map[string]any{"pullRequest": 44}, status: http.StatusConflict, code: "PULL_REQUEST_FROM_FORK"},
		{name: "a pull request from a fork GitHub no longer has", body: map[string]any{"pullRequest": 45}, status: http.StatusConflict, code: "PULL_REQUEST_FROM_FORK"},
		{name: "no pull request", body: map[string]any{"pullRequest": 0}, status: http.StatusBadRequest, code: "INVALID_PULL_REQUEST"},
		{name: "no head", body: map[string]any{"head": nil}, status: http.StatusBadRequest, code: "MISSING_FIELD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grant := architect.grant(t)
			if tc.grant != nil {
				grant = tc.grant()
			}
			refused(t, assign(grant, tc.body), tc.status, tc.code)
			if got := reviewAssignmentOf(t, h, "LEGION-209"); !reflect.DeepEqual(got, standing) {
				t.Fatalf("LEGION-209's assignment after the refusal of %s = %+v, want the one standing, %+v", tc.name, got, standing)
			}
		})
	}
}

// A pull request of a SHA-256 repository has a head of 64 digits, and an architect of the
// reviewer's tree assigns the reviewer that pull request at that head as it assigns a SHA-1
// repository's at 40: the route takes the head GitHub answers and records it. A head one digit
// short of that format or one past it is no full commit id, which the route refuses before it
// reads GitHub or records anything (INVALID_HEAD).
func TestAnArchitectAssignsAReviewAtASHA256Head(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func(head string) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
			"repo": "acme/widgets", "pullRequest": 46, "head": head}, nil)
	}
	for _, malformed := range []string{sha256SideHead[:63], sha256SideHead + "6"} {
		refused(t, assign(malformed), http.StatusBadRequest, "INVALID_HEAD")
		if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
			t.Fatalf("LEGION-209's assignment after one at a head of %d digits = %+v, want none", len(malformed), got)
		}
	}
	if recorder := assign(sha256SideHead); recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("the assignment at a SHA-256 head = %d %s, want 200 {}", recorder.Code, recorder.Body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-209"); got == nil || got.Number != 46 || got.Head != sha256SideHead {
		t.Fatalf("LEGION-209's assignment = %+v, want acme/widgets#46 at %s", got, sha256SideHead)
	}
}

// An issue whose own pull request is open is refused an assignment, naming that pull request: its
// reviewer reviews its own pull request, which every launch reads first. Once that pull request
// merged, the issue's reviewer takes an assignment, which its launch reads before the merged row.
func TestAnAssignmentIsRefusedWhileTheIssuesOwnPullRequestIsOpen(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func() *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208",
			"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	}
	recorder := assign()
	body := recorder.Body.String()
	refused(t, recorder, http.StatusConflict, "OWN_PULL_REQUEST_OPEN")
	if !strings.Contains(body, "acme/widgets#50") {
		t.Fatalf("the refusal %s does not name LEGION-208's open pull request acme/widgets#50", body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-208"); got != nil {
		t.Fatalf("the refused assignment of LEGION-208 was recorded: %+v", got)
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 50, Branch: "legion/LEGION-208", HeadSHA: strings.Repeat("5", 40), MergeSHA: strings.Repeat("e", 40), Failing: []string{}, Generation: 1})
	}); err != nil {
		t.Fatalf("merge LEGION-208's pull request: %v", err)
	}
	if recorder := assign(); recorder.Code != http.StatusOK {
		t.Fatalf("the assignment of LEGION-208 once its own pull request merged = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-208"); got == nil || got.Number != 42 || got.Head != sideHead {
		t.Fatalf("LEGION-208's assignment once its own pull request merged = %+v, want acme/widgets#42 at %s", got, sideHead)
	}
}

// recordWrite runs fn in a transaction of pool, as another writer of the record would.
func recordWrite(t *testing.T, pool *store.Pool, fn func(ctx context.Context, tx pgx.Tx, records record.Store) error) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, records)
	}); err != nil {
		t.Errorf("write the record: %v", err)
	}
}

// An assignment is of the generation its architect's authority was read at. A next change of
// LEGION-209 (its generation's clear, as StartNextChange runs it, and the generation raised) that
// lands while the route reads GitHub leaves no assignment for the new generation's reviewer to
// read: the route refuses it, REVIEW_ASSIGNMENT_STALE. The control, with nothing landing during
// the read, records the assignment.
func TestAnAssignmentRacingANextChangeIsRefused(t *testing.T) {
	nextChange := func(pool *store.Pool) {
		recordWrite(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			issue, err := records.Issue(ctx, tx, "LEGION-209")
			if err != nil {
				return err
			}
			if err := records.ClearChangeGeneration(ctx, tx, "LEGION-209", issue.Generation); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "update issues set generation = generation + 1 where key = 'LEGION-209'")
			return err
		})
	}
	for _, tc := range []struct {
		name   string
		during func(*store.Pool)
	}{{name: "control: nothing lands during the read"}, {name: "a next change lands during the read", during: nextChange}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarnessDuring(t, tc.during)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
			got := reviewAssignmentOf(t, h, "LEGION-209")
			if tc.during == nil {
				if recorder.Code != http.StatusOK || got == nil {
					t.Fatalf("control: the route answered %d %s and LEGION-209's assignment is %+v; want 200 and the assignment", recorder.Code, recorder.Body, got)
				}
				return
			}
			if got != nil {
				t.Fatalf("after a next change of LEGION-209 inside the route (answered %d %s), its new generation's reviewer reads the old run's assignment %+v",
					recorder.Code, strings.TrimSpace(recorder.Body.String()), *got)
			}
			refused(t, recorder, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
		})
	}
}

// A record that lands while the route reads GitHub refuses the assignment as one standing before
// would, and nothing is recorded: LEGION-208 linking acme/widgets#42 (PULL_REQUEST_RECORDED), and
// LEGION-209 opening its own pull request (OWN_PULL_REQUEST_OPEN). The control is
// TestAnAssignmentRacingANextChangeIsRefused's, which records with nothing landing.
func TestAnAssignmentRacingARecordOfItsPullRequestIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, tx pgx.Tx, records record.Store) error
		code  string
	}{
		{name: "LEGION-208 links the pull request", code: "PULL_REQUEST_RECORDED", write: func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 42}})
		}},
		{name: "LEGION-209 opens its own pull request", code: "OWN_PULL_REQUEST_OPEN", write: func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "acme/widgets",
				Number: 60, Branch: "legion/LEGION-209", HeadSHA: strings.Repeat("6", 40), Failing: []string{}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarnessDuring(t, func(pool *store.Pool) { recordWrite(t, pool, tc.write) })
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
			if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
				t.Fatalf("after %s inside the route (answered %d %s), LEGION-209 holds the assignment %+v",
					tc.name, recorder.Code, strings.TrimSpace(recorder.Body.String()), *got)
			}
			refused(t, recorder, http.StatusConflict, tc.code)
		})
	}
}

// An assignment is of the run of the tree it was written in, too. A re-admission of the tree's
// root that lands while the route reads GitHub, as admission's readmit makes it (the root's
// generation and tree run raised, then ClearTreeGeneration over the old run), leaves LEGION-209
// its own generation, so the member's generation alone binds the assignment to nothing that
// moved: the route refuses it, REVIEW_ASSIGNMENT_STALE, and the new run reads none. The control
// is TestAnAssignmentRacingANextChangeIsRefused's, which records with nothing landing.
func TestAnAssignmentRacingATreeReadmissionIsRefused(t *testing.T) {
	readmit := func(pool *store.Pool) {
		recordWrite(t, pool, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			root, err := records.Issue(ctx, tx, "LEGION-208")
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update issues set generation = generation + 1, tree_generation = generation + 1 where key = 'LEGION-208'"); err != nil {
				return err
			}
			_, err = records.ClearTreeGeneration(ctx, tx, "LEGION-208", root.Generation,
				func(context.Context, pgx.Tx, string, record.KeptDecisions, []record.QueuedChanges) error { return nil })
			return err
		})
	}
	h := newReviewAssignHarnessDuring(t, readmit)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if got := reviewAssignmentOf(t, h, "LEGION-209"); got != nil {
		t.Fatalf("after a re-admission of LEGION-208 inside the route (answered %d %s), its new run's reviewer of LEGION-209 reads the old run's assignment %+v",
			recorder.Code, strings.TrimSpace(recorder.Body.String()), *got)
	}
	refused(t, recorder, http.StatusConflict, "REVIEW_ASSIGNMENT_STALE")
}

// movedHeadRefusal is the refusal of the launch of a reviewer whose assigned pull request GitHub
// answers at another head, past the bound of the wait for a new assignment, as the daemon's
// readReviewBase gives it: a supervise.AssignedHeadMoved, which fails the claim under
// supervise.CauseAssignedHeadMoved (the daemon's
// TestAnAssignedReviewerWhosePullRequestMovedFailsAtTheKeepsBound holds its own failure to that
// cause). otherRefusal is a launch the runtime refused for any other cause, and quotedRefusal one
// whose text quotes the moved head's clause but whose cause is another: the refusal of a role file
// whose front matter's mode is that clause, as the daemon's resolveRepositoryRole wraps
// prompts.ParseRepositoryRole's error.
var (
	movedHeadRefusal = &supervise.AssignedHeadMoved{Refusal: fmt.Sprintf("GitHub answers acme/widgets#42 at head %q, not at %s, the head its "+
		"architect assigned this reviewer, and no new assignment came within 3h5m0s of the launch, so the reviewer does not launch: %s",
		movedOnHead, sideHead, reviewround.MovedHeadFix)}
	otherRefusal = errors.New("the runtime refused the launch")
)

// quotedRefusal is the role file's refusal the doc above names: ParseRepositoryRole refuses a mode
// that is the moved head's clause, and quotes it.
func quotedRefusal(t *testing.T) error {
	t.Helper()
	_, err := prompts.ParseRepositoryRole("---\nmode: " + reviewround.MovedHeadFix + "\n---\nbody\n")
	if err == nil || !strings.Contains(err.Error(), reviewround.MovedHeadFix) {
		t.Fatalf("setup: a role file whose mode is the moved head's clause parsed to %v, want a refusal that quotes it", err)
	}
	return fmt.Errorf("the repository role file of legion-legion-legion-209-reviewer: %w", err)
}

// failedReviewer is the reviewer of issue, of tree, failed on the refusal of a reviewer whose
// assigned pull request moved (movedHeadRefusal), the one failure the route retries.
func failedReviewer(t *testing.T, h *harness, tree, issue string) (*supervise.Machine, claim.Token) {
	t.Helper()
	return failedReviewerOn(t, h, tree, issue, movedHeadRefusal)
}

// failedReviewerOn is the reviewer of issue, of tree, failed on its launch budget: the runtime
// refused each of the harness's three launches with refusal, so the claim's window of failed
// launches is full and its failure ends with refusal's text.
func failedReviewerOn(t *testing.T, h *harness, tree, issue string, refusal error) (*supervise.Machine, claim.Token) {
	t.Helper()
	token, err := claim.NewToken(testProject, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", tree, err)
	}
	refusedLaunch := fake.SpawnResult{Err: refusal}
	h.runtime.ScriptSpawn(refusedLaunch, refusedLaunch, refusedLaunch)
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{Token: token, Project: testProject, Tree: tree, Issue: issue,
		Role: claim.RoleReviewer, State: supervise.StateQueued}, "role prompt")
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	_ = m.Handle(h.ctx, supervise.RequestSpawn{Claim: token})
	if c := m.Claim(); c.State != supervise.StateFailed || len(c.LaunchFailureTimes) != 3 || !strings.HasSuffix(c.Failure, refusal.Error()) {
		t.Fatalf("setup: the reviewer is %s counting the failed launches %v, failed %q; want failed with the harness's limit of three on %q",
			c.State, c.LaunchFailureTimes, c.Failure, refusal)
	}
	return m, token
}

// crashedReviewer is the reviewer of issue, of tree, failed as a crash-looping one fails: its
// process came up, died, and the runtime refused each relaunch, so the claim failed on the death
// (supervise.CauseDied), whose relaunches spent the launch budget.
func crashedReviewer(t *testing.T, h *harness, tree, issue string) (*supervise.Machine, claim.Token) {
	t.Helper()
	m, token := crashedReviewerOn(t, h, tree, issue, errors.New("the runtime refused the relaunch"))
	if c := m.Claim(); c.FailureCause != supervise.CauseDied {
		t.Fatalf("setup: the reviewer whose process died failed %q for %q; want failed for %q", c.Failure, c.FailureCause, supervise.CauseDied)
	}
	return m, token
}

// crashedReviewerOn is the reviewer of issue, of tree, whose process came up and died, and each
// of whose relaunches was refused with refusal until the launch budget ran out, so the claim failed.
func crashedReviewerOn(t *testing.T, h *harness, tree, issue string, refusal error) (*supervise.Machine, claim.Token) {
	t.Helper()
	token, _ := h.launchIn(tree, issue, claim.RoleReviewer)
	h.ready(token, "ses_reviewer", 1)
	refused := fake.SpawnResult{Err: refusal}
	h.runtime.ScriptSpawn(refused, refused, refused)
	h.runtime.ScriptResume(refused, refused, refused)
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	_ = m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *m.Claim().Locator, Kind: runtime.Gone}})
	if c := m.Claim(); c.State != supervise.StateFailed {
		t.Fatalf("setup: the reviewer whose process died and whose relaunches were refused is %s, failed %q for %q; want failed",
			c.State, c.Failure, c.FailureCause)
	}
	return m, token
}

// launchesOf counts every start the harness's runtime was asked for, fresh or resumed.
func launchesOf(h *harness) int {
	return len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume"))
}

// The architect's assignment is its fix for a reviewer that failed on an assigned pull request's
// moved head, so the route that records it retries a reviewer of the issue that failed on that
// refusal: the claim's window of failed launches is emptied and the workflow's retry launches it at
// once, with no controller's step. An assignment the route refuses retries nothing.
func TestAnAssignmentRetriesTheIssuesFailedReviewer(t *testing.T) {
	for _, tc := range []struct {
		name, head string
		retries    bool
	}{
		{name: "an assignment the route records", head: sideHead, retries: true},
		{name: "control: an assignment the route refuses, HEAD_NOT_CURRENT", head: movedOnHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
			spawns := len(h.runtime.CallsOf("Spawn"))
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": tc.head}, nil)
			got := m.Claim()
			if !tc.retries {
				refused(t, recorder, http.StatusConflict, "HEAD_NOT_CURRENT")
				if got.State != supervise.StateFailed || len(h.runtime.CallsOf("Spawn")) != spawns {
					t.Fatalf("a refused assignment left %s %s after %d launches, want it failed, launched no more", token, got.State, len(h.runtime.CallsOf("Spawn"))-spawns)
				}
				return
			}
			if recorder.Code != http.StatusOK {
				t.Fatalf("the assignment = %d %s, want 200", recorder.Code, recorder.Body)
			}
			if got.State == supervise.StateFailed || got.Locator == nil || len(got.LaunchFailureTimes) != 0 || len(h.runtime.CallsOf("Spawn")) != spawns+1 {
				t.Fatalf("after the assignment %s is %s over %+v counting the failed launches %v, launched %d more times; want it launched once at once, counting none",
					token, got.State, got.Locator, got.LaunchFailureTimes, len(h.runtime.CallsOf("Spawn"))-spawns)
			}
		})
	}
}

// The route retries a failed reviewer only where it failed on the refusal the assignment fixes,
// which the claim records as its cause (supervise.CauseAssignedHeadMoved), read off the refusal's
// type and never off its text. A reviewer that failed for any other cause — a crash loop, whose
// process died until the relaunches ran out, a launch the runtime refused, or a launch refused for
// a role file whose mode quotes the moved head's clause, which a text check reads as the moved head
// — is left as it stands however often its architect assigns it: its window of failed launches is
// not emptied, nothing is launched, and the claim stays failed on the failure it had, for the
// retries every failed worker has. Each assignment is still recorded. The controls: the route
// that retried a reviewer failed for any cause relaunches all three, and the route that read the
// failure's text for the clause relaunches the third.
func TestAnAssignmentLeavesAReviewerThatFailedForAnotherCause(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failed func(t *testing.T, h *harness) *supervise.Machine
	}{
		{name: "a crash-looping reviewer", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := crashedReviewer(t, h, "LEGION-208", "LEGION-209")
			return m
		}},
		{name: "a reviewer whose launches the runtime refused", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := failedReviewerOn(t, h, "LEGION-208", "LEGION-209", otherRefusal)
			return m
		}},
		{name: "a reviewer whose launch error quotes the moved head's clause", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := failedReviewerOn(t, h, "LEGION-208", "LEGION-209", quotedRefusal(t))
			if failure := m.Claim().Failure; !strings.Contains(failure, reviewround.MovedHeadFix) {
				t.Fatalf("setup: the reviewer's failure %q does not quote the moved head's clause", failure)
			}
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarness(t)
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			m := tc.failed(t, h)
			before, launches := m.Claim(), launchesOf(h)
			if before.FailureCause == supervise.CauseAssignedHeadMoved {
				t.Fatalf("setup: the reviewer failed %q for the moved head's cause", before.Failure)
			}
			for _, assigned := range []struct {
				number int
				head   string
			}{{42, sideHead}, {43, nextSideHead}, {42, sideHead}} {
				recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
					"repo": "acme/widgets", "pullRequest": assigned.number, "head": assigned.head}, nil)
				if recorder.Code != http.StatusOK {
					t.Fatalf("the assignment of #%d = %d %s, want 200", assigned.number, recorder.Code, recorder.Body)
				}
				if got := reviewAssignmentOf(t, h, "LEGION-209"); got == nil || got.Number != assigned.number || got.Head != assigned.head {
					t.Fatalf("after the assignment of #%d at %s the record holds %+v", assigned.number, assigned.head, got)
				}
				got := m.Claim()
				if got.State != supervise.StateFailed || got.Failure != before.Failure || got.FailureCause != before.FailureCause ||
					!reflect.DeepEqual(got.LaunchFailureTimes, before.LaunchFailureTimes) || launchesOf(h) != launches {
					t.Fatalf("after the assignment of #%d the reviewer is %s, failed %q for %q, counting the failed launches %v, launched %d more times; "+
						"want it left failed %q for %q, counting %v, launched no more",
						assigned.number, got.State, got.Failure, got.FailureCause, got.LaunchFailureTimes, launchesOf(h)-launches,
						before.Failure, before.FailureCause, before.LaunchFailureTimes)
				}
			}
		})
	}
}

// A reviewer an operator stopped is retired, and stays so: the route retries a failed reviewer and
// no other, even one that failed on the moved head before the operator stopped it and so still
// carries that failure (supervise.Claim.FailureCause's doc). The assignment is recorded and nothing
// is launched. The control is the route whose guard took a retired claim too
// (supervise.FailedOrRetired), as the machine's retry row does: it relaunches the stopped reviewer.
func TestAnAssignmentLeavesAReviewerTheOperatorStopped(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop %s = %d, want 200; body %s", token, recorder.Code, recorder.Body)
	}
	before, launches := m.Claim(), launchesOf(h)
	if before.State != supervise.StateRetired || before.FailureCause != supervise.CauseAssignedHeadMoved {
		t.Fatalf("setup: the stopped reviewer is %s, failed %q; want retired, still carrying the moved head's failure", before.State, before.Failure)
	}
	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment = %d %s, recorded %+v; want 200 and recorded", recorder.Code, recorder.Body, reviewAssignmentOf(t, h, "LEGION-209"))
	}
	if got := m.Claim(); got.State != supervise.StateRetired || launchesOf(h) != launches {
		t.Fatalf("after the assignment the stopped reviewer is %s, launched %d more times; want it retired, launched no more", got.State, launchesOf(h)-launches)
	}
}

// The route's retry is a start a route asks for, so it answers once the start is under way, as
// every such route does (startUnderWay, dispatch://INFRA-5649 R4): a start that hangs on its pod
// holds no architect. The route answers 200 within the bound while the reviewer's start still
// hangs, the reviewer was written launching, and once the start is let go the reviewer is
// launched, once. The control is the route that waited for the whole start (Machine.Handle): it
// answers nothing until the start is let go.
func TestAnAssignmentAnswersWhileTheReviewersStartRuns(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	spawns := len(h.runtime.CallsOf("Spawn"))
	hung := hangStarts(t, h, nil)

	recorder := answerWithinTime(t, "the assignment that retries the failed reviewer", 5*time.Second, func() *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
			"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	})
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment = %d %s, want 200 and recorded", recorder.Code, recorder.Body)
	}
	if state := m.View().Claim.State; state != supervise.StateLaunching {
		t.Fatalf("while its start hangs the reviewer reads %s, want launching", state)
	}

	hung.release()
	got := startEnded(h, token)
	if got.State == supervise.StateFailed || got.Locator == nil || len(got.LaunchFailureTimes) != 0 || len(h.runtime.CallsOf("Spawn")) != spawns+1 {
		t.Fatalf("once its start was let go the reviewer is %s over %+v counting the failed launches %v, launched %d more times; want it launched once, counting none",
			got.State, got.Locator, got.LaunchFailureTimes, len(h.runtime.CallsOf("Spawn"))-spawns)
	}
}

// A daemon that is stopping begins no start (startUnderWay's stopRefusal), and the route's retry
// is one. The assignment is recorded, the reviewer stays failed and nothing is launched, and the
// route answers 503 DAEMON_STOPPING naming the stop's refusal, as the controller's retry answers
// it, so the architect knows the retry did not run and assigns again once the daemon is back. The
// controls: the route that posted the retry past that check launches the reviewer while the daemon
// stops; the route that answered 200 for the refused retry fails the answer.
func TestAStoppingDaemonRefusesTheAssignmentsRetry(t *testing.T) {
	stopping, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	h := newReviewAssignHarnessStopping(t, stopping)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, _ := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	launches := launchesOf(h)
	stop()

	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment while the daemon stops recorded nothing; answered %d %s", recorder.Code, recorder.Body)
	}
	body := recorder.Body.String()
	refused(t, recorder, http.StatusServiceUnavailable, "DAEMON_STOPPING")
	for _, said := range []string{"the daemon is stopping", "is recorded", "assign it again"} {
		if !strings.Contains(body, said) {
			t.Errorf("the stop's answer %s does not say %q", body, said)
		}
	}
	if got := m.Claim(); got.State != supervise.StateFailed || launchesOf(h) != launches {
		t.Fatalf("while the daemon stops the assignment left the reviewer %s, launched %d more times; want it failed, launched no more",
			got.State, launchesOf(h)-launches)
	}
	if logged := h.serverLog.String(); !strings.Contains(logged, "the daemon is stopping") {
		t.Errorf("the server logged no refusal of the retry for the daemon's stop:\n%s", logged)
	}
}

// A reviewer whose process died, and each of whose relaunches was then refused on the moved head,
// fails under the moved head's cause, not the death's: the last refusal is the one the
// architect's assignment fixes, and the failure's sentence names that fix, so the route retries
// it and it runs again. (The relaunches the setup scripted and the death left unused are refused
// first, so the count of starts is not read.) The control is failLaunch keeping the death's pending
// cause first: the reviewer fails `died`, and the route leaves it failed.
func TestAnAssignmentRetriesAReviewerWhoseRelaunchAfterADeathMetAMovedHead(t *testing.T) {
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, _ := crashedReviewerOn(t, h, "LEGION-208", "LEGION-209", movedHeadRefusal)
	before, launches := m.Claim(), launchesOf(h)
	if before.FailureCause != supervise.CauseAssignedHeadMoved {
		t.Errorf("the reviewer whose relaunch after a death met the moved head failed for %q, want %q", before.FailureCause, supervise.CauseAssignedHeadMoved)
	}
	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the assignment = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := startEnded(h, m.Claim().Token); got.State == supervise.StateFailed || got.Locator == nil || launchesOf(h) == launches {
		t.Fatalf("after the assignment the reviewer is %s over %+v, started %d more times; want it running again", got.State, got.Locator, launchesOf(h)-launches)
	}
}

// An older caller is never served `assigned_head_moved`: its reader takes the cause fields with a
// closed list of the words before reviewAssignmentContract and refuses the whole state body for
// another. Through the whole issue shaping (shapeIssue, every row of valueStrips), a caller at the
// cyber-policy entry and one at the release just before this entry are served `launch_refused` in
// its place, and a caller at this entry keeps the word. The cyber-policy entry's one row of the
// strip holds back every cause word a later entry adds, so this entry adds no row of its own. The
// control is failureCauseStandIn without the word's row: both older callers are served
// `unrecorded`.
func TestAnOlderCallerIsServedLaunchRefusedForTheMovedHead(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "LEGION-209", Architect: &ClaimView{Session: "ses_architect", State: "failed",
		Failure: &ClaimFailureView{Cause: supervise.CauseAssignedHeadMoved, Detail: "launch failures ran out: GitHub answers another head"}}}
	for _, tc := range []struct {
		name     string
		contract int
		want     supervise.FailureCause
	}{
		{"a caller at the cyber-policy entry", entryNumber(cyberPolicyContract), supervise.CauseLaunchRefused},
		{"a caller at the release before this entry", entryNumber(reviewAssignmentContract) - 1, supervise.CauseLaunchRefused},
		{"a caller at this entry", entryNumber(reviewAssignmentContract), supervise.CauseAssignedHeadMoved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := shapeIssue(issue, tc.contract, tc.contract, nil)
			if got.Architect == nil || got.Architect.Failure == nil || got.Architect.Failure.Cause != tc.want {
				t.Fatalf("a caller at contract %d is served the failed architect %+v, want its cause %q", tc.contract, got.Architect, tc.want)
			}
			if issue.Architect.Failure.Cause != supervise.CauseAssignedHeadMoved {
				t.Fatalf("the shaping rewrote the source issue's cause to %q", issue.Architect.Failure.Cause)
			}
		})
	}
}
