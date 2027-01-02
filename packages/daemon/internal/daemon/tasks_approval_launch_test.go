package daemon

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
//
// Cases 8 and 9 run with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, and their plan joins: a reports
// H, join delivers it on pull request N, review and test attest both, and accept needs the two, so
// that Dispatch's check-states settler reads the merge gate at a moved head itself (this rig runs no
// merge bot). The verification checks proof and rerun pass at H, and the daemon launches the merger
// there. Main then changes join.txt, in conflict with H, and c.go, and the pull request moves to M, a
// merge of main into H that resolves join.txt by hand; in case 9 M also changes b.go, which has no
// conflict. Dispatch keeps every planned pass and the daemon launches no task again. At M Dispatch
// holds no result and no joined approval, and the merger can launch. The merger's session records a
// carry of proof's pass from H and then a new pass of rerun at M, each read back from Dispatch, and
// only after both does Dispatch approve the joined head. The merger then merges M through the same
// webhook: Dispatch finalizes that protected merge, delivers join's original attempt and takes the
// merger's report.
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
		{name: "case8_forward_merge_of_main_with_conflicting_parents", manual: true, event: func(s *approvalLaunchScenario) string {
			return s.mergeMain(false)
		}},
		{name: "case9_forward_merge_of_main_with_b_go_edit", manual: true, event: func(s *approvalLaunchScenario) string {
			return s.mergeMain(true)
		}},
		{name: "case10_person_commit_without_trailer", pushed: true, event: func(s *approvalLaunchScenario) string {
			return s.commitOnHead(approvalLaunchPerson, "Fix a word by hand", "person.txt")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newApprovalLaunchScenario(t, c.manual)
			if c.setup != nil {
				c.setup(s)
			}
			if c.manual {
				s.passJoined()
			} else {
				s.passAll()
			}
			moved := c.event(s)
			switch {
			case c.manual:
				s.decideAt(moved)
			case c.pushed:
				s.requireRelaunchedAt(moved)
			default:
				s.requireNothingRelaunched()
			}
			if c.after != nil {
				c.after(s, moved)
			}
			if c.manual {
				s.landDecided(moved)
			} else {
				s.land(moved)
			}
		})
	}
}

type approvalLaunchCase struct {
	name   string
	pushed bool
	manual bool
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

var approvalLaunchJoinedTasks = []string{"a", "join", "review", "test", "accept"}

var approvalLaunchDecisions = []string{"proof", "rerun"}

const (
	approvalLaunchBaseB    = "package b\n\nconst Changed = false\n"
	approvalLaunchChangedB = "package b\n\nconst Changed = true\n"
	approvalLaunchBaseC    = "package c\n\nconst Main = false\n"
	approvalLaunchMainC    = "package c\n\nconst Main = true\n"
)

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
	tasks    []string
	merger   attestationTask

	mu          sync.Mutex
	pullBase    string
	baseMovedAt time.Time
}

func newApprovalLaunchScenario(t *testing.T, manual bool) *approvalLaunchScenario {
	t.Helper()
	origin := t.TempDir()
	worker := startApprovalConflictWorker(t, origin)
	env := []string{"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s", "DISPATCH_MERGE_WINDOW_WORKER_URL=" + worker}
	if manual {
		env = append(env, "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on")
	}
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
	}, env...)
	s := &approvalLaunchScenario{r: r, client: client, listener: listener, branch: claim.IssueBranch(r.key) + ".join",
		tasks: approvalLaunchTasks, first: map[string]attestationTask{}, receipts: map[string]report.Receipt{}}
	s.base = r.repo.Head(t, "main")
	if manual {
		s.tasks, s.branch = approvalLaunchJoinedTasks, "work"
		s.base = r.repo.Commit(t, "main", map[string]string{"join.txt": "the first version\n", "b.go": approvalLaunchBaseB,
			"c.go": approvalLaunchBaseC}, "Hold join.txt, b.go and c.go")
	}
	s.head = r.repo.Commit(t, s.branch, map[string]string{"join.txt": "the delivered change\n"}, "Deliver the change")
	if manual {
		s.planJoined()
	} else {
		s.planSingle()
	}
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

func (s *approvalLaunchScenario) planSingle() {
	r, t := s.r, s.r.t
	t.Helper()
	s.openPull()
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
	s.awaitPullRead()
	approveTypedPlan(r)
}

