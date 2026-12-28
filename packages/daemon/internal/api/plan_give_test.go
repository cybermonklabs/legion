package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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

func planAnswer(version int, added, running string) string {
	task := `{"id":"a","steps":["implementer","reviewer"],"needs":[]`
	if running != "" {
		task += `,"running":[` + running + `]`
	}
	return `{"plan":{"version":` + strconv.Itoa(version) + `,"added":[` + added + `],"tasks":[` + task + `}]}}`
}

const atImplementer = `{"kind":"step","place":1,"role":"implementer"}`

const addsA = `"a"`

func (w planWorld) taken(t *testing.T, giver liveClaim, version int, why string) {
	t.Helper()
	w.takenAnswer(t, giver, version, planAnswer(version, addsA, ""), why)
}

func (w planWorld) takenRunning(t *testing.T, giver liveClaim, version int, why string) {
	t.Helper()
	w.takenAnswer(t, giver, version, planAnswer(version, addsA, atImplementer), why)
}

func (w planWorld) takenAnswer(t *testing.T, giver liveClaim, version int, want, why string) {
	t.Helper()
	answer := registerPlan(w.h, giver.grant(t), "LEGION-209", childDoc, version)
	if body := strings.TrimSpace(answer.Body.String()); answer.Code != http.StatusOK || body != want {
		t.Fatalf("version %d given by %s = %d %s, want 200 with %s: %s", version, giver.token, answer.Code, body, want, why)
	}
}

func (w planWorld) leaves(t *testing.T, key string) {
	t.Helper()
	seedIssueAt(t, w.h, key, phase.Admitted)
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

type versionRow struct {
	Version  int
	Document string
	Giver    string
	Earlier  []string
}

func (w planWorld) versionsOf(t *testing.T, generation uint64) []versionRow {
	t.Helper()
	rows, err := w.h.store.Pool().Query(context.Background(), `select version, artifact_id, given_by, earlier_givers
		from issue_plans where issue = 'LEGION-209' and generation = $1 order by version`, int64(generation))
	if err != nil {
		t.Fatalf("read the versions of LEGION-209: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[versionRow])
	if err != nil {
		t.Fatalf("read the versions of LEGION-209: %v", err)
	}
	for i := range versions {
		if len(versions[i].Earlier) == 0 {
			versions[i].Earlier = nil
		}
	}
	return versions
}

func (w planWorld) tasksOf(t *testing.T, generation uint64) []string {
	t.Helper()
	rows, err := w.h.store.Pool().Query(context.Background(), `select task from plan_tasks
		where issue = 'LEGION-209' and generation = $1 order by task`, int64(generation))
	if err != nil {
		t.Fatalf("read the tasks of LEGION-209: %v", err)
	}
	tasks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the tasks of LEGION-209: %v", err)
	}
	return tasks
}

var defaultVersion = versionRow{}

func ownersVersion(version int, giver liveClaim, earlier ...liveClaim) versionRow {
	row := versionRow{Version: version, Document: childDoc, Giver: string(giver.token)}
	for _, before := range earlier {
		row.Earlier = append(row.Earlier, string(before.token))
	}
	return row
}

func (w planWorld) phaseOf(t *testing.T) phase.Phase {
	t.Helper()
	got := recordedChild(t, w.h, "LEGION-209")
	if got == nil {
		t.Fatal("LEGION-209 is not recorded")
	}
	return got.Phase
}

func (w planWorld) notTaken(t *testing.T) []string {
	t.Helper()
	rows, err := w.h.store.Pool().Query(context.Background(), `select payload->>'reason' from outbox
		where issue = 'LEGION-209' and kind = 'notice' and payload->>'kind' = 'plan-not-taken' order by id`)
	if err != nil {
		t.Fatalf("read the plan-not-taken notices: %v", err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the plan-not-taken notices: %v", err)
	}
	return reasons
}

func TestAPlanVersionPassedOverIsJudgedWhenGivenAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		giver func(w planWorld) liveClaim
		back  bool
	}{
		{"by a new owner", func(w planWorld) liveClaim { return w.root }, false},
		{"by its owner again", func(w planWorld) liveClaim { return w.sub }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.taken(t, w.sub, 1, "premise: the sub-architect's version 1")
			w.leaves(t, "LEGION-211")
			w.firstStep(t)
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, []versionRow{defaultVersion}) {
				t.Fatalf("premise: after its first step LEGION-209 holds %+v, want the default steps alone", got)
			}
			if tc.back {
				seedMember(t, w.h, "LEGION-211", "LEGION-208")
			}
			giver := tc.giver(w)
			if stopped := stopTask(w.h, giver.grant(t), "LEGION-209", plan.DefaultTask); stopped.Code != http.StatusOK {
				t.Fatalf("stop the default steps = %d %s, want 200", stopped.Code, stopped.Body)
			}

			refused := registerPlan(w.h, giver.grant(t), "LEGION-209", childDoc, 1)
			work := intake.TaskWorkRemoved(plan.DefaultTask, []string{"the branch legion/LEGION-209", "a run of step 1"})
			assertPlanRefused(t, refused, PlanReason{Task: work.Task, Reason: work.Reason})
			if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, []versionRow{defaultVersion}) {
				t.Errorf("LEGION-209 holds %+v at generation 1 after the refusal, want the default steps alone", got)
			}
			if got := w.tasksOf(t, 1); !slices.Equal(got, []string{plan.DefaultTask}) {
				t.Errorf("LEGION-209 holds the tasks %q at generation 1, want [default]: its work stays", got)
			}
		})
	}
}

