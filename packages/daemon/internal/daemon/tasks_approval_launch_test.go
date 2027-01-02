package daemon

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestOnlyANewPullHeadMakesTheDaemonRelaunchThePlannedPasses runs one plan per case through the
// daemon and the controlled runtime: join delivers pull request N at head H, review and test attest
// join at H, and accept needs both. After every pass stands and the merger's slot is ready, one
// GitHub event comes. A new head (a commit by the implementer with two GitHub approvals after it, a
// force-push of the same tree, a rebase onto a moved main, a commit by the reviewing agent, a
// commit by a person) makes Dispatch return join, and the daemon launches join, review, test and
// accept again, once each, at the new head. A new base branch, a dismissed approval and a request
// for changes make the daemon launch nothing, and every original receipt stands. Then the merger
// merges the pull request at its current head, and a signed pull_request webhook of the merge goes
// to a real Envoy listener. A merge into main is protected: Dispatch finalizes it with that head and
// merge commit, takes the merger's report and delivers join's current attempt. In case 4 the merge
// goes into release: Dispatch finalizes it as not protected, refuses the merger's report of it and
// does not deliver join's attempt.
func TestOnlyANewPullHeadMakesTheDaemonRelaunchThePlannedPasses(t *testing.T) {
	t.Parallel()
	for _, c := range []approvalLaunchCase{
		{name: "case1_implementer_commit_then_github_approvals", pushed: true, event: func(s *approvalLaunchScenario) string {
			moved := s.commitOnHead(approvalLaunchImplementer, "Finish the change\n\nLegion-Role: implementer", "own.txt")
			for i, reviewer := range []string{"dispatch-review[bot]", "alice"} {
				s.recordReview(strings.TrimSuffix(reviewer, "[bot]"), int64(9001+i), "APPROVED", moved)
			}
			s.requireReviews(moved, "APPROVED", 2)
			return moved
		}, after: func(s *approvalLaunchScenario, moved string) {
			s.requireReviews(moved, "APPROVED", 2)
		}},
		{name: "case2_force_push_of_the_same_tree", pushed: true, event: func(s *approvalLaunchScenario) string {
			same := s.git("commit-tree", s.head+"^{tree}", "-p", s.base, "-m", "Push the same change again")
			if same == s.head || s.git("rev-parse", same+"^{tree}") != s.git("rev-parse", s.head+"^{tree}") {
				s.r.t.Fatalf("the force-pushed commit %s is not a new commit with the tree of %s", same, s.head)
			}
			s.moveHead(same)
			return same
		}},
		{name: "case3_rebase_after_main_moves", pushed: true, event: func(s *approvalLaunchScenario) string {
			main := s.r.repo.Commit(s.r.t, "main", map[string]string{"main-moved.txt": "main moved\n"}, "Move main")
			if _, err := s.provider.Exec(s.r.t.Context(), `update merge_window_repositories set base_sha = $1 where repo = $2`, main, liveRepo); err != nil {
				s.r.t.Fatalf("record the moved main %s: %v", main, err)
			}
			tree, _, _ := strings.Cut(s.git("merge-tree", "--write-tree", main, s.head), "\n")
			rebased := s.git("commit-tree", tree, "-p", main, "-m", "Rebase the change onto main")
			if s.git("rev-parse", rebased+"^") != main || s.r.ancestor(s.head, rebased) {
				s.r.t.Fatalf("the rebased commit %s does not sit on main %s apart from %s", rebased, main, s.head)
			}
			s.moveHead(rebased)
			return rebased
		}},
		{name: "case4_base_branch_becomes_release", event: func(s *approvalLaunchScenario) string {
			s.moveBase("release")
			return s.head
		}},
		{name: "case5_person_approval_dismissed", setup: func(s *approvalLaunchScenario) {
			s.recordReview("carol", 9101, "APPROVED", s.head)
		}, event: func(s *approvalLaunchScenario) string {
			s.dismissReview("carol")
			s.requireReviews(s.head, "DISMISSED", 1)
			return s.head
		}},
		{name: "case6_other_reviewer_requests_changes", event: func(s *approvalLaunchScenario) string {
			s.recordReview("dave", 9201, "CHANGES_REQUESTED", s.head)
			s.requireReviews(s.head, "CHANGES_REQUESTED", 1)
			return s.head
		}},
		{name: "case7_reviewing_agent_commit", pushed: true, event: func(s *approvalLaunchScenario) string {
			return s.commitOnHead(approvalLaunchReviewer, "Rename the helper the review named\n\nLegion-Role: reviewer", "review.txt")
		}},
		{name: "case10_person_commit_without_trailer", pushed: true, event: func(s *approvalLaunchScenario) string {
			return s.commitOnHead(approvalLaunchPerson, "Fix a word by hand", "person.txt")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newApprovalLaunchScenario(t)
			if c.setup != nil {
				c.setup(s)
			}
			s.passAll()
			moved := c.event(s)
			if c.pushed {
				s.requireRelaunchedAt(moved)
			} else {
				s.requireNothingRelaunched()
			}
			if c.after != nil {
				c.after(s, moved)
			}
			s.land(moved)
		})
	}
}