func (s *approvalLaunchScenario) planJoined() {
	r, t := s.r, s.r.t
	t.Helper()
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowFilter", "true")
	r.githubMu.Lock()
	r.githubFront = s.serveGitHub
	r.githubMu.Unlock()
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Change join.txt.
:::

:::plan_task{#join role="joiner" needs=%[1]q merges="true" workspace="worktree"}
Join a on the pull request.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review the joined head.
:::

:::plan_task{#test role="tester" needs=%[2]q attests=%[2]q}
Test the joined head.
:::

:::plan_task{#accept role="acceptance" agent="owner" needs=%[3]q}
Accept the reviewed and tested head.
:::
`, block+"a", block+"a "+block+"join", block+"review "+block+"test"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the joined plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
}

func (s *approvalLaunchScenario) openPull() {
	t := s.r.t
	t.Helper()
	s.provider, s.pull = attestationPull(s.r, s.branch, s.head, s.base)
	if _, err := s.provider.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, s.base); err != nil {
		t.Fatalf("record main's head %s: %v", s.base, err)
	}
}

func (s *approvalLaunchScenario) awaitPullRead() {
	t := s.r.t
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the recorded pull from GitHub", func() bool {
		var read bool
		if err := s.provider.QueryRow(t.Context(), `select facts_at is not null or verified_repository_event_at is distinct from event_at
			from pull_request_heads where repo = $1 and number = $2`, liveRepo, s.pull).Scan(&read); err != nil {
			t.Fatalf("read the provider mirror: %v", err)
		}
		return read
	})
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

func (s *approvalLaunchScenario) passJoined() {
	t := s.r.t
	t.Helper()
	s.first["a"] = takeAttestationTask(s.r, s.client, "a", claim.RoleImplementer, "", 0)
	s.receipts["a"] = s.first["a"].submit(t, s.client, report.Facts{Summary: "Changed join.txt.", Commit: s.head, Body: "{}"})
	s.first["a"].worker.endTurn()
	s.first["join"] = takeAttestationTask(s.r, s.client, "join", "joiner", "", 0)
	s.openPull()
	s.awaitPullRead()
	s.approveDecisionChecks()
	for _, check := range approvalLaunchDecisions {
		s.r.person(http.MethodPost, "/api/v1/issues/"+s.r.key+"/results", map[string]string{
			"check": check, "verdict": "pass", "commit": s.head, "surface": "cli", "run": "check the joined change",
			"observed": check + " passed at " + s.head + ".", "negative_control": "Broke the joined change, and " + check + " failed.",
		}, http.StatusCreated, nil)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "proof and rerun to pass at "+s.head, func() bool {
		return s.decisionsRead(s.head)
	})
	s.receipts["join"] = s.first["join"].submit(t, s.client, s.pullOf(report.Facts{Summary: "Joined a on the pull request.", Commit: s.head, Body: "{}"}))
	s.first["join"].worker.endTurn()
	for _, id := range []string{"review", "test"} {
		s.first[id] = takeAttestationTask(s.r, s.client, id, approvalLaunchRoles[id], s.head, s.pull, 0)
	}
	for _, id := range []string{"review", "test"} {
		s.receipts[id] = s.pass(s.first[id], s.head)
	}
	s.first["accept"] = takeAttestationTask(s.r, s.client, "accept", "acceptance", "", 0)
	s.receipts["accept"] = s.pass(s.first["accept"], s.head)
	joinKey := typedPlanSlot(t, s.view(), "join").Key
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merger of join to become ready at "+s.head, func() bool {
		return slices.ContainsFunc(s.view().Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Role == string(claim.RoleMerger) && slot.Serves != nil && *slot.Serves == joinKey && (slot.Ready || slot.Attempt != "")
		})
	})
	s.merger = s.takeMerger(s.view(), joinKey, s.head)
	s.starts = map[claim.Role]int{}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester, claim.RoleArchitect, claim.RoleMerger} {
		s.starts[role] = taskRoleRuntimeStarts(s.r, role)
	}
	s.requireKept("before main moves", s.head)
	t.Logf("every planned pass stands at %s on pull %d, and the daemon launched the merger as launch %d of attempt %s on session %s at %+v",
		s.head, s.pull, s.merger.start.Launch, s.merger.start.Run, s.merger.saved.Session, s.merger.placement)
}

func (s *approvalLaunchScenario) approveDecisionChecks() {
	r := s.r
	r.t.Helper()
	id := r.document("verification.md", `:::check{#proof when="before_merge" surface="cli" run="check the joined change" negative_control="Break the joined change and require a failure."}
The joined change passes at the head it names.
:::

:::check{#rerun when="before_merge" surface="cli" run="run the joined change again" negative_control="Restore main's join.txt in the head and require a failure."}
The joined change passes again at the head it names.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func (s *approvalLaunchScenario) decisionStates(head string) (map[string]dispatch.WorkflowCheck, bool) {
	for _, set := range s.view().Checks {
		if !strings.EqualFold(set.Repository, liveRepo) || set.Head != head || !set.Current || set.Serial == 0 {
			continue
		}
		states := map[string]dispatch.WorkflowCheck{}
		for _, check := range set.Checks {
			if slices.Contains(approvalLaunchDecisions, check.ID) && check.Cursor > 0 {
				states[check.ID] = check
			}
		}
		return states, len(states) == len(approvalLaunchDecisions)
	}
	return nil, false
}

func decisionsFailing(states map[string]dispatch.WorkflowCheck, failing []string) bool {
	for _, id := range approvalLaunchDecisions {
		check, held := states[id]
		if !held || !slices.Contains(failing, id) && check.State != dispatch.PassStandsYes ||
			slices.Contains(failing, id) && (check.State != dispatch.PassStandsNo || check.Reason != dispatch.PassStandsReasonNoResult) {
			return false
		}
	}
	return true
}

func (s *approvalLaunchScenario) decisionsRead(head string, failing ...string) bool {
	states, read := s.decisionStates(head)
	return read && decisionsFailing(states, failing)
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
	s.settleCheckStates()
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

func (s *approvalLaunchScenario) settleCheckStates() {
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
}

func (s *approvalLaunchScenario) mergeMain(editB bool) string {
	t := s.r.t
	t.Helper()
	if changed := strings.Fields(s.git("diff", "--name-only", s.base+"..."+s.head)); !slices.Equal(changed, []string{"join.txt"}) {
		t.Fatalf("H %s changes %q from main %s, want join.txt alone", s.head, changed, s.base)
	}
	main := s.r.repo.Commit(t, "main", map[string]string{"join.txt": "main's version\n", "c.go": approvalLaunchMainC}, "Change join.txt and c.go")
	if tag, err := s.provider.Exec(t.Context(), `update merge_window_repositories set base_sha = $2, read_at = now() where repo = $1`,
		liveRepo, main); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record main's new head %s: %v, %v", main, tag, err)
	}
	out, err := s.r.git.Try(s.r.repo.Dir(), "git", "merge-tree", "--write-tree", "--name-only", s.head, main)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("git merge-tree --write-tree %s %s = %v, want a conflict:\n%s", s.head, main, err, out)
	}
	tree, rest, _ := strings.Cut(out, "\n")
	names, _, _ := strings.Cut(rest, "\n\n")
	if conflicted := strings.Fields(names); !slices.Equal(conflicted, []string{"join.txt"}) {
		t.Fatalf("git's merge of H %s and main %s conflicts in %q, want join.txt alone", s.head, main, conflicted)
	}
	files := map[string]string{"join.txt": "resolved by hand\n", "c.go": approvalLaunchMainC}
	var differs []string
	if editB {
		files["b.go"], differs = approvalLaunchChangedB, []string{"b.go"}
	}
	staged := "approval-launch-staged"
	s.git("update-ref", "refs/heads/"+staged, s.head)
	resolved := s.r.repo.Commit(t, staged, files, "Stage the resolution")
	s.git("update-ref", "-d", "refs/heads/"+staged)
	merge := s.r.git.With("GIT_AUTHOR_NAME="+approvalLaunchImplementer.name, "GIT_AUTHOR_EMAIL="+approvalLaunchImplementer.email).
		Run(s.r.repo.Dir(), "git", "commit-tree", resolved+"^{tree}", "-p", s.head, "-p", main, "-m", "Merge main, resolving join.txt by hand")
	outside := slices.DeleteFunc(strings.Fields(s.git("diff", "--name-only", strings.TrimSpace(tree), merge)), func(path string) bool {
		return path == "join.txt"
	})
	if !slices.Equal(outside, differs) || s.git("rev-parse", merge+"^1") != s.head || s.git("rev-parse", merge+"^2") != main {
		t.Fatalf("the merge %s differs from git's merge of H %s and main %s outside join.txt in %q, want %q", merge, s.head, main, outside, differs)
	}
	s.base = main
	s.moveHead(merge)
	return merge
}

func (s *approvalLaunchScenario) decideAt(merge string) {
	t := s.r.t
	t.Helper()
	s.settleCheckStates()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to read the merge gate at "+merge, func() bool {
		_, read := s.decisionStates(merge)
		carried, _ := s.carriedAt(merge)
		return read && carried || len(s.lost()) != 0
	})
	testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(s.lost()) != 0 })
	s.requireKept("after the merge of main", merge)
	var head, base string
	if err := s.provider.QueryRow(t.Context(), `select head_sha, base_ref from pull_request_heads where repo = $1 and number = $2`,
		liveRepo, s.pull).Scan(&head, &base); err != nil || head != merge || base != "main" {
		t.Fatalf("after the merge of main the provider mirror holds pull #%d at %s on %s (%v), want %s on main", s.pull, head, base, err, merge)
	}
	s.requireDecisions("before any decision", merge, nil, approvalLaunchDecisions...)
	proof := s.decide("/result-carries", map[string]any{"check": "proof", "commit": merge, "carried_from": s.head,
		"reason": "The hand resolution keeps the joined change, so the pass at the joined head still holds."})
	if proof.Check != "proof" || proof.Commit != merge || proof.CarriedFrom != s.head || proof.Verdict != "pass" || proof.Session != s.merger.saved.Session {
		t.Fatalf("the carry of proof to %s answered %+v, want a pass carried from %s by the merger's session %s", merge, proof, s.head, s.merger.saved.Session)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "proof to pass at "+merge+" while rerun has no result", func() bool {
		return s.decisionsRead(merge, "rerun")
	})
	s.requireDecisions("with proof carried", merge, []string{"proof"}, "rerun")
	s.requireKept("with proof carried", merge)
	rerun := s.decide("/results", map[string]any{"check": "rerun", "verdict": "pass", "commit": merge, "surface": "cli",
		"run": "run the joined change again", "observed": "The joined change passed again at " + merge + ".",
		"negative_control": "Restored main's join.txt in the head, and rerun failed."})
	if rerun.Check != "rerun" || rerun.Commit != merge || rerun.CarriedFrom != "" || rerun.Verdict != "pass" || rerun.Session != s.merger.saved.Session {
		t.Fatalf("the new pass of rerun at %s answered %+v, want a pass recorded there by the merger's session %s", merge, rerun, s.merger.saved.Session)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to approve the joined head at "+merge, func() bool {
		_, approved := s.carriedAt(merge)
		return approved && s.decisionsRead(merge)
	})
	s.requireDecisions("after both decisions", merge, approvalLaunchDecisions)
	s.requireKept("after both decisions", merge)
}

