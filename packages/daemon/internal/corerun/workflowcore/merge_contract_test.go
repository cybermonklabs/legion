package workflowcore_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

type contractTask struct {
	id        string
	needs     []string
	roles     []string
	keys      []string
	mergeVeto bool
}

func putContractPlan(ctx context.Context, tx pgx.Tx, attests bool, tasks ...contractTask) error {
	records, roles := record.NewStore(), plan.BuiltinRoles()
	version := record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, Source: record.PlanSourceDefault, GivenAt: epoch.Add(-time.Hour)}
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: issueKey, Generation: 7, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
			Needs: task.needs, MergeVeto: task.mergeVeto, State: record.TaskWaiting})
		for i, role := range task.roles {
			kind := plan.TypeReview
			if def, ok := roles[role]; ok {
				kind = def.Type
			}
			key := ""
			if i < len(task.keys) {
				key = task.keys[i]
			}
			steps = append(steps, record.PlanStep{Issue: issueKey, Generation: 7, Task: task.id, Position: i + 1, Role: role, Type: kind, AgentKey: key})
		}
	}
	if err := records.PutPlan(ctx, tx, version, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
		return err
	}
	if attests {
		return records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-time.Hour), true)
	}
	return nil
}

func standTask(ctx context.Context, tx pgx.Tx, task string, place record.TaskPlace, state record.TaskState) error {
	records := record.NewStore()
	id, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, task)
	if err != nil {
		return err
	}
	return records.MoveTask(ctx, tx, id, place, state)
}

func waitForAttestation(ctx context.Context, tx pgx.Tx, task string) error {
	since := epoch.Add(-time.Minute)
	return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, task, record.StepWaitAttestation, &since)
}

func waitForVerifying(ctx context.Context, tx pgx.Tx, task string) error {
	since := epoch.Add(-time.Minute)
	return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, task, record.StepWaitVerifying, &since)
}

type loadedTask struct {
	id      string
	phases  []workflow.Phase
	attests []int64
	at      int64
	state   workflow.TaskState
	wait    string
}

func loadedTasks(s workflow.State) []loadedTask {
	var tasks []loadedTask
	for _, t := range s.Tasks {
		read := loadedTask{id: t.ID, at: t.At, state: t.State, wait: t.Wait}
		for i, step := range t.Line {
			read.phases = append(read.phases, step.Phase)
			if step.Attests {
				read.attests = append(read.attests, int64(i+1))
			}
		}
		tasks = append(tasks, read)
	}
	return tasks
}

func mergeContractBroken(s workflow.State) []string {
	var broken []string
	for _, t := range s.Tasks {
		merges := false
		for i, step := range t.Line {
			if step.Phase != workflow.Merging {
				continue
			}
			merges = true
			if i+1 != len(t.Line) {
				broken = append(broken, fmt.Sprintf("last: task %s's merge stands at place %d of %d", t.ID, i+1, len(t.Line)))
			}
			if step.Attests {
				broken = append(broken, fmt.Sprintf("unattesting: task %s's merge at place %d attests", t.ID, i+1))
			}
		}
		if merges && t.State == workflow.TaskPassed {
			broken = append(broken, fmt.Sprintf("notPassed: task %s merges and is passed", t.ID))
		}
		if t.At >= 1 && t.At <= int64(len(t.Line)) && t.Line[t.At-1].Phase == workflow.Merging &&
			(t.Wait == workflow.WaitAttestation || t.Wait == workflow.WaitVerifying) {
			broken = append(broken, fmt.Sprintf("noWaitAtMerge: task %s waits for %q at its merge, place %d", t.ID, t.Wait, t.At))
		}
	}
	return broken
}

var (
	contractRetro = record.TaskPlace{Kind: record.PlaceRetro}
	contractMerge = record.TaskPlace{Kind: record.PlaceMerge}
)

func contractStep(position int) record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: position}
}

