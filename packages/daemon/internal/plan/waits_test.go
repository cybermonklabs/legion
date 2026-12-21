package plan

import (
	"strings"
	"testing"
)

func TestAPlanWhoseWaitsFormACycleIsRefused(t *testing.T) {
	t.Parallel()
	merging := func(id string, needs ...string) Block {
		b := taskNeeding(id, needs...)
		b.Attributes["merges"] = "true"
		b.Attributes["steps"] = "implementer reviewer acceptance:owner"
		return b
	}
	tester := func(id string, needs ...string) Block {
		b := taskNeeding(id, needs...)
		b.Attributes["steps"] = "tester acceptance:owner"
		return b
	}
	const waits = "the waits of the plan form a cycle"
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   [][]string
	}{
		{
			name:   "the attester needs a waiter on the merge",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "a", "b")},
			want:   [][]string{{"step 1 of task t attests task a", "task b", "waits for the merge"}, {waits, "task a", "task b", "task t"}},
		},
		{
			name:   "the attester needs a waiter through another task",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), taskNeeding("c", "b"), tester("t", "a", "c")},
			want:   [][]string{{"step 1 of task t attests task a", "task c, which needs task b"}, {waits, "task a", "task b", "task c", "task t"}},
		},
		{
			name:   "a merge inherits a wait for an attestation of its input",
			blocks: []Block{taskNeeding("a"), merging("j", "a"), taskNeeding("b", "j"), tester("x", "a", "b")},
			want:   [][]string{{waits, "task j", "task b", "the report of step 1 of task x"}},
		},
		{
			name:   "the attested task does not merge by itself",
			blocks: []Block{taskNeeding("a"), taskNeeding("b", "a"), tester("t", "a", "b")},
		},
		{
			name: "each attester waits for the merge held by the other",
			blocks: []Block{merging("a"), merging("b"), taskNeeding("ua", "a"), taskNeeding("ub", "b"),
				tester("ta", "a", "ub"), tester("tb", "b", "ua")},
			want: [][]string{{waits, "task a", "task b", "task ta", "task tb"}},
		},
		{
			name: "only one attester waits for a merge",
			blocks: []Block{merging("a"), merging("b"), taskNeeding("ua", "a"), taskNeeding("ub", "b"),
				tester("ta", "a", "ub"), tester("tb", "b")},
		},
		{
			name:   "the attester does not need the waiter on the merge",
			blocks: []Block{merging("a"), taskNeeding("b", "a"), tester("t", "a")},
		},
		{
			name:   "the inherited attestation does not wait for the merge",
			blocks: []Block{taskNeeding("a"), merging("j", "a"), taskNeeding("b", "j"), tester("x", "b")},
		},
		{
			name:   "another attester co-reads b without holding the merge of a",
			blocks: []Block{merging("a"), taskNeeding("b"), taskNeeding("c", "a"), tester("t", "a", "b"), tester("u", "b", "c")},
		},
		{
			name:   "an ordinary needs cycle keeps its own reason",
			blocks: []Block{taskNeeding("a", "b"), taskNeeding("b", "a")},
			want:   [][]string{{"task a needs itself", "a needs b", "b needs a"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Validate(planOf(t, 1, tc.blocks...), builtin)
			if len(got) != len(tc.want) {
				t.Fatalf("Validate = %+v; want %d wait or need reasons: %v", got, len(tc.want), tc.want)
			}
			for i, words := range tc.want {
				for _, word := range words {
					if !strings.Contains(got[i].Reason, word) {
						t.Errorf("reason %d = %q; want it to name %q", i+1, got[i].Reason, word)
					}
				}
			}
		})
	}
}
