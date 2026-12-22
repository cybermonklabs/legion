package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	replanWorkHead    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	replanOldHead     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	replanLiveHead    = "cccccccccccccccccccccccccccccccccccccccc"
	replanGateHead    = "dddddddddddddddddddddddddddddddddddddddd"
	replanOtherHead   = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	replanCurrentHead = "ffffffffffffffffffffffffffffffffffffffff"
	replanOldKey      = "attestation:work:other:1"
	replanLiveKey     = "attestation:work:current:1"
)

func replanTask(t *testing.T, s workflow.State, id string) workflow.Task {
	t.Helper()
	for _, task := range s.Tasks {
		if task.ID == id {
			return task
		}
	}
	t.Fatalf("loaded plan has no task %q: %+v", id, s.Tasks)
	return workflow.Task{}
}

// replanStart opens a real run under the claim the loaded plan assigns to this step.
// The joined heads are the trusted answer of the preceding join, not attestation rows.
func replanStart(t *testing.T, r *rig, task string, position int, entry int64, head string, joined map[string]string) string {
	t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		open, err := records.OpenRuns(ctx, tx, []string{issueKey})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Ref.Task().String() == task {
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		if err := standTask(ctx, tx, task, contractStep(position), record.TaskRunning); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, task, head, joined)
	})
	line := replanTask(t, r.load(workflow.Event{}), task).Line
	if position < 1 || position > len(line) {
		t.Fatalf("task %s has no position %d: %+v", task, position, line)
	}
	step := line[position-1]
	if step.Claim == "" {
		t.Fatalf("task %s step %d has no claim: %+v", task, position, step)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
		if err != nil {
			return err
		}
		started := epoch.Add(-time.Minute)
		_, err = records.StartRun(ctx, tx, id, contractStep(position), record.RunStart{
			Claim: claim.Token(step.Claim), StartedAt: started,
			Entry: record.RunEntry{Entry: entry, Task: "Read the work.", Given: "Read the work."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: task,
					Step: position, Kind: record.PlaceStep, Role: step.Role, Agent: step.Claim, Generation: 7, StartedAt: &started}
			},
		})
		return err
	})
	return step.Claim
}

// replanPass submits a real report through the production loader, Step, save and carriers.
// In particular the test never writes an attestation: the tester's pass creates it.
func replanPass(t *testing.T, r *rig, task, role, token, head string, entry int64) {
	t.Helper()
	report := workflow.Report{
		Key: fmt.Sprintf("replan-pass:%s:%s:%d", task, role, entry), Claim: token, Role: role, Task: task,
		Generation: 7, Serving: 7, Entry: entry, Commit: head, Verdict: "pass", Summary: "Work passed.",
		Body: `{"head":"` + head + `"}`, Record: fmt.Sprintf("report-%s-%s-%d", task, role, entry), Version: 1, Session: "session-1",
	}
	result := r.apply(report.Key, workflow.NewReport(ms(epoch), report))
	if answer := workflowcore.AnswerOf(result); answer != (workflowcore.Answer{}) || !result.Spent {
		t.Fatalf("pass of %s/%s: answer %+v, effects %+v", task, role, answer, result.Effects)
	}
}

func replanEvidence(t *testing.T, r *rig, attester, head string) record.Attestation {
	t.Helper()
	var found []record.Attestation
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		found, err = record.NewStore().Attestations(ctx, tx, issueKey, 7)
		return err
	})
	for _, a := range found {
		if a.Task == "work" && a.Attester == attester && a.Position == 1 {
			if a.Verdict != "pass" || a.SourceHead != replanWorkHead || a.ReadHead != head || a.Entry < 1 || a.Report == "" {
				t.Fatalf("%s's persisted evidence = %+v", attester, a)
			}
			return a
		}
	}
	t.Fatalf("no persisted pass of work by %s: %+v", attester, found)
	return record.Attestation{}
}

func replanAsPlan(stored *record.StoredPlan) plan.Plan {
	p := plan.Plan{}
	for _, row := range stored.Tasks {
		task := row.Block()
		task.Steps = record.NamedSteps(stored.Steps[row.Task])
		p.Tasks = append(p.Tasks, task)
	}
	return p
}