type approvalLaunchCase struct {
	name   string
	pushed bool
	setup  func(s *approvalLaunchScenario)
	event  func(s *approvalLaunchScenario) string
	after  func(s *approvalLaunchScenario, moved string)
}

type approvalLaunchAuthor struct{ name, email string }

var (
	approvalLaunchImplementer = approvalLaunchAuthor{"Implementer agent", "implementer@agents.example.com"}
	approvalLaunchReviewer    = approvalLaunchAuthor{"Reviewer agent", "reviewer@agents.example.com"}
	approvalLaunchPerson      = approvalLaunchAuthor{"A person", "person@example.com"}
)

var approvalLaunchTasks = []string{"join", "review", "test", "accept"}

var approvalLaunchRoles = map[string]claim.Role{
	"join": claim.RoleImplementer, "review": claim.RoleReviewer, "test": claim.RoleTester, "accept": "acceptance",
}

type approvalLaunchScenario struct {
	r        *tasksRig
	client   *dispatch.HTTPClient
	provider *pgx.Conn
	listener *idleRigListener
	branch   string
	base     string
	head     string
	pull     int
	first    map[string]attestationTask
	receipts map[string]report.Receipt
	starts   map[claim.Role]int

	mu          sync.Mutex
	pullBase    string
	baseMovedAt time.Time
}

func newApprovalLaunchScenario(t *testing.T) *approvalLaunchScenario {
	t.Helper()
	origin := t.TempDir()
	worker := startApprovalConflictWorker(t, origin)
	var listener *idleRigListener
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "approval-launch", "ENVOY_WEBHOOKS=github",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
		r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowAnySHA1InWant", "true")
		served := filepath.Join(origin, filepath.FromSlash(liveRepo)+".git")
		if err := os.MkdirAll(filepath.Dir(served), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(r.repo.Dir(), served); err != nil {
			t.Fatal(err)
		}
	}, "DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s", "DISPATCH_MERGE_WINDOW_WORKER_URL="+worker)
	s := &approvalLaunchScenario{r: r, client: client, listener: listener, branch: claim.IssueBranch(r.key) + ".join",
		first: map[string]attestationTask{}, receipts: map[string]report.Receipt{}}
	s.base = r.repo.Head(t, "main")
	s.head = r.repo.Commit(t, s.branch, map[string]string{"join.txt": "the delivered change\n"}, "Deliver the change")
	s.provider, s.pull = attestationPull(r, s.branch, s.head, s.base)
	if _, err := s.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, s.base); err != nil {
		t.Fatalf("record main's head %s: %v", s.base, err)
	}
	r.githubMu.Lock()
	r.githubFront = s.serveGitHub
	r.githubMu.Unlock()
	approveAttestationCheck(r)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	pull := fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, s.pull)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#join role="implementer" merges="true" workspace="worktree" pull_request=%[3]q}
Deliver the change on its pull request.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the delivered head.
:::

