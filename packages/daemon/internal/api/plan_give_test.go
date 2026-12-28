package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type planWorld struct {
	h                *harness
	engine           *workflow.Engine
	root, sub, third liveClaim
}

func newPlanWorld(t *testing.T, recorded bool) planWorld {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	seedIssueAt(t, h, "LEGION-208", phase.Admitted)
	h.handoffs.documents = map[string]string{childDoc: "LEGION-209"}
	h.handoffs.approvals = map[string]dispatch.Approval{childDoc: {State: "none", LatestVersion: 3}}
	h.handoffs.plans = map[string]dispatch.DocumentVersion{}
	parent := "LEGION-208"
	h.handoffs.issues = map[string]dispatch.Issue{
		"LEGION-208": {Key: "LEGION-208", Status: "todo", LastSeq: 7},
		"LEGION-209": {Key: "LEGION-209", Status: "backlog", Parent: &parent},
	}
	for version := 1; version <= 3; version++ {
		h.handoffs.givePlan(childDoc, version, taskBlock("a", "implementer reviewer"))
	}
	members := []string{"LEGION-211", "LEGION-212"}
	if recorded {
		members = append(members, "LEGION-209")
	}
	for _, key := range members {
		seedMember(t, h, key, "LEGION-208")
	}
	return planWorld{h: h, engine: engine, root: newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect),
		sub: newLiveClaimIn(t, h, "LEGION-208", "LEGION-211", claim.RoleArchitect), third: newLiveClaimIn(t, h, "LEGION-208", "LEGION-212", claim.RoleArchitect)}
}

func legacyReader(t *testing.T) (planWorld, dispatch.DocumentBlock, dispatch.DocumentBlock) {
	t.Helper()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	a := taskBlock("a", "implementer reviewer")
	b := needing(taskBlock("b", "reviewer"), childRef("a"))
	w.h.handoffs.givePlan(childDoc, 1, a, b)
	err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: childDoc, GivenBy: w.root.token, GivenAt: time.Now()}
		tasks := []record.PlanTask{
			{Issue: v.Issue, Generation: 1, PlanVersion: 1, Task: "a", BlockText: a.Text, State: record.TaskWaiting},
			{Issue: v.Issue, Generation: 1, PlanVersion: 1, Task: "b", BlockText: b.Text, Needs: []string{"a"}, State: record.TaskDone,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: v.Issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Issue: v.Issue, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
			{Issue: v.Issue, Generation: 1, Task: "b", Position: 1, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
		}
		return record.NewStore().PutPlan(ctx, tx, v, tasks, steps)
	})
	if err != nil {
		t.Fatalf("record the legacy plan: %v", err)
	}
	return w, a, b
}

