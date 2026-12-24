package cmdtest

import (
	"strings"
	"testing"
)

func TestPrebuiltCommandDoesNotLogEnvironmentValues(t *testing.T) {
	// Not parallel: it uses t.Setenv to change process-wide build settings.
	t.Setenv("ENVOY_TEST_BINARIES", `{"command":"example","binaries":[]}`)
	const value = "private-test-environment-value"
	_, configured, err := prebuiltCommand(Command{Name: "example", Env: []string{"TOKEN=" + value}})
	if !configured || err == nil {
		t.Fatalf("configured %t, error %v; want refusal", configured, err)
	}
	if strings.Contains(err.Error(), value) {
		t.Fatal("the refusal exposes an environment value")
	}
}