// replanGate takes an actual tester's pass, passes that task's last step, stops
// it while its own ancestry read is pending, and writes version 2 with PutPlan.
// It then restarts and completes the changed line.
// In the zero-attester case this is a record-writer/loader/Step trace, not a
// currently accepted plan-route transition: UnattestedSince refuses removing the
// last attester. The mixed and keeping controls retain a current attester.
func replanGate(t *testing.T, keep, mixed bool) *rig {
	t.Helper()
	r := newRig(t, phase.Testing, nil)
	records := record.NewStore()
	noAttesters := !keep && !mixed
	gateRole := "tester"
	if noAttesters {
		gateRole = "planner"
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{issueKey})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		tasks := []contractTask{
			{id: "work", roles: []string{"implementer"}},
			{id: "other", needs: []string{"work"}, roles: []string{"tester", "planner"}},
			{id: "default", needs: []string{"work", "other"}, roles: []string{gateRole}},
		}
		if mixed {
			tasks[2].needs = append(tasks[2].needs, "current")
			tasks = append(tasks, contractTask{id: "current", needs: []string{"work"}, roles: []string{"tester", "planner"}})
		}
		if err := putContractPlan(ctx, tx, true, tasks...); err != nil {
			return err
		}
		// PutPlan keeps existing task state. The seed's default was running at
		// its old tester place, which is not a step of this new line.
		if err := standTask(ctx, tx, "default", record.TaskPlace{}, record.TaskWaiting); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "work", contractStep(1), record.TaskDone); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "work", replanWorkHead); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, "work", replanWorkHead, map[string]string{"head:work": replanWorkHead})
	})

	if mixed {
		token := replanStart(t, r, "current", 1, 1, replanLiveHead, map[string]string{"work": replanWorkHead})
		replanPass(t, r, "current", "tester", token, replanLiveHead, 1)
		replanEvidence(t, r, "current", replanLiveHead)
		inputs := map[string]string{"work": replanWorkHead}
		joined := record.ReadAnswered(map[string]string{"work": replanWorkHead, "head:current": replanCurrentHead}, "current", inputs)
		token = replanStart(t, r, "current", 2, 1, replanCurrentHead, joined)
		replanPass(t, r, "current", "planner", token, replanCurrentHead, 1)
		if task := replanTask(t, r.load(workflow.NewSettle(ms(epoch))), "current"); task.State != workflow.TaskDone {
			t.Fatalf("current attester did not finish: %+v", task)
		}
	}

	token := replanStart(t, r, "other", 1, 2, replanOldHead, map[string]string{"work": replanWorkHead})
	replanPass(t, r, "other", "tester", token, replanOldHead, 2)
	old := replanEvidence(t, r, "other", replanOldHead)
	token = replanStart(t, r, "other", 2, 2, replanOtherHead, map[string]string{"work": replanWorkHead})
	replanPass(t, r, "other", "planner", token, replanOtherHead, 2)
	if task := replanTask(t, r.load(workflow.NewSettle(ms(epoch))), "other"); task.State != workflow.TaskPassed {
		t.Fatalf("attester did not pass before its stop: %+v", task)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "other")
		if err != nil {
			return err
		}
		if err := records.StopTask(ctx, tx, id, "Change the task's line."); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		before := replanAsPlan(stored)
		row, ok := stored.TaskOf("other")
		if !ok || row.State != record.TaskStopped {
			return fmt.Errorf("other was not stopped: %+v", row)
		}
		steps := slices.Clone(stored.Steps["other"])
		if !keep {
			steps = steps[1:]
			steps[0].Position = 1
		}
		row.PlanVersion = 2
		row.BlockText = "Do the changed task."
		after := replanAsPlan(stored)
		for i := range after.Tasks {
			if after.Tasks[i].ID == "other" {
				after.Tasks[i].Text = row.BlockText
				after.Tasks[i].Steps = record.NamedSteps(steps)
			}
		}
		if refusals := plan.Refusals(after, record.BuiltinDeployment); len(refusals) != 0 {
			return fmt.Errorf("replanned line is not supported: %+v", refusals)
		}
		if refused, _ := plan.UnattestedSince(after, before, record.BuiltinDeployment, nil, nil); !noAttesters && len(refused) != 0 {
			return fmt.Errorf("control replan makes an implementation unattested: %+v", refused)
		}
		return records.PutPlan(ctx, tx, record.PlanVersion{Issue: issueKey, Generation: 7, Version: 2,
			Source: record.PlanSourceDefault, GivenAt: epoch}, []record.PlanTask{row}, steps)
	})
	if got := replanEvidence(t, r, "other", replanOldHead); got != old {
		t.Fatalf("PutPlan changed the old evidence: before %+v, after %+v", old, got)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		attesters := stored.PlanAttesters()["work"]
		if noAttesters && len(attesters) != 0 ||
			slices.Contains(attesters, record.PlanAttester{Task: "other", Place: 1}) != keep ||
			slices.Contains(attesters, record.PlanAttester{Task: "current", Place: 1}) != mixed {
			return fmt.Errorf("replanned work has unexpected attesters (keep %t, mixed %t): %+v", keep, mixed, attesters)
		}
		return nil
	})
	loaded := replanTask(t, r.load(workflow.NewSettle(ms(epoch))), "other")
	if keep && (len(loaded.Line) < 2 || !loaded.Line[0].Attests) || !keep && (len(loaded.Line) != 1 || loaded.Line[0].Attests) {
		t.Fatalf("replanned other has the wrong line (keep %t): %+v", keep, loaded.Line)
	}

	// A changed stopped task restarts at its first step. In the control that is
	// the tester again; the resulting newer pass remains a current attestation.
	if keep {
		token = replanStart(t, r, "other", 1, 3, replanOldHead, map[string]string{"work": replanWorkHead})
		replanPass(t, r, "other", "tester", token, replanOldHead, 3)
		replanEvidence(t, r, "other", replanOldHead)
	}
	compared := map[string]string{"work": replanWorkHead}
	covered := map[string]string{"work": replanWorkHead, "head:other": replanOtherHead}
	if mixed {
		compared[replanLiveKey] = replanLiveHead
		covered[replanLiveKey] = replanLiveHead
	}
	plannerPosition := 1
	if keep {
		plannerPosition = 2
	}
	token = replanStart(t, r, "other", plannerPosition, 3, replanOtherHead, record.ReadAnswered(covered, "other", compared))
	replanPass(t, r, "other", "planner", token, replanOtherHead, 3)
	if task := replanTask(t, r.load(workflow.NewSettle(ms(epoch))), "other"); task.State != workflow.TaskDone {
		t.Fatalf("replanned task did not finish: %+v", task)
	}

	work := map[string]string{"work": replanWorkHead, "other": replanOtherHead}
	if mixed {
		work["current"] = replanCurrentHead
	}
	token = replanStart(t, r, "default", 1, 20, replanGateHead, work)
	replanPass(t, r, "default", gateRole, token, replanGateHead, 20)
	gate := replanTask(t, r.load(workflow.NewSettle(ms(epoch))), "default")
	if !workflow.WaitsAtMergeGate(gate) || gate.State != workflow.TaskRunning {
		t.Fatalf("default did not reach its merge gate: %+v", gate)
	}
	return r
}

