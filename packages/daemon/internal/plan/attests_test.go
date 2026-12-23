package plan

import (
	"slices"
	"testing"
)

func TestFromBlocksIgnoresUnusableAttestsEntries(t *testing.T) {
	block := func(id string, attributes map[string]string) Block {
		return Block{ID: id, Type: TaskBlockType, Attributes: attributes, Text: "Do " + id + "."}
	}
	p := planOf(t, 1,
		block("a", map[string]string{"steps": "implementer reviewer"}),
		block("b", map[string]string{"steps": "implementer reviewer"}),
		block("c", map[string]string{"steps": "tester", "needs": "a",
			"attests": "b gone c a a dispatch://ACME-9/artifact/plan-md#b-a"}))
	c := p.Tasks[2]
	if !slices.Equal(c.Attests, []string{"a"}) || !slices.Equal(c.Needs, []string{"a"}) {
		t.Errorf("c attests %q and needs %q, want [a] and [a]", c.Attests, c.Needs)
	}
	if got := Validate(p, builtin); len(got) != 0 {
		t.Errorf("the plan with unusable attests entries was refused: %+v", got)
	}
}
