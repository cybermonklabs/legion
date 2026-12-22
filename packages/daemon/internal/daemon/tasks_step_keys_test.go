package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type toldOwnerRun struct {
	Task       string `json:"task"`
	Kind       string `json:"kind"`
	Place      int    `json:"place"`
	Starts     int64  `json:"starts"`
	Generation uint64 `json:"generation"`
}

type ownerRunNotice struct {
	Kind   record.NoticeKind `json:"kind"`
	Phase  phase.Phase       `json:"phase"`
	Run    toldOwnerRun      `json:"ownerStep"`
	Reason string            `json:"reason"`
}

func (r *tasksRig) ownerRunNotices(at phase.Phase) []ownerRunNotice {
	r.t.Helper()
	var got []ownerRunNotice
	for _, sent := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))) {
		var notice ownerRunNotice
		if err := json.Unmarshal([]byte(sent.Payload), &notice); err != nil {
			r.t.Fatalf("decode the owner's notice: %v", err)
		}
		if notice.Kind == record.OwnerStepNotice && notice.Phase == at {
			got = append(got, notice)
		}
	}
	return got
}

func (r *tasksRig) ownerRunAt(at phase.Phase, n int) ownerRunNotice {
	r.t.Helper()
	var got []ownerRunNotice
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("owner notice %d for %s", n, at), func() bool {
		got = r.ownerRunNotices(at)
		return len(got) >= n
	})
	return got[n-1]
}

func (r *tasksRig) completeOwner(run toldOwnerRun, req api.HandoffCompleteRequest) (int, string) {
	r.t.Helper()
	req.GrantID = r.worker(claim.RoleArchitect).grant()
	var body map[string]any
	encoded, err := json.Marshal(req)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &body); err != nil {
		r.t.Fatal(err)
	}
	body["ownerStep"] = run
	status, answer := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", body, false)
	return status, string(answer)
}

func (r *tasksRig) completeOwnerOK(run toldOwnerRun, req api.HandoffCompleteRequest) {
	r.t.Helper()
	if status, answer := r.completeOwner(run, req); status != http.StatusOK {
		r.t.Fatalf("complete owner's run %+v = %d %s, want 200", run, status, answer)
	}
}

func TestOwnerRunsAndCompletesATestStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	for _, invalid := range []struct{ doc, steps string }{
		{"acceptance-no-key.md", "implementer tester acceptance"},
		{"acceptance-other-key.md", "implementer tester acceptance:k"},
	} {
		p := r.document(invalid.doc, r.planText(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": invalid.steps}}))
		if status, body := r.registerPlan(p, 1); status != http.StatusConflict || !strings.Contains(body, "PLAN_REFUSED") {
			t.Fatalf("register_plan with %q = %d %s, want PLAN_REFUSED", invalid.steps, status, body)
		}
	}
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester:owner reviewer acceptance:owner"}})
	r.openGate(phase.Implementing)
	impl, first := r.nextStep("a's implementation")
	r.implement(impl, first)

	owner := r.worker(claim.RoleArchitect)
	got := r.ownerRunAt(phase.Testing, 1)
	want := toldOwnerRun{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 1, Generation: 1}
	if got.Run != want || !strings.Contains(got.Reason, "Write a.txt") {
		t.Fatalf("owner got %+v, want testing run %+v and the work of task a", got, want)
	}
	if launches := r.launchesOfRole(claim.RoleTester); len(launches) != 0 {
		t.Fatalf("tester worker launched for an owner step: %v", launches)
	}
	owner.ownTurn()
	req := testCompletion(r.repo.Head(t, first.branch))
	req.Report = r.report(owner.session, "test")

	for _, stale := range []toldOwnerRun{
		{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 2, Generation: 1},
		{Task: "a", Kind: record.PlaceStep, Place: 2, Starts: 1, Generation: 2},
	} {
		if status, body := r.completeOwner(stale, req); status != http.StatusConflict {
			t.Fatalf("complete mismatched run %+v = %d %s, want 409", stale, status, body)
		}
		if current := r.d.state().Issues[r.key].Phase; current != phase.Testing {
			t.Fatalf("mismatched owner report moved the issue to %s, want testing", current)
		}
	}

	r.completeOwnerOK(got.Run, req)
	r.waitPhase(phase.Reviewing)
	before := r.stepStarts()
	status, body := r.completeOwner(got.Run, req)
	if status != http.StatusOK && (status != http.StatusConflict || !strings.Contains(body, "HANDOFF_ALREADY_RECORDED")) {
		t.Fatalf("repeat owner's completion = %d %s, want acknowledgment of the recorded report", status, body)
	}
	if after := r.stepStarts(); !slices.Equal(before, after) || r.d.state().Issues[r.key].Phase != phase.Reviewing {
		t.Fatalf("replay changed the run counts or issue phase: before %v, after %v", before, after)
	}
	owner.endTurn()
}

func TestASecondOwnerStepWaitsForItsOwner(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"x", "y", "e"}, needs: map[string][]string{"e": {"x", "y"}},
		steps: map[string]string{"x": "implementer tester:owner", "y": "implementer tester:owner", "e": "tester acceptance:owner"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("x", "y")
	for _, task := range []string{"x", "y"} {
		start := starts[task]
		step, ok := taskStepOf(start.prompt)
		if !ok {
			t.Fatalf("no implementation step in %s's first prompt", task)
		}
		r.implement(start.agent, step)
	}
	first := r.ownerRunAt(phase.Testing, 1).Run
	waiting := "y"
	if first.Task == "y" {
		waiting = "x"
	} else if first.Task != "x" {
		t.Fatalf("unexpected first owner testing step: %+v", first)
	}
	checkWaitingOwner(t, r, first.Task, waiting, phase.Testing)
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	req := testCompletion(r.lasts[first.Task])
	req.Report = r.report(owner.session, "test")
	r.completeOwnerOK(first, req)
	owner.endTurn()
	if next := r.ownerRunAt(phase.Testing, 2).Run; next.Task != waiting || next.Place != 2 || next.Starts != 1 {
		t.Fatalf("owner received %+v after finishing %s, want %s's first testing run", next, first.Task, waiting)
	}
}

func checkWaitingOwner(t *testing.T, r *tasksRig, active, waiting string, at phase.Phase) {
	t.Helper()
	var rows map[string]taskRow
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, waiting+" to wait for the owner of "+active, func() bool {
		rows = r.taskRows()
		return rows[waiting].wait == record.StepWaitAgent
	})
	if !rows[active].open || rows[waiting].open || len(r.ownerRunNotices(at)) != 1 {
		t.Fatalf("owner has overlapping runs or notices: tasks %+v", rows)
	}
}

