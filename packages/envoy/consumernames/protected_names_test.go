package consumernames

import (
	"slices"
	"strings"
	"testing"
)

func TestDaemonDurablesCarryProjectWakeAndNormalizedHandoff(t *testing.T) {
	for _, row := range []struct {
		project string
		wake    string
		handoff string
	}{
		{"INFRA", "legion-go-INFRA-wake-project", "legion-go-infra-answers"},
		{"AB2", "legion-go-AB2-wake-project", "legion-go-ab2-answers"},
		{"example-project", "legion-go-example-project-wake-project", "legion-go-exampleproject-answers"},
		{"---", "legion-go-----wake-project", ""},
	} {
		t.Run(row.project, func(t *testing.T) {
			names := DaemonDurables(row.project)
			if !slices.Contains(names, row.wake) {
				t.Errorf("DaemonDurables(%q) omits the project wake %s", row.project, row.wake)
			}
			handoff := slices.IndexFunc(names, func(name string) bool {
				return strings.HasSuffix(name, "-answers")
			})
			if row.handoff == "" {
				if handoff != -1 {
					t.Errorf("DaemonDurables(%q) has a handoff without a project token: %s", row.project, names[handoff])
				}
			} else if handoff == -1 || names[handoff] != row.handoff {
				t.Errorf("DaemonDurables(%q) omits normalized handoff %s", row.project, row.handoff)
			}
			for _, name := range names {
				if _, err := FamilyNaming("daemon/"+row.project, name); err != nil {
					t.Errorf("daemon family refuses its declared name %s: %v", name, err)
				}
			}
			original := slices.Clone(names)
			names[0] = "changed"
			if !slices.Equal(original, DaemonDurables(row.project)) {
				t.Error("editing a returned list changed the daemon family's names")
			}
		})
	}
}
