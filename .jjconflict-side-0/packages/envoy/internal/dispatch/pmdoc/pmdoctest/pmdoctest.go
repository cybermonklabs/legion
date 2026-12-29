package pmdoctest

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	MarkdownAnswersSchemaVersion   = 11
	MarkdownAnswersSchemaCreatable = 8
)

func UseBlockSchema(t testing.TB, schema pmdoc.BlockSchema) {
	t.Helper()
	t.Setenv("PMDOC_TEST_SWAPS_THE_BLOCK_SCHEMA", "1")
	restore, err := pmdoc.SetBlockSchemaForTest(schema)
	if err != nil {
		t.Fatalf("use test block schema: %v", err)
	}
	t.Cleanup(restore)
}

// CalloutKindCreatableSince is the served block schema with the callout's kind attribute creatable
// from block schema version since.
func CalloutKindCreatableSince(t testing.TB, since int) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name != "callout" {
			continue
		}
		for attr := range schema.Types[index].Attributes {
			if attribute := &schema.Types[index].Attributes[attr]; attribute.Name == "kind" {
				attribute.CreatableSince = since
				return schema
			}
		}
	}
	t.Fatal("the served schema declares no callout kind attribute")
	return schema
}

// CalloutContentSchema is the served block schema with the callout's content rule set to content.
func CalloutContentSchema(t testing.TB, content pmdoc.BlockContentRule) pmdoc.BlockSchema {
	t.Helper()
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		t.Fatalf("decode the served block schema: %v", err)
	}
	for index := range schema.Types {
		if schema.Types[index].Name == "callout" {
			schema.Types[index].Content = content
			return schema
		}
	}
	t.Fatal("the served schema declares no callout type")
	return schema
}

func BlockPointerSchema(claimAttributes pmdoc.BlockAttributes) pmdoc.BlockSchema {
	var schema pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &schema); err != nil {
		panic("pmdoctest: decode the block schema: " + err.Error())
	}
	if claimAttributes == nil {
		claimAttributes = pmdoc.BlockAttributes{{
			Name:                 "serves",
			BlockAttributeSchema: pmdoc.BlockAttributeSchema{Kind: pmdoc.BlockAttributeBlockList, Targets: []string{"requirement"}},
		}}
	}
	schema.Types = slices.DeleteFunc(schema.Types, func(typ pmdoc.BlockTypeSchema) bool {
		return typ.Name == "claim"
	})
	schema.Types = append(schema.Types,
		pmdoc.BlockTypeSchema{Name: "claim", Content: pmdoc.BlockContentParagraphs, Render: "host", Attributes: claimAttributes},
	)
	return schema
}

func WaitingCopySchema(name string) pmdoc.BlockSchema {
	schema, err := pmdoc.WaitingCopySchemaForTest(name)
	if err != nil {
		panic("pmdoctest: " + err.Error())
	}
	return schema
}

func BothWaitingSchema(name string) pmdoc.BlockSchema {
	schema, err := pmdoc.BothWaitingSchemaForTest(name)
	if err != nil {
		panic("pmdoctest: " + err.Error())
	}
	return schema
}
