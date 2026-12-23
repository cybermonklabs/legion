//go:build e2e

package dispatch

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
