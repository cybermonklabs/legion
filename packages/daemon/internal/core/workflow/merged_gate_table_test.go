package workflow

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

var (
	mergedGateLacking = []Input{{Key: "head:m", Head: "h"}}
	mergedGateHolding = []Input{{Key: "a", Head: "head-a"}, {Key: "head:m", Head: "h"}}
	mergedGateFailed  = FailedInput{Task: "m", Place: 1, Input: "m", Head: "h", Lacking: ownHeadCarried}
)

func mergedGateM(inputs []Input, pull string) Task {
	return Task{ID: "m", At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "h",
		JoinedHead: "h", JoinedInputs: inputs, PullState: pull, PullHead: "h",
		PullRepo: "o/r", PullNumber: 7, Line: ownHeadMergeLine(), ReadCompared: ownHeadCarried, ReadComparedKnown: true}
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
	return State{Attests: true, Issue: "L-1", Generation: 1, Owner: "arch",
		Tasks:       []Task{ownHeadReadA(), mergedGateM(inputs, pull)},
		PullRequest: issuePull,
		Rows:        []Row{{Task: "m", Place: 1, Role: Implementer, Completed: 1, Commit: "h"}},
		Runs:        []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}},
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
			want:  Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[1]; e.Merge.Number != 7 || e.Step.Task != "m" || e.Step.Place != 2 {
					t.Errorf("take_merge names #%d, task %s at %d; want #7, m at 2", e.Merge.Number, e.Step.Task, e.Step.Place)
				}
			}},
		{name: "merged_holding_moves", start: mergedGateAt(mergedGateHolding, PullRequestMerged, merged), task: 1,
			want: Task{State: TaskVerifying, At: 2}, kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}},
		{name: "open_lacking_returns", task: 1,
			start: mergedGateAt(mergedGateLacking, PullRequestOpen, mergedGatePull(PullRequestOpen)),
			want:  Task{State: TaskRunning, At: 1, Pass: 1}, kinds: []EffectKind{EffectOweTask, EffectOpen},
			failed: &mergedGateFailed},
		{name: "merged_unread_moves", start: mergedGateAt(nil, PullRequestMerged, merged), task: 1,
			want:  Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}},
		{name: "merged_with_open_sibling_asks_no_read", start: mergedGateShut(PullRequestMerged), task: 1,
			want: Task{State: TaskDone, At: 2}, kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}},
		{name: "open_gate_asks_read", start: mergedGateShut(PullRequestOpen), task: 1,
			want: mergedGateM(nil, PullRequestOpen), whole: true, kinds: []EffectKind{EffectReadInputs},
			also: func(t *testing.T, effects []Effect) {
				if want := (ReadInputs{Task: "m", Attempt: 0, Position: 1, Entry: 1}); effects[0].Inputs != want {
					t.Errorf("the settle asked the read %+v, want %+v", effects[0].Inputs, want)
				}
			}},
		{name: "unloaded_takes_merge", start: mergedGateAt(mergedGateLacking, PullRequestMerged, PullRequest{}),
			task: 1, want: Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[1]; e.Merge != (PullRequestKey{Repo: "o/r", Number: 7}) || e.Step.Task != "m" || e.Step.Place != 2 {
					t.Errorf("take_merge names %v, task %s at %d; want o/r#7, m at 2", e.Merge, e.Step.Task, e.Step.Place)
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

func TestSeparateMergeGateUsesComparedInputSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		hasBranch     bool
		hasReviewHead bool
		wantAt        int64
		wantRole      string
	}{
		{name: "protected_delivery", wantAt: 3, wantRole: Merger},
		{name: "protected_delivery_and_unmerged_input", hasBranch: true, hasReviewHead: true, wantAt: 3, wantRole: Merger},
		{name: "unmerged_input_missing_its_review_head", hasBranch: true, wantAt: 1, wantRole: Implementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			steps := []LineStep{
				{Phase: Implementing, Role: Implementer, Claim: "impl-b", Implements: true},
				{Phase: Reviewing, Role: Reviewer, Claim: "review-b", Attests: true},
			}
			mergeLine := append(slices.Clone(steps), LineStep{Phase: Merging, Role: Merger, Claim: "merger"})
			storedSteps := []record.PlanStep{
				{Position: 1, Role: Implementer, Type: "implementation"},
				{Position: 2, Role: Reviewer, Type: "review"},
			}
			stored := record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{
				{Task: "a", Merges: true, State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceMerge},
					PassedHead: "a-head", JoinedHead: "a-join"},
				{Task: "b", Merges: true, Needs: []string{"a"}},
			}, Steps: map[string][]record.PlanStep{"a": storedSteps, "b": storedSteps}}
			recorded := []record.Attestation{
				{Task: "a", Attester: "a", Position: 2, SourceHead: "a-head", ReadHead: "a-review", Verdict: VerdictPass},
				{Task: "b", Attester: "b", Position: 2, SourceHead: "b-head", ReadHead: "b-head", Verdict: VerdictPass},
			}
			s := State{Attests: true, Issue: "L-1", Generation: 1, Tasks: []Task{
				{ID: "a", State: TaskDone, At: 3, Line: mergeLine, PassedHead: "a-head", JoinedHead: "a-join", PullState: PullRequestMerged},
				{ID: "b", State: TaskRunning, At: 2, Line: mergeLine, Needs: []string{"a"}, Wait: WaitAttestation,
					PassedHead: "b-head", JoinedHead: "b-head", PullHead: "b-head", PullState: PullRequestOpen},
			}, Runs: []Run{{Task: "b", Place: 2, Role: Reviewer, Claim: "review-b", Entry: 1, Given: true}},
				Rows: []Row{{Task: "b", Place: 2, Role: Reviewer, Claim: "review-b", Completed: 100,
					Decision: ReviewDecision{State: DecisionApproved, Head: "b-head"}}}}
			if tc.hasBranch {
				stored.Tasks[1].Needs = append(stored.Tasks[1].Needs, "c")
				stored.Tasks = append(stored.Tasks, record.PlanTask{Task: "c", DoesNotMerge: true, State: record.TaskDone,
					PassedHead: "c-head", JoinedHead: "c-join"})
				stored.Steps["c"] = storedSteps
				recorded = append(recorded, record.Attestation{Task: "c", Attester: "c", Position: 2,
					SourceHead: "c-head", ReadHead: "c-review", Verdict: VerdictPass})
				s.Tasks[1].Needs = append(s.Tasks[1].Needs, "c")
				s.Tasks = append(s.Tasks, Task{ID: "c", State: TaskDone, At: 2, Line: steps,
					PassedHead: "c-head", JoinedHead: "c-join", PullState: PullRequestOpen})
			}
			for _, a := range recorded {
				s.Evidence = append(s.Evidence, Attestation{Task: a.Task, Attester: a.Attester, Position: int64(a.Position),
					SourceHead: a.SourceHead, ReadHead: a.ReadHead, Verdict: a.Verdict})
			}
			compared, ready := stored.ReadInputs("b", recorded)
			if !ready {
				t.Fatal("the read is not ready after the required delivery")
			}
			found := map[string]string{record.HeadReadKey("b"): "b-head"}
			for key, head := range compared {
				if head == "c-head" || head == "c-join" || head == "c-review" && tc.hasReviewHead {
					found[key] = head
				}
			}
			answered := record.ReadAnswered(found, "b", compared)
			read, known := record.ReadCompared(answered, "b")
			toInputs := func(heads map[string]string) []Input {
				var inputs []Input
				for _, key := range slices.Sorted(maps.Keys(heads)) {
					inputs = append(inputs, Input{Key: key, Head: heads[key]})
				}
				return inputs
			}
			s.Tasks[1].JoinedInputs = toInputs(answered)
			s.Tasks[1].ReadCompared, s.Tasks[1].ReadComparedKnown = toInputs(read), known
			next, effects := Step(s, NewSettle(200))
			b := taskIn(t, next, "b")
			if b.At != tc.wantAt || b.Wait != "" || !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Task == "b" && e.Owe.Role == tc.wantRole
			}) {
				t.Fatalf("b at %d waiting %q after comparing %v and finding %v; want its %s owed at %d, effects %v",
					b.At, b.Wait, compared, found, tc.wantRole, tc.wantAt, effectKindsOf(effects))
			}
		})
	}
}
