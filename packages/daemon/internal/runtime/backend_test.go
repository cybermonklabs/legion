package runtime

import (
	"strings"
	"testing"
)

func TestEveryNamedBackendResolvesAndAnUnknownOneIsRefused(t *testing.T) {
	for _, name := range BackendNames() {
		info, err := LookupBackend(Backend(name))
		if err != nil || info.Name == "" {
			t.Errorf("LookupBackend(%q) = %+v, %v; want the backend the name stands for", name, info, err)
		}
	}
	if info, err := LookupBackend(""); err != nil || info.Name != Backends[BackendOmp].Name {
		t.Errorf("LookupBackend(\"\") = %+v, %v; want %+v, the default", info, err, Backends[BackendOmp])
	}
	want := `backend "harness" is not one of ` + strings.Join(BackendNames(), ", ")
	if _, err := LookupBackend("harness"); err == nil || err.Error() != want {
		t.Errorf("LookupBackend(harness) = %v, want %q", err, want)
	}
}
