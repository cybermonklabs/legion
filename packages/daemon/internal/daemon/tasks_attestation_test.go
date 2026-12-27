package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *tasksRig) seedLegacyTasksPlan(p tasksPlan) {
	r.t.Helper()
	artifact := r.document("plan.md", r.planText(p))
	roles := stepplan.BuiltinRoles()
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, id := range p.order {
		tasks = append(tasks, record.PlanTask{Issue: r.key, Generation: 1, Task: id,
			PlanVersion: 1, BlockID: r.key + "/plan-md#" + id + "@1", Needs: p.needs[id],
			BlockText: "Write " + id + ".txt, the work of task " + id + ".", State: record.TaskWaiting})
		named, err := stepplan.ParseSteps(p.steps[id])
		if err != nil {
			r.t.Fatal(err)
		}
		for i, step := range named {
			role, ok := roles[step.Role]
			if !ok {
				r.t.Fatalf("legacy plan fixture names unknown role %q", step.Role)
			}
			steps = append(steps, record.PlanStep{Issue: r.key, Generation: 1, Task: id, Position: i + 1,
				Role: step.Role, Type: role.Type, AgentKey: step.Key, Together: step.Together})
		}
	}
	v := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: strings.ToLower(artifact),
		Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now().UTC()}
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPlan(ctx, tx, v, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return r.seedEarlierReaderRuns(ctx, tx)
	}); err != nil {
		r.t.Fatalf("store legacy plan of %s: %v", r.key, err)
	}
}

func (r *tasksRig) seedEarlierReaderRuns(ctx context.Context, tx pgx.Tx) error {
	stored, err := r.records.Plan(ctx, tx, r.key, 1)
	if err != nil {
		return err
	}
	at := time.Now().UTC().Add(-time.Hour)
	for _, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		if len(steps) == 0 || slices.ContainsFunc(steps, func(s record.PlanStep) bool { return s.Role == string(claim.RoleImplementer) }) {
			continue
		}
		token, err := claim.AgentToken(r.project, r.key, steps[0].AgentName())
		if err != nil {
			return err
		}
		id := task.Task
		run, err := r.records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "An earlier run of task " + id + "."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: id, Kind: record.PlaceStep,
					Step: 1, Role: steps[0].Role, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		if err != nil {
			return err
		}
		if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	return nil
}

func (r *tasksRig) requirePublishedFirstTesterPass(task, head string) {
	r.t.Helper()
	var originalStep string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select record->>'id' from retained_runs
		where issue = $1 and task = 'c' and kind = 'step' and place = 1 and starts = 2`, r.key).Scan(&originalStep); err != nil || originalStep == "" {
		r.t.Fatalf("read C's original tester's step record: %q (%v)", originalStep, err)
	}
	type attestation struct {
		Task            string `json:"task"`
		Attester        string `json:"attester"`
		TaskBlockID     string `json:"task_block_id"`
		AttesterBlockID string `json:"attester_block_id"`
		Step            string `json:"step"`
		ReadHead        string `json:"read_head"`
		Verdict         string `json:"verdict"`
	}
	want := attestation{Task: task, Attester: "c", Step: originalStep, ReadHead: head, Verdict: "pass",
		TaskBlockID: r.key + "/plan-md#" + task + "@1", AttesterBlockID: r.key + "/plan-md#c@1"}
	var got attestation
	var readErr error
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		var response struct {
			Attestations []attestation `json:"attestations"`
		}
		readErr = r.personRead("/api/v1/issues/"+r.key+"/attestations", &response)
		for _, current := range response.Attestations {
			if current.Attester == "c" && current.Task == task {
				got = current
				return true
			}
		}
		return false
	}) || got != want {
		r.t.Fatalf("Dispatch tester evidence = %+v (%v), want %+v", got, readErr, want)
	}
}

func (r *tasksRig) assertAttestationReturn() {
	r.t.Helper()
	tasks := r.taskRows()
	if tasks["a"].state != record.TaskRunning || tasks["b"].state != record.TaskPassed || tasks["c"].state != record.TaskRunning || tasks["c"].wait != record.StepWaitAttestation {
		r.t.Fatalf("the failure did not return only A and suspend C while retaining B: %v", tasks)
	}
	var pass, place int
	if err := r.st.Pool().QueryRow(context.Background(), `select pass, position from retained_tasks where issue = $1 and task = 'a'`, r.key).Scan(&pass, &place); err != nil {
		r.t.Fatal(err)
	}
	if pass != 1 || place != 1 {
		r.t.Fatalf("A returned more than once or to the wrong implementation step: pass %d, place %d", pass, place)
	}
}

func (r *tasksRig) restartAttestation() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		c.reconnect()
	}
}

func (r *tasksRig) countOldTesterPass(c *stepClaimant, req api.HandoffCompleteRequest, fixed, corrected string) {
	r.t.Helper()
	r.githubMu.Lock()
	r.attestationCompareControl = "/repos/" + liveRepo + "/compare/" + fixed + "..." + req.Commit
	r.githubMu.Unlock()
	defer func() {
		r.githubMu.Lock()
		r.attestationCompareControl = ""
		r.githubMu.Unlock()
	}()
	if r.ancestor(fixed, req.Commit) || !r.ancestor(fixed, corrected) {
		r.t.Fatal("the old-pass control has no stale tester head to count")
	}
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("the old-pass control failed before the report/decision boundary: %d %s", status, body)
	}
}

type dependentStepSnapshot struct {
	pass, position, attempt int
	starts                  int64
	run                     string
}

func (r *tasksRig) dependentStepSnapshot(task string) dependentStepSnapshot {
	r.t.Helper()
	var snapshot dependentStepSnapshot
	if err := r.st.Pool().QueryRow(context.Background(), `select pass, position, join_attempt from retained_tasks
		where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&snapshot.pass, &snapshot.position, &snapshot.attempt); err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.Pool().QueryRow(context.Background(), `select starts, run from retained_runs
		where issue = $1 and task = $2 and kind = 'step' and place = 1`, r.key, task).Scan(&snapshot.starts, &snapshot.run); err != nil {
		r.t.Fatal(err)
	}
	return snapshot
}

func (r *tasksRig) assertDependentUnchanged(task string, c *stepClaimant, session string, before dependentStepSnapshot) {
	r.t.Helper()
	if after := r.dependentStepSnapshot(task); after != before || r.d.claim(c.token).Session != session ||
		r.taskStates()[task] != record.TaskRunning {
		r.t.Fatalf("input news restarted or completed %s: before %+v, after %+v, session %s", task, before, after, r.d.claim(c.token).Session)
	}
}

func (r *tasksRig) inputHeadMessages(c *stepClaimant, verdict string) []listenerPublish {
	r.t.Helper()
	var messages []listenerPublish
	for _, message := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(c.token)) {
		if strings.Contains(message.Message, "Task a of "+r.key+" "+verdict+" attestation") {
			messages = append(messages, message)
		}
	}
	return messages
}

func (r *tasksRig) awaitInputHead(c *stepClaimant, verdict, head string) {
	r.t.Helper()
	testwait.Eventually(r.t, "D's "+verdict+" input-head message", func() bool {
		return len(r.inputHeadMessages(c, verdict)) > 0
	})
	messages := r.inputHeadMessages(c, verdict)
	if len(messages) != 1 || !strings.Contains(messages[0].Message, head) || messages[0].DedupeKey == "" {
		r.t.Fatalf("D's durable %s notification lost its exact head or retry key: %+v", verdict, messages)
	}
}
