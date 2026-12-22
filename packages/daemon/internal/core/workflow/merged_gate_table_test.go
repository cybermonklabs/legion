package workflow

import (
	"reflect"
	"testing"
)

// The spec's R7 and R24: a task that merges and whose own pull request merged to main stands as merged
// at its merge's gate, so its merge moves the issue to verifying also where the read of its own head
// lacks an input; a merge into another issue's branch is no merge of the task's work. Each case is
// field for field the Lean theorem of the same name in Cores/Workflow/Witnesses/MergedGate.lean, on
// Step at a Settle; the cases of row 7b of Main9982.lean, no read is asked at a merged gate, are those
// of Cores/Workflow/Witnesses/Main9982.lean.

var (
	mergedGateLacking = []Input{{Key: "head:m", Head: "h"}}
	mergedGateHolding = []Input{{Key: "a", Head: "head-a"}, {Key: "head:m", Head: "h"}}
	mergedGateFailed  = FailedInput{Task: "m", Place: 1, Input: "m", Head: "h", Lacking: ownHeadCarried}
)

// mergedGateM: m needs a, merges, and waits for attestation at the merge's gate with the record inputs,
// its own pull request o/r#7 in state pull at h, merged into another issue's branch where intoBase. A
// read of h, where inputs holds one, compared a@head-a.
func mergedGateM(inputs []Input, pull string, intoBase bool) Task {
	return Task{ID: "m", At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "h",
		JoinedHead: "h", JoinedInputs: inputs, PullState: pull, PullHead: "h", PullMergedIntoIssueBase: intoBase,
		PullRepo: "o/r", PullNumber: 7, Line: ownHeadMergeLine(), ReadCompared: ownHeadCarried, ReadComparedKnown: true}
}

// mergedGateShut: m has no read of h. Its direct need a is done, but a's prerequisite o runs
// again and keeps the merge gate shut.
func mergedGateShut(pull string) State {
	s := mergedGateAt(nil, pull, false, mergedGatePull(pull, false))
	s.Tasks[0].Needs = []string{"o"}
	s.Tasks = append(s.Tasks, Task{ID: "o", Line: ownHeadReadStep, At: 1, State: TaskRunning})
	return s
}

// mergedGatePull: m's own pull request #7 as the issue's.
func mergedGatePull(pull string, intoBase bool) PullRequest {
	return PullRequest{State: pull, Head: "h", Repo: "o/r", Number: 7, Task: "m", MergedIntoIssueBase: intoBase}
}

func mergedGateAt(inputs []Input, pull string, intoBase bool, issuePull PullRequest) State {
	return State{Attests: true, Issue: "L-1", Generation: 1, Owner: "arch",
		Tasks:       []Task{ownHeadReadA(), mergedGateM(inputs, pull, intoBase)},
		PullRequest: issuePull,
		Rows:        []Row{{Task: "m", Place: 1, Role: Implementer, Completed: 1, Commit: "h"}},
		Runs:        []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}},
	}
}