:::plan_task{#test role="tester" needs=%[1]q attests=%[1]q}
Test the delivered head.
:::

:::plan_task{#accept role="acceptance" agent="owner" needs=%[2]q}
Accept the reviewed and tested head.
:::
`, block+"join", block+"review "+block+"test", pull))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s, want 200", status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the recorded pull from GitHub", func() bool {
		var read bool
		if err := s.provider.QueryRow(t.Context(), `select facts_at is not null or verified_repository_event_at is distinct from event_at
			from pull_request_heads where repo = $1 and number = $2`, liveRepo, s.pull).Scan(&read); err != nil {
			t.Fatalf("read the provider mirror: %v", err)
		}
		return read
	})
	approveTypedPlan(r)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var warned []string
		for line := range strings.Lines(r.dispatch.output.String()) {
			if strings.Contains(line, `"severity":"WARNING"`) || strings.Contains(line, `"severity":"ERROR"`) {
				warned = append(warned, line)
			}
		}
		t.Logf("Dispatch's warnings:\n%s", strings.Join(warned[max(0, len(warned)-40):], ""))
	})
	return s
}

func (s *approvalLaunchScenario) view() dispatch.WorkflowSnapshot {
	return readTypedPlan(s.r.t, s.client, s.r.key)
}

func (s *approvalLaunchScenario) pullOf(facts report.Facts) report.Facts {
	facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: s.pull}
	return facts
}

func (s *approvalLaunchScenario) passAll() {
	t := s.r.t
	t.Helper()
	join := takeAttestationTask(s.r, s.client, "join", claim.RoleImplementer, "", s.pull)
	t.Logf("join launched at %+v", join.placement)
	recordAttestationCheck(s.r, s.head, "pass")
	awaitAttestationCheck(s.r, s.client, s.head, "yes", "")
	s.first["join"] = join
	s.receipts["join"] = join.submit(t, s.client, s.pullOf(report.Facts{Summary: "Delivered the change.", Commit: s.head, Body: "{}"}))
	join.worker.endTurn()
	for _, id := range []string{"review", "test"} {
		s.first[id] = takeAttestationTask(s.r, s.client, id, approvalLaunchRoles[id], s.head, s.pull, 0)
	}
	for _, id := range []string{"review", "test"} {
		s.receipts[id] = s.pass(s.first[id], s.head)
	}
	s.first["accept"] = takeAttestationTask(s.r, s.client, "accept", "acceptance", "", 0)
	s.receipts["accept"] = s.pass(s.first["accept"], s.head)
	view := s.view()
	joinKey := typedPlanSlot(t, view, "join").Key
	var merger dispatch.WorkflowTaskSlot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merger of join to become ready", func() bool {
		for _, slot := range s.view().Tasks {
			if slot.Role == string(claim.RoleMerger) && slot.Serves != nil && *slot.Serves == joinKey && (slot.Ready || slot.Attempt != "") {
				merger = slot
				return true
			}
		}
		return false
	})
	t.Logf("the merger of join is %+v", merger)
	view = s.view()
	s.starts = map[claim.Role]int{}
	for _, id := range approvalLaunchTasks {
		role := approvalLaunchRoles[id]
		attempts := taskAttempts(view, id)
		if len(attempts) != 1 || attempts[0].ID != s.first[id].start.Run || len(attempts[0].Launches) != 1 {
			t.Fatalf("before the event %s has attempts %+v, want one attempt %s with one launch", id, attempts, s.first[id].start.Run)
		}
		requireAttestationResult(t, view, id, s.receipts[id])
		if s.receipts[id].Commit != s.head {
			t.Fatalf("before the event %s's receipt %s is at %s, want %s", id, s.receipts[id].ID, s.receipts[id].Commit, s.head)
		}
		if role == "acceptance" {
			role = claim.RoleArchitect
		}
		s.starts[role] = taskRoleRuntimeStarts(s.r, role)
	}
	for _, id := range []string{"review", "test"} {
		placement := s.first[id].placement
		t.Logf("%s launched at %+v, bound pull %+v", id, placement, attestationAttempt(t, view, s.first[id].start.Run).BoundPull)
		if placement.Revision != s.head || id == "review" && placement.PullRequest != s.pull {
			t.Fatalf("before the event %s launched at %s on pull %d, want %s on pull %d", id, placement.Revision, placement.PullRequest, s.head, s.pull)
		}
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester, claim.RoleArchitect} {
		if s.starts[role] != 1 {
			t.Fatalf("before the event the runtime started %d %s processes, want one", s.starts[role], role)
		}
	}
	t.Logf("every planned pass stands at %s on pull %d", s.head, s.pull)
}

func (s *approvalLaunchScenario) pass(task attestationTask, head string) report.Receipt {
	t := s.r.t
	t.Helper()
	body := "{}"
	if task.start.Run == "" {
		t.Fatal("the task has no launch")
	}
	if attestationAttempt(t, s.view(), task.start.Run).Definition.Role == "acceptance" {
		body = ""
	}
	passed := task.submit(t, s.client, report.Facts{Summary: "The change passes at " + head + ".", Commit: head, Verdict: "pass", Body: body})
	task.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the pass of "+task.start.Run+" to stand", func() bool {
		a := attestationAttempt(t, s.view(), task.start.Run)
		return a.Decision == "pass" && a.PassStands
	})
	return passed
}

func (s *approvalLaunchScenario) git(args ...string) string {
	s.r.t.Helper()
	return s.r.git.Run(s.r.repo.Dir(), append([]string{"git"}, args...)...)
}

func (s *approvalLaunchScenario) commitOnHead(author approvalLaunchAuthor, message, path string) string {
	t := s.r.t
	t.Helper()
	staged := "approval-launch-staged"
	s.git("update-ref", "refs/heads/"+staged, s.head)
	tree := s.r.repo.Commit(t, staged, map[string]string{path: author.name + "\n"}, "Stage the tree")
	s.git("update-ref", "-d", "refs/heads/"+staged)
	commit := s.r.git.With("GIT_AUTHOR_NAME="+author.name, "GIT_AUTHOR_EMAIL="+author.email).
		Run(s.r.repo.Dir(), "git", "commit-tree", tree+"^{tree}", "-p", s.head, "-m", message)
	role := s.git("log", "-1", "--format=%(trailers:key=Legion-Role,valueonly)", commit)
	if got := s.git("log", "-1", "--format=%an", commit); got != author.name || s.git("rev-parse", commit+"^") != s.head ||
		strings.Contains(message, "Legion-Role:") == (role == "") {
		t.Fatalf("the commit %s has author %q and role %q, want %q on %s", commit, got, role, author.name, s.head)
	}
	s.moveHead(commit)
	return commit
}

func (s *approvalLaunchScenario) moveHead(commit string) {
	s.r.t.Helper()
	s.git("update-ref", "refs/heads/"+s.branch, commit)
	moveAttestationPull(s.r, s.provider, s.pull, s.head, commit)
}

func (s *approvalLaunchScenario) moveBase(branch string) {
	t := s.r.t
	t.Helper()
	s.git("update-ref", "refs/heads/"+branch, s.base)
	s.mu.Lock()
	s.pullBase, s.baseMovedAt = branch, time.Now().UTC().Truncate(time.Microsecond)
	at := s.baseMovedAt
	s.mu.Unlock()
	var pull struct {
		Base struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"base"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	s.r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, s.pull), nil, http.StatusOK, &pull)
	if pull.Base.Ref != branch || pull.Base.SHA != s.base || !pull.UpdatedAt.Equal(at) {
		t.Fatalf("the stand-in's pull #%d has base %+v updated at %s, want %s at %s updated at %s", s.pull, pull.Base, pull.UpdatedAt, branch, s.base, at)
	}
	tag, err := s.provider.Exec(t.Context(), `update pull_request_heads
		set base_ref = $3, event_at = $4, checked_at = now(), verified_repository_event_at = $4
		where repo = $1 and number = $2 and base_ref = 'main'`, liveRepo, s.pull, branch, at)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the new base %s of pull #%d: %v, %v", branch, s.pull, tag, err)
	}
}

func (s *approvalLaunchScenario) serveGitHub(w http.ResponseWriter, req *http.Request) bool {
	switch {
	case req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/app/installations/") && strings.HasSuffix(req.URL.Path, "/access_tokens"):
		return s.mintScoped(w, req)
	case req.Method == http.MethodGet && req.URL.Path == fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, s.pull):
		return s.pullOnMovedBase(w, req)
	}
	return false
}

func (s *approvalLaunchScenario) mintScoped(w http.ResponseWriter, req *http.Request) bool {
	body, err := io.ReadAll(req.Body)
	req.Body = io.NopCloser(bytes.NewReader(body))
	var mint struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err != nil || json.Unmarshal(body, &mint) != nil || len(mint.Permissions) == 0 || len(mint.RepositoryIDs) == 0 {
		return false
	}
	permissions := maps.Clone(mint.Permissions)
	permissions["metadata"] = "read"
	var repositories []map[string]any
	for _, id := range mint.RepositoryIDs {
		repositories = append(repositories, map[string]any{"id": id, "full_name": liveRepo})
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token": "approval-launch-scoped-token", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		"permissions": permissions, "repository_selection": "selected", "repositories": repositories,
	})
	return true
}

func (s *approvalLaunchScenario) pullOnMovedBase(w http.ResponseWriter, req *http.Request) bool {
	s.mu.Lock()
	branch, at := s.pullBase, s.baseMovedAt
	s.mu.Unlock()
	if branch == "" {
		return false
	}
	recorded := httptest.NewRecorder()
	s.r.pullAnswers(recorded, req)
	var pull map[string]any
	base, moved := map[string]any(nil), false
	if recorded.Code == http.StatusOK && json.Unmarshal(recorded.Body.Bytes(), &pull) == nil {
		base, moved = pull["base"].(map[string]any)
	}
	head, err := s.r.repo.TryHead(branch)
	if !moved || err != nil {
		s.r.t.Errorf("answer pull #%d on base %s: HTTP %d %s (%v)", s.pull, branch, recorded.Code, recorded.Body, err)
		w.WriteHeader(http.StatusInternalServerError)
		return true
	}
	base["ref"], base["label"], base["sha"] = branch, "acme:"+branch, head
	pull["updated_at"] = at
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pull)
	return true
}

func (s *approvalLaunchScenario) recordReview(reviewer string, id int64, state, commit string) {
	t := s.r.t
	t.Helper()
	if _, err := s.provider.Exec(t.Context(), `insert into pull_request_reviews (repo, number, reviewer, review_id, state, commit_sha, submitted_at, write_access)
		values ($1, $2, $3, $4, $5, $6, clock_timestamp(), true)`, liveRepo, s.pull, reviewer, id, state, commit); err != nil {
		t.Fatalf("record the %s review by %s at %s: %v", state, reviewer, commit, err)
	}
}

func (s *approvalLaunchScenario) dismissReview(reviewer string) {
	t := s.r.t
	t.Helper()
	tag, err := s.provider.Exec(t.Context(), `update pull_request_reviews set state = 'DISMISSED'
		where repo = $1 and number = $2 and reviewer = $3 and state = 'APPROVED'`, liveRepo, s.pull, reviewer)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("dismiss the review by %s: %v, %v", reviewer, tag, err)
	}
}

func (s *approvalLaunchScenario) requireReviews(commit, state string, want int) {
	t := s.r.t
	t.Helper()
	var got int
	if err := s.provider.QueryRow(t.Context(), `select count(*) from pull_request_reviews
		where repo = $1 and number = $2 and commit_sha = $3 and state = $4`, liveRepo, s.pull, commit, state).Scan(&got); err != nil || got != want {
		t.Fatalf("the provider mirror holds %d %s reviews of %s (%v), want %d", got, state, commit, err, want)
	}
}

func (s *approvalLaunchScenario) requireRelaunchedAt(moved string) {
	t := s.r.t
	t.Helper()
	var returned dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to return join after its head moved to "+moved, func() bool {
		returned = s.view()
		return typedPlanSlot(t, returned, "join").Attempt != s.first["join"].start.Run
	})
	rejoin := takeAttestationTask(s.r, s.client, "join", claim.RoleImplementer, "", s.pull)
	t.Logf("join launched again at %+v", rejoin.placement)
	recordAttestationCheck(s.r, moved, "pass")
	awaitAttestationCheck(s.r, s.client, moved, "yes", "")
	again := map[string]attestationTask{"join": rejoin}
	receipts := map[string]report.Receipt{
		"join": rejoin.submit(t, s.client, s.pullOf(report.Facts{Summary: "Delivered the change again.", Commit: moved, Body: "{}"})),
	}
	rejoin.worker.endTurn()
	for _, id := range []string{"review", "test"} {
		again[id] = takeAttestationTask(s.r, s.client, id, approvalLaunchRoles[id], moved, s.pull, 0)
	}
	for _, id := range []string{"review", "test"} {
		if placement := again[id].placement; placement.Revision != moved || id == "review" && placement.PullRequest != s.pull {
			t.Fatalf("%s launched again at %s on pull %d, want %s on pull %d", id, placement.Revision, placement.PullRequest, moved, s.pull)
		}
		receipts[id] = s.pass(again[id], moved)
	}
	again["accept"] = takeAttestationTask(s.r, s.client, "accept", "acceptance", "", 0)
	requireAttestationInputs(t, s.view(), again["accept"].start.Run, []dispatch.WorkflowInput{
		{Attempt: again["review"].start.Run}, {Attempt: again["test"].start.Run},
	})
	receipts["accept"] = s.pass(again["accept"], moved)
	view := s.view()
	for _, id := range approvalLaunchTasks {
		attempts := taskAttempts(view, id)
		current := attestationAttempt(t, view, again[id].start.Run)
		if len(attempts) != 2 || again[id].start.Run == s.first[id].start.Run || len(current.Launches) != 1 || again[id].start.Launch != 1 {
			t.Fatalf("after the head moved to %s %s has attempts %+v, want the original and one new attempt with one launch", moved, id, attempts)
		}
		if original := attestationAttempt(t, view, s.first[id].start.Run); original.PassStands {
			t.Fatalf("after the head moved to %s the original %s attempt %s still stands: %+v", moved, id, s.first[id].start.Run, original)
		}
		requireAttestationResult(t, view, id, receipts[id])
		if receipts[id].Commit != moved {
			t.Fatalf("%s's new receipt %s is at %s, want %s", id, receipts[id].ID, receipts[id].Commit, moved)
		}
	}
	for role, before := range s.starts {
		if got := taskRoleRuntimeStarts(s.r, role); got != before {
			t.Fatalf("after the head moved to %s the runtime started %d %s processes, want the %d it started before", moved, got, role, before)
		}
	}
	for _, id := range approvalLaunchTasks {
		t.Logf("%s launched again as launch %d of attempt %s on claim %s session %s", id, again[id].start.Launch, again[id].start.Run, again[id].saved.Claim, again[id].saved.Session)
	}
}

func (s *approvalLaunchScenario) requireNothingRelaunched() {
	t := s.r.t
	t.Helper()
	if _, err := s.provider.Exec(t.Context(), `select check_states_owe($1)`, s.r.key); err != nil {
		t.Fatalf("owe the check states of %s: %v", s.r.key, err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to settle the check states of "+s.r.key, func() bool {
		var owed int
		if err := s.provider.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = $1`, s.r.key).Scan(&owed); err != nil {
			t.Fatalf("read the owed check states: %v", err)
		}
		return owed == 0
	})
	changed := func() bool {
		view := s.view()
		for _, id := range approvalLaunchTasks {
			if len(taskAttempts(view, id)) != 1 || typedPlanSlot(t, view, id).Attempt != s.first[id].start.Run {
				return true
			}
		}
		for role, before := range s.starts {
			if taskRoleRuntimeStarts(s.r, role) != before {
				return true
			}
		}
		return false
	}
	if testwait.Holds(5*time.Second, testwait.Poll, changed) {
		t.Fatalf("the event made the daemon launch a planned task again: %+v", s.view().Attempts)
	}
	view := s.view()
	for _, id := range approvalLaunchTasks {
		attempts := taskAttempts(view, id)
		if len(attempts) != 1 || len(attempts[0].Launches) != 1 {
			t.Fatalf("after the event %s has attempts %+v, want the original attempt with one launch", id, attempts)
		}
		requireAttestationResult(t, view, id, s.receipts[id])
	}
	for role, before := range s.starts {
		if got := taskRoleRuntimeStarts(s.r, role); got != before {
			t.Fatalf("after the event the runtime started %d %s processes, want %d", got, role, before)
		}
	}
	s.mu.Lock()
	want := cmp.Or(s.pullBase, "main")
	s.mu.Unlock()
	var head, base string
	if err := s.provider.QueryRow(t.Context(), `select head_sha, base_ref from pull_request_heads where repo = $1 and number = $2`,
		liveRepo, s.pull).Scan(&head, &base); err != nil || head != s.head || base != want {
		t.Fatalf("after the event the provider mirror holds pull #%d at %s on %s (%v), want %s on %s", s.pull, head, base, err, s.head, want)
	}
}

