//go:build e2e

package dispatch

// scripts/e2e/composed-workflows.sh copies this file alone onto the previous producer's archive
// and builds that package's test binary there, so PlanDocument below is the previous release's
// unchanged daemon client. The reader case of composed_workflows_live_test.go runs the binary
// against the current Dispatch, which serves a version holding an issue scalar, and compares what
// this client decoded with the handler's answer. In this checkout it compiles against the current
// client and skips without the driver's variables. It writes nothing to Dispatch.

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestComposedWorkflowsPreviousPlanDocument(t *testing.T) {
	base := os.Getenv("LEGION_E2E_COMPOSED_READ_URL")
	if base == "" {
		t.Skip("the composed-workflows reader case runs this test binary against its current Dispatch")
	}
	version, err := strconv.Atoi(os.Getenv("LEGION_E2E_COMPOSED_READ_VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	client := New(base, dispatchtest.Contract, BearerTransport(os.Getenv("LEGION_E2E_COMPOSED_READ_TOKEN"), nil))
	document, err := client.PlanDocument(t.Context(), os.Getenv("LEGION_E2E_COMPOSED_READ_ARTIFACT"), version)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("LEGION_E2E_COMPOSED_READ_OUT"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}
