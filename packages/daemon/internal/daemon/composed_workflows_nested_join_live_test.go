//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	nestedInspector       claim.Role = "inspector"
	nestedInspectorModel             = "test-provider/nested-inspector"
	nestedInspectorPrompt            = "# Inspector\n\nInspect one input of the child's join on its own."
	nestedSharedFile                 = "shared.txt"
	nestedBaseLine                   = "value: base\n"
	nestedFirstLine                  = "value: changed the first way\n"
	nestedSecondLine                 = "value: changed the second way\n"
	nestedCycle                      = "cycle of task dependencies through merge delivery: " +
		"u4 (ready) needs m4 (delivered) needs ft4 (ready) needs u5 (ready) needs m5 (delivered) needs ft5 (ready) needs u4 (ready)"
)

// nestedLayout says where the fixture places the second input of the child's join.
type nestedLayout int

const (
	nestedInputsInChild nestedLayout = iota
	nestedSecondInputInParent
)

// nestedRefusal is what the story saw after a join that lacks an input: Dispatch's answer to the
// verified close of the child, the input the join lacks, and the close-refused notices the daemon
// sent the child's architect.
type nestedRefusal struct {
	observed bool
	child    string
	closing  string
	input    string
	told     []string
}

type nestedScenario struct {
	f               *composedOutside
	t               *testing.T
	layout          nestedLayout
	parent, child   scratchIssue
	listener        *statesListener
	parentPlan      string
	childPlan       string
	childDoc        string
	childVersion    int
	parentArchitect string
	childArchitect  string
	childTopic      string
	parentTopic     string
	first, second   string
	wrongPull       composedPull
	starts          []composedWorkerStart
	receipts        []report.Receipt
	parentTasks     []map[string]any
	inputs          map[string]composedWorker
	childTeam       composedTeam
	independent     composedWorker
	refusal         *nestedRefusal
}

// composedNestedJoin runs the nested scenario with both inputs of the join in the child. Whether
// Dispatch's refusal names the input that the first join lacks, and whether the child's architect
// is given that cause, are subtests of their own, so the rest of the story reads apart from them.
func composedNestedJoin(t *testing.T) {
	var refusal nestedRefusal
	t.Run("story", func(t *testing.T) {
		composedNestedScenario(t, nestedInputsInChild, &refusal)
	})
	named := func(text string) bool {
		return regexp.MustCompile(`\b` + regexp.QuoteMeta(refusal.input) + `\b`).MatchString(text)
	}
	t.Run("inputs-not-joined", func(t *testing.T) {
		if !refusal.observed {
			t.Fatal("UNKNOWN: the story ended before Dispatch refused the close of the child whose join lacks an input")
		}
		if !named(refusal.closing) {
			t.Errorf("Dispatch's CLOSE_DELIVERY_MISSING answer does not name the input %s that the join's result lacks: %q",
				refusal.input, refusal.closing)
		}
	})
	t.Run("cause-to-child-architect", func(t *testing.T) {
		if !refusal.observed {
			t.Fatal("UNKNOWN: the story ended before Dispatch refused the close of the child whose join lacks an input")
		}
		if !slices.ContainsFunc(refusal.told, func(reason string) bool {
			return strings.Contains(reason, "Dispatch did not close "+refusal.child) && named(reason)
		}) {
			t.Errorf("the child's architect was not given the cause of the refused close, naming the input %s, within 10s: told %q",
				refusal.input, refusal.told)
		}
	})
}