func TestTheLoaderKeepsTheMergeContract(t *testing.T) {
	t.Parallel()
	impl, review := workflow.Implementing, workflow.Reviewing
	pair := []string{"implementer", "reviewer"}
	stepsLine := []workflow.Phase{impl, review}
	retroLine := []workflow.Phase{impl, review, workflow.Retro, workflow.Merging}
	besideLine := []workflow.Phase{impl, review, workflow.Merging}
	type stage struct {
		name  string
		write func(ctx context.Context, tx pgx.Tx) error
		want  []loadedTask
	}
	for _, tc := range []struct {
		name    string
		attests bool
		tasks   []contractTask
		stages  []stage
	}{
		{name: "a plan with one merge", tasks: []contractTask{{id: "a", roles: pair}, {id: "b", needs: []string{"a"}, roles: pair}},
			stages: []stage{{name: "its task at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: retroLine, attests: []int64{2}, at: 4, state: workflow.TaskRunning},
			}}}},
		{name: "the vetoed sink has a historical retro place",
			tasks: []contractTask{{id: "a", roles: pair}, {id: "b", needs: []string{"a"}, roles: pair, mergeVeto: true}},
			stages: []stage{{name: "its old place gives it no merge", write: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractRetro, record.TaskDone)
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: stepsLine, attests: []int64{2}, state: workflow.TaskDone},
			}}}},
		{name: "two merging tasks at the merge",
			tasks: []contractTask{{id: "a", roles: pair}, {id: "b", roles: pair}},
			stages: []stage{{name: "one done and one at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
				if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
					return err
				}
				return standTask(ctx, tx, "b", contractMerge, record.TaskRunning)
			}, want: []loadedTask{
				{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
				{id: "b", phases: retroLine, attests: []int64{2}, at: 4, state: workflow.TaskRunning},
			}}}},
		{name: "a task at its merge's gate", attests: true,
			tasks: []contractTask{{id: "a", roles: pair}, {id: "m", needs: []string{"a"}, roles: pair}},
			stages: []stage{
				{name: "its step passed while its input waits for attestation", write: func(ctx context.Context, tx pgx.Tx) error {
					if err := standTask(ctx, tx, "a", contractStep(2), record.TaskPassed); err != nil {
						return err
					}
					if err := standTask(ctx, tx, "m", contractStep(2), record.TaskRunning); err != nil {
						return err
					}
					return waitForAttestation(ctx, tx, "m")
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskPassed},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 2, state: workflow.TaskRunning, wait: workflow.WaitAttestation},
				}},
				{name: "its step held for a verifying while its input waits", write: func(ctx context.Context, tx pgx.Tx) error {
					return waitForVerifying(ctx, tx, "m")
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskPassed},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 2, state: workflow.TaskRunning, wait: workflow.WaitVerifying},
				}},
				{name: "its gate opened and it moved into its merge", write: func(ctx context.Context, tx pgx.Tx) error {
					if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
						return err
					}
					return standTask(ctx, tx, "m", contractMerge, record.TaskRunning)
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 3, state: workflow.TaskRunning},
				}},
				{name: "its merge taken", write: func(ctx context.Context, tx pgx.Tx) error {
					return standTask(ctx, tx, "m", contractMerge, record.TaskDone)
				}, want: []loadedTask{
					{id: "a", phases: stepsLine, attests: []int64{2}, at: 2, state: workflow.TaskDone},
					{id: "m", phases: besideLine, attests: []int64{2}, at: 3, state: workflow.TaskDone},
				}},
			}},
		{name: "a step stored under the merger's role", tasks: []contractTask{{id: "x", roles: []string{"merger", "implementer"}}},
			stages: []stage{{name: "its task at that step", write: func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "x", contractStep(1), record.TaskRunning)
			}, want: []loadedTask{
				{id: "x", phases: []workflow.Phase{workflow.StepPhase, impl, workflow.Retro, workflow.Merging}, attests: []int64{1}, at: 1,
					state: workflow.TaskRunning},
			}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted)
			r.write(func(ctx context.Context, tx pgx.Tx) error { return putContractPlan(ctx, tx, tc.attests, tc.tasks...) })
			for _, st := range tc.stages {
				r.write(st.write)
				s := r.load(workflow.Event{})
				if got := loadedTasks(s); !reflect.DeepEqual(got, st.want) {
					t.Errorf("%s: the tasks load as %+v, want %+v: this case proves nothing", st.name, got, st.want)
				}
				if broken := mergeContractBroken(s); len(broken) > 0 {
					t.Errorf("%s: the loaded state breaks the merge contract: %s", st.name, strings.Join(broken, "; "))
				}
			}
		})
	}
}

