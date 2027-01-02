package access

import (
	"strings"
	"testing"
)

func TestTheMemberRefusalTellsNothingOfHiddenProjects(t *testing.T) {
	t.Parallel()
	const hidden = "one or more projects you do not see"
	sees := func(project string) bool { return project == "OPEN" }
	message := func(projects ...string) string { return (&MemberOwns{Projects: projects}).Message(sees) }
	one, two, beside := message("HIDDEN"), message("HIDDEN", "SECRET"), message("HIDDEN", "OPEN")
	if one != two || !strings.Contains(one, hidden) {
		t.Errorf("the refusal tells one hidden project from two:\n%s\n%s", one, two)
	}
	if !strings.Contains(beside, hidden) || !strings.Contains(beside, "OPEN") || strings.Contains(beside, "HIDDEN") {
		t.Errorf("the refusal must name the project that its reader sees and say of the other only that there is one: %s", beside)
	}
	if visible := message("OPEN"); strings.Contains(visible, hidden) {
		t.Errorf("the refusal speaks of hidden projects where there are none: %s", visible)
	}
}
