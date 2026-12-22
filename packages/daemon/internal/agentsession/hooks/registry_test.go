package hooks_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
)

func TestToolInputCoversSchemas(t *testing.T) {
	t.Parallel()
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	specs := registry.Specs(registry.Allowed(nil))
	schemas := make(map[string]json.RawMessage, len(specs))
	for _, spec := range specs {
		schemas[spec.Name] = spec.Schema
	}
	hooks.CheckToolInputCoversSchemas(t, schemas)
}