func TestTheLoaderLoadsAPlanWhoseNeedsAreRecorded(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name  string
		tasks []contractTask
		stand map[string]record.TaskState
	}{
		{name: "two tasks that no task needs, with the plan's needs recorded",
			tasks: []contractTask{{id: "a", needs: []string{"c"}, roles: pair}, {id: "b", roles: pair}, {id: "c", roles: pair}},
			stand: map[string]record.TaskState{"c": record.TaskDone, "a": record.TaskRunning, "b": record.TaskRunning}},
		{name: "control: a plan of one task",
			tasks: []contractTask{{id: "a", roles: pair}},
			stand: map[string]record.TaskState{"a": record.TaskRunning}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return putContractPlan(ctx, tx, false, tc.tasks...)
			})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				for _, task := range tc.tasks {
					if err := standTask(ctx, tx, task.id, contractStep(2), tc.stand[task.id]); err != nil {
						return err
					}
				}
				return nil
			})
			issue, refused := r.loadRefused(workflow.Event{})
			if refused != nil || issue.Hold != nil {
				t.Fatalf("the load of %s = %v, the issue %s (hold %+v), want it loaded and not held", tc.name, refused, issue.Phase, issue.Hold)
			}
		})
	}
}

func TestTheLoaderRefusesAStateThatBreaksTheMergeContract(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name    string
		write   func(ctx context.Context, tx pgx.Tx) error
		planted string
		want    string
	}{
		{name: "a task that merges stored passed", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
				return err
			}
			return standTask(ctx, tx, "b", contractStep(2), record.TaskPassed)
		}, planted: `state = 'passed' and running_kind = 'step' and position = 2`, want: "task b merges and is stored passed"},
		{name: "a task stored waiting for attestation at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
				return err
			}
			if err := standTask(ctx, tx, "b", contractMerge, record.TaskRunning); err != nil {
				return err
			}
			return waitForAttestation(ctx, tx, "b")
		}, planted: `state = 'running' and running_kind = 'merge' and step_wait = 'attestation'`,
			want: "task b is stored waiting for attestation at its merge"},
		{name: "a task stored waiting for a verifying at its merge", write: func(ctx context.Context, tx pgx.Tx) error {
			if err := standTask(ctx, tx, "a", contractStep(2), record.TaskDone); err != nil {
				return err
			}
			if err := standTask(ctx, tx, "b", contractMerge, record.TaskRunning); err != nil {
				return err
			}
			return waitForVerifying(ctx, tx, "b")
		}, planted: `state = 'running' and running_kind = 'merge' and step_wait = 'verifying'`,
			want: "task b is stored waiting for a verifying at its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, true, contractTask{id: "a", roles: pair}, contractTask{id: "b", needs: []string{"a"}, roles: pair}); err != nil {
					return err
				}
				return tc.write(ctx, tx)
			})
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'b' and `+tc.planted, issueKey); n != 1 {
				t.Fatalf("tasks b stored with %s = %d, want 1: this case proves nothing", tc.planted, n)
			}
			var loaded workflow.State
			var refused error
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				kept, err := keptOf(ctx, tx)
				if err != nil {
					return err
				}
				loaded, refused = r.adapter().Load(ctx, tx, issueKey, workflow.Event{}, kept)
				return nil
			})
			if refused == nil || !strings.Contains(refused.Error(), tc.want) {
				t.Fatalf("the load answers %v, want a refusal naming %q; the state it gives breaks the merge contract: %s", refused, tc.want,
					strings.Join(mergeContractBroken(loaded), "; "))
			}
			const key = "load:merge-contract"
			_, err := r.runner().Apply(t.Context(), issueKey, key, workflowcore.Event(issueKey, workflow.Event{}))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the apply of an event over the stored row answers %v, want a refusal of the load naming %q", err, tc.want)
			}
			if n := r.count(`select count(*) from core_events where core = $1 and subject = $2 and key = $3`, workflowcore.Name, issueKey, key); n != 0 {
				t.Errorf("the refused event was spent (%d events), want none", n)
			}
		})
	}
}

func TestTheReviewAfterBranchPreparationGivesTheIndependentPass(t *testing.T) {
	t.Parallel()
	const head = "prepared-head"
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true,
			contractTask{id: "a", roles: []string{"implementer"}},
			contractTask{id: "b", needs: []string{"a"}, roles: []string{"reviewer", "auditor"}}); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "a", contractStep(1), record.TaskDone); err != nil {
			return err
		}
		if err := standTask(ctx, tx, "b", contractStep(1), record.TaskRunning); err != nil {
			return err
		}
		records := record.NewStore()
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, "a", head); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, issueKey, 7, "b", head, map[string]string{"a": head})
	})
	for _, approves := range []bool{true, false} {
		name := "the preparer hands off without approving its own work"
		if approves {
			name = "the preparer's approval does not count independently"
		}
		t.Run(name, func(t *testing.T) {
			s := r.load(workflow.Event{})
			preparer, reviewer := s.Tasks[1].Line[0], s.Tasks[1].Line[1]
			if preparer.Claim == reviewer.Claim {
				t.Fatalf("both steps run as %s, want independent claims", preparer.Claim)
			}
			s.Tasks[1].PullState, s.Tasks[1].PullHead = workflow.PullRequestOpen, head
			s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: head,
				MergeState: workflow.MergeStateClean, Mergeability: workflow.MergeabilityMergeable,
				HeadChecks: "concluded", ReviewRequestsRead: true, StateReadAt: 100}
			s.Runs = []workflow.Run{{Task: "b", Place: 1, Role: preparer.Role, Claim: preparer.Claim, Entry: 1, Given: true}}
			if approves {
				s.Rows = append(s.Rows, workflow.Row{Task: "b", Place: 1, Role: preparer.Role,
					Decision: workflow.ReviewDecision{State: workflow.DecisionApproved, Head: head}})
			}
			next, effects := workflow.Step(s, workflow.NewReport(200, workflow.Report{
				Key: "prepared", Task: "b", Role: preparer.Role, Claim: preparer.Claim, Generation: 7, Serving: 7, Entry: 1,
				Commit: head, Summary: "Prepared the branch.", Body: `{"head":"prepared-head"}`, Record: "preparation", Version: 1,
			}))
			if next.Tasks[1].At != 2 || next.Tasks[1].State != workflow.TaskRunning || len(next.Evidence) != 0 {
				t.Fatalf("after preparation: task %+v, evidence %+v, effects %+v; want the second step with no review evidence",
					next.Tasks[1], next.Evidence, effects)
			}
			next.Runs = append(next.Runs, workflow.Run{Task: "b", Place: 2, Role: reviewer.Role, Claim: reviewer.Claim, Entry: 1, Given: true})
			settled, effects := workflow.Step(next, workflow.NewReport(300, workflow.Report{
				Key: "reviewed", Task: "b", Role: reviewer.Role, Claim: reviewer.Claim, Generation: 7, Serving: 7, Entry: 1,
				Commit: head, Summary: "Reviewed the prepared change.", Verdict: workflow.VerdictPass,
			}))
			if settled.Tasks[1].PassedHead != head || len(settled.Evidence) != 1 ||
				settled.Evidence[0].Attester != "b" || settled.Evidence[0].Position != 2 || settled.Evidence[0].Verdict != workflow.VerdictPass {
				t.Fatalf("after independent review: task %+v, evidence %+v, effects %+v; want the later step's pass at %s",
					settled.Tasks[1], settled.Evidence, effects, head)
			}
			if settled.Evidence[0].ReadHead != head {
				t.Fatalf("the independent pass is recorded at %s, want the revision it read, %s: a pass names the revision it releases",
					settled.Evidence[0].ReadHead, head)
			}
			stale, effects := workflow.Step(next, workflow.NewReport(300, workflow.Report{
				Key: "reviewed-stale", Task: "b", Role: reviewer.Role, Claim: reviewer.Claim, Generation: 7, Serving: 7, Entry: 1,
				Commit: "another-head", Summary: "Reviewed another revision.", Verdict: workflow.VerdictPass,
			}))
			refused := slices.ContainsFunc(effects, func(e workflow.Effect) bool {
				return e.Kind == workflow.EffectRefuse && e.Refuse.Code == "ATTESTATION_OLD_HEAD"
			})
			if len(stale.Evidence) != 0 || stale.Tasks[1].PassedHead == head || !refused {
				t.Fatalf("a pass reported on another-head recorded %+v and passed %q, effects %+v; want it refused as ATTESTATION_OLD_HEAD with no evidence, so it releases no merge of %s",
					stale.Evidence, stale.Tasks[1].PassedHead, effects, head)
			}
		})
	}
}

// Arm 1 of INFRA-3570's self-merge question, observed at the merge decision rather than at the
// helper. The three shapes are the ones main refuses at registration and this head takes. Each
// runs twice: with task a authored by the joiner's own agent, and with a authored by another.
func TestAJoinsOwnPassAtTheMergeDecision(t *testing.T) {
	t.Parallel()
	const head = "joined-head"
	for _, shape := range []struct {
		name  string
		roles []string
	}{
		{name: "reviewer:prep", roles: []string{"reviewer"}},
		{name: "reviewer:prep tester:prep", roles: []string{"reviewer", "tester"}},
		{name: "tester:prep", roles: []string{"tester"}},
	} {
		for _, author := range []struct {
			name string
			key  string
		}{
			{name: "a authored by the joiner's own agent", key: "prep"},
			{name: "a authored by another agent", key: "other"},
		} {
			t.Run(shape.name+", "+author.name, func(t *testing.T) {
				t.Parallel()
				keys := make([]string, len(shape.roles))
				for i := range keys {
					keys[i] = "prep"
				}
				r := newRig(t, phase.Admitted)
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					if err := putContractPlan(ctx, tx, true,
						contractTask{id: "a", roles: []string{"implementer"}, keys: []string{author.key}},
						contractTask{id: "c", roles: []string{"implementer"}, keys: []string{"impl-c"}},
						contractTask{id: "join", needs: []string{"a", "c"}, roles: shape.roles, keys: keys}); err != nil {
						return err
					}
					for _, done := range []string{"a", "c"} {
						if err := standTask(ctx, tx, done, contractStep(1), record.TaskDone); err != nil {
							return err
						}
					}
					if err := standTask(ctx, tx, "join", contractStep(1), record.TaskRunning); err != nil {
						return err
					}
					records := record.NewStore()
					for _, input := range []string{"a", "c"} {
						if err := records.SetPassedHead(ctx, tx, issueKey, 7, input, head); err != nil {
							return err
						}
					}
					return records.SetJoinedHeads(ctx, tx, issueKey, 7, "join", head, map[string]string{"a": head, "c": head})
				})
				s := r.load(workflow.Event{})
				join := 2
				s.Tasks[join].PullState, s.Tasks[join].PullHead = workflow.PullRequestOpen, head
				s.PullRequest = workflow.PullRequest{State: workflow.PullRequestOpen, Head: head,
					MergeState: workflow.MergeStateClean, Mergeability: workflow.MergeabilityMergeable,
					HeadChecks: "concluded", ReviewRequestsRead: true, StateReadAt: 100}
				t.Logf("joiner steps: %+v", s.Tasks[join].Line)
				t.Logf("a step claim: %+v", s.Tasks[0].Line[0])
				for i := range shape.roles {
					step := s.Tasks[join].Line[i]
					s.Runs = []workflow.Run{{Task: "join", Place: int64(i + 1), Role: step.Role, Claim: step.Claim, Entry: 1, Given: true}}
					next, effects := workflow.Step(s, workflow.NewReport(core.Time(300+i), workflow.Report{
						Key: fmt.Sprintf("pass-%d", i), Task: "join", Role: step.Role, Claim: step.Claim, Generation: 7, Serving: 7,
						Entry: 1, Commit: head, Summary: "Checked the joined inputs.", Verdict: workflow.VerdictPass,
					}))
					t.Logf("after step %d (%s, claim %s): at=%d state=%q wait=%q passed=%q evidence=%+v effects=%+v",
						i+1, step.Role, step.Claim, next.Tasks[join].At, next.Tasks[join].State, next.Tasks[join].Wait,
						next.Tasks[join].PassedHead, next.Evidence, effects)
					s = next
				}
				line := s.Tasks[join].Line
				at := s.Tasks[join].At
				merging := at >= 1 && at <= int64(len(line)) && line[at-1].Phase == workflow.Merging
				t.Logf("RESULT %s / %s: at=%d of %d merging=%t wait=%q state=%q", shape.name, author.name, at, len(line), merging, s.Tasks[join].Wait, s.Tasks[join].State)
			})
		}
	}
}
