//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func InstallAtDirectCommit(t *testing.T, schemas ...pmdoc.BlockSchema) *int {
	t.Helper()
	checks := 0
	docs.OnTransactionSchemaCheckForTest(func() {
		if checks < len(schemas) {
			if err := pmdoc.Install(schemas[checks]); err != nil {
				t.Errorf("install schema at the transaction commit: %v", err)
			}
		}
		checks++
	})
	testcleanup.Add(t, func() { docs.OnTransactionSchemaCheckForTest(nil) })
	return &checks
}

func UseServedBlockSchema(t *testing.T) {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	pmdoctest.UseBlockSchema(t, schema)
}

func SchemaWithAttribute(t *testing.T, typ, name string, change func(*pmdoc.BlockAttribute)) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	for i := range schema.Types {
		if schema.Types[i].Name != typ {
			continue
		}
		for j := range schema.Types[i].Attributes {
			if attribute := &schema.Types[i].Attributes[j]; attribute.Name == name {
				change(attribute)
				return schema
			}
		}
	}
	t.Fatalf("the served schema declares no %s attribute of %s", name, typ)
	return schema
}

func HideFromMarkdown(attribute *pmdoc.BlockAttribute) { attribute.Markdown = new(false) }