func (s *approvalLaunchScenario) carriedAt(head string) (carried, approved bool) {
	t := s.r.t
	t.Helper()
	if err := s.provider.QueryRow(t.Context(), `select count(*) > 0, coalesce(bool_or(joined_approvals -> -1 ->> 'tree' is not null
		and joined_approvals -> -1 ->> 'ended_at' is null), false)
		from workflow_task_carried_heads where issue_key = $1 and head_sha = $2`, s.r.key, head).Scan(&carried, &approved); err != nil {
		t.Fatalf("read the carried heads of %s at %s: %v", s.r.key, head, err)
	}
	return carried, approved
}

type approvalLaunchResult struct {
	ID              string `json:"id"`
	Check           string `json:"check_block_id"`
	Commit          string `json:"commit_sha"`
	Verdict         string `json:"verdict"`
	Session         string `json:"session"`
	CarriedFrom     string `json:"carried_from"`
	NegativeControl string `json:"negative_control"`
}

func (s *approvalLaunchScenario) decide(route string, body map[string]any) approvalLaunchResult {
	t := s.r.t
	t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": s.merger.saved.Session}
	status, answer := s.r.agent(http.MethodPost, "/api/v1/issues/"+s.r.key+route, body)
	var recorded struct {
		Result approvalLaunchResult `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil || recorded.Result.ID == "" {
		t.Fatalf("the merger's session %s posted %s = %d %s, want 201 with its result", s.merger.saved.Session, route, status, answer)
	}
	return recorded.Result
}

func (s *approvalLaunchScenario) resultsAt(commit string) map[string]approvalLaunchResult {
	s.r.t.Helper()
	var read struct {
		Checks []struct {
			Results []approvalLaunchResult `json:"results"`
		} `json:"checks"`
	}
	s.r.person(http.MethodGet, "/api/v1/issues/"+s.r.key+"/results", nil, http.StatusOK, &read)
	held := map[string]approvalLaunchResult{}
	for _, check := range read.Checks {
		for _, result := range check.Results {
			if result.Commit == commit && slices.Contains(approvalLaunchDecisions, result.Check) {
				held[result.Check] = result
			}
		}
	}
	return held
}

func (s *approvalLaunchScenario) mergerLaunchReady() bool {
	return slices.ContainsFunc(s.view().Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Attempt == s.merger.start.Run && slot.LaunchReady
	})
}

func (s *approvalLaunchScenario) requireDecisions(stage, merge string, decided []string, failing ...string) {
	t := s.r.t
	t.Helper()
	results := s.resultsAt(merge)
	states, _ := s.decisionStates(merge)
	_, approved := s.carriedAt(merge)
	launch := s.mergerLaunchReady()
	held := slices.Sorted(maps.Keys(results))
	if want := slices.Sorted(slices.Values(decided)); !slices.Equal(held, want) || !decisionsFailing(states, failing) ||
		approved != (len(failing) == 0) || !launch {
		t.Fatalf("%s at the merge %s: Dispatch holds results of %q there, the checks read %+v, the joined approval=%t and the merger can launch=%t; want results of %q, failing %q, approval=%t and a merger that can launch",
			stage, merge, held, states, approved, launch, want, failing, len(failing) == 0)
	}
	s.requireMergerResults(stage, merge, results)
	t.Logf("%s at the merge %s: results %+v, checks %+v, joined approval=%t, merger can launch=%t", stage, merge, results, states, approved, launch)
}

func (s *approvalLaunchScenario) requireMergerResults(stage, merge string, results map[string]approvalLaunchResult) {
	t := s.r.t
	t.Helper()
	for id, result := range results {
		if result.Verdict != "pass" || result.Session != s.merger.saved.Session || id == "proof" && result.CarriedFrom != s.head ||
			id == "rerun" && (result.CarriedFrom != "" || result.NegativeControl == "") {
			t.Fatalf("%s at the merge %s Dispatch reads %s's result as %+v; want a pass by the merger's session %s, proof carried from %s and rerun recorded at the merge with its negative control",
				stage, merge, id, result, s.merger.saved.Session, s.head)
		}
	}
}

func (s *approvalLaunchScenario) lostTasks(view dispatch.WorkflowSnapshot) []string {
	var lost []string
	for _, id := range s.tasks {
		attempts := taskAttempts(view, id)
		a, found := taskAttemptOf(view, s.first[id].start.Run)
		slot := typedPlanSlot(s.r.t, view, id)
		if len(attempts) != 1 || !found || slot.Attempt != s.first[id].start.Run || !a.PassStands || a.Report == nil ||
			a.Report.ID != s.receipts[id].ID || len(a.Launches) != 1 {
			lost = append(lost, fmt.Sprintf("%s:%s(attempts=%d stands=%t decision=%q)", id, s.receipts[id].ID, len(attempts), a.PassStands, a.Decision))
		}
	}
	if m, found := taskAttemptOf(view, s.merger.start.Run); !found || len(m.Launches) != 1 {
		lost = append(lost, fmt.Sprintf("merger:%s(launches=%d)", s.merger.start.Run, len(m.Launches)))
	}
	return lost
}

func (s *approvalLaunchScenario) lost() []string {
	lost := s.lostTasks(s.view())
	for _, role := range slices.Sorted(maps.Keys(s.starts)) {
		if got := taskRoleRuntimeStarts(s.r, role); got != s.starts[role] {
			lost = append(lost, fmt.Sprintf("%s runtime starts %d, before %d", role, got, s.starts[role]))
		}
	}
	return lost
}

func (s *approvalLaunchScenario) requireKept(stage, head string) {
	t := s.r.t
	t.Helper()
	if lost := s.lost(); len(lost) != 0 {
		t.Fatalf("%s at %s the original receipts %q no longer stand; want every planned pass kept with its one attempt, launch and runtime start",
			stage, head, lost)
	}
}

func (s *approvalLaunchScenario) landDecided(merge string) {
	t := s.r.t
	t.Helper()
	merged := s.closeMerged("main")
	finals := s.finalized()
	if len(finals) != 1 || !strings.EqualFold(finals[0].Repository, liveRepo) || finals[0].Number != s.pull || finals[0].Head != merge ||
		finals[0].Merge != merged || finals[0].State != "merged" || finals[0].Base != "main" || !finals[0].Protected {
		t.Fatalf("Dispatch recorded the finalized pull #%d as %+v, want one event merged at the merge %s into main as %s with protected=true",
			s.pull, finals, merge, merged)
	}
	s.requireStandInMerged(merge, "main", merged)
	join := s.first["join"].start.Run
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver join's original attempt "+join, func() bool {
		return attestationAttempt(t, s.view(), join).Delivered
	})
	s.requireKept("after the protected merge "+merged, merge)
	receipt := s.merger.submit(t, s.client, report.Facts{Summary: "Merged the change.", Commit: merge,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: s.pull, MergeCommit: merged}})
	s.merger.worker.endTurn()
	view := s.view()
	if a := attestationAttempt(t, view, s.merger.start.Run); receipt.Run != s.merger.start.Run || a.Report == nil || a.Report.ID != receipt.ID ||
		a.Report.Status != report.Accepted || a.Report.Commit != merge || a.Report.PullRequest == nil || a.Report.PullRequest.MergeCommit != merged {
		t.Fatalf("the merger's report %s reads back on attempt %s as %+v; want it accepted at the merge %s with the merge commit %s",
			receipt.ID, s.merger.start.Run, a.Report, merge, merged)
	}
	delivered := attestationAttempt(t, view, join)
	if !delivered.Delivered || typedPlanSlot(t, view, "join").Attempt != join || delivered.Report == nil ||
		delivered.Report.ID != s.receipts["join"].ID || delivered.Report.Commit != s.head {
		t.Fatalf("join's attempt %s is %+v after pull #%d merged at %s as %s, want the original attempt delivered with its receipt %s at %s",
			join, delivered, s.pull, merge, merged, s.receipts["join"].ID, s.head)
	}
	if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return strings.EqualFold(p.Repository, liveRepo) && p.Number == s.pull && p.State == "merged" && p.Head == merge &&
			p.Merge == merged && p.Base == "main" && p.Protected
	}) {
		t.Fatalf("Dispatch holds pull requests %+v, want pull #%d merged at %s into main as %s with protected=true", view.PullRequests, s.pull, merge, merged)
	}
	if lost := s.lostTasks(view); len(lost) != 0 {
		t.Fatalf("after the merger's report the original receipts %q no longer stand; want every planned pass kept with its one attempt and launch", lost)
	}
	results := s.resultsAt(merge)
	if held := slices.Sorted(maps.Keys(results)); !slices.Equal(held, approvalLaunchDecisions) {
		t.Fatalf("after the protected merge Dispatch holds results of %q at the merge %s, want %q", held, merge, approvalLaunchDecisions)
	}
	s.requireMergerResults("after the protected merge", merge, results)
	t.Logf("pull #%d merged at the merge %s into main as %s: Dispatch recorded %+v, delivered join's attempt %s and accepted the merger's report %s; results %+v",
		s.pull, merge, merged, finals[0], join, receipt.ID, results)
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
	s.requireStandInMerged(head, base, merged)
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

func (s *approvalLaunchScenario) requireStandInMerged(head, base, merged string) {
	t := s.r.t
	t.Helper()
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
	merged := s.closeMerged(base)
	_, err := merger.send(t, s.client, report.Facts{Summary: "Merged the change.", Commit: head,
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

func (s *approvalLaunchScenario) closeMerged(base string) string {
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