// composedNestedScenario runs a parent issue whose task f is bound to its existing child issue, whose
// task h needs f, and whose task g is independent. The child runs its own plan under its own
// architect, with a role prompt of its own plan. Its inputs f1 and f2 start at once and change one
// line in two ways, each with an independent attester. A first join that holds only f1 passes its
// check and lands; Dispatch then refuses the child's verified close and the daemon tells the
// child's architect why. The child's architect selects a version that adds join f3 of both
// inputs, and Dispatch refuses a child-written version of the parent's plan, a parent-written
// version of the child's plan, and a child version whose checks wait on each other's protected
// delivery. f3 resolves the conflict and keeps both changes, its merge task lands it, and f and h
// wait while the child's last check is open. After the child's verified close h starts, and its
// first checkout holds f3's commit and both input changes. g runs while f waits.
func composedNestedScenario(t *testing.T, layout nestedLayout, refusal *nestedRefusal) {
	f := newComposedOutside(t, "nested-join")
	f.home.cfg.Models = append(f.home.cfg.Models, nestedInspectorModel)
	s := &nestedScenario{f: f, t: t, layout: layout, inputs: map[string]composedWorker{}, refusal: refusal}
	s.parent = f.issue(f.home, "Parent whose task runs in its child", "backlog", "")
	s.child = f.issue(f.home, "Child that joins two inputs", "backlog", s.parent.Key)
	base := f.gitHome.Commit(t, "main", map[string]string{nestedSharedFile: nestedBaseLine}, "Add the shared line")
	s.listener = f.deliveryListener()
	s.first = f.gitHome.Commit(t, "nested-f1", map[string]string{nestedSharedFile: nestedFirstLine}, "Change the shared line the first way")
	s.second = f.gitHome.Commit(t, "nested-f2", map[string]string{nestedSharedFile: nestedSecondLine}, "Change the shared line the second way")
	f.sourceGitHub("branch at the first input", http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/nested-conflict", "sha": s.first}, http.StatusCreated)
	f.sourceGitHub("merge the second input into the first", http.MethodPost, "/merges", map[string]string{"head": "nested-f2", "base": "nested-conflict"}, http.StatusConflict)
	if f.gitHome.Head(t, "main") != base {
		t.Fatalf("the conflicting inputs moved main from %s", base)
	}

	s.selectPlans()
	f.home.boot()
	f.admitWithApprovedSpec(f.home, s.parent)
	f.admitPlannedChild(f.home, s.child)
	f.home.admitted(s.child.Key)
	s.ownArchitects()
	s.startInputs()
	if layout == nestedInputsInChild {
		s.offerJoinWithoutSecondInput()
	}
	join, pull := s.addJoinAndRefuseOtherVersions()
	s.passJoin(join, pull)
	t.Run("join-merges", func(sub *testing.T) {
		f.t, s.t = sub, sub
		defer func() { f.t, s.t = t, t }()
		landed, evidence := s.mergeJoin(join, pull)
		s.startConsumer(join, landed, evidence)
		f.finish(s.starts, s.receipts)
	})
}

func (s *nestedScenario) selectPlans() {
	f, t := s.f, s.t
	delegated := map[string]any{"id": "f", "role": "implementer", "child_issue": s.child.Key, "merges": false}
	waiting := composedOutsideTask("h", "f")
	waiting["workspace"] = "worktree"
	s.parentTasks = []map[string]any{delegated, waiting, composedOutsideTask("g")}
	if s.layout == nestedSecondInputInParent {
		s.parentTasks = append(s.parentTasks, composedOutsideTask("f2"))
	}
	s.parentPlan = uuid.NewString()
	f.selectAs("parent-plan", composedTeam{rig: f.home}, s.parent.Key, s.parentPlan,
		composedPlanBody("default", "", 0, s.parentTasks...), http.StatusOK)
	tasks := []map[string]any{composedOutsideTask("f1"), nestedCheck("f1-check", string(nestedInspector), "f1")}
	if s.layout == nestedInputsInChild {
		f.sourceGitHub("branch the first join at f1", http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/nested-j", "sha": s.first}, http.StatusCreated)
		wrong := f.gitHome.Commit(t, "nested-j", map[string]string{"j.txt": "joins the first input alone\n"}, "Join f1 alone")
		s.wrongPull = f.openDeliveryPullAt(s.listener, s.child.Key, "nested-j", "main", wrong)
		join := composedTaskAs("j", "joiner", "f1", "f2")
		join["merges"], join["repository"], join["pull_request"] = true, composedSourceRepo, s.wrongPull.number
		tasks = append(tasks, composedOutsideTask("f2"), nestedCheck("f2-check", "reviewer", "f2"), join, nestedCheck("j-check", "tester", "j"))
	}
	s.childDoc = f.home.uploadDocument(s.child.Key, "plan.md", nestedDocument(nestedIDs(tasks)...))
	s.childVersion = 1
	s.childPlan = uuid.NewString()
	f.selectAs("child-plan", composedTeam{rig: f.home}, s.child.Key, s.childPlan,
		composedPlanBody("owner", s.childDoc, s.childVersion, tasks...), http.StatusOK)
}

func (s *nestedScenario) ownArchitects() {
	f, t := s.f, s.t
	parent, child := f.home.architects[s.parent.Key], f.home.architects[s.child.Key]
	if parent.session == "" || child.session == "" || parent.session == child.session ||
		parent.launch.Claim != f.home.architectToken(s.parent.Key) || child.launch.Claim != f.home.architectToken(s.child.Key) {
		t.Fatalf("the parent and the child run under architects %s (%s) and %s (%s), want one of each issue's own",
			parent.session, parent.launch.Claim, child.session, child.launch.Claim)
	}
	s.parentArchitect, s.childArchitect = parent.session, child.session
	s.parentTopic = notify.RoleTopicPrefix + string(parent.launch.Claim)
	s.childTopic = notify.RoleTopicPrefix + string(child.launch.Claim)
	s.childTeam = f.planTeam(f.home, s.child.Key)
	if s.childTeam.architectSession != s.childArchitect {
		t.Fatalf("the child's plan team acts for %s, want the child's architect %s", s.childTeam.architectSession, s.childArchitect)
	}
}

func (s *nestedScenario) startInputs() {
	f, t := s.f, s.t
	parentWork := []composedWorker{f.worker(f.home, s.parent.Key, claim.RoleImplementer)}
	if s.layout == nestedSecondInputInParent {
		parentWork = append(parentWork, f.worker(f.home, s.parent.Key, claim.RoleImplementer, parentWork[0].start.Claim))
	}
	started := f.workflow("parent-independent-start", s.parent.Key)
	for _, w := range parentWork {
		s.starts = append(s.starts, w.start)
		if w.start.Attempt == started.slot(t, "g").Attempt {
			s.independent = w
		}
	}
	f.assertStart(s.independent, s.parent.Key, started.slot(t, "g"))

	ids := []string{"f1"}
	if s.layout == nestedInputsInChild {
		ids = append(ids, "f2")
	}
	workers := []composedWorker{f.worker(f.home, s.child.Key, claim.RoleImplementer)}
	if len(ids) == 2 {
		workers = append(workers, f.worker(f.home, s.child.Key, claim.RoleImplementer, workers[0].start.Claim))
	}
	atOnce := f.workflow("child-inputs-at-once", s.child.Key)
	for _, w := range workers {
		s.starts = append(s.starts, w.start)
		for _, id := range ids {
			if slot := atOnce.slot(t, id); w.start.Attempt == slot.Attempt {
				f.assertStart(w, s.child.Key, slot)
				s.inputs[id] = w
			}
		}
	}
	if len(s.inputs) != len(ids) {
		t.Fatalf("the child's first workers run %+v, want %v at once", workers, ids)
	}
	childTeam, err := openOutboxStore(t, f.home.pool).TaskTeamRun(t.Context(), s.child.Key)
	if err != nil || childTeam == "" {
		t.Fatalf("UNKNOWN: the child's own task team: %q (%v)", childTeam, err)
	}
	parentTeam := started.slot(t, "g").TeamRun
	for _, id := range ids {
		if slot := atOnce.slot(t, id); slot.TeamRun != childTeam || slot.TeamRun == parentTeam || s.inputs[id].start.TeamIssue != s.child.Key {
			t.Fatalf("%s runs under team %s for %s, want the child's own team %s, not the parent's %s", id, slot.TeamRun, s.inputs[id].start.TeamIssue, childTeam, parentTeam)
		}
	}
	commits := map[string]string{"f1": s.first, "f2": s.second}
	for _, id := range ids {
		s.receipts = append(s.receipts, f.report(s.inputs[id], report.Facts{Summary: "Input " + id + " is ready", Commit: commits[id], Body: `{}`}))
	}

	inspector := f.worker(f.home, s.child.Key, nestedInspector)
	s.attest(inspector, "f1-check", "f1", s.first, report.Facts{Summary: "Input f1 passes", Verdict: "pass", Commit: s.first})
	launch := nestedLaunchOf(t, f, s.child.Key, inspector)
	prompt, err := runtime.ComposePrompt(launch.Prompt)
	if launch.Role != nestedInspector || err != nil || !strings.Contains(prompt, nestedInspectorPrompt) {
		t.Fatalf("the child's attester of f1 ran as %s with prompt %q (%v), want the child's plan role %s and its prompt",
			launch.Role, prompt, err, nestedInspector)
	}
	if len(ids) == 2 {
		reviewer := f.worker(f.home, s.child.Key, claim.RoleReviewer)
		s.attest(reviewer, "f2-check", "f2", s.second, report.Facts{Summary: "Input f2 passes", Verdict: "pass", Commit: s.second, Body: `{}`})
	}
}

// attest checks that worker w starts check id of the child on the exact attempt and commit of work,
// independent of the work's own worker, and that its pass stands.
func (s *nestedScenario) attest(w composedWorker, id, work, commit string, facts report.Facts) report.Receipt {
	f, t := s.f, s.t
	view := f.workflow(id+"-start", s.child.Key)
	f.assertStart(w, s.child.Key, view.slot(t, id))
	producer := s.inputs[work]
	attempt := nestedAttempt(t, view, w.start.Attempt)
	if !slices.Contains(attempt.Inputs, report.AttemptInput{Attempt: producer.start.Attempt, Attests: true}) || w.start.Session == producer.start.Session {
		t.Fatalf("%s started as %+v, want an independent attester of %s's attempt %s", id, attempt, work, producer.start.Attempt)
	}
	receipt := f.report(w, facts)
	s.starts, s.receipts = append(s.starts, w.start), append(s.receipts, receipt)
	if passed := nestedAttempt(t, f.workflow(id+"-passed", s.child.Key), w.start.Attempt); !passed.PassStands ||
		passed.Report == nil || passed.Report.ID != receipt.ID || passed.Report.Commit != commit {
		t.Fatalf("%s's pass at %s does not stand: %+v", id, commit, passed)
	}
	return receipt
}

// offerJoinWithoutSecondInput runs the first join j, whose result holds f1 and not f2. Its check
// passes and its merge task lands its pull request. Dispatch refuses the child's verified close,
// and the daemon gives the child's architect the cause.
func (s *nestedScenario) offerJoinWithoutSecondInput() {
	f, t := s.f, s.t
	view := f.workflow("first-join-ready", s.child.Key)
	joiner := f.workerFor(f.home, s.child.Key, claim.RoleImplementer, view.slot(t, "j").Key)
	f.assertStart(joiner, s.child.Key, view.slot(t, "j"))
	s.starts = append(s.starts, joiner.start)
	s.receipts = append(s.receipts, f.report(joiner, report.Facts{Summary: "Joined the inputs", Commit: s.wrongPull.head, PullRequest: s.wrongPull.result(), Body: `{}`}))
	checkStart, checked := nestedPassCheck(f, s.child.Key, s.wrongPull, "j-check")
	s.starts, s.receipts = append(s.starts, checkStart), append(s.receipts, checked)
	if ready := nestedSnapshotSlot(f, s.child.Key, "j").DeliveryReady; ready == nil || *ready {
		t.Fatalf("Dispatch counts the delivery of the join that lacks f2 as ready or does not say: %v", ready)
	}
	landed := f.landDeliveryPull(s.listener, "first-join-outside-merge", s.wrongPull, true)
	t.Logf("GitHub merged the first join outside a merge task at %s", landed.Merge)
	f.assertChildWaiting("h-after-first-join", s.parent.Key, "h", s.child.Key)
	if joined := nestedAttemptOf(t, f.workflow("first-join-landed", s.child.Key), "j"); joined.Delivered {
		t.Fatalf("Dispatch counts the join %s, whose head lacks f2, as delivered", joined.ID)
	}

	client := f.clients[f.home]
	var refused struct {
		Outcome string  `json:"outcome"`
		Code    *string `json:"code"`
		Reason  string  `json:"reason"`
	}
	for try := range 8 {
		state := f.readClose(fmt.Sprintf("first-join-close-basis-%d", try+1), s.child.Key)
		if state.State != "open" {
			t.Fatalf("the child whose join lacks an input closed: %+v", state)
		}
		answer := f.callWith(client, fmt.Sprintf("first-join-close-refused-%d", try+1), http.MethodPost, "/api/v2/issues/"+s.child.Key+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": *state.Revision}, http.StatusConflict)
		if err := json.Unmarshal(answer, &refused); err != nil || refused.Outcome != "refused" || refused.Code == nil {
			t.Fatalf("decode Dispatch's refusal of the child's close: %s (%v)", answer, err)
		}
		t.Logf("Dispatch refused the verified close of %s: %s", s.child.Key, answer)
		if *refused.Code != "CLOSE_REVISION_STALE" {
			break
		}
	}
	if *refused.Code != "CLOSE_DELIVERY_MISSING" {
		t.Fatalf("Dispatch refused the verified close of %s with %s, want CLOSE_DELIVERY_MISSING: %s", s.child.Key, *refused.Code, refused.Reason)
	}
	if after := f.readClose("first-join-still-open", s.child.Key); after.State != "open" || after.Disposition != nil {
		t.Fatalf("the refused close changed the child: %+v", after)
	}
	s.refusal.observed, s.refusal.child, s.refusal.closing, s.refusal.input = true, s.child.Key, refused.Reason, "f2"
	for _, message := range f.notices.acceptedOn(s.parentTopic) {
		if strings.Contains(message.Payload, "close-refused") {
			t.Fatalf("the parent's architect was told of the child's refused close: %s", message.Payload)
		}
	}
	testwait.Holds(10*time.Second, testwait.Poll, func() bool { return s.childToldWhy() })
}

// childToldWhy records each close-refused notice the daemon sent the child's architect, and reports
// whether one arrived.
func (s *nestedScenario) childToldWhy() bool {
	type notice struct {
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	}
	var told []string
	for _, message := range s.f.notices.acceptedOn(s.childTopic) {
		var sent notice
		if json.Unmarshal([]byte(message.Payload), &sent) == nil && sent.Kind == "close-refused" {
			told = append(told, sent.Reason)
		}
	}
	s.refusal.told = told
	return len(told) > 0
}

// addJoinAndRefuseOtherVersions lets the child's architect select the version that adds join f3 of
// both inputs, then has Dispatch refuse three other versions before f3 reports.
func (s *nestedScenario) addJoinAndRefuseOtherVersions() (string, composedPull) {
	f, t := s.f, s.t
	git := fixturegit.Isolated(t, t.TempDir()).With("GIT_AUTHOR_NAME=Joiner", "GIT_AUTHOR_EMAIL=joiner@example.com",
		"GIT_COMMITTER_NAME=Joiner", "GIT_COMMITTER_EMAIL=joiner@example.com")
	onto := f.gitHome.Head(t, "main")
	var head string
	if s.layout == nestedInputsInChild {
		f.sourceGitHub("branch the join at main", http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/nested-f3", "sha": onto}, http.StatusCreated)
		f.sourceGitHub("merge the second input into main", http.MethodPost, "/merges", map[string]string{"head": "nested-f2", "base": "nested-f3"}, http.StatusConflict)
		resolved := f.gitHome.Commit(t, "nested-f3-tree", map[string]string{nestedSharedFile: nestedFirstLine + nestedSecondLine}, "Keep both changes of the shared line")
		tree := git.Run(f.gitHome.Dir(), "git", "rev-parse", resolved+"^{tree}")
		head = git.Run(f.gitHome.Dir(), "git", "commit-tree", tree, "-p", onto, "-p", s.second, "-m", "Join f1 and f2, keeping both changes")
		git.Run(f.gitHome.Dir(), "git", "update-ref", "refs/heads/nested-f3", head, onto)
	} else {
		f.sourceGitHub("branch the join at f1", http.MethodPost, "/git/refs", map[string]string{"ref": "refs/heads/nested-f3", "sha": s.first}, http.StatusCreated)
		head = f.gitHome.Commit(t, "nested-f3", map[string]string{"f3.txt": "joins the first input\n"}, "Join f1")
	}
	pull := f.openDeliveryPullAt(s.listener, s.child.Key, "nested-f3", "main", head)
	join := composedTaskAs("f3", "joiner", "f1")
	tasks := []map[string]any{composedOutsideTask("f1"), nestedCheck("f1-check", string(nestedInspector), "f1")}
	if s.layout == nestedInputsInChild {
		join = composedTaskAs("f3", "joiner", "f1", "f2")
		tasks = append(tasks, composedOutsideTask("f2"), nestedCheck("f2-check", "reviewer", "f2"))
	}
	join["merges"], join["repository"], join["pull_request"] = true, composedSourceRepo, pull.number
	tasks = append(tasks, join, nestedCheck("f3-check", "tester", "f3"), composedTaskAs("q-verify", "tester", "f3"))

	s.publishChildVersion(tasks)
	body := composedPlanBody("owner", s.childDoc, s.childVersion, tasks...)
	if s.layout == nestedInputsInChild {
		body["cancellations"] = []map[string]string{
			{"task": "j", "reason": "The first join lacks the second input."},
			{"task": "j-check", "reason": "It checked the join that lacks the second input."},
		}
		const tag = "nested-first-join"
		git.Run(f.gitHome.Dir(), "git", "update-ref", "refs/tags/"+tag, s.wrongPull.head)
		f.pullObservations.Store("/repos/"+composedSourceRepo+"/git/ref/tags/"+tag,
			map[string]any{"ref": "refs/tags/" + tag, "object": map[string]string{"type": "commit", "sha": s.wrongPull.head}})
		body["archives"] = []report.TaskArchive{{Task: f.workflow("first-join-archive", s.child.Key).slot(t, "j").Key,
			Repository: composedSourceRepo, Tag: tag, Commit: s.wrongPull.head}}
	}
	f.selectAs("child-plan-with-join", s.childTeam, s.child.Key, s.childPlan, body, http.StatusOK)
	selected := f.workflow("child-join-selected", s.child.Key)
	if selected.Plan == nil || selected.Plan.ID != s.childPlan || selected.Plan.Version != s.childVersion {
		t.Fatalf("the child's architect's version %d of %s is not selected: %+v", s.childVersion, s.childPlan, selected.Plan)
	}
	for id, w := range s.inputs {
		if slot := selected.slot(t, id); slot.Attempt != w.start.Attempt {
			t.Fatalf("the join's version replaced %s's attempt %s with %q", id, w.start.Attempt, slot.Attempt)
		}
	}
	parentBefore := f.workflow("parent-before-refusals", s.parent.Key)

	parentTeam := f.planTeam(f.home, s.parent.Key)
	if parentTeam.architectSession != s.parentArchitect {
		t.Fatalf("the parent's plan team acts for %s, want the parent's architect %s", parentTeam.architectSession, s.parentArchitect)
	}
	fromChild := parentTeam
	fromChild.architectSession = s.childArchitect
	changed := slices.Clone(s.parentTasks)
	changed[1] = composedTaskAs("h", "reviewer", "f")
	parentBody := composedPlanBody("default", "", 0, changed...)
	parentBody["generation"] = 2
	s.requireRefusal("child-architect-changes-h", fromChild, s.parent.Key, uuid.NewString(), parentBody, http.StatusForbidden, "RUN_REPORT_FORBIDDEN",
		"only the plan holder's current architect can write the plan, so this version cannot change or remove task h of "+s.parent.Key)

	cycle := slices.Clone(tasks)
	merger := func(id, work string) map[string]any {
		task := composedTaskAs(id, "merger", work)
		task["merges"] = true
		return task
	}
	consumer := func(id, merge string) map[string]any { return composedTaskAs(id, "planner", merge) }
	check := func(id, work, waits string) map[string]any {
		task := composedTaskAs(id, "reviewer", waits)
		task["attests"] = []string{work}
		return task
	}
	cycle = append(cycle, composedOutsideTask("f4"), merger("m4", "f4"), consumer("u4", "m4"), check("ft4", "f4", "u5"),
		composedOutsideTask("f5"), merger("m5", "f5"), consumer("u5", "m5"), check("ft5", "f5", "u4"))
	s.publishChildVersion(cycle)

	fromParent := s.childTeam
	fromParent.architectSession = s.parentArchitect
	removed := slices.DeleteFunc(slices.Clone(tasks), func(task map[string]any) bool { return task["id"] == "f1" })
	s.requireRefusal("parent-architect-removes-f1", fromParent, s.child.Key, s.childPlan, composedPlanBody("owner", s.childDoc, s.childVersion, removed...),
		http.StatusForbidden, "RUN_REPORT_FORBIDDEN",
		"only the plan holder's current architect can write the plan, so this version cannot change or remove task f1 of "+s.child.Key)
	s.requireRefusal("child-cycle-version", s.childTeam, s.child.Key, s.childPlan, composedPlanBody("owner", s.childDoc, s.childVersion, cycle...),
		http.StatusBadRequest, "PLAN_INPUT", nestedCycle)

	parentAfter := f.workflow("parent-after-refusals", s.parent.Key)
	childAfter := f.workflow("child-after-refusals", s.child.Key)
	if parentAfter.Plan == nil || parentBefore.Plan == nil || parentAfter.Plan.ID != parentBefore.Plan.ID || parentAfter.Plan.Version != parentBefore.Plan.Version ||
		len(parentAfter.Plan.Tasks) != len(parentBefore.Plan.Tasks) || childAfter.Plan == nil || childAfter.Plan.ID != s.childPlan || childAfter.Plan.Version != selected.Plan.Version {
		t.Fatalf("a refused version replaced a selected plan: parent %+v then %+v, child %+v then %+v", parentBefore.Plan, parentAfter.Plan, selected.Plan, childAfter.Plan)
	}
	if held := nestedAttemptOf(t, childAfter, "f3"); held.ID != "" && held.Report != nil {
		t.Fatalf("f3 reported before the refusals: %+v", held)
	}
	return head, pull
}

// publishChildVersion uploads the next version of the child's plan document as the child's architect.
func (s *nestedScenario) publishChildVersion(tasks []map[string]any) {
	f, t := s.f, s.t
	client, session := f.architectClient(s.childTeam)
	answer := f.callWith(client, fmt.Sprintf("child-plan-document-%d", s.childVersion+1), http.MethodPost, "/api/v1/issues/"+s.child.Key+"/artifacts", map[string]any{
		"name": "plan.md", "content": nestedDocument(nestedIDs(tasks)...), "actor": map[string]string{"kind": "session", "id": session},
		"precondition": map[string]string{"document": f.home.documentToken(s.child.Key, "plan.md")},
	}, http.StatusCreated, http.StatusOK)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(answer, &uploaded); err != nil || uploaded.Artifact.ID != s.childDoc {
		t.Fatalf("the child's architect's plan document is %s (%v), want a new version of %s", answer, err, s.childDoc)
	}
	s.childVersion++
}

func (s *nestedScenario) requireRefusal(label string, team composedTeam, issue, plan string, body map[string]any, status int, code, reason string) {
	s.t.Helper()
	answer := s.f.selectAs(label, team, issue, plan, body, status)
	var refused struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &refused); err != nil || refused.Code != code || !strings.Contains(refused.Error, reason) {
		s.t.Fatalf("%s: Dispatch answered %s (%v), want %s naming %q", label, answer, err, code, reason)
	}
}

// passJoin runs f3 and its check; h still waits, and g reports while f waits.
func (s *nestedScenario) passJoin(head string, pull composedPull) {
	f, t := s.f, s.t
	view := f.workflow("child-join-start", s.child.Key)
	joiner := f.workerFor(f.home, s.child.Key, claim.RoleImplementer, view.slot(t, "f3").Key)
	view = f.workflow("child-join-started", s.child.Key)
	f.assertStart(joiner, s.child.Key, view.slot(t, "f3"))
	joining := nestedAttempt(t, view, joiner.start.Attempt)
	for id, w := range s.inputs {
		if !slices.ContainsFunc(joining.Inputs, func(input report.AttemptInput) bool { return input.Attempt == w.start.Attempt }) {
			t.Fatalf("f3 started on inputs %+v, without %s's attempt %s", joining.Inputs, id, w.start.Attempt)
		}
	}
	s.starts = append(s.starts, joiner.start)
	s.receipts = append(s.receipts, f.report(joiner, report.Facts{Summary: "Joined f1 and f2", Commit: head, PullRequest: pull.result(), Body: `{}`}))
	t.Logf("the join's inputs and head: f1 %s, f2 %s, f3 %s on pull request #%d", s.first, s.second, head, pull.number)
	checkStart, checked := nestedPassCheck(f, s.child.Key, pull, "f3-check")
	s.starts, s.receipts = append(s.starts, checkStart), append(s.receipts, checked)
	f.assertChildWaiting("h-before-protected-merge", s.parent.Key, "h", s.child.Key)
	s.receipts = append(s.receipts, f.report(s.independent, report.Facts{Summary: "g is done while f waits", Body: `{}`,
		Commit: f.gitHome.Commit(t, "nested-g", map[string]string{"g.txt": "work of g\n"}, "Produce g")}))
}

// mergeJoin lands f3's pull request through its merge task as a protected merge, and runs the
// child's last check after the merge. f and h wait through the protected merge while that check is
// open. It returns the merge and the event of the child's verified close.
func (s *nestedScenario) mergeJoin(head string, pull composedPull) (composedFinalization, string) {
	f, t := s.f, s.t
	merger := f.workerFor(f.home, s.child.Key, claim.RoleMerger, nestedServedBy(f, s.child.Key, "f3", "merger").Key)
	s.starts = append(s.starts, merger.start)
	landed := f.landDeliveryPull(s.listener, "child-protected", pull, true)
	s.receipts = append(s.receipts, f.report(merger, report.Facts{Summary: "The join is merged", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: composedSourceRepo, Number: pull.number, MergeCommit: landed.Merge}}))
	f.assertChildWaiting("h-after-protected-merge", s.parent.Key, "h", s.child.Key)
	verifier := f.workerFor(f.home, s.child.Key, claim.RoleTester, f.workflow("child-last-check", s.child.Key).slot(t, "q-verify").Key)
	s.starts = append(s.starts, verifier.start)
	if testwait.Holds(2*time.Second, testwait.Poll, func() bool {
		h := f.workflow("h-while-check-open", s.parent.Key).slot(t, "h")
		return h.Ready || h.Attempt != "" || f.readClose("child-while-check-open", s.child.Key).State == "closed"
	}) {
		t.Fatal("the child closed or h started after the protected merge while the child's last check was open")
	}
	s.receipts = append(s.receipts, f.report(verifier, report.Facts{Summary: "The merged join passes", Verdict: "pass", Commit: landed.Merge, Body: `{}`}))
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		return len(f.readClose("child-close-blockers", s.child.Key).Blockers) == 0
	}) {
		f.workflow("child-delivery-unknown", s.child.Key)
		t.Fatalf("UNKNOWN: Dispatch did not count f3's protected join as the child's delivery: %+v", f.readClose("child-close-blockers", s.child.Key))
	}
	return landed, f.verifyClose(composedTeam{rig: f.home, issue: s.child.Key})
}