func TestMergedGateTable(t *testing.T) {
	t.Parallel()
	merged := mergedGatePull(PullRequestMerged, false)
	cIssueBase := ownHeadReadPlan(ownHeadLacking, PullRequestMerged)
	cIssueBase.Tasks[1].PullMergedIntoIssueBase = true
	for _, c := range []struct {
		name   string
		start  State
		task   int
		want   Task // the task's State, At, Pass and Wait
		whole  bool // the task's whole value is want
		kinds  []EffectKind
		failed *FailedInput
		also   func(t *testing.T, effects []Effect)
	}{
		// A merge already made is taken at the move into the merge, after the retro beside the merge
		// the entry opens: the merge line has no retro place (S7 enterMerge, retro before take).
		{name: "merged_lacking_moves", start: mergedGateAt(mergedGateLacking, PullRequestMerged, false, merged), task: 1,
			want:  Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectRetroBesideMerge, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[2]; e.Merge.Number != 7 || e.Step.Task != "m" || e.Step.Place != 2 {
					t.Errorf("take_merge names #%d, task %s at %d; want #7, m at 2", e.Merge.Number, e.Step.Task, e.Step.Place)
				}
				if r := effects[1].Retro; r != (RetroBesideMerge{Task: "m", Place: 2, Generation: 1}) {
					t.Errorf("retro_beside_merge names %+v; want task m's retro at its merge, 2, of generation 1", r)
				}
			}},
		{name: "merged_holding_moves", start: mergedGateAt(mergedGateHolding, PullRequestMerged, false, merged), task: 1,
			want: Task{State: TaskVerifying, At: 2}, kinds: []EffectKind{EffectNotice, EffectRetroBesideMerge, EffectTakeMerge, EffectEndStep}},
		{name: "open_lacking_returns", task: 1,
			start: mergedGateAt(mergedGateLacking, PullRequestOpen, false, mergedGatePull(PullRequestOpen, false)),
			want:  Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &mergedGateFailed},
		{name: "issue_base_lacking_returns", task: 1,
			start: mergedGateAt(mergedGateLacking, PullRequestMerged, true, mergedGatePull(PullRequestMerged, true)),
			want:  Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &mergedGateFailed},
		// Row 7b of Main9982.lean: m's own pull request merged, so its gate asks no read of its head; its
		// merge takes the merge already made.
		{name: "merged_unread_moves", start: mergedGateAt(nil, PullRequestMerged, false, merged), task: 1,
			want:  Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectRetroBesideMerge, EffectTakeMerge, EffectEndStep}},
		// Row 7b of Main9982.lean: m's own pull request merged to main, no read of h, and o runs, so the gate
		// stays shut, and no read of h is asked: no read of its head can send merged work back.
		{name: "merged_gate_asks_no_read", start: mergedGateShut(PullRequestMerged), task: 1,
			want: mergedGateM(nil, PullRequestMerged, false), whole: true, kinds: []EffectKind{}},
		// The control: m's pull request open: the read of h is asked.
		{name: "open_gate_asks_read", start: mergedGateShut(PullRequestOpen), task: 1,
			want: mergedGateM(nil, PullRequestOpen, false), whole: true, kinds: []EffectKind{EffectReadInputs},
			also: func(t *testing.T, effects []Effect) {
				if want := (ReadInputs{Task: "m", Attempt: 0, Position: 1, Entry: 1}); effects[0].Inputs != want {
					t.Errorf("the settle asked the read %+v, want %+v", effects[0].Inputs, want)
				}
			}},
		// Witnesses/MergedGateUnloaded.lean unloaded_takes_merge: no pull request loaded in the state for
		// m at its merge gate; the move reads m's own pull request, so it still takes m's merge, #7.
		{name: "unloaded_takes_merge", start: mergedGateAt(mergedGateLacking, PullRequestMerged, false, PullRequest{}),
			task: 1, want: Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectRetroBesideMerge, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[2]; e.Merge != (PullRequestKey{Repo: "o/r", Number: 7}) || e.Step.Task != "m" || e.Step.Place != 2 {
					t.Errorf("take_merge names %v, task %s at %d; want o/r#7, m at 2", e.Merge, e.Step.Task, e.Step.Place)
				}
			}},
		{name: "issue_base_passed_returns", start: cIssueBase, task: 1,
			want: Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &FailedInput{Task: "c", Place: 1, Input: "c", Head: "head-c", Lacking: ownHeadCarried}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewSettle(100))
			task := got.Tasks[c.task]
			if c.whole && !reflect.DeepEqual(task, c.want) {
				t.Errorf("task %s after the settle is %+v, want %+v", task.ID, task, c.want)
			}
			if task.State != c.want.State || task.At != c.want.At || task.Pass != c.want.Pass || task.Wait != c.want.Wait {
				t.Errorf("task %s after the settle: state %s, at %d, pass %d, wait %q; want %s, %d, %d, %q",
					task.ID, task.State, task.At, task.Pass, task.Wait, c.want.State, c.want.At, c.want.Pass, c.want.Wait)
			}
			if kinds := effectKindsOf(effects); !reflect.DeepEqual(kinds, c.kinds) {
				t.Fatalf("the settle emitted %v, want %v", kinds, c.kinds)
			}
			if c.failed != nil && (!reflect.DeepEqual(effects[0].Owe.Failed, *c.failed) || !effects[0].Owe.MovedBack) {
				t.Errorf("the return owed %+v moved back %v, want %+v moved back", effects[0].Owe.Failed,
					effects[0].Owe.MovedBack, *c.failed)
			}
			if c.also != nil {
				c.also(t, effects)
			}
		})
	}
}