func TestAGiveOfTheVersionInForceStoresNothing(t *testing.T) {
	t.Parallel()
	t.Run("taken at the issue's generation, given again by its giver and by another owner", func(t *testing.T) {
		w := newPlanWorld(t, true)
		w.taken(t, w.sub, 1, "premise: the sub-architect's version 1")
		before := testdb.TableRows(t, w.h.store.Pool())
		w.taken(t, w.sub, 1, "the sub-architect gives the version it gave")
		again := testdb.TableRows(t, w.h.store.Pool())
		if changed := testdb.ChangedTables(before, again); len(changed) != 0 {
			t.Errorf("the sub-architect's give again changed the rows of %q, want no table changed", changed)
		}
		w.taken(t, w.root, 1, "the root's architect gives the version the sub-architect gave")
		if changed := testdb.ChangedTables(again, testdb.TableRows(t, w.h.store.Pool())); !slices.Equal(changed, []string{"issue_plans"}) {
			t.Errorf("the root's architect's give changed the rows of %q, want issue_plans alone: the giver it adds", changed)
		}
		if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(1, w.root, w.sub)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v, want %+v: version 1 given by both owners", got, want)
		}
	})

	t.Run("given at generation 0 and carried to the issue's generation by its first step", func(t *testing.T) {
		w := newPlanWorld(t, false)
		w.taken(t, w.root, 1, "premise: version 1 given before the daemon recorded LEGION-209")
		seedMember(t, w.h, "LEGION-209", "LEGION-208")
		w.firstStep(t)
		if got := w.versionsOf(t, 1); !reflect.DeepEqual(got, []versionRow{ownersVersion(1, w.root)}) {
			t.Fatalf("premise: after its first step LEGION-209 holds %+v at generation 1, want version 1 carried from generation 0", got)
		}
		before := testdb.TableRows(t, w.h.store.Pool())
		w.takenRunning(t, w.root, 1, "the first step carried version 1 to generation 1, where the give names it")
		if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); !slices.Equal(changed, []string{"processed_events"}) {
			t.Errorf("the give again changed the rows of %q, want processed_events alone: its mark", changed)
		}
	})
}

