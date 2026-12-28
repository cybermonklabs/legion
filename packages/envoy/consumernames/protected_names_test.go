package consumernames

import (
	"slices"
	"testing"
)

func TestDaemonDurablesCarryEachFamilyKeyAndProjectWakeStaysSeparate(t *testing.T) {
	for _, row := range []struct {
		project string
		want    []string
		wake    string
	}{
		{"INFRA", []string{"legion-go-INFRA-dispatch", "legion-go-INFRA-github", "legion-go-INFRA-wake", "legion-go-INFRA-kept", "legion-go-INFRA-ready", "legion-go-infra-answers"}, "legion-go-INFRA-wake-project"},
		{"AB2", []string{"legion-go-AB2-dispatch", "legion-go-AB2-github", "legion-go-AB2-wake", "legion-go-AB2-kept", "legion-go-AB2-ready", "legion-go-ab2-answers"}, "legion-go-AB2-wake-project"},
		{"example-project", []string{"legion-go-example-project-dispatch", "legion-go-example-project-github", "legion-go-example-project-wake", "legion-go-example-project-kept", "legion-go-example-project-ready", "legion-go-exampleproject-answers"}, "legion-go-example-project-wake-project"},
		{"---", []string{"legion-go-----dispatch", "legion-go-----github", "legion-go-----wake", "legion-go-----kept", "legion-go-----ready"}, "legion-go-----wake-project"},
	} {
		t.Run(row.project, func(t *testing.T) {
			names := DaemonDurables(row.project)
			if !slices.Equal(row.want, names) {
				t.Fatalf("DaemonDurables(%q) = %v, want %v", row.project, names, row.want)
			}
			if got := ProjectWakeDurable(row.project); got != row.wake {
				t.Errorf("ProjectWakeDurable(%q) = %s, want %s", row.project, got, row.wake)
			}
			for _, name := range names {
				if _, err := FamilyNaming("daemon/"+row.project, name); err != nil {
					t.Errorf("daemon family refuses its declared name %s: %v", name, err)
				}
			}
			if _, err := FamilyNaming("daemon/"+row.project, row.wake); err == nil {
				t.Errorf("daemon family accepts the separately protected project-wake name %s", row.wake)
			}
			names[0] = "changed"
			if !slices.Equal(row.want, DaemonDurables(row.project)) {
				t.Error("editing a returned list changed the daemon family's names")
			}
		})
	}
}
