package workflow

import (
	"reflect"
	"testing"
)

var (
	mergedGateCheck   = Input{Key: "attestation:a:a:2", Head: "head-a"}
	mergedGateLacking = []Input{mergedGateCheck, {Key: "head:m", Head: "h"}}
	mergedGateHolding = []Input{{Key: "a", Head: "head-a"}, mergedGateCheck, {Key: "head:m", Head: "h"}}
	mergedGateFailed  = FailedInput{Task: "m", Place: 2, Input: "m", Head: "h", Lacking: ownHeadCarried}
)

func mergedGateM(inputs []Input, pull string) Task {
	return Task{ID: "m", At: 2, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "h",
		JoinedHead: "h", JoinedInputs: inputs, PullState: pull, PullHead: "h",
		PullRepo: "o/r", PullNumber: 7,
		Line: []LineStep{ownHeadReadStep[0], {Phase: Testing, Role: Tester, Claim: "test-m", Attests: true, Agent: "tester-m"},
			{Phase: Merging, Role: Merger, Claim: "merger"}},
		ReadCompared: []Input{{Key: "a", Head: "head-a"}, mergedGateCheck}, ReadComparedKnown: true}
}

func mergedGateShut(pull string) State {
	s := mergedGateAt(nil, pull, mergedGatePull(pull))
	s.Tasks = append(s.Tasks, Task{ID: "o", Line: ownHeadReadStep, At: 1, State: TaskRunning})
	return s
}

func mergedGatePull(pull string) PullRequest {
	return PullRequest{State: pull, Head: "h", Repo: "o/r", Number: 7, Task: "m"}
}

func mergedGateAt(inputs []Input, pull string, issuePull PullRequest) State {
	a := ownHeadReadA()
	a.Line = []LineStep{ownHeadReadStep[0], {Phase: Testing, Role: Tester, Claim: "test-a", Attests: true, Agent: "tester-a"}}
	a.At = 2
	return State{Attests: true, Issue: "L-1", Generation: 1, Owner: "arch",
		Tasks:       []Task{a, mergedGateM(inputs, pull)},
		PullRequest: issuePull,
		Rows:        []Row{{Task: "m", Place: 2, Role: Tester, Completed: 1, Commit: "h", Verdict: VerdictPass}},
		Runs: []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true},
			{Task: "m", Place: 2, Role: Tester, Claim: "test-m", Entry: 1, Given: true}},
		Evidence: []Attestation{
			{Task: "a", Attester: "a", Position: 2, Entry: 1, SourceHead: "head-a", ReadHead: "head-a", Verdict: VerdictPass},
			{Task: "m", Attester: "m", Position: 2, Entry: 1, SourceHead: "h", ReadHead: "h", Verdict: VerdictPass},
		},
		// The earlier pass of a has already been told to m's implementer.
		Told: []Told{{Kind: ToldInputHead, Key: "L-1:1:m:a:head-a:passed:head-a"}},
	}
}

func TestMergedGateTable(t *testing.T) {
	t.Parallel()
	merged := mergedGatePull(PullRequestMerged)
	for _, c := range []struct {
		name   string
		start  State
		task   int
		want   Task
		whole  bool
		kinds  []EffectKind
		failed *FailedInput
		also   func(t *testing.T, effects []Effect)
	}{
		{name: "merged_lacking_moves", start: mergedGateAt(mergedGateLacking, PullRequestMerged, merged), task: 1,
			want:  Task{State: TaskVerifying, At: 3},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[1]; e.Merge.Number != 7 || e.Step.Task != "m" || e.Step.Place != 3 {
					t.Errorf("take_merge names #%d, task %s at %d; want #7, m at 3", e.Merge.Number, e.Step.Task, e.Step.Place)
				}
			}},
		{name: "merged_holding_moves", start: mergedGateAt(mergedGateHolding, PullRequestMerged, merged), task: 1,
			want: Task{State: TaskVerifying, At: 3}, kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}},
		{name: "open_lacking_returns", task: 1,
			start: mergedGateAt(mergedGateLacking, PullRequestOpen, mergedGatePull(PullRequestOpen)),
			want:  Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &mergedGateFailed},
		{name: "merged_unread_moves", start: mergedGateAt(nil, PullRequestMerged, merged), task: 1,
			want:  Task{State: TaskVerifying, At: 3},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}},
		{name: "merged_gate_asks_no_read", start: mergedGateShut(PullRequestMerged), task: 1,
			want: mergedGateM(nil, PullRequestMerged), whole: true, kinds: []EffectKind{}},
		{name: "open_gate_asks_read", start: mergedGateShut(PullRequestOpen), task: 1,
			want: mergedGateM(nil, PullRequestOpen), whole: true, kinds: []EffectKind{EffectReadInputs},
			also: func(t *testing.T, effects []Effect) {
				if want := (ReadInputs{Task: "m", Attempt: 0, Position: 2, Entry: 1}); effects[0].Inputs != want {
					t.Errorf("the settle asked the read %+v, want %+v", effects[0].Inputs, want)
				}
			}},
		{name: "unloaded_takes_merge", start: mergedGateAt(mergedGateLacking, PullRequestMerged, PullRequest{}),
			task: 1, want: Task{State: TaskVerifying, At: 3},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[1]; e.Merge != (PullRequestKey{Repo: "o/r", Number: 7}) || e.Step.Task != "m" || e.Step.Place != 3 {
					t.Errorf("take_merge names %v, task %s at %d; want o/r#7, m at 3", e.Merge, e.Step.Task, e.Step.Place)
				}
			}},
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