type approvalLaunchFinal struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
	Merge      string `json:"merge"`
	State      string `json:"state"`
	Base       string `json:"base"`
	Protected  bool   `json:"protected"`
}

func (s *approvalLaunchScenario) land(head string) {
	t := s.r.t
	t.Helper()
	s.mu.Lock()
	base := cmp.Or(s.pullBase, "main")
	s.mu.Unlock()
	view := s.view()
	join := typedPlanSlot(t, view, "join")
	merger := s.takeMerger(view, join.Key, head)
	protected := base == "main"
	var merged string
	if protected {
		merged, _ = finishFindingMerge(s.r, s.client, s.listener, merger, s.branch, head, s.pull)
	} else {
		merged = s.mergeInto(base, merger, head)
	}
	finals := s.finalized()
	if len(finals) != 1 || !strings.EqualFold(finals[0].Repository, liveRepo) || finals[0].Number != s.pull || finals[0].Head != head ||
		finals[0].Merge != merged || finals[0].State != "merged" || finals[0].Base != base || finals[0].Protected != protected {
		t.Fatalf("Dispatch recorded the finalized pull #%d as %+v, want one event merged at %s into %s as %s with protected=%t",
			s.pull, finals, head, base, merged, protected)
	}
	var read struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Merge  string `json:"merge_commit_sha"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	s.r.hub("join", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, s.pull), nil, http.StatusOK, &read)
	if read.State != "closed" || !read.Merged || read.Merge != merged || read.Head.SHA != head || read.Base.Ref != base {
		t.Fatalf("the stand-in reads pull #%d back as %+v, want it closed and merged at %s into %s as %s", s.pull, read, head, base, merged)
	}
	var attempt dispatch.WorkflowAttempt
	delivered := func() bool {
		view = s.view()
		attempt = attestationAttempt(t, view, join.Attempt)
		return attempt.Delivered
	}
	if protected && !testwait.Holds(stepRecordsWait, testwait.Poll, delivered) || !protected && delivered() {
		t.Fatalf("join's attempt %s is %+v after pull #%d merged at %s into %s as %s, want delivered=%t; pull requests %+v",
			join.Attempt, attempt, s.pull, head, base, merged, protected, view.PullRequests)
	}
	if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return strings.EqualFold(p.Repository, liveRepo) && p.Number == s.pull && p.State == "merged" && p.Head == head &&
			p.Merge == merged && p.Base == base && p.Protected == protected
	}) || attempt.Report == nil || attempt.Report.Commit != head {
		t.Fatalf("Dispatch holds pull requests %+v and join's attempt %+v, want pull #%d merged at %s into %s as %s with protected=%t",
			view.PullRequests, attempt, s.pull, head, base, merged, protected)
	}
	if kept := head == s.head; kept != (join.Attempt == s.first["join"].start.Run) || kept && attempt.Report.ID != s.receipts["join"].ID {
		t.Fatalf("join's attempt %s with receipt %s merged at %s, want the original attempt %s with receipt %s only while the head stays %s",
			join.Attempt, attempt.Report.ID, head, s.first["join"].start.Run, s.receipts["join"].ID, s.head)
	}
	t.Logf("pull #%d merged at %s into %s as %s: Dispatch recorded %+v; join's attempt %s delivered=%t", s.pull, head, base, merged, finals[0], join.Attempt, attempt.Delivered)
}

func (s *approvalLaunchScenario) takeMerger(view dispatch.WorkflowSnapshot, join, head string) attestationTask {
	t := s.r.t
	t.Helper()
	var id string
	for _, slot := range view.Tasks {
		if slot.Role == string(claim.RoleMerger) && slot.Serves != nil && *slot.Serves == join {
			id = slot.ID
		}
	}
	if id == "" {
		t.Fatalf("the plan has no merger of join %s: %+v", join, view.Tasks)
	}
	return takeAttestationTask(s.r, s.client, id, claim.RoleMerger, head, s.pull)
}

func (s *approvalLaunchScenario) finalized() []approvalLaunchFinal {
	t := s.r.t
	t.Helper()
	var finals []approvalLaunchFinal
	for _, event := range scratchEventsOf(t, s.r.dispatch.base, s.r.key) {
		var final approvalLaunchFinal
		if event.Type != "pull_request.finalized" {
			continue
		}
		if err := json.Unmarshal(event.Payload, &final); err != nil {
			t.Fatal(err)
		}
		if final.Number == s.pull {
			finals = append(finals, final)
		}
	}
	return finals
}

func (s *approvalLaunchScenario) mergeInto(base string, merger attestationTask, head string) string {
	t := s.r.t
	t.Helper()
	path := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, s.pull)
	var pull map[string]any
	s.r.hub("merge", http.MethodGet, path, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(s.r, base, s.branch)
	s.r.hub("merge", http.MethodPatch, path, map[string]string{"state": "closed"}, http.StatusOK, nil)
	s.r.githubMu.Lock()
	s.r.merged[s.pull] = merged
	s.r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": s.pull, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "land-"+base+"-"+s.r.key)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("Envoy webhook of %s#%d merged into %s = %d %s", liveRepo, s.pull, base, response.StatusCode, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to record the merge into "+base+" from the webhook", func() bool {
		return slices.ContainsFunc(s.finalized(), func(final approvalLaunchFinal) bool { return final.Merge == merged })
	})
	_, err = merger.send(t, s.client, report.Facts{Summary: "Merged the change.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: s.pull, MergeCommit: merged}})
	requireAttestationRefusal(t, err, http.StatusBadRequest, "RUN_REPORT_INPUT", "the merger report must match the assigned pull request's protected merge")
	merger.worker.endTurn()
	if a := attestationAttempt(t, s.view(), merger.start.Run); a.Report != nil {
		t.Fatalf("the merger's attempt %s recorded %+v for the merge into %s, want no report", merger.start.Run, a.Report, base)
	}
	t.Logf("Dispatch refused the merger's report of attempt %s launch %d at %s merged into %s as %s: %v",
		merger.start.Run, merger.start.Launch, head, base, merged, err)
	return merged
}

func startApprovalConflictWorker(t *testing.T, origin string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/merge-window")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	home, gitDir := t.TempDir(), t.TempDir()
	cmd := exec.Command(binary)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "MERGE_WINDOW_LISTEN=" + address,
		"MERGE_WINDOW_GIT_DIR=" + gitDir, "MERGE_WINDOW_ORIGIN=file://" + origin, "MERGE_WINDOW_PARALLEL=2"}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			testwait.Receive(t, "the conflict worker to exit after its kill", exited)
		}
		if t.Failed() {
			t.Logf("conflict worker log:\n%s", logs.String())
		}
	})
	url := "http://" + address
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		resp, err := pollClient.Get(url + "/livez")
		if err != nil {
			return false
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the conflict worker did not serve %s:\n%s", url, logs.String())
	}
	return url
}
