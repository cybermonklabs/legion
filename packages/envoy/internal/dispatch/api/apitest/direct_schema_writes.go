//go:build testhooks

package apitest

import (
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func InstallAtDirectCommit(t *testing.T, schemas ...pmdoc.BlockSchema) *atomic.Int32 {
	t.Helper()
	return installAtChecks(t, docs.OnTransactionSchemaCheckForTest, "the transaction commit", schemas)
}

func InstallAtDocumentCheck(t *testing.T, service *docs.Service, schemas ...pmdoc.BlockSchema) *atomic.Int32 {
	t.Helper()
	return installAtChecks(t, service.OnWriteSchemaCheckForTest, "the check of a document step", schemas)
}

func InstallAtSchemaRun(t *testing.T, schemas ...pmdoc.BlockSchema) *atomic.Int32 {
	t.Helper()
	return installAtChecks(t, pmdoc.OnSchemaRunForTest, "a run under one schema", schemas)
}

func installAtChecks(t *testing.T, onCheck func(func()), at string, schemas []pmdoc.BlockSchema) *atomic.Int32 {
	t.Helper()
	checks := new(atomic.Int32)
	var oneAtATime sync.Mutex
	onCheck(func() {
		oneAtATime.Lock()
		defer oneAtATime.Unlock()
		if check := int(checks.Add(1)); check <= len(schemas) {
			if err := pmdoc.Install(schemas[check-1]); err != nil {
				t.Errorf("install schema at %s: %v", at, err)
			}
		}
	})
	testcleanup.Add(t, func() { onCheck(nil) })
	return checks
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