// nestedSnapshot reads Dispatch's workflow of issue.
func nestedSnapshot(f *composedOutside, label, issue string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	var snapshot dispatch.WorkflowSnapshot
	body := f.callWith(f.clients[f.home], label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Issue != issue {
		f.t.Fatalf("read the workflow of %s: %s (%v)", issue, body, err)
	}
	return snapshot
}

// nestedSnapshotSlot answers the uncancelled task id of issue as Dispatch's workflow shows it.
func nestedSnapshotSlot(f *composedOutside, issue, id string) dispatch.WorkflowTaskSlot {
	f.t.Helper()
	snapshot := nestedSnapshot(f, issue+"-slot-"+id, issue)
	for _, slot := range snapshot.Tasks {
		if slot.ID == id && !slot.Cancelled {
			return slot
		}
	}
	f.t.Fatalf("UNKNOWN: %s has no task %s: %+v", issue, id, snapshot.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

// nestedServedBy waits up to 20s for the generated task of role on issue that serves its task id.
func nestedServedBy(f *composedOutside, issue, id, role string) dispatch.WorkflowTaskSlot {
	f.t.Helper()
	var slot dispatch.WorkflowTaskSlot
	if !testwait.Holds(20*time.Second, testwait.Poll, func() bool {
		var found bool
		slot, found = nestedGenerated(f, issue, id, role)
		return found
	}) {
		tasks, _ := json.Marshal(nestedSnapshot(f, issue+"-no-"+role+"-of-"+id, issue).Tasks)
		f.t.Fatalf("UNKNOWN: %s shows no %s task that serves %s within 20s: %s", issue, role, id, tasks)
	}
	return slot
}

// nestedGenerated answers the generated task of role on issue that serves its task id, and false
// while Dispatch shows none: it shows a generated task once it is ready or held.
func nestedGenerated(f *composedOutside, issue, id, role string) (dispatch.WorkflowTaskSlot, bool) {
	f.t.Helper()
	snapshot := nestedSnapshot(f, issue+"-"+role+"-of-"+id, issue)
	served := ""
	for _, slot := range snapshot.Tasks {
		if slot.ID == id && !slot.Cancelled {
			served = slot.Key
		}
	}
	for _, slot := range snapshot.Tasks {
		if served != "" && slot.Role == role && slot.Serves != nil && *slot.Serves == served && !slot.Cancelled {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

// nestedDelegated answers the task of issue that is bound to child, as Dispatch's workflow shows it.
func nestedDelegated(f *composedOutside, label, issue, child string) dispatch.WorkflowTaskSlot {
	f.t.Helper()
	snapshot := nestedSnapshot(f, label, issue)
	for _, slot := range snapshot.Tasks {
		if slot.Child != nil && slot.Child.Issue == child {
			return slot
		}
	}
	f.t.Fatalf("UNKNOWN: %s holds no task bound to its child %s: %+v", issue, child, snapshot.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

// startConsumer checks that h starts only after the child's verified close, in a worktree at the
// protected merge, whose checkout holds f3's last commit and both input changes.
func (s *nestedScenario) startConsumer(head string, landed composedFinalization, evidence string) {
	f, t := s.f, s.t
	waiting := f.workflow("h-after-verified-close", s.parent.Key)
	consumer := f.workerForTask(f.home, s.parent.Key, claim.RoleImplementer, waiting.slot(t, "h").Key, true)
	resumed := f.workflow("h-started", s.parent.Key)
	f.assertStart(consumer, s.parent.Key, resumed.slot(t, "h"))
	s.starts = append(s.starts, consumer.start)
	assertComposedChildInput(t, resumed, consumer, s.child.Key, evidence)
	if delegated := nestedDelegated(f, "f-done-at-h-start", s.parent.Key, s.child.Key); delegated.ChildClosedSeq == nil || delegated.State != "done" {
		t.Fatalf("h started while %s does not count its task %s done on the child's verified close: %+v", s.parent.Key, delegated.ID, delegated)
	}
	placement := composedLaunchPlacement(t, resumed, consumer)
	if placement.Workspace != "worktree" || placement.Repository != composedSourceRepo || placement.Revision != landed.Merge ||
		consumer.start.Checkout != landed.Merge || consumer.checkout == "" {
		t.Fatalf("h launched at %+v with checkout %s in %q, want a worktree of %s at the protected merge %s",
			placement, consumer.start.Checkout, consumer.checkout, composedSourceRepo, landed.Merge)
	}
	git := fixturegit.Isolated(t, t.TempDir())
	if _, err := git.Try(consumer.checkout, "git", "merge-base", "--is-ancestor", head, "HEAD"); err != nil {
		t.Fatalf("h's first checkout at %s does not hold f3's last commit %s: %v", consumer.start.Checkout, head, err)
	}
	shared, err := os.ReadFile(filepath.Join(consumer.checkout, nestedSharedFile))
	if err != nil {
		t.Fatal(err)
	}
	for input, line := range map[string]string{"f1": nestedFirstLine, "f2": nestedSecondLine} {
		if !strings.Contains(string(shared), line) {
			t.Fatalf("h's first checkout at %s lacks %s's change: %s reads %q", consumer.start.Checkout, input, nestedSharedFile, shared)
		}
	}
	composedCapture(t, "nested-join-h-launch.json", map[string]any{
		"parent": s.parent.Key, "child": s.child.Key, "f1": s.first, "f2": s.second, "join": head,
		"protected_head": landed.Merge, "h_placement": placement, "verified_close": evidence,
	})
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		return f.architectMessages()[strings.TrimPrefix(s.parentTopic, notify.RoleTopicPrefix)]["child-closed"] != 0
	}) {
		t.Error("the parent's architect was not told that its child closed")
	}
	messages := f.architectMessages()
	composedCapture(t, "nested-join-architect-messages.json", messages)
	for architect, sent := range messages {
		for _, kind := range []string{"pr-merged", "carried-gate-opened", "child-status", "held", "worker-silent"} {
			if sent[kind] != 0 {
				t.Errorf("%s was sent %d %s, which ask nothing of it: %v", architect, sent[kind], kind, sent)
			}
		}
	}
}

// nestedPassCheck runs the tester of check id of issue, found by its own task, and reports its pass
// at the head of pull.
func nestedPassCheck(f *composedOutside, issue string, pull composedPull, id string) (composedWorkerStart, report.Receipt) {
	f.t.Helper()
	checker := f.workerFor(f.home, issue, claim.RoleTester, f.workflow(id+"-ready", issue).slot(f.t, id).Key)
	f.assertStart(checker, issue, f.workflow(id+"-start", issue).slot(f.t, id))
	return checker.start, f.report(checker, report.Facts{Summary: "Independent pass on the delivery head", Verdict: "pass", Commit: pull.head, Body: `{}`})
}

func nestedCheck(id, role, work string) map[string]any {
	task := composedTaskAs(id, role, work)
	task["attests"] = []string{work}
	return task
}

func nestedIDs(tasks []map[string]any) []string {
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task["id"].(string))
	}
	return ids
}

func nestedDocument(ids ...string) string {
	var text strings.Builder
	fmt.Fprintf(&text, ":::plan_role{#%s type=\"testing\" model=%q}\n%s\n:::\n\n", nestedInspector, nestedInspectorModel, nestedInspectorPrompt)
	for _, id := range ids {
		fmt.Fprintf(&text, ":::plan_task{#%s}\nCarry out task %s.\n:::\n\n", id, id)
	}
	return text.String()
}

func nestedAttempt(t *testing.T, view composedOutsideWorkflow, id string) report.TaskAttempt {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt report.TaskAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("Dispatch did not enumerate the attempt %s on %s", id, view.Issue)
	return report.TaskAttempt{}
}

// nestedAttemptOf answers the attempt that holds task id's slot, or an empty attempt when none does.
func nestedAttemptOf(t *testing.T, view composedOutsideWorkflow, id string) report.TaskAttempt {
	t.Helper()
	if slot := view.slot(t, id); slot.Attempt != "" {
		return nestedAttempt(t, view, slot.Attempt)
	}
	return report.TaskAttempt{}
}

func nestedLaunchOf(t *testing.T, f *composedOutside, issue string, w composedWorker) runtime.SpawnSpec {
	t.Helper()
	for _, launch := range f.workerRuntimes[f.home].launchesFor(issue) {
		if launch.spec.Claim == w.start.Claim && launch.spec.Generation == w.start.Generation {
			return launch.spec
		}
	}
	t.Fatalf("UNKNOWN: no runtime launch of %s at generation %d on %s", w.start.Claim, w.start.Generation, issue)
	return runtime.SpawnSpec{}
}

// assertChildWaiting fails if task of issue has left its wait, or the task of issue bound to child
// counts as done, while child is still open. It reads the parent first and the child after, so a
// child that closes in between fails nothing.
func (f *composedOutside) assertChildWaiting(label, issue, task, child string) {
	f.t.Helper()
	slot := f.workflow(label, issue).slot(f.t, task)
	delegated := nestedDelegated(f, label+"-delegated", issue, child)
	if f.readClose(label+"-child", child).State == "closed" {
		return
	}
	if slot.Ready || slot.Attempt != "" {
		f.t.Fatalf("%s: %s/%s left its wait before the child's verified close: %+v", label, issue, task, slot)
	}
	if delegated.ChildClosedSeq != nil || delegated.State == "done" {
		f.t.Fatalf("%s: %s counts its task %s bound to %s as done before the child's verified close: %+v", label, issue, delegated.ID, child, delegated)
	}
}

// sourceGitHub sends one request to the source repository's GitHub stand-in and fails unless it answers want.
func (f *composedOutside) sourceGitHub(label, method, path string, body any, want int) []byte {
	f.t.Helper()
	status, answer := dispatchAnswerWith(f.t, f.home.github, method, "/repos/"+composedSourceRepo+path, body, func(*http.Request) {})
	if status != want {
		f.t.Fatalf("%s: HTTP %d %s, want %d", label, status, answer, want)
	}
	return answer
}

// composedLaunchPlacement answers the placement Dispatch confirmed for the consumer's launch.
func composedLaunchPlacement(t *testing.T, view composedOutsideWorkflow, consumer composedWorker) report.Placement {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt struct {
			ID       string `json:"id"`
			Launches []struct {
				Number    uint64            `json:"number"`
				Placement *report.Placement `json:"placement"`
			} `json:"launches"`
		}
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID != consumer.start.Attempt {
			continue
		}
		for _, launch := range attempt.Launches {
			if launch.Number == consumer.start.Launch && launch.Placement != nil {
				return *launch.Placement
			}
		}
	}
	t.Fatalf("UNKNOWN: Dispatch holds no confirmed placement for %s's launch %d of attempt %s", view.Issue, consumer.start.Launch, consumer.start.Attempt)
	return report.Placement{}
}
