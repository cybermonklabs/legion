package consumernames

import (
	"slices"
	"testing"
)

func TestDaemonDurablesCarryEachFamilyKey(t *testing.T) {
	kinds := []string{"private-dispatch", "private-project", "private-wake", "wake-project", "wake-project%2", "project-access", "dispatch", "github", "wake", "kept", "ready", "project", "repository-cache"}
	for _, row := range []struct {
		project string
		handoff []string
	}{
		{"INFRA", []string{"legion-go-infra-answers"}},
		{"AB2", []string{"legion-go-ab2-answers"}},
		{"example-project", []string{"legion-go-exampleproject-answers"}},
		{"---", nil},
	} {
		t.Run(row.project, func(t *testing.T) {
			var want []string
			for _, kind := range kinds {
				want = append(want, "legion-go-"+row.project+"-"+kind)
			}
			want = append(want, row.handoff...)
			names := DaemonDurables(row.project)
			if !slices.Equal(want, names) {
				t.Fatalf("DaemonDurables(%q) = %v, want %v", row.project, names, want)
			}
			for _, name := range names {
				if _, err := FamilyNaming("daemon/"+row.project, name); err != nil {
					t.Errorf("daemon family refuses its declared name %s: %v", name, err)
				}
			}
			names[0] = "changed"
			if !slices.Equal(want, DaemonDurables(row.project)) {
				t.Error("editing a returned list changed the daemon family's names")
			}
		})
	}
}