// replanRead writes an ancestry answer: it found every ordinary work input, but
// not the separately passed attester heads named in compared. old selects the
// read issued by the old reader, which included the surviving old evidence.
func replanRead(t *testing.T, r *rig, old, mixed bool) {
	t.Helper()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		gate, ok := stored.TaskOf("default")
		if !ok {
			return fmt.Errorf("no default task")
		}
		answer := maps.Clone(gate.JoinedInputs)
		answer["work"], answer["other"], answer["head:default"] = replanWorkHead, replanOtherHead, replanGateHead
		delete(answer, replanOldKey)
		delete(answer, replanLiveKey)
		compared := map[string]string{"work": replanWorkHead, "other": replanOtherHead}
		if old {
			compared[replanOldKey] = replanOldHead
		}
		if mixed {
			answer["current"] = replanCurrentHead
			compared["current"] = replanCurrentHead
			compared[replanLiveKey] = replanLiveHead
		}
		return record.NewStore().SetJoinedHeads(ctx, tx, issueKey, 7, "default", replanGateHead, record.ReadAnswered(answer, "default", compared))
	})
}

// Retry the same captured join after GitHub reports that its branch did not
// merge. The tester completes a new real entry before the next ancestry read.
func replanFailedJoin(t *testing.T, r *rig, keep, mixed bool) {
	t.Helper()
	var joined map[string]string
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		gate, ok := stored.TaskOf("default")
		if !ok || gate.StepWait != record.StepWaitJoin {
			return fmt.Errorf("default is not waiting for the captured join: %+v", gate)
		}
		want := map[string]string{replanOldKey: replanOldHead}
		if mixed {
			want = map[string]string{replanLiveKey: replanLiveHead}
		}
		if got := record.GateJoinHeads(gate.JoinedInputs); !maps.Equal(got, want) {
			return fmt.Errorf("captured required heads = %v, want %v", got, want)
		}
		joined = maps.Clone(gate.JoinedInputs)
		delete(joined, record.HeadReadKey("default"))
		delete(joined, record.ReadInputsKey("default"))
		delete(joined, record.ReadComparedKey("default"))
		return nil
	})
	token := replanStart(t, r, "default", 1, 21, replanGateHead, joined)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetJoinResult(ctx, tx, issueKey, 7, "default", nil, true)
	})
	replanPass(t, r, "default", "tester", token, replanGateHead, 21)
	replanRead(t, r, keep, mixed)
}