func TestAGiveOfAVersionBelowThePlanInForceIsRefusedWhateverItsID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		given func(t *testing.T, w planWorld)
	}{
		{"carried from generation 0, under an id never marked", func(t *testing.T, w planWorld) {
			w.taken(t, w.root, 1, "premise: version 1 at generation 0")
			w.takenAnswer(t, w.root, 2, planAnswer(2, "", ""), "premise: version 2 at generation 0, which adds no task over version 1")
			seedMember(t, w.h, "LEGION-209", "LEGION-208")
			w.firstStep(t)
		}},
		{"taken at the issue's generation, under the id of its own take", func(t *testing.T, w planWorld) {
			seedMember(t, w.h, "LEGION-209", "LEGION-208")
			w.taken(t, w.root, 1, "premise: version 1 at generation 1")
			w.takenAnswer(t, w.root, 2, planAnswer(2, "", ""), "premise: version 2 at generation 1, which adds no task over version 1")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, false)
			tc.given(t, w)
			before := testdb.TableRows(t, w.h.store.Pool())
			refusedSaying(t, registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1), http.StatusConflict, "PLAN_VERSION_OLD",
				"the plan in force of LEGION-209 is version 2, and Legion takes only a later version: version 1 changed nothing.")
			if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); len(changed) != 0 {
				t.Errorf("the refused give changed the rows of %q, want no table changed", changed)
			}
		})
	}
}

func TestAnOwnersGiveOverAnEarlierOwnersVersionIsStoredAndRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		earlier, given int
	}{
		{"the same version", 1, 1},
		{"a lower version", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.taken(t, w.sub, tc.earlier, "premise: the sub-architect's version")
			w.leaves(t, "LEGION-211")

			w.taken(t, w.root, tc.given, "the root's architect's version")
			if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(tc.given, w.root)}; !reflect.DeepEqual(got, want) {
				t.Fatalf("LEGION-209 holds %+v at generation 1, want %+v: the root's architect's version alone", got, want)
			}
			w.firstStep(t)
			if got := w.phaseOf(t); got != phase.Implementing {
				t.Errorf("LEGION-209 after its first step stands in %s, want implementing, the first step of the root's architect's version", got)
			}
			if got := w.notTaken(t); len(got) != 0 {
				t.Errorf("the plan-not-taken notices of LEGION-209 = %q, want none", got)
			}
		})
	}
}

func TestAVersionRunsWhileOneOfItsGiversOwnsTheIssue(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.taken(t, w.root, 1, "the root's architect's version 1")
	w.taken(t, w.sub, 1, "the sub-architect's give of the same version")
	if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(1, w.sub, w.root)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-209 holds %+v, want %+v", got, want)
	}
	w.leaves(t, "LEGION-211")

	w.firstStep(t)
	if got := w.phaseOf(t); got != phase.Implementing {
		t.Errorf("LEGION-209 after its first step stands in %s, want implementing, the first step of version 1", got)
	}
	if got := w.notTaken(t); len(got) != 0 {
		t.Errorf("the plan-not-taken notices of LEGION-209 = %q, want none", got)
	}
}

func TestAVersionEveryGiverOfWhichLeftIsPassedOver(t *testing.T) {
	t.Parallel()
	given := func(t *testing.T) planWorld {
		t.Helper()
		w := newPlanWorld(t, true)
		w.taken(t, w.sub, 1, "premise: the sub-architect of LEGION-211's version 1")
		w.taken(t, w.third, 1, "premise: the sub-architect of LEGION-212's give of the same version")
		w.leaves(t, "LEGION-211")
		w.leaves(t, "LEGION-212")
		return w
	}

	t.Run("at the first step", func(t *testing.T) {
		w := given(t)
		w.firstStep(t)
		if got := w.phaseOf(t); got != phase.Planning {
			t.Errorf("LEGION-209 after its first step stands in %s, want planning, the first of the default steps", got)
		}
		want := []string{"The first step of LEGION-209 took no plan of an earlier owner: version 1 of document " + childDoc + ", given by " +
			string(w.third.token) + " and " + string(w.sub.token) + ". It runs the default steps. To run a plan it did not take, give it again with register_plan as your own."}
		if got := w.notTaken(t); !slices.Equal(got, want) {
			t.Errorf("the plan-not-taken notices of LEGION-209 = %q, want %q", got, want)
		}
	})

	t.Run("at the owner's give", func(t *testing.T) {
		w := given(t)
		w.taken(t, w.root, 1, "the root's architect's give of the version passed over")
		if got, want := w.versionsOf(t, 1), []versionRow{ownersVersion(1, w.root)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v, want %+v: the root's architect's version alone", got, want)
		}
	})
}