func TestKeyedAgentKeepsSessionAcrossRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		planner, tester runtime.Backend
		resumes         bool
	}{
		{name: "Oh My Pi resumes with the new role", resumes: true},
		{name: "a different backend starts a new session", tester: runtime.BackendClaude},
		{name: "Claude Code needs a new session for the new role", planner: runtime.BackendClaude, tester: runtime.BackendClaude},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testKeyedRoleChange(t, tc.planner, tc.tester, tc.resumes)
		})
	}
}

func testKeyedRoleChange(t *testing.T, from, to runtime.Backend, resumes bool) {
	t.Helper()
	r := newTasksRig(t, false, func(cfg *config.Config) {
		cfg.WorkerBackends = map[claim.Role]runtime.Backend{
			claim.RolePlanner: runtime.Of(from), claim.RoleTester: runtime.Of(to),
		}
	})
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "planner:k implementer tester:k reviewer acceptance:owner"}})
	r.openGate(phase.Planning)
	planner, plan := r.nextStep("a's planning step")
	if plan.task != "a" || plan.place != 1 {
		t.Fatalf("first step is %+v, want a at place 1", plan)
	}
	const planWord = "plan"
	if status, body := r.complete(planner, api.HandoffCompleteRequest{Summary: "planned the change", Report: r.report(planner.session, planWord)}); status != http.StatusOK {
		t.Fatalf("complete planner's step = %d %s, want 200", status, body)
	}
	planner.endTurn()
	impl, implementation := r.nextStep("a's implementation")
	r.implement(impl, implementation)
	tester, test := r.nextStep("a's testing step")
	if test.task != "a" || test.place != 3 || tester.token != planner.token {
		t.Fatalf("step %s/%d went to %s; want a/3 on planner's claim %s", test.task, test.place, tester.token, planner.token)
	}
	if (tester.session == planner.session) != resumes {
		t.Fatalf("planner session %s, tester session %s, want same session: %t", planner.session, tester.session, resumes)
	}
	if launch := lastLaunch(t, r.rt, tester.token); launch.Role != claim.RoleTester || runtime.Of(launch.Backend) != runtime.Of(to) {
		t.Fatalf("same claim runs with role %q on %q, want tester on %q", launch.Role, launch.Backend, runtime.Of(to))
	}
	if got := r.launchesOfRole(claim.RoleTester); len(got) != 0 {
		t.Fatalf("a separate tester claim was launched: %v", got)
	}
	if !resumes {
		if told := r.lostSessionNotices(planner.session); len(told) != 1 {
			t.Fatalf("the owner got %d notices about session %s, want one", len(told), planner.session)
		}
	}
	r.test(tester, test)
}