func TestGateReplanIgnoresRemovedAttesterAndRequiresKeptAttester(t *testing.T) {
	for _, tc := range []struct {
		name  string
		keep  bool
		mixed bool
	}{
		{name: "no attesters after direct PutPlan"},
		{name: "kept attester", keep: true},
		{name: "removed and current attesters", mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := replanGate(t, tc.keep, tc.mixed)
			// The old reader included the evidence row after the replan. A newer
			// gate must treat that answer as stale, rather than rejoin for it.
			replanRead(t, r, true, tc.mixed)
			before := r.load(workflow.NewSettle(ms(epoch)))
			gate := replanTask(t, before, "default")
			if !workflow.WaitsAtMergeGate(gate) || !gate.ReadComparedKnown {
				t.Fatalf("missing standing gate read: %+v", gate)
			}
			if !tc.keep {
				_, staleEffects := workflow.Step(before, workflow.NewSettle(ms(epoch)))
				for _, effect := range staleEffects {
					if effect.Kind == workflow.EffectJoin && effect.Join.Task == "default" ||
						effect.Kind == workflow.EffectNotice && effect.Notice.Task == "default" && effect.Notice.Kind == "task-join-failed" {
						t.Fatalf("the old read made the removed attester required: %+v", effect)
					}
				}
				asked := r.apply("replan-gate-old-read", workflow.NewSettle(ms(epoch)))
				if !slices.ContainsFunc(workflowEffects(asked.Effects), func(e workflow.Effect) bool {
					return e.Kind == workflow.EffectReadInputs && e.Inputs.Task == "default"
				}) {
					t.Fatalf("the changed plan did not ask for a current read: %+v", asked.Effects)
				}
				replanRead(t, r, false, tc.mixed)
				before = r.load(workflow.NewSettle(ms(epoch)))
				gate = replanTask(t, before, "default")
				if !workflow.WaitsAtMergeGate(gate) || !gate.ReadComparedKnown {
					t.Fatalf("missing current gate read: %+v", gate)
				}
			}
			next, effects := workflow.Step(before, workflow.NewSettle(ms(epoch)))
			var joins []workflow.Join
			for _, effect := range effects {
				if effect.Kind == workflow.EffectJoin && effect.Join.Task == "default" {
					joins = append(joins, effect.Join)
				}
				if effect.Kind == workflow.EffectNotice && effect.Notice.Task == "default" && effect.Notice.Kind == "task-join-failed" {
					t.Fatalf("the first read unexpectedly reported a failed join: %+v", effect)
				}
				if !tc.keep && !tc.mixed && effect.Kind == workflow.EffectReadInputs && effect.Inputs.Task == "default" {
					t.Fatalf("stale evidence caused another ancestry read: %+v", effect)
				}
			}
			if !tc.keep && !tc.mixed {
				if len(joins) != 0 {
					t.Fatalf("removed attester caused a rejoin: %+v", joins)
				}
				after := replanTask(t, next, "default")
				if after.Wait == workflow.WaitAttestation || after.Wait == workflow.WaitJoin ||
					after.At < 1 || after.At > int64(len(after.Line)) || after.Line[after.At-1].Phase != workflow.Merging {
					t.Fatalf("zero-attester gate did not move into merging: %+v", after)
				}
				return
			}
			if len(joins) != 1 {
				t.Fatalf("current attester needs one rejoin, got %+v; effects %+v", joins, effects)
			}
			want := replanOldKey + "=" + replanOldHead
			if tc.mixed {
				want = replanLiveKey + "=" + replanLiveHead
			}
			if !strings.Contains(joins[0].Reason, want) {
				t.Fatalf("rejoin reason %q does not name %s", joins[0].Reason, want)
			}
			key := replanOldKey
			if tc.mixed {
				key = replanLiveKey
			}
			if !strings.Contains(fmt.Sprintf("%+v", joins[0].Snapshot), key) {
				t.Fatalf("captured join does not require the current attester %s: %+v", key, joins[0])
			}
			if tc.mixed && (strings.Contains(joins[0].Reason, replanOldKey) || strings.Contains(fmt.Sprintf("%+v", joins[0].Snapshot), replanOldKey)) {
				t.Fatalf("rejoin includes removed attester: %+v", joins[0])
			}
			first := r.apply("replan-gate-first", workflow.NewSettle(ms(epoch)))
			if !slices.ContainsFunc(workflowEffects(first.Effects), func(e workflow.Effect) bool {
				return e.Kind == workflow.EffectJoin && e.Join.Task == "default"
			}) {
				t.Fatalf("the first rejoin was not carried: %+v", first.Effects)
			}
			replanFailedJoin(t, r, tc.keep, tc.mixed)
			again := r.load(workflow.NewSettle(ms(epoch)))
			if gate := replanTask(t, again, "default"); !workflow.WaitsAtMergeGate(gate) || !gate.JoinBlocked {
				t.Fatalf("the retried gate did not retain its failed join: %+v", gate)
			}
			notified := r.apply("replan-gate-failed-join", workflow.NewSettle(ms(epoch)))
			var notices []workflow.Notice
			for _, effect := range workflowEffects(notified.Effects) {
				if effect.Kind == workflow.EffectJoin && effect.Join.Task == "default" {
					t.Fatalf("the unchanged failed join was repeated: %+v", effect)
				}
				if effect.Kind == workflow.EffectNotice && effect.Notice.Task == "default" && effect.Notice.Kind == "task-join-failed" {
					notices = append(notices, effect.Notice)
				}
			}
			if len(notices) != 1 || !strings.Contains(notices[0].Why, want) {
				t.Fatalf("the failed join notices = %+v, want one naming %s", notices, want)
			}
			if tc.mixed && strings.Contains(notices[0].Why, replanOldKey) {
				t.Fatalf("the notice names the removed attester: %+v", notices[0])
			}
			_, replay := workflow.Step(r.load(workflow.NewSettle(ms(epoch))), workflow.NewSettle(ms(epoch)))
			for _, effect := range replay {
				if effect.Kind == workflow.EffectJoin && effect.Join.Task == "default" ||
					effect.Kind == workflow.EffectNotice && effect.Notice.Task == "default" && effect.Notice.Kind == "task-join-failed" {
					t.Fatalf("reloading repeated the failed join or notice: %+v", effect)
				}
			}
		})
	}
}

