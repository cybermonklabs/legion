//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func IssueTreeNeedsSchema(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	var shipped pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &shipped); err != nil {
		t.Fatal(err)
	}
	creates := 0
	for _, typ := range shipped.Types {
		if needs, declared := typ.Attributes.Lookup("needs"); typ.Name == "plan_task" && declared {
			creates = needs.IssueTreeCreatableSince
		}
	}
	if creates <= pmdoc.BuiltSchemaVersion() {
		t.Fatalf("plan_task.needs creates issue-tree needs from %d, want a version above this build's %d", creates, pmdoc.BuiltSchemaVersion())
	}
	var creating pmdoc.BlockSchema
	if err := json.Unmarshal(ManifestAsOf(t, creates), &creating); err != nil {
		t.Fatal(err)
	}
	return creating
}