func TestOwnerReviewAndMovesRecordTheReportedCommit(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer reviewer:owner tester acceptance:owner"}})
	r.openGate(phase.Implementing)
	implementer, step := r.nextStep("a's implementation")
	r.implement(implementer, step)
	firstHead := r.lasts["a"]
	firstReview := r.ownerRunAt(phase.Reviewing, 1).Run
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", map[string]any{
		"grantId": owner.grant(), "issue": r.key, "task": "a", "to": phase.Implementing, "returnTo": 1,
		"reason": "The first implementation needs another change.", "commit": firstHead, "ownerStep": firstReview,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("owner moves back from review at %s = %d %s, want 200", firstHead, status, body)
	}
	r.requireOwnerEnd(firstReview, firstHead)
	owner.endTurn()

	implementer, step = r.nextStep("a's rework")
	r.implement(implementer, step)
	secondHead := r.lasts["a"]
	if firstHead == secondHead {
		t.Fatal("review control needs distinct commits on the pull request")
	}
	secondReview := r.ownerRunAt(phase.Reviewing, 2).Run
	owner.ownTurn()
	req := api.HandoffCompleteRequest{Summary: "Reviewed the implementation", Verdict: "approve", Commit: firstHead, Report: r.report(owner.session, "review")}
	if status, body := r.completeOwner(secondReview, req); status != http.StatusConflict {
		t.Fatalf("review of old head %s, after %s was opened for review = %d %s, want 409", firstHead, secondHead, status, body)
	}
	req.Commit = secondHead
	r.completeOwnerOK(secondReview, req)
	r.requireOwnerEnd(secondReview, secondHead)
	owner.endTurn()

	tester, step := r.nextStep("a's independent test")
	r.test(tester, step)
	accept := r.ownerRunAt(phase.Accepting, 1).Run
	owner.ownTurn()
	status, body = r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{
		"grantId": owner.grant(), "issue": r.key, "task": "a", "commit": secondHead,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("owner's sign-off at %s = %d %s, want 200", secondHead, status, body)
	}
	r.requireOwnerEnd(accept, secondHead)
	owner.endTurn()
}

func (r *tasksRig) requireOwnerEnd(ref toldOwnerRun, head string) {
	r.t.Helper()
	var gotHead, mark string
	var actor claim.Token
	if err := r.st.Pool().QueryRow(context.Background(), `select claim, run, end_commit from step_starts
		where issue=$1 and generation=$2 and task=$3 and kind=$4 and place=$5 and starts=$6`,
		r.key, ref.Generation, ref.Task, ref.Kind, ref.Place, ref.Starts).Scan(&actor, &mark, &gotHead); err != nil {
		r.t.Fatalf("read the end of the owner's run %+v: %v", ref, err)
	}
	if actor != r.token(claim.RoleArchitect) || mark != string(record.RunEnded) || gotHead != head {
		r.t.Fatalf("run %+v ended by %s, marked %q, commit %s; want owner's claim, ended, %s", ref, actor, mark, gotHead, head)
	}
}

// ownerNoticeIndex is the place of the first owner-step notice of run among the notices the
// owner's role topic took, which is how many notices that topic had taken before it.
func (r *tasksRig) ownerNoticeIndex(run toldOwnerRun) int {
	r.t.Helper()
	for i, sent := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))) {
		var notice ownerRunNotice
		if err := json.Unmarshal([]byte(sent.Payload), &notice); err != nil {
			r.t.Fatalf("decode the owner's notice: %v", err)
		}
		if notice.Kind == record.OwnerStepNotice && notice.Run == run {
			return i
		}
	}
	r.t.Fatalf("the owner's topic took no owner-step notice of %+v", run)
	return -1
}

// requireSlotCheckedBefore fails unless, of the writes and checks of the owner's slot made before
// its topic took the notice at told (ownerNoticeIndex), the last was a check that passed for app
// and the last write that landed gave the slot app.
func (r *tasksRig) requireSlotCheckedBefore(told int, app appauth.AppRole, what string) {
	r.t.Helper()
	var last, wrote slotEvent
	for _, event := range r.pod.slotEventsOf(r.token(claim.RoleArchitect)) {
		if event.notices > told {
			break
		}
		last = event
		if event.op == "write" && event.ok {
			wrote = event
		}
	}
	if last.op != "check" || !last.ok || last.app != app || wrote.app != app {
		r.t.Fatalf("before %s the owner's slot was last %+v after the write %+v, want a passed check of the %s App after its write",
			what, last, wrote, app)
	}
}

