package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const reviewAssignRoute = "/legion/v1/reviews/assign"

const (
	sideHead     = "51de000000000000000000000000000000000042"
	nextSideHead = "51de000000000000000000000000000000000043"
	movedOnHead  = "51de0000000000000000000000000000000000ff"
	// sha256SideHead is the head of a pull request of a SHA-256 repository, 64 digits.
	sha256SideHead = "51de000000000000000000000000000000000000000000000000000000000046"
)

func reviewAssignGitHub(t *testing.T, during func()) string {
	t.Helper()
	var once sync.Once
	heads := map[string]string{"/repos/acme/widgets/pulls/42": sideHead, "/repos/acme/widgets/pulls/43": nextSideHead,
		"/repos/acme/widgets/pulls/50": sideHead, "/repos/acme/widgets/pulls/51": sideHead, "/repos/acme/gadgets/pulls/42": sideHead,
		"/repos/acme/widgets/pulls/44": sideHead, "/repos/acme/widgets/pulls/45": sideHead, "/repos/acme/widgets/pulls/46": sha256SideHead}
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
		_, _ = fmt.Fprintf(w, `{"number":%s,"state":"open","head":{"sha":%q,"repo":%s},"base":{"ref":"main","repo":{"full_name":%q}}}`, number, head, headRepo, base)
	}))
	t.Cleanup(github.Close)
	return github.URL
}

func newReviewAssignHarness(t *testing.T) *harness {
	t.Helper()
	return newReviewAssignHarnessDuring(t, nil)
}

func newReviewAssignHarnessDuring(t *testing.T, during func(pool *store.Pool)) *harness {
	t.Helper()
	return reviewAssignHarness(t, during, context.Background())
}

func newReviewAssignHarnessStopping(t *testing.T, stopping context.Context) *harness {
	t.Helper()
	return reviewAssignHarness(t, nil, stopping)
}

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