func TestALaterPlanKeepsACompletedLegacyPullRequestReader(t *testing.T) {
	t.Parallel()
	h, facts, d := authoredPlanHarness(t)
	issue := typedPlanIssue
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	grant := architect.grant(t)
	const (
		planID     = "14e63de8-c579-4aba-8240-b741bafb856a"
		buildKey   = "54471dd0-900d-47c9-8d1b-ce4b9233a9cc"
		reviewKey  = "7fd36a4a-2b4e-4cb0-910e-70f4d0820fd6"
		buildID    = "86e7a510-52ae-4016-aef3-9779bbbf02b6"
		waitKey    = "37d324ed-f491-4ea4-9335-d4c0511b8c0c"
		waitID     = "27d7193d-a7b0-43cb-8b4b-b3984a93ce20"
		reviewID   = "f2348182-50e0-4fb8-810d-9b21301c3e75"
		planningID = "03ca1101-5964-4b87-8973-9393106aea81"
		teamRun    = "291ed4bc-059e-4722-9e7a-0f2d03429c0d"
		oldText    = "Build the parser."
		newText    = "Build the parser and explain the grammar."
	)
	a := taskBlock("a", "implementer")
	a.BlockID, a.Text = buildKey, oldText
	b := needing(taskBlock("b", "reviewer"), "dispatch://LEGION-208/artifact/plan-md#b-a")
	b.BlockID = reviewKey
	c := taskBlock("c", "tester")
	c.BlockID = waitKey
	d.givePlan(planDoc, 1, a, b, c)
	a.Text = newText
	d.givePlan(planDoc, 2, a, b, c)
	changedRole := a
	changedRole.Attributes = map[string]string{"steps": "tester"}
	d.givePlan(planDoc, 3, changedRole, b, c)
	d.givePlan(planDoc, 4, a)

	build := dispatch.WorkflowTask{ID: "a", BlockID: buildKey, Role: "implementer", Type: "implementation",
		Agent: "deep", Model: "provider/model", Needs: []string{}, Merges: new(false), Text: oldText}
	reader := dispatch.WorkflowTask{ID: "b", BlockID: reviewKey, Role: "reviewer", Type: "review",
		Needs: []string{"a"}, Attests: []string{"a"}, Merges: new(false), Text: b.Text}
	check := dispatch.WorkflowTask{ID: "c", BlockID: waitKey, Role: "tester", Type: "testing", Text: c.Text, Needs: []string{}}
	imported := &dispatch.WorkflowPlan{
		ID: planID, Generation: 1, Source: "owner", Group: "owner",
		ArtifactID: new(planDoc), Version: new(1), Tasks: []dispatch.WorkflowTask{build, reader, check},
	}
	running := dispatch.WorkflowAttempt{
		ID: buildID, Task: "a", TaskKey: buildKey, TeamRun: teamRun, TeamProject: testDispatchProject, TeamIssue: issue,
		PlanID: planID, PlanVersion: 1, Definition: build, Current: true,
		Launches: []dispatch.WorkflowLaunch{{Number: 2, Session: "retained-implementer", Agent: "deep"}},
	}
	completed := dispatch.WorkflowAttempt{
		ID: reviewID, Task: "b", TaskKey: reviewKey, TeamRun: teamRun, TeamProject: testDispatchProject, TeamIssue: issue,
		PlanID: planID, PlanVersion: 1, Definition: reader, Current: true, PassStands: true,
		Decision: "pass", Inputs: []dispatch.WorkflowInput{{Attempt: buildID, Attests: true}},
	}
	waiting := dispatch.WorkflowAttempt{
		ID: waitID, Task: "c", TaskKey: waitKey, TeamRun: teamRun, TeamProject: testDispatchProject, TeamIssue: issue,
		PlanID: planID, PlanVersion: 1, Definition: check, Current: true,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "retained-tester"}},
	}
	d.snapshots[issue] = imported
	d.workflow = dispatch.WorkflowSnapshot{
		Issue: issue, Project: testDispatchProject, Open: true,
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Role: "architect", Attempt: planningID, TeamRun: teamRun},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "a", Key: buildKey, Role: "implementer", Attempt: buildID, TeamRun: teamRun},
			{ID: "b", Key: reviewKey, Role: "reviewer", Attempt: reviewID, TeamRun: teamRun, ClosedAt: new(time.Now())},
			{ID: "c", Key: waitKey, Role: "tester", Attempt: waitID, TeamRun: teamRun},
		},
		Attempts: []dispatch.WorkflowAttempt{running, completed, waiting, {
			ID: planningID, Task: "@plan", TaskKey: "@plan", TeamRun: teamRun, TeamProject: testDispatchProject,
			TeamIssue: issue, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: architect.session}},
		}},
		People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{
			{Current: true, TaskKey: new(buildKey), Attempt: new(buildID), TaskWait: &report.TaskWait{
				Task: buildKey, Attempt: buildID, Launch: 1, Session: "retained-implementer", Current: true,
			}},
			{Current: true, TaskKey: new(waitKey), Attempt: new(waitID), TaskWait: &report.TaskWait{
				Task: waitKey, Attempt: waitID, Launch: 1, Session: "retained-tester", Current: true,
			}},
		}},
	}
	holderSession := architect.session
	d.selectPlan = func(request planSelection, held *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
		if request.write.PlanAttempt != d.workflow.PlanTask.Attempt || request.write.ArchitectSession != holderSession {
			return nil, &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "only the current plan holder may select a version"}
		}
		if *held.Version == request.write.Version {
			return held, nil
		}
		selected := selectedAuthoredPlan(request)
		selected.TextEditBaseVersion = request.write.PreviousVersion
		selected.Tasks = slices.Clone(held.Tasks)
		for i := range selected.Tasks {
			for _, block := range d.plans[planVersion(*selected.ArtifactID, *selected.Version)].Blocks {
				if block.ID == selected.Tasks[i].ID {
					selected.Tasks[i].Text = block.Text
					break
				}
			}
		}
		return selected, nil
	}

	type attemptReply = dispatch.PlanAttemptSummary
	wantAttempts := []attemptReply{{Task: "a", TaskKey: buildKey, Attempt: buildID, State: "running"},
		{Task: "c", TaskKey: waitKey, Attempt: waitID, State: "waiting"}}
	var afterAuthorizedReply func()
	d.replyPlan = func(selected dispatch.WorkflowPlan) dispatch.WorkflowPlan {
		selected.Attempts = wantAttempts
		if afterAuthorizedReply != nil {
			afterAuthorizedReply()
		}
		return selected
	}
	readAttempts := func(t *testing.T, body []byte) {
		t.Helper()
		var got struct {
			Plan struct {
				Attempts []attemptReply `json:"attempts"`
			} `json:"plan"`
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Plan.Attempts, wantAttempts) {
			t.Fatalf("selection reply attempts = %+v, want the original running and waiting attempts %+v", got.Plan.Attempts, wantAttempts)
		}
	}
	requireRegisteredPlan(t, registerPlan(h, grant, issue, planDoc, 1), 1)
	answer := registerPlan(h, grant, issue, planDoc, 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("register the prose-only edit to the running imported task = %d %s, want 200", answer.Code, answer.Body)
	}
	t.Run("selection shows current attempts", func(t *testing.T) {
		readAttempts(t, answer.Body.Bytes())
	})
	requireRegisteredPlan(t, answer, 2)
	selected := requireSelectedVersion(t, d, issue, planDoc, 2)
	if selected.ID != planID || selected.Generation != 1 || len(selected.Tasks) != 3 || selected.Tasks[0].Text != newText {
		t.Fatalf("selected plan = %+v, want existing plan and tasks with the amended text", selected)
	}
	build.Text = newText
	if !reflect.DeepEqual(selected.Tasks, []dispatch.WorkflowTask{build, reader, check}) {
		t.Fatalf("the prose edit changed the selected task definitions: %+v", selected.Tasks)
	}
	for _, version := range []int{3, 4} {
		requireTaskPlanRefusal(t, registerPlan(h, grant, issue, planDoc, version))
	}
	replay := registerPlan(h, grant, issue, planDoc, 2)
	t.Run("replay shows current attempts", func(t *testing.T) {
		readAttempts(t, replay.Body.Bytes())
	})
	requireRegisteredPlan(t, replay, 2)
	if len(d.requests) != 2 || d.snapshots[issue] != selected {
		t.Errorf("want the edit and its authorized replay to reach Dispatch while keeping one selection, got %+v", d.requests)
	}
	write := d.requests[0]
	if write.id != planID || write.write.PlanAttempt != planningID || write.write.ArchitectSession != architect.session ||
		write.write.PreviousVersion == nil || *write.write.PreviousVersion != 1 ||
		len(write.write.Tasks) != 0 || len(write.write.Cancellations) != 0 {
		t.Fatalf("the edit changed the plan holder or asked to cancel a task: %+v", write)
	}
	after, err := d.WorkflowSnapshot(t.Context(), issue)
	if err != nil || len(after.Attempts) != 4 || len(after.Tasks) != 3 ||
		!reflect.DeepEqual(after.Attempts[:3], []dispatch.WorkflowAttempt{running, completed, waiting}) ||
		after.Tasks[0].Key != buildKey || after.Tasks[0].Attempt != buildID || after.Tasks[0].ClosedAt != nil || after.Tasks[0].Cancelled ||
		after.Tasks[1].Key != reviewKey || after.Tasks[1].Attempt != reviewID || after.Tasks[1].ClosedAt == nil || after.Tasks[1].Cancelled {
		t.Fatalf("the edit disturbed the running attempt or the completed reader: %+v (%v)", after, err)
	}
	t.Run("authorized reply survives later custody change", func(t *testing.T) {
		const nextWork = "4c5aab70-1ec4-463e-9637-9555d293272f"
		const nextHolder = "bb7a0d60-4451-42e6-b79b-dd288ec899a2"
		originalHolder := d.workflow.PlanTask.Attempt
		originalPlanning := d.workflow.Attempts[3]
		originalAttempt := d.workflow.Attempts[0]
		t.Cleanup(func() {
			afterAuthorizedReply = nil
			d.snapshots[issue] = selected
			d.workflow.PlanTask.Attempt = originalHolder
			d.workflow.Tasks[0].Attempt = originalAttempt.ID
			d.workflow.Attempts[0] = originalAttempt
			d.workflow.Attempts[3] = originalPlanning
			holderSession = architect.session
		})
		afterAuthorizedReply = func() {
			next := *selected
			next.Version = new(3)
			d.snapshots[issue] = &next
			d.workflow.PlanTask.Attempt = nextHolder
			d.workflow.Tasks[0].Attempt = nextWork
			d.workflow.Attempts[3].ID = nextHolder
			holderSession = "later-architect"
			d.workflow.Attempts[3].Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: holderSession}}
			d.workflow.Attempts[0].ID = nextWork
			d.workflow.Attempts[0].PlanVersion = 3
		}
		reply := registerPlan(h, grant, issue, planDoc, 2)
		if *d.snapshots[issue].Version != 3 || d.workflow.PlanTask.Attempt == originalHolder || d.workflow.Tasks[0].Attempt == originalAttempt.ID {
			t.Fatal("the fixture did not change both the holder and the attempt after the authorized replay")
		}
		if reply.Code != http.StatusOK {
			t.Fatalf("replay under the original holder = %d %s, want 200", reply.Code, reply.Body)
		}
		readAttempts(t, reply.Body.Bytes())
		requireRegisteredPlan(t, reply, 2)
	})
	t.Run("replay refuses a replaced architect", func(t *testing.T) {
		holderSession = "replacement-architect"
		const replacement = "cdf29d4a-5859-4321-84a5-157676255a69"
		d.workflow.PlanTask.Attempt = replacement
		d.workflow.Attempts[3].ID = replacement
		d.workflow.Attempts[3].Launches[0].Session = holderSession
		assertPlanRefused(t, registerPlan(h, grant, issue, planDoc, 2),
			PlanReason{Reason: "only the current plan holder may select a version"})
	})
	assertNoPositionalRegistration(t, h, facts, issue)
}