func TestAGiversGiveAgainAtGenerationZeroWritesNothing(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, false)
	w.taken(t, w.sub, 1, "the sub-architect's version 1")
	w.taken(t, w.root, 1, "the root's architect's give of the same version")
	want := []versionRow{ownersVersion(1, w.root, w.sub)}
	if got := w.versionsOf(t, 0); !reflect.DeepEqual(got, want) {
		t.Fatalf("LEGION-209 holds %+v at generation 0, want %+v", got, want)
	}
	before := testdb.TableRows(t, w.h.store.Pool())

	w.taken(t, w.sub, 1, "the sub-architect's give delivered again")
	if got := w.versionsOf(t, 0); !reflect.DeepEqual(got, want) {
		t.Errorf("after the second delivery LEGION-209 holds %+v at generation 0, want %+v unchanged", got, want)
	}
	if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); len(changed) != 0 {
		t.Errorf("the second delivery changed the rows of %q, want no table changed", changed)
	}
}

func (w planWorld) handedOver(t *testing.T, run bool) {
	t.Helper()
	at := phase.Admitted
	if run {
		at = phase.Implementing
	}
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if run {
			if err := record.NewStore().CarryPlan(ctx, tx, "LEGION-209", 1, 2, true); err != nil {
				return err
			}
		}
		_, err := recordtest.SeedAt(ctx, tx, record.NewStore(), record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: "LEGION-209", Project: testProject, Title: "LEGION-209", Generation: 2,
			Status: "in_progress", HandedOver: true, HandedOverFrom: "LEGION-208"}, at)
		return err
	}); err != nil {
		t.Fatalf("hand LEGION-209 over: %v", err)
	}
}

func TestTheNewOwnersGiveOfAHandedOverVersion(t *testing.T) {
	t.Parallel()
	t.Run("a hand-over that carries its run", func(t *testing.T) {
		w := newPlanWorld(t, true)
		w.taken(t, w.root, 1, "premise: the root's architect's version 1")
		w.firstStep(t)
		w.handedOver(t, true)
		owner := newLiveClaim(t, w.h, "LEGION-209", claim.RoleArchitect)
		before := testdb.TableRows(t, w.h.store.Pool())

		w.takenRunning(t, owner, 1, "the version the carried run walks")
		if changed := testdb.ChangedTables(before, testdb.TableRows(t, w.h.store.Pool())); !slices.Equal(changed, []string{"issue_plans", "processed_events"}) {
			t.Errorf("the give changed the rows of %q, want issue_plans and processed_events alone: the giver and the mark", changed)
		}
		if got, want := w.versionsOf(t, 2), []versionRow{ownersVersion(1, owner, w.root)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v at generation 2, want %+v", got, want)
		}
	})

	t.Run("a hand-over that carries no run", func(t *testing.T) {
		w := newPlanWorld(t, true)
		w.taken(t, w.root, 1, "premise: the root's architect's version 1")
		w.handedOver(t, false)
		owner := newLiveClaim(t, w.h, "LEGION-209", claim.RoleArchitect)

		w.taken(t, owner, 1, "the new generation's first plan")
		if got, want := w.versionsOf(t, 2), []versionRow{ownersVersion(1, owner)}; !reflect.DeepEqual(got, want) {
			t.Errorf("LEGION-209 holds %+v at generation 2, want %+v", got, want)
		}
	})
}