// The task-branch fact settles the core before it commits. Check its committed
// task and outbox, rather than manufacturing a state between the read and settle.
func TestRealGateReadIgnoresRemovedAttesterAfterReplan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		keep  bool
		mixed bool
	}{
		{name: "no attesters after direct PutPlan"},
		{name: "kept attester", keep: true},
		{name: "removed and current attesters", mixed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := replanGate(t, tc.keep, tc.mixed)
			records := record.NewStore()
			var before record.PlanTask
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				var ok bool
				before, ok = stored.TaskOf("default")
				if !ok || before.State != record.TaskRunning || before.StepWait != record.StepWaitAttestation {
					return fmt.Errorf("default is not waiting at the gate: %+v", before)
				}
				return nil
			})

			var read record.TaskBranch
			for _, queued := range payloads[record.TaskBranch](r, record.OutboxKindTaskBranch) {
				if queued.Generation == 7 && queued.Task == "default" && queued.ReadAttestations &&
					queued.Attempt == before.JoinAttempt && queued.AttestationPosition == 1 && queued.AttestationEntry == 20 {
					read = queued
				}
			}
			if !read.ReadAttestations {
				t.Fatal("the gate did not queue the read of its current run")
			}

			// These are the compared heads of the old reader, independently
			// stated: the read did not find either attester's separate head.
			sources := map[string]string{
				"work": replanWorkHead, "other": replanOtherHead, replanOldKey: replanOldHead,
			}
			found := map[string]string{
				"work": replanWorkHead, "other": replanOtherHead, "head:default": replanGateHead,
			}
			if tc.mixed {
				sources["current"], sources[replanLiveKey] = replanCurrentHead, replanLiveHead
				found["current"] = replanCurrentHead
			}
			fact := intake.TaskJoined{
				Issue: issueKey, Generation: 7, Task: "default", Branch: before.BranchOf(issueKey),
				Needs: slices.Clone(before.Needs), Attempt: read.Attempt, Head: replanGateHead,
				SourceHeads: sources, Inputs: found, ReadAttestations: true,
				AttestationPosition: read.AttestationPosition, AttestationEntry: read.AttestationEntry,
			}
			flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }},
				slog.New(slog.DiscardHandler), workflowtest.Core)
			apply := func(id string, f intake.TaskJoined) intake.Result {
				t.Helper()
				result, err := intake.ApplyFact(t.Context(), r.facts, "github", id, f, flow)
				if err != nil {
					t.Fatalf("apply the real ancestry read %s: %v", id, err)
				}
				if result.Duplicate {
					t.Fatalf("the real ancestry read %s was a duplicate: %+v", id, result)
				}
				return result
			}
			row := func() record.PlanTask {
				t.Helper()
				var task record.PlanTask
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					stored, err := records.Plan(ctx, tx, issueKey, 7)
					if err != nil {
						return err
					}
					var ok bool
					task, ok = stored.TaskOf("default")
					if !ok {
						return fmt.Errorf("the committed plan has no default task")
					}
					return nil
				})
				return task
			}
			requireNoStaleJoin := func(task record.PlanTask) {
				t.Helper()
				if tc.keep {
					return
				}
				if _, found := record.GateJoinHeads(task.JoinedInputs)[replanOldKey]; found ||
					strings.Contains(task.StartReason, replanOldKey) {
					t.Fatalf("the committed join requires removed evidence: %+v", task)
				}
				for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
					if notice.Kind == record.TaskJoinFailedNotice && strings.Contains(notice.Reason, replanOldKey) {
						t.Fatalf("a notice names removed evidence: %+v", notice)
					}
				}
			}

			const oldReadID = "replan-real-old-read"
			result := apply(oldReadID, fact)
			retryID := "replan-real-fresh-read"
			if result.Refusal != nil {
				if tc.keep || result.Refusal.Code != "ATTESTATION_STALE_READ" || !result.Unspent {
					t.Fatalf("the old read was unexpectedly refused: %+v", result)
				}
				// The old attempt was unspent; applying the corrected observation
				// under the same id proves that the refusal did not consume it.
				retryID = oldReadID
			} else {
				committed := row()
				requireNoStaleJoin(committed)
				if !tc.keep && !tc.mixed && (committed.StepWait == record.StepWaitJoin || committed.JoinAttempt != before.JoinAttempt) {
					t.Fatalf("a removed attester made the real read rejoin: before %+v, after %+v", before, committed)
				}
			}

			// An accepted old read can be made obsolete by the new gate rule.
			// Deliver the fresh read only while the gate still waits for one.
			after := row()
			if result.Refusal != nil || !tc.keep && after.StepWait == record.StepWaitAttestation {
				fresh := fact
				fresh.SourceHeads = maps.Clone(fact.SourceHeads)
				delete(fresh.SourceHeads, replanOldKey)
				result = apply(retryID, fresh)
				if result.Refusal != nil {
					t.Fatalf("the fresh ancestry read was refused: %+v", result)
				}
				after = row()
			}
			requireNoStaleJoin(after)
			if !tc.keep && !tc.mixed {
				if after.StepWait == record.StepWaitJoin || after.JoinAttempt != before.JoinAttempt || after.Place.Kind != record.PlaceMerge {
					t.Fatalf("a gate with no attesters did not reach its merge: before %+v, after %+v", before, after)
				}
				return
			}

			want := map[string]string{replanOldKey: replanOldHead}
			if tc.mixed {
				want = map[string]string{replanLiveKey: replanLiveHead}
			}
			if after.StepWait != record.StepWaitJoin || after.JoinAttempt != before.JoinAttempt+1 ||
				!maps.Equal(record.GateJoinHeads(after.JoinedInputs), want) {
				t.Fatalf("the real read did not join the current attestation alone: before %+v, after %+v, want %v", before, after, want)
			}
			if !slices.ContainsFunc(payloads[record.TaskBranch](r, record.OutboxKindTaskBranch), func(branch record.TaskBranch) bool {
				return branch.Generation == 7 && branch.Task == "default" && !branch.ReadAttestations && branch.Attempt == after.JoinAttempt
			}) {
				t.Fatalf("the current attestation's join at attempt %d was not queued", after.JoinAttempt)
			}
		})
	}
}
