package consumernames

import (
	"slices"
	"testing"
)

func TestProtectedDaemonNamesPreserveEveryCurrentFamilyKey(t *testing.T) {
	want := []string{"legion-go-INFRA-dispatch", "legion-go-INFRA-github", "legion-go-INFRA-wake", "legion-go-INFRA-kept", "legion-go-INFRA-ready", "legion-go-infra-answers"}
	got := DaemonDurables("INFRA")
	if !slices.Equal(want, got) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	for _, name := range got {
		if _, err := FamilyNaming("daemon/INFRA", name); err != nil {
			t.Fatal(err)
		}
	}
	if name := ProjectWakeDurable("INFRA"); name != "legion-go-INFRA-wake-project" {
		t.Fatal(name)
	}
	if _, err := FamilyNaming("daemon/INFRA", ProjectWakeDurable("INFRA")); err == nil {
		t.Fatal("project wake changed the selection store's accepted keys")
	}
}