func TestAPlanVersionThatMovesTheMergeOfAClosedChildStartsItsWorkAndStopsNothing(t *testing.T) {
	t.Parallel()
	const key, tree = "LEGION-209", "LEGION-208"
	const passedHead = "head-a"
	for _, tc := range []struct {
		name     string
		hasRetro bool
	}{
		{"no open retro", false},
		{"an open retro", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.taken(t, w.root, 1, "the first plan")
			ctx := context.Background()
			retroKey := record.TaskRetroKey{Issue: key, Generation: 1, Task: "a"}
			var retroAgent claim.Token
			if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				issue.Status = "done"
				_, err = recordtest.SeedAt(ctx, tx, records, *issue, phase.Done)
				return err
			}); err != nil {
				t.Fatalf("close the child on its first plan: %v", err)
			}
			if tc.hasRetro {
				worker := newLiveClaimIn(t, w.h, tree, key, claim.RoleImplementer)
				retroAgent = worker.token
				at := time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC)
				if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.MarkRunStarted(ctx, tx, key, 1, tree, at.Add(-time.Hour), true); err != nil {
						return err
					}
					if err := records.SetPassedHead(ctx, tx, key, 1, "a", passedHead); err != nil {
						return err
					}
					if err := records.MarkRetroStarted(ctx, tx, key, 1, at); err != nil {
						return err
					}
					if err := records.OpenRetroAfterClose(ctx, tx, key, 1, tree, at, at.Add(24*time.Hour), worker.token, 0); err != nil {
						return err
					}
					_, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceRetro},
						record.RunStart{Claim: worker.token, StartedAt: at, Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: workflow.StepID(key, ref.Generation(), ref.Place(), ref.Starts()), Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(worker.token), Generation: ref.Generation(), StartedAt: &at}
						}})
					if err != nil {
						return err
					}
					retro, err := records.RetroOfTask(ctx, tx, retroKey)
					if err == nil && (retro == nil || !retro.Open() || retro.Key() != retroKey || retro.Agent != retroAgent) {
						t.Fatalf("the child's retro before moving its merge = %+v, want the open retro of %+v for %s", retro, retroKey, retroAgent)
					}
					return err
				}); err != nil {
					t.Fatalf("open the closed child's retro: %v", err)
				}
			}
			if issue := recordedChild(t, w.h, key); issue == nil || issue.Phase != phase.Done {
				t.Fatalf("the child before its new plan = %+v, want it closed", issue)
			}
			w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", "implementer reviewer"), needing(taskBlock("b", "implementer reviewer"), "a"))
			answer := registerPlan(w.h, w.root.grant(t), key, childDoc, 2)
			if answer.Code != http.StatusOK {
				t.Fatalf("the closed child's plan version = %d %s, want 200:\n%s", answer.Code, answer.Body, w.h.serverLog.String())
			}
			var state, input string
			if err := w.h.store.Pool().QueryRow(ctx, `select state, coalesce(joined_inputs->>'a', '')
				from plan_tasks where issue = $1 and generation = 1 and task = 'b'`, key).Scan(&state, &input); err != nil {
				t.Fatalf("read the new task after the plan: %v", err)
			}
			if state != string(record.TaskRunning) {
				t.Fatalf("task b = %s, want running", state)
			}
			if tc.hasRetro && input != passedHead {
				t.Fatalf("task b started with task a at %q, want %q", input, passedHead)
			}
			issue := recordedChild(t, w.h, key)
			if issue.Phase != phase.Implementing {
				t.Fatalf("issue phase = %s, want implementing", issue.Phase)
			}
			var stops int
			if err := w.h.store.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and
				(kind = 'issue_suspend' or kind = 'supervise' and payload->>'op' = 'issue_close')`, key).Scan(&stops); err != nil {
				t.Fatalf("read the child's queued stops: %v", err)
			}
			if stops != 0 {
				t.Fatalf("queued stops = %d, want 0", stops)
			}
			if err := store.Transact(ctx, w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if !tc.hasRetro {
					retro, err := records.RunRetro(ctx, tx, key, 1)
					if err == nil && retro != nil && retro.EndedBy != "" {
						t.Fatalf("no retro was open, but a retro end was written: ended by %s", retro.EndedBy)
					}
					return err
				}
				retro, err := records.RetroOfTask(ctx, tx, retroKey)
				if err != nil {
					return err
				}
				if retro == nil || retro.Key() != retroKey || retro.Agent != retroAgent ||
					retro.EndedAt == nil || retro.Outcome != record.RetroOutcomeStopped || retro.EndedBy != record.RetroEndMergeMoved {
					t.Fatalf("the child's retro after moving its merge = %+v, want the retro of %+v for %s stopped by the merge move", retro, retroKey, retroAgent)
				}
				return nil
			}); err != nil {
				t.Fatalf("read the retro: %v", err)
			}
		})
	}
}