func TestAFreshRunGivesAnUnpreparedTaskFromAnEarlierPlanItsImplementer(t *testing.T) {
	t.Parallel()
	w, _, _ := legacyReader(t)
	if _, err := w.h.store.Pool().Exec(t.Context(), `update issues set generation = 2 where key = 'LEGION-209'`); err != nil {
		t.Fatalf("record a fresh generation: %v", err)
	}
	// b checks a and makes no change of its own, so under the one merge rule (R12) it merges only when marked;
	// the test is about the implementer an unprepared merging task gets, so its fixture marks b.
	if _, err := w.h.store.Pool().Exec(t.Context(), `update plan_tasks set merges = true where issue = 'LEGION-209' and generation = 1 and task = 'b'`); err != nil {
		t.Fatalf("mark b as the task that merges: %v", err)
	}
	w.firstStep(t)
	var previous, current, upstream, steps string
	if err := w.h.store.Pool().QueryRow(t.Context(), `select old.state, copy.state, upstream.state,
		(select string_agg(position || ' ' || role, ', ' order by position) from retained_roles
			where issue = copy.issue and generation = copy.generation and task = copy.task)
		from plan_tasks old join plan_tasks copy on copy.issue = old.issue and copy.task = old.task
		join plan_tasks upstream on upstream.issue = copy.issue and upstream.generation = copy.generation and upstream.task = 'a'
		where old.issue = 'LEGION-209' and old.generation = 1 and old.task = 'b' and copy.generation = 2`).
		Scan(&previous, &current, &upstream, &steps); err != nil {
		t.Fatalf("read both runs' task rows: %v", err)
	}
	if previous != "done" || current != "waiting" || upstream != "running" || steps != "1 implementer, 2 reviewer" {
		t.Fatalf("prior b=%q, fresh b=%q with steps %q, upstream a=%q; want the earlier work preserved, b waiting with an implementer before its reviewer, and a running",
			previous, current, steps, upstream)
	}
}

func (w planWorld) firstStep(t *testing.T) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		issue, err := record.NewStore().Issue(ctx, tx, "LEGION-209")
		if err != nil || issue == nil {
			return errors.Join(err, errors.New("LEGION-209 is not recorded"))
		}
		ctx = w.engine.OpenFact(ctx)
		if err := w.engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
			return err
		}
		return w.engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first step of LEGION-209: %v", err)
	}
}
