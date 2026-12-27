package plan

import "testing"

func TestAPlanTakesIndependentMergesAndADependentTask(t *testing.T) {
	t.Parallel()
	first := taskNeeding("first")
	first.Attributes["merges"] = "true"
	second := taskNeeding("second")
	follow := taskNeeding("follow", "first")
	follow.Attributes["merges"] = "false"
	p := planOf(t, 1, first, second, follow)
	if got := Supported(p, Deployment{Roles: BuiltinRoles()}); len(got) != 0 {
		t.Fatalf("valid independent merges were refused: %v", got)
	}
}

func TestAnExplicitNonMergingTaskDoesNotGetADefaultMerge(t *testing.T) {
	t.Parallel()
	first := taskNeeding("first")
	first.Attributes["merges"] = "true"
	second := taskNeeding("second")
	follow := taskNeeding("follow", "first")
	follow.Attributes["merges"] = "false"
	p := planOf(t, 1, first, second, follow)
	got := Merging(p.Tasks, everyTaskProduces)
	if len(got) != 2 || got[0] != "first" || got[1] != "second" {
		t.Fatalf("the plan's separate merges = %v; want first and second", got)
	}
}