func TestAssignedDeliveredReviewPromptCarriesItsPinnedScope(t *testing.T) {
	t.Parallel()
	const reviewerAgent = "reviewer"
	for _, tc := range []struct {
		name        string
		inputAuthor claim.Agent
		targets     []string
	}{
		{"both targets", "implementer", []string{plan.DefaultTask + " at " + headSHA, "dependency at " + sideHead}},
		{"reviewer authored the dependency", reviewerAgent, []string{plan.DefaultTask + " at " + headSHA}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			assignedDeliveredFixture(t, h, "implementer", assignedIssue, tc.inputAuthor, false)
			recordWrite(t, h.store.Pool(), func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				if err := records.SetJoinedHeads(ctx, tx, assignedIssue, 1, "dependency", nextSideHead, nil); err != nil {
					return err
				}
				pins := map[string]string{"dependency": sideHead, "work:dependency": nextSideHead}
				answer := map[string]string{"dependency": sideHead, "work:dependency": nextSideHead,
					"attestation:dependency:peer:2": sideHead, record.HeadReadKey(plan.DefaultTask): headSHA}
				joined := record.ReadAnswered(answer, plan.DefaultTask, pins)
				return records.SetJoinedHeads(ctx, tx, assignedIssue, 1, plan.DefaultTask, headSHA, joined)
			})
			architect := newLiveClaim(t, h, assignedIssue, claim.RoleArchitect)
			response := h.request(http.MethodPost, reviewAssignRoute, ReviewAssignRequest{
				GrantID: architect.grant(t), Issue: assignedIssue, Repo: assignedRepo, PullRequest: 42, Head: headSHA,
			}, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("assign the delivered review = %d %s, want 200", response.Code, response.Body)
			}
			saved := reviewAssignmentOf(t, h, assignedIssue)
			if saved == nil || saved.Delivered == nil || saved.Head != headSHA || saved.AssignedBy != string(architect.token) {
				t.Fatalf("the architect's delivered review at %s was not saved: %+v", headSHA, saved)
			}
			var payload []byte
			row := saved.Delivered.Entry
			if err := h.store.Pool().QueryRow(t.Context(), `select payload from outbox
				where id = $1 and issue = $2 and kind = 'supervise'`, row, assignedIssue).Scan(&payload); err != nil {
				t.Fatal(err)
			}
			var start record.SuperviseRequest
			if err := json.Unmarshal(payload, &start); err != nil {
				t.Fatal(err)
			}
			reviewer := untaskedClaim(t, h, assignedIssue, claim.RoleReviewer)
			if start.Op != "start" || !start.DeliveredReview || start.Role != claim.RoleReviewer ||
				start.Claim != reviewer.token || start.Claim != saved.Delivered.Worker ||
				start.Tree != assignedIssue || start.Generation != saved.Generation {
				t.Fatalf("outbox entry %d does not start the assigned reviewer: %+v", row, start)
			}
			if key, named := start.Agent.Key(); !named || key != reviewerAgent {
				t.Fatalf("outbox entry %d starts agent %q, want the fixture's named agent %q", row, start.Agent, reviewerAgent)
			}
			conn := fake.NewConn()
			id := record.OutboxDeliveryID(row)
			holdingTask(t, h, reviewer, supervise.RequestDeliver{ID: id, Row: row, Entry: row, Task: start.Task,
				Phase: phase.Reviewing, Generation: start.Generation, Role: start.Role, Agent: start.Agent})
			machine := machineOf(t, reviewer)
			h.conns.Register(reviewer.token, conn)
			if err := machine.Handle(t.Context(), supervise.StreamHello{Claim: reviewer.token, Generation: machine.Claim().Generation}); err != nil {
				t.Fatalf("connect the reviewer to the worker stream: %v", err)
			}
			machine.Wait()
			sent := conn.Prompts()
			if len(sent) != 1 || sent[0].DeliveryID != id || !strings.Contains(sent[0].Message, start.Task) {
				t.Fatalf("worker prompts = %+v, want the task of outbox entry %d", sent, row)
			}
			prompt := sent[0].Message
			t.Logf("outbox entry %d sent to %s:\n%s", row, start.Claim, prompt)
			if !slices.ContainsFunc(strings.Split(prompt, "\n"), func(line string) bool {
				return strings.Contains(line, headSHA) && strings.Contains(line, assignedRepo+"#42")
			}) {
				t.Errorf("worker prompt does not bind %s#42 to delivered head %s", assignedRepo, headSHA)
			}
			for _, want := range []struct {
				section string
				items   []string
			}{
				{"Recorded join input pins", []string{"dependency at " + sideHead, "work:dependency at " + nextSideHead}},
				{"Assigned implementation targets", tc.targets},
			} {
				_, section, found := strings.Cut(prompt, "\n\n"+want.section+"\n\n")
				list, _, ended := strings.Cut(section, "\n\n")
				items := strings.Split(list, "\n")
				for index, item := range items {
					items[index] = strings.TrimPrefix(item, "- ")
				}
				if !found || !ended || !slices.Equal(items, want.items) {
					t.Errorf("worker prompt %s = %q, want %q", want.section, items, want.items)
				}
			}
			if !strings.Contains(prompt, "failed_tasks") || !strings.Contains(prompt, "handoff_complete") {
				t.Error("worker prompt does not name failed_tasks for the handoff_complete tool")
			}
		})
	}
}

func TestAnArchitectAssignsItsReviewerAPullRequestOfASHA256Repository(t *testing.T) {
	t.Parallel()
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func(head string) *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute,
			map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209", "repo": "acme/widgets", "pullRequest": 46, "head": head}, nil)
	}
	for _, cut := range []string{sha256SideHead[:40], sha256SideHead[:63], strings.ToUpper(sha256SideHead)} {
		if recorder := assign(cut); recorder.Code == http.StatusOK {
			t.Errorf("an assignment at %q, no whole commit ID of the pull request's head, = %d %s, want a refusal", cut, recorder.Code, recorder.Body)
		}
	}
	if recorder := assign(sha256SideHead); recorder.Code != http.StatusOK || strings.TrimSpace(recorder.Body.String()) != "{}" {
		t.Fatalf("the assignment at the 64-digit head %s = %d %s, want 200 {}", sha256SideHead, recorder.Code, recorder.Body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-209"); got == nil || got.Number != 46 || got.Head != sha256SideHead {
		t.Fatalf("LEGION-209's assignment = %+v, want acme/widgets#46 at %s", got, sha256SideHead)
	}
}

