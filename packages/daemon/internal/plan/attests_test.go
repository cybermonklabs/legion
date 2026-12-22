package plan

import (
	"slices"
	"strings"
	"testing"
)

// FromBlocks reads each attests word as it reads a needs word, and Validate refuses each entry
// that names no task of the plan, names work in another issue, or names a task its task does not
// need (the task itself included), naming the task and the word or task: an attester reads the
// work its needs supply, and a dropped entry would take away an attester the architect named
// (R14, R24). Needs are left as the block writes them.
func TestFromBlocksReadsAttestsAsNeedsAndValidateRefusesWhatItCannotRun(t *testing.T) {
	block := func(id string, attributes map[string]string) Block {
		return Block{ID: id, Type: TaskBlockType, Attributes: attributes, Text: "Do " + id + "."}
	}
	p := planOf(t, 1,
		block("a", map[string]string{"steps": "implementer reviewer"}),
		block("b", map[string]string{"steps": "implementer reviewer"}),
		block("c", map[string]string{"steps": "tester", "needs": "a",
			"attests": "b gone c a dispatch://ACME-9/artifact/plan-md#b-a"}))
	c := p.Tasks[2]
	if !slices.Equal(c.Attests, []string{"b", "c", "a"}) || !slices.Equal(c.Needs, []string{"a"}) {
		t.Errorf("c attests %q and needs %q, want [b c a] and [a]", c.Attests, c.Needs)
	}
	if !slices.Equal(c.AttestsUnresolved, []string{"gone"}) || !slices.Equal(c.AttestsOutsideIssue, []string{"dispatch://ACME-9/artifact/plan-md#b-a"}) ||
		!slices.Equal(c.AttestsNotNeeded, []string{"b", "c"}) {
		t.Errorf("c's refused attests = %q, %q and %q, want [gone], the reference into ACME-9, and [b c]",
			c.AttestsUnresolved, c.AttestsOutsideIssue, c.AttestsNotNeeded)
	}
	want := map[string]bool{
		"task c attests gone, which names no task of this plan.": false,
		"which names another issue":                              false,
		"task c attests b, which task c does not need":           false,
		"task c attests c, which task c does not need":           false,
	}
	for _, refusal := range Validate(p, Deployment{}) {
		for words := range want {
			if refusal.Task == "c" && strings.Contains(refusal.Reason, words) && strings.HasPrefix(refusal.Reason, "task c attests ") {
				want[words] = true
			}
		}
	}
	for words, found := range want {
		if !found {
			t.Errorf("Validate gave c no reason holding %q", words)
		}
	}
	ok := planOf(t, 1,
		block("a", map[string]string{"steps": "implementer reviewer"}),
		block("c", map[string]string{"steps": "tester", "needs": "a", "attests": "a a"}))
	for _, refusal := range Validate(ok, Deployment{}) {
		if strings.Contains(refusal.Reason, "attests") {
			t.Errorf("a task that attests a task it needs, named twice, was refused: %+v", refusal)
		}
	}
}

// An attests word that names no task is a kind of its own, apart from such needs words: a plan
// with more unresolved needs than a refusal names still names its unresolved attests word, rather
// than counting it among the needs.
func TestAnUnresolvedAttestsWordIsNamedApartFromUnresolvedNeeds(t *testing.T) {
	needs := make([]string, MostReasons+1)
	for i := range needs {
		needs[i] = "gone" + strings.Repeat("x", i)
	}
	p := planOf(t, 1,
		Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer reviewer"}, Text: "Do a."},
		Block{ID: "c", Type: TaskBlockType, Attributes: map[string]string{"steps": "tester", "needs": "a " + strings.Join(needs, " "),
			"attests": "lost"}, Text: "Do c."})
	named := false
	for _, refusal := range Validate(p, Deployment{}) {
		named = named || refusal.Reason == "task c attests lost, which names no task of this plan."
	}
	if !named {
		t.Errorf("Validate did not name c's unresolved attests word apart from its %d unresolved needs: %+v", len(needs), Validate(p, Deployment{}))
	}
}
