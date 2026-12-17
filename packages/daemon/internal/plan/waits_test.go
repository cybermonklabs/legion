package plan

import (
	"reflect"
	"testing"
)

// R14 refuses a plan whose waits form a cycle (the Design's part "Waits in a circle"), and names
// one case of it: a step that attests a task that merges by itself, whose task needs, directly or
// through other tasks, a task that starts only once that merge is on main. Each refused shape is
// beside the nearest plan R14 takes, which differs from it by one need or one merges.
//
// Its controls: Validate without waitReasons, under which each refused row is taken; and
// waitReasons with the start of a task that attests a merging input waiting for that merge too
// (startDeps), under which the nearest plan of the first shape, where t attests a, is refused.
func TestAPlanWhoseWaitsFormACycleIsRefused(t *testing.T) {
	t.Parallel()
	merges := func(b Block) Block {
		b.Attributes["merges"] = "true"
		return b
	}
	tester := func(id string, needs ...string) Block {
		b := taskNeeding(id, needs...)
		b.Attributes["steps"] = "tester"
		return b
	}
	a, aMerges := taskNeeding("a"), merges(taskNeeding("a"))
	bNeedsA, cNeedsB := taskNeeding("b", needWord("a")), taskNeeding("c", needWord("b"))
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{name: "a step attests a task that merges by itself, and its task needs a task that waits for that merge",
			blocks: []Block{aMerges, bNeedsA, tester("t", needWord("a"), needWord("b"))},
			want: []Refusal{{Task: "t", Reason: "step 1 of task t attests task a, which merges by itself, and task t needs task b, " +
				"which starts only once the merge of a is on main: that merge waits for step 1 of task t, and that step waits for the merge."}}},
		{name: "the same need through another task",
			blocks: []Block{aMerges, bNeedsA, cNeedsB, tester("t", needWord("a"), needWord("c"))},
			want: []Refusal{{Task: "t", Reason: "step 1 of task t attests task a, which merges by itself, and task t needs task c, which needs task b, " +
				"which starts only once the merge of a is on main: that merge waits for step 1 of task t, and that step waits for the merge."}}},
		{name: "nearest taken: the attested task does not merge by itself",
			blocks: []Block{a, bNeedsA, tester("t", needWord("a"), needWord("b"))}},
		{name: "nearest taken: the task that waits for the merge is no need of the attester's task",
			blocks: []Block{aMerges, bNeedsA, tester("t", needWord("a"))}},
		{name: "a cycle through the attestation of a task that a merging task builds on",
			blocks: []Block{a, merges(taskNeeding("j", needWord("a"))), taskNeeding("t", needWord("j")), tester("x", needWord("a"), needWord("t"))},
			want: []Refusal{{Task: "j", Reason: "the waits of the plan form a cycle, so none of them ends: the finish of task j waits for the report of step 1 of task x, " +
				"which waits for the start of task x, which waits for the pass of the last step of task t, which waits for the report of step 2 of task t, " +
				"which waits for the report of step 1 of task t, which waits for the start of task t, which waits for the merge of task j, " +
				"which waits for the finish of task j."}}},
		{name: "nearest taken: the attester does not attest the task that the merging task builds on",
			blocks: []Block{a, merges(taskNeeding("j", needWord("a"))), taskNeeding("t", needWord("j")), tester("x", needWord("t"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Refusals(planOf(t, 1, tc.blocks...), builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Refusals =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}