func TestAnArchitectOfTheTreeAssignsItsReviewerAPullRequest(t *testing.T) {
	t.Parallel()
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

	for _, number := range []int{50, 51} {
		if recorder := assign(architect.grant(t), map[string]any{"pullRequest": number}); recorder.Code != http.StatusOK {
			t.Fatalf("assign the recorded or linked pull request #%d = %d %s, want 200", number, recorder.Code, recorder.Body)
		}
		if got := reviewAssignmentOf(t, h, "LEGION-209"); got == nil || got.Number != number || got.Head != sideHead {
			t.Fatalf("LEGION-209's assignment = %+v, want acme/widgets#%d at %s", got, number, sideHead)
		}
	}
}

func TestAnAssignmentIsRecordedWhileTheIssuesOwnPullRequestIsOpen(t *testing.T) {
	t.Parallel()
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	assign := func() *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-208",
			"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	}
	if recorder := assign(); recorder.Code != http.StatusOK {
		t.Fatalf("the assignment while LEGION-208's own pull request is open = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := reviewAssignmentOf(t, h, "LEGION-208"); got == nil || got.Number != 42 || got.Head != sideHead || got.OwnPullRequest != 50 {
		t.Fatalf("the assignment = %+v, want acme/widgets#42 at %s beside #50", got, sideHead)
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
	if got := reviewAssignmentOf(t, h, "LEGION-208"); got == nil || got.Number != 42 || got.Head != sideHead || got.OwnPullRequest != 50 {
		t.Fatalf("LEGION-208's assignment once its own pull request merged = %+v, want acme/widgets#42 at %s", got, sideHead)
	}
}

func recordWrite(t *testing.T, pool *store.Pool, fn func(ctx context.Context, tx pgx.Tx, records record.Store) error) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, tx, records)
	}); err != nil {
		t.Errorf("write the record: %v", err)
	}
}

func TestAnAssignmentRacingANextChangeIsRefused(t *testing.T) {
	t.Parallel()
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

func TestAnAssignmentIsRecordedWhenALinkOrOwnPullRequestAppearsDuringIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, tx pgx.Tx, records record.Store) error
		own   int
	}{
		{name: "LEGION-208 links the pull request", write: func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.ReplacePullRequestLinks(ctx, tx, "LEGION-208", []record.PullRequestLink{{Repo: "acme/widgets", Number: 42}})
		}},
		{name: "LEGION-209 opens its own pull request", own: 60, write: func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "acme/widgets",
				Number: 60, Branch: "legion/LEGION-209", HeadSHA: strings.Repeat("6", 40), Failing: []string{}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newReviewAssignHarnessDuring(t, func(pool *store.Pool) { recordWrite(t, pool, tc.write) })
			architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
			recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
				"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
			got := reviewAssignmentOf(t, h, "LEGION-209")
			if recorder.Code != http.StatusOK || got == nil || got.Number != 42 || got.Head != sideHead || got.OwnPullRequest != tc.own {
				t.Fatalf("assignment while the record changes = %d %s, stored %+v; want 200 and acme/widgets#42 at %s beside own pull request %d",
					recorder.Code, recorder.Body, got, sideHead, tc.own)
			}
		})
	}
}

func TestAnAssignmentRacingATreeReadmissionIsRefused(t *testing.T) {
	t.Parallel()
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

var (
	movedHeadRefusal = &supervise.AssignedHeadMoved{Refusal: fmt.Sprintf("GitHub answers acme/widgets#42 at head %q, not at %s, the head its "+
		"architect assigned this reviewer, and no new assignment came within 3h5m0s of the launch, so the reviewer does not launch: %s",
		movedOnHead, sideHead, reviewround.MovedHeadFix)}
	errOtherRefusal = errors.New("the runtime refused the launch")
)

func quotedRefusal(t *testing.T) error {
	t.Helper()
	_, err := prompts.ParseRepositoryRole("---\nmode: " + reviewround.MovedHeadFix + "\n---\nbody\n")
	if err == nil || !strings.Contains(err.Error(), reviewround.MovedHeadFix) {
		t.Fatalf("setup: a role file whose mode is the moved head's clause parsed to %v, want a refusal that quotes it", err)
	}
	return fmt.Errorf("the repository role file of legion-legion-legion-209-reviewer: %w", err)
}

func failedReviewer(t *testing.T, h *harness, tree, issue string) (*supervise.Machine, claim.Token) {
	t.Helper()
	return failedReviewerOn(t, h, tree, issue, movedHeadRefusal)
}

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
		Role: claim.RoleReviewer, State: supervise.StateQueued})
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

