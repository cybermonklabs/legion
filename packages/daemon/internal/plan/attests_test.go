package plan

import (
	"slices"
	"strings"
	"testing"
)

// FromBlocks reads each attests word as it reads a needs word: an id of a task of the plan is
// kept, and added to the task's needs where the block does not need it, so the attester waits for
// that work and joins it; a word naming the task itself is dropped; a word that names no task of
// the plan, and a reference into another issue, are kept apart, and Validate refuses each, naming
// the task and the word (R14, R24).
func TestFromBlocksReadsAttestsAsNeedsAndValidateRefusesWhatNamesNoTask(t *testing.T) {
	block := func(id string, attributes map[string]string) Block {
		return Block{ID: id, Type: TaskBlockType, Attributes: attributes, Text: "Do " + id + "."}
	}
	p := planOf(t, 1,
		block("a", map[string]string{"steps": "implementer reviewer"}),
		block("b", map[string]string{"steps": "implementer reviewer"}),
		block("c", map[string]string{"steps": "tester", "needs": "a",
			"attests": "b gone c a dispatch://ACME-9/artifact/plan-md#b-a"}))
	c := p.Tasks[2]
	if !slices.Equal(c.Attests, []string{"b", "a"}) {
		t.Errorf("c attests %q, want [b a]: its own id is dropped and each word that names no task kept apart", c.Attests)
	}
	if !slices.Equal(c.Needs, []string{"a", "b"}) {
		t.Errorf("c needs %q, want [a b]: b, which c attests and does not need, is added", c.Needs)
	}
	if !slices.Equal(c.AttestsUnresolved, []string{"gone"}) || !slices.Equal(c.AttestsOutsideIssue, []string{"dispatch://ACME-9/artifact/plan-md#b-a"}) {
		t.Errorf("c's unread attests words = %q and %q, want [gone] and the reference into ACME-9", c.AttestsUnresolved, c.AttestsOutsideIssue)
	}
	var unresolved, outside bool
	for _, refusal := range Validate(p, Deployment{}) {
		unresolved = unresolved || refusal.Task == "c" && strings.HasPrefix(refusal.Reason, "task c attests gone, which names no task of this plan")
		outside = outside || refusal.Task == "c" && strings.HasPrefix(refusal.Reason, "task c attests ") && strings.Contains(refusal.Reason, "which names another issue")
	}
	if !unresolved || !outside {
		t.Errorf("Validate refused c's attests words: names no task %t, another issue %t; want both", unresolved, outside)
	}
}
