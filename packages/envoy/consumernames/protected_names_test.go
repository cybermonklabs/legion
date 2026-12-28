package consumernames

import (
	"slices"
	"testing"
)

func TestDaemonDurablesCarryEachFamilyKey(t *testing.T) {
	kinds := []string{"private-dispatch", "private-project", "private-wake", "wake-project", "project-access", "dispatch", "github", "wake", "ready", "project"}
	for _, row := range []struct {
		project string
		handoff []string
	}{
<<<<<<< 12de77c8958298e3fb36b9cab3d87f1ecd582090
		{"INFRA", []string{"legion-go-infra-answers"}},
		{"AB2", []string{"legion-go-ab2-answers"}},
		{"example-project", []string{"legion-go-exampleproject-answers"}},
		{"---", nil},
=======
		{"INFRA", []string{"legion-go-INFRA-dispatch", "legion-go-INFRA-github", "legion-go-INFRA-wake", "legion-go-INFRA-kept", "legion-go-INFRA-ready", "legion-go-infra-answers"}, "legion-go-INFRA-wake-project"},
		{"AB2", []string{"legion-go-AB2-dispatch", "legion-go-AB2-github", "legion-go-AB2-wake", "legion-go-AB2-kept", "legion-go-AB2-ready", "legion-go-ab2-answers"}, "legion-go-AB2-wake-project"},
		{"example-project", []string{"legion-go-example-project-dispatch", "legion-go-example-project-github", "legion-go-example-project-wake", "legion-go-example-project-kept", "legion-go-example-project-ready", "legion-go-exampleproject-answers"}, "legion-go-example-project-wake-project"},
		{"---", []string{"legion-go-----dispatch", "legion-go-----github", "legion-go-----wake", "legion-go-----kept", "legion-go-----ready"}, "legion-go-----wake-project"},
>>>>>>> refs/up/9239now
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