func crashedReviewer(t *testing.T, h *harness, tree, issue string) (*supervise.Machine, claim.Token) {
	t.Helper()
	m, token := crashedReviewerOn(t, h, tree, issue, errors.New("the runtime refused the relaunch"))
	if c := m.Claim(); c.FailureCause != supervise.CauseDied {
		t.Fatalf("setup: the reviewer whose process died failed %q for %q; want failed for %q", c.Failure, c.FailureCause, supervise.CauseDied)
	}
	return m, token
}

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

func launchesOf(h *harness) int {
	return len(h.runtime.CallsOf("Spawn")) + len(h.runtime.CallsOf("Resume"))
}

func TestAnAssignmentRetriesTheIssuesFailedReviewer(t *testing.T) {
	t.Parallel()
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

func TestAnAssignmentLeavesAReviewerThatFailedForAnotherCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed func(t *testing.T, h *harness) *supervise.Machine
	}{
		{name: "a crash-looping reviewer", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := crashedReviewer(t, h, "LEGION-208", "LEGION-209")
			return m
		}},
		{name: "a reviewer whose launches the runtime refused", failed: func(t *testing.T, h *harness) *supervise.Machine {
			m, _ := failedReviewerOn(t, h, "LEGION-208", "LEGION-209", errOtherRefusal)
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

func TestAnAssignmentLeavesAReviewerTheOperatorStopped(t *testing.T) {
	t.Parallel()
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil); recorder.Code != http.StatusOK {
		t.Fatalf("stop %s = %d, want 200; body %s", token, recorder.Code, recorder.Body)
	}
	before, launches := m.Claim(), launchesOf(h)
	if before.State != supervise.StateQueued || before.FailureCause != supervise.CauseAssignedHeadMoved {
		t.Fatalf("setup: the stopped reviewer is %s, failed %q; want queued, still carrying the moved head's failure", before.State, before.Failure)
	}
	recorder := h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
		"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment = %d %s, recorded %+v; want 200 and recorded", recorder.Code, recorder.Body, reviewAssignmentOf(t, h, "LEGION-209"))
	}
	if got := m.Claim(); got.State != supervise.StateQueued || launchesOf(h) != launches {
		t.Fatalf("after the assignment the stopped reviewer is %s, launched %d more times; want it queued, launched no more", got.State, launchesOf(h)-launches)
	}
}

func TestAnAssignmentAnswersWhileTheReviewersStartRuns(t *testing.T) {
	t.Parallel()
	h := newReviewAssignHarness(t)
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	m, token := failedReviewer(t, h, "LEGION-208", "LEGION-209")
	spawns := len(h.runtime.CallsOf("Spawn"))
	hung := hangStarts(t, h, nil)

	recorder := answerWithin(t, "the assignment that retries the failed reviewer", func() *httptest.ResponseRecorder {
		return h.request(http.MethodPost, reviewAssignRoute, map[string]any{"grantId": architect.grant(t), "issue": "LEGION-209",
			"repo": "acme/widgets", "pullRequest": 42, "head": sideHead}, nil)
	})
	if recorder.Code != http.StatusOK || reviewAssignmentOf(t, h, "LEGION-209") == nil {
		t.Fatalf("the assignment = %d %s, want 200 and recorded", recorder.Code, recorder.Body)
	}
	if state := m.View().State; state != supervise.StateLaunching {
		t.Fatalf("while its start hangs the reviewer reads %s, want launching", state)
	}

	hung.release()
	got := startEnded(h, token)
	if got.State == supervise.StateFailed || got.Locator == nil || len(got.LaunchFailureTimes) != 0 || len(h.runtime.CallsOf("Spawn")) != spawns+1 {
		t.Fatalf("once its start was let go the reviewer is %s over %+v counting the failed launches %v, launched %d more times; want it launched once, counting none",
			got.State, got.Locator, got.LaunchFailureTimes, len(h.runtime.CallsOf("Spawn"))-spawns)
	}
}

func TestAStoppingDaemonRefusesTheAssignmentsRetry(t *testing.T) {
	t.Parallel()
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

func TestAnAssignmentRetriesAReviewerWhoseRelaunchAfterADeathMetAMovedHead(t *testing.T) {
	t.Parallel()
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
