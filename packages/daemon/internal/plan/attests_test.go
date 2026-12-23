package plan

import (
	"slices"
	"testing"
)

func attestsBlock(id string, attributes map[string]string) Block {
	return Block{ID: id, Type: TaskBlockType, Attributes: attributes, Text: "Do " + id + "."}
}

// An attests word that names a task c does not need, c itself, or another issue selects nothing,
// and the plan is taken.
func TestFromBlocksIgnoresUnusableAttestsEntries(t *testing.T) {
	p := planOf(t, 1,
		attestsBlock("a", map[string]string{"steps": "implementer reviewer"}),
		attestsBlock("b", map[string]string{"steps": "implementer reviewer"}),
		attestsBlock("c", map[string]string{"steps": "tester", "needs": "a",
			"attests": "b c a a dispatch://ACME-9/artifact/plan-md#b-a"}))
	c := p.Tasks[2]
	if !slices.Equal(c.Attests, []string{"a"}) || !slices.Equal(c.Needs, []string{"a"}) || len(c.AttestsUnresolved) != 0 {
		t.Errorf("c attests %q, needs %q and leaves %q, want [a], [a] and none", c.Attests, c.Needs, c.AttestsUnresolved)
	}
	if got := Validate(p, builtin); len(got) != 0 {
		t.Errorf("the plan with unusable attests entries was refused: %+v", got)
	}
}

// An attests word that names no task of the plan is refused, naming c and the word, once however
// often c writes it; the needed task c also lists stays selected.
func TestValidateRefusesAnAttestsWordThatNamesNoTask(t *testing.T) {
	p := planOf(t, 1,
		attestsBlock("a", map[string]string{"steps": "implementer reviewer"}),
		attestsBlock("c", map[string]string{"steps": "tester", "needs": "a", "attests": "gone a gone"}))
	c := p.Tasks[1]
	if !slices.Equal(c.Attests, []string{"a"}) || !slices.Equal(c.AttestsUnresolved, []string{"gone"}) {
		t.Fatalf("c attests %q and leaves %q, want [a] and [gone]", c.Attests, c.AttestsUnresolved)
	}
	want := []Refusal{{Task: "c", Reason: "task c attests gone, which names no task of this plan."}}
	if got := Validate(p, builtin); !slices.Equal(got, want) {
		t.Errorf("Validate = %+v, want %+v", got, want)
	}
}