// waitSlotWrittenAndChecked waits until, of the writes and checks of the owner's slot after its
// first after, a write that landed gave the slot app and a check then passed for app, and answers
// that check.
func (r *tasksRig) waitSlotWrittenAndChecked(after int, app appauth.AppRole, what string) slotEvent {
	r.t.Helper()
	var checked slotEvent
	testwait.WithinPolling(r.t, stepRecordsWait, testwait.Poll, what, func() bool {
		wrote := false
		for _, event := range r.pod.slotEventsOf(r.token(claim.RoleArchitect))[after:] {
			switch {
			case event.op == "write" && event.ok:
				wrote = event.app == app
			case event.op == "check" && event.ok && event.app == app && wrote:
				checked = event
				return true
			}
		}
		return false
	})
	return checked
}

// The owner's implementation runs on the implement App and its acceptance on the review App: the
// owner's slot was written and checked at the implement App before the implementation's notice
// (control: delete prepareOwnerStep's SlotHoldsCredential call, and the last act on the slot before
// that notice is a write), and once the owner completes it the slot is written back to the review
// App and checked there while the independent tester works, before the acceptance's notice
// (control: delete workflow's returnOwnerSlot call in endRun, and the slot keeps the implement App
// until the acceptance's own gate, which comes only after the tester's pass).
func TestOwnerImplementationUsesItsAppAndCompletesItsRetro(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer:owner tester acceptance:owner"}})
	r.openGate(phase.Implementing)
	start := r.ownerRunAt(phase.Implementing, 1)
	if start.Run.Task != "a" || start.Run.Place != 1 || start.Run.Starts != 1 {
		t.Fatalf("owner received the wrong implementation run: %+v", start.Run)
	}
	owner := r.worker(claim.RoleArchitect)
	branch := claim.IssueBranch(r.key)
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "the owner's work\n"}, "Implement A")
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)

	owner.ownTurn()
	r.requireSlotCheckedBefore(r.ownerNoticeIndex(start.Run), appauth.Implement, "the owner's implementation notice")
	completed := len(r.pod.slotEventsOf(owner.token))
	r.completeOwnerOK(start.Run, api.HandoffCompleteRequest{Summary: "implemented A", Commit: head, Report: r.report(owner.session, "implement")})
	owner.endTurn()
	returned := r.waitSlotWrittenAndChecked(completed, appauth.Review, "the owner's slot written back to the review App after its implementation")
	tester, step := r.nextStep("the independent test of the owner's implementation")
	if tester.token == owner.token {
		t.Fatal("the owner was given its own implementation to attest")
	}
	r.test(tester, step)
	accept := r.ownerRunAt(phase.Accepting, 1)
	if told := r.ownerNoticeIndex(accept.Run); returned.notices > told {
		t.Fatalf("the owner's slot was checked at the review App after %d notices, want it before the acceptance's notice, its %dth", returned.notices, told+1)
	}
	r.signOff(r.key)

	retroOwner, retro := r.nextStep("the owner's implementation retro")
	if retro.phase != string(phase.Retro) || retro.task != "a" || retroOwner.token != owner.token || retroOwner.session != owner.session {
		t.Fatalf("retro %+v reached %s in %s, want a's retro on the owner's claim and session", retro, retroOwner.token, retroOwner.session)
	}
	r.retroOf(retroOwner, retro)
	if launches := r.launchesOfRole(claim.RoleImplementer); len(launches) != 0 {
		t.Fatalf("an independent implementer claim launched for the owner's implementation or retro: %v", launches)
	}
}

func TestAnAnswerReachesTheOwnerDoingTheStep(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := startTasksRig(t, newLiveProofWith(t, natsURL, false, true), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), false)
	artifact := r.document("plan.md", r.planText(tasksPlan{order: []string{"a"},
		steps: map[string]string{"a": "implementer tester:owner reviewer acceptance:owner"}}))
	if status, answer := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan with owner testing = %d %s, want 200", status, answer)
	}
	r.openGate(phase.Implementing)
	impl, first := r.nextStep("the implementation before owner testing")
	r.implement(impl, first)
	run := r.ownerRunAt(phase.Testing, 1).Run

	status, answer := r.registerPlan(artifact, 1)
	if status != http.StatusOK {
		t.Fatalf("read running step through register_plan = %d %s, want 200", status, answer)
	}
	var current struct {
		Plan struct {
			Tasks []struct {
				ID      string `json:"id"`
				Running []struct {
					PlaceRole claim.Role `json:"placeRole"`
					StepRole  claim.Role `json:"stepRole"`
				} `json:"running"`
			} `json:"tasks"`
		} `json:"plan"`
	}
	if err := json.Unmarshal([]byte(answer), &current); err != nil {
		t.Fatal(err)
	}
	tasks := current.Plan.Tasks
	if len(tasks) != 1 || tasks[0].ID != run.Task || len(tasks[0].Running) != 1 ||
		tasks[0].Running[0].PlaceRole != claim.RoleArchitect || tasks[0].Running[0].StepRole != claim.RoleTester {
		t.Fatalf("the active run %+v did not distinguish who works it from the work: %s", run, answer)
	}

	owner := r.worker(claim.RoleArchitect)
	code, body := r.agent(http.MethodPost, "/api/v1/issues/"+r.key+"/asks", map[string]any{
		"question": "Which fixture should the owner test?",
		"options":  []map[string]string{{"label": "Small"}, {"label": "Large"}},
		"actor":    map[string]string{"kind": "session", "id": owner.session},
	})
	var ask struct{ ID string }
	if err := json.Unmarshal(body, &ask); code != http.StatusCreated || err != nil || ask.ID == "" {
		t.Fatalf("the owner's question = %d %s (%v), want a stored ask", code, body, err)
	}
	const decision = "Use the smaller widget fixture."
	r.person(http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Small"}, "text": decision, "expected_edited_at": nil,
	}, http.StatusOK, nil)
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the answer on the owner's session topic", func() bool {
		got, err := stream.GetLastMsgForSubject(t.Context(), idleRigAgentSubjectPrefix+owner.session)
		return err == nil && strings.Contains(string(got.Data), ask.ID) && strings.Contains(string(got.Data), decision)
	})
}

// The owner implements task a and then reviews task b: the owner's slot was checked at the implement
// App before a's implementation was told, and at the review App before b's review was told (control:
// delete prepareOwnerStep's SlotHoldsCredential call, and the last act on the slot before each notice
// is a write).
func TestOwnerSlotChangesFromImplementToReviewAcrossTasks(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{
		"a": "implementer:owner tester acceptance:owner",
		"b": "implementer reviewer:owner acceptance:owner",
	}})
	r.openGate(phase.Implementing)
	owner := r.worker(claim.RoleArchitect)
	ownerSession := owner.session
	implementation := r.ownerRunAt(phase.Implementing, 1).Run
	if implementation.Task != "a" || implementation.Place != 1 {
		t.Fatalf("the owner started %+v, want a's implementation", implementation)
	}
	r.requireSlotCheckedBefore(r.ownerNoticeIndex(implementation), appauth.Implement, "a's implementation notice")
	implementer, work := r.nextStep("b's independent implementation")
	if work.task != "b" || implementer.token == owner.token {
		t.Fatalf("b's start reached %s for task %s, want b on a worker other than its owner", implementer.token, work.task)
	}
	r.implement(implementer, work)
	checkWaitingOwner(t, r, "a", "b", phase.Implementing)
	branch := r.branchesOfTasks()["a"]
	head := r.repo.Commit(t, branch, map[string]string{"a.txt": "the owner's work\n"}, "Implement A")
	r.hub("a", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": a", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, nil)
	owner.ownTurn()
	r.completeOwnerOK(implementation, api.HandoffCompleteRequest{Summary: "implemented A", Commit: head, Report: r.report(owner.session, "implement")})
	owner.endTurn()

	review := r.ownerRunAt(phase.Reviewing, 1).Run
	if got := r.worker(claim.RoleArchitect).session; review.Task != "b" || review.Place != 2 || got != ownerSession {
		t.Fatalf("review %+v went to session %s, want b's review in the original owner session %s", review, got, ownerSession)
	}
	r.requireSlotCheckedBefore(r.ownerNoticeIndex(review), appauth.Review, "b's review notice")
	owner.ownTurn()
	r.completeOwnerOK(review, api.HandoffCompleteRequest{Summary: "reviewed B", Verdict: "approve", Commit: r.lasts["b"],
		Report: r.report(owner.session, "review")})
	owner.endTurn()
	r.requireOwnerEnd(review, r.lasts["b"])
}
