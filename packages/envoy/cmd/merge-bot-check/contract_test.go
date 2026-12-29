package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// The contract test holds each mirror shape against Dispatch's published contract: the required
// list and the property set must be the producer's, so a field the producer requires cannot be
// read as optional and a field the producer does not serve cannot be invented. The fields the
// checkers read ahead of the producer are listed in testdata/contracts/ahead-of-the-producer.json
// with the commit they were read at, and this test fails once the published schema holds one of
// them, so the mirror is reconciled instead of drifting.

// publishedDocument is Dispatch's /api/v2 OpenAPI document, which the build writes.
const publishedDocument = "../../../contracts/generated/dispatch-api-v2/openapi.json"

func schemaProperties(schema publishedSchema) []string {
	out := make([]string, 0, len(schema.Properties))
	for key := range schema.Properties {
		out = append(out, key)
	}
	slices.Sort(out)
	return out
}

type publishedSchema struct {
	AdditionalProperties *bool                      `json:"additionalProperties"`
	Required             []string                   `json:"required"`
	Properties           map[string]json.RawMessage `json:"properties"`
}

func readPublishedSchemas(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(publishedDocument)
	if err != nil {
		t.Fatalf("Dispatch's published contract is the required-field source, and it is unreadable (`bun run gen:api` in packages/contracts writes it): %v", err)
	}
	var document struct {
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Components.Schemas) == 0 {
		t.Fatalf("%s holds no component schema", publishedDocument)
	}
	return document.Components.Schemas
}

func readPublishedSchema(t *testing.T, name string) publishedSchema {
	t.Helper()
	raw, published := readPublishedSchemas(t)[name]
	if !published {
		t.Fatalf("Dispatch's published contract holds no schema %s", name)
	}
	var schema publishedSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Properties) == 0 {
		t.Fatalf("%s lists no property, so this test enumerated nothing", name)
	}
	return schema
}

// shapeFields reports a mirror shape's JSON fields and the ones it requires.
func shapeFields(typ reflect.Type) (properties, required []string) {
	for _, field := range strictFields(typ) {
		properties = append(properties, field.name)
		if !field.optional {
			required = append(required, field.name)
		}
	}
	slices.Sort(properties)
	slices.Sort(required)
	return properties, required
}

type aheadOfProducer struct {
	Fields []struct {
		Schema   string `json:"schema"`
		Field    string `json:"field"`
		Required bool   `json:"required"`
		Producer string `json:"producer"`
		Commit   string `json:"commit"`
	} `json:"fields"`
	Shapes []struct {
		Shape      string   `json:"shape"`
		Required   []string `json:"required"`
		Properties []string `json:"properties"`
		Ahead      []string `json:"ahead"`
	} `json:"shapes"`
}

func readAheadOfProducer(t *testing.T) aheadOfProducer {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "contracts", "ahead-of-the-producer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var ahead aheadOfProducer
	if err := json.Unmarshal(raw, &ahead); err != nil {
		t.Fatal(err)
	}
	if len(ahead.Fields) == 0 || len(ahead.Shapes) == 0 {
		t.Fatal("the vendored contract lists nothing, so this test enumerated nothing")
	}
	return ahead
}

func TestMirrorShapesHoldDispatchsPublishedContract(t *testing.T) {
	t.Parallel()
	ahead := readAheadOfProducer(t)
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
	}{
		{"MergeBotStagingsV2", reflect.TypeFor[dispatchStagings]()},
		{"MergeBotStagingV2", reflect.TypeFor[dispatchStaging]()},
		{"MergeBotStagingPushV2", reflect.TypeFor[dispatchStagingPush]()},
		{"MergeBotMemberV2", reflect.TypeFor[dispatchStagingMember]()},
		{"MergeBotStagingCancelV2", reflect.TypeFor[dispatchStagingCancel]()},
		{"MergeBotStagingLeftV2", reflect.TypeFor[dispatchStagingLeft]()},
		{"MergeBotRetryPairV2", reflect.TypeFor[dispatchRetryPair]()},
		{"MergeBotJournalV2", reflect.TypeFor[dispatchJournal]()},
		{"MergeBotJournalEntryV2", reflect.TypeFor[dispatchJournalEntry]()},
		{"MergeBotJournalLayerV2", reflect.TypeFor[dispatchJournalLayer]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			schema := readPublishedSchema(t, tc.schema)
			if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Fatalf("%s is not a closed object in the published contract, and the mirror closes it", tc.schema)
			}
			properties, required := shapeFields(tc.typ)
			published := schemaProperties(schema)
			publishedRequired := slices.Clone(schema.Required)
			slices.Sort(publishedRequired)
			for _, field := range ahead.Fields {
				if field.Schema != tc.schema {
					continue
				}
				if slices.Contains(published, field.Field) {
					t.Fatalf("the published contract now holds %s.%s: reconcile the mirror shape with the schema and delete the entry from testdata/contracts/ahead-of-the-producer.json", tc.schema, field.Field)
				}
				published = append(published, field.Field)
				if field.Required {
					publishedRequired = append(publishedRequired, field.Field)
				}
			}
			slices.Sort(published)
			slices.Sort(publishedRequired)
			if !slices.Equal(properties, published) {
				t.Fatalf("%s holds %v where the mirror reads %v", tc.schema, published, properties)
			}
			if !slices.Equal(required, publishedRequired) {
				t.Fatalf("%s requires %v where the mirror requires %v", tc.schema, publishedRequired, required)
			}
		})
	}
}

func TestMirrorShapesHoldTheVendoredContract(t *testing.T) {
	t.Parallel()
	byName := map[string]reflect.Type{
		"dispatchBuildRun":          reflect.TypeFor[dispatchBuildRun](),
		"dispatchBuildJob":          reflect.TypeFor[dispatchBuildJob](),
		"dispatchBuildPod":          reflect.TypeFor[dispatchBuildPod](),
		"dispatchBuildContainerEnd": reflect.TypeFor[dispatchBuildContainerEnd](),
		"dispatchBuildObject":       reflect.TypeFor[dispatchBuildObject](),
		"dispatchBuildResult":       reflect.TypeFor[dispatchBuildResult](),
		"dispatchBuildBaseRun":      reflect.TypeFor[dispatchBuildBaseRun](),
	}
	for _, shape := range readAheadOfProducer(t).Shapes {
		t.Run(shape.Shape, func(t *testing.T) {
			t.Parallel()
			typ, mirrored := byName[shape.Shape]
			if !mirrored {
				t.Fatalf("the vendored contract names %s, which no mirror shape holds", shape.Shape)
			}
			properties, required := shapeFields(typ)
			wantProperties, wantRequired := slices.Clone(shape.Properties), slices.Clone(shape.Required)
			slices.Sort(wantProperties)
			slices.Sort(wantRequired)
			if !slices.Equal(properties, wantProperties) {
				t.Fatalf("%s holds %v where the vendored contract names %v", shape.Shape, properties, wantProperties)
			}
			if !slices.Equal(required, wantRequired) {
				t.Fatalf("%s requires %v where the vendored contract requires %v", shape.Shape, required, wantRequired)
			}
		})
	}
}

// The target-report route is legion#14048's, which Dispatch has not merged. The mirror holds the
// schemas that pull request publishes, vendored at 41cfdd26, and this test fails once Dispatch
// publishes them.
func TestTargetReportShapesHoldTheVendoredSchemas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
	}{
		{"MergeBotTargetReportsV2", reflect.TypeFor[dispatchTargetReports]()},
		{"BuildTargetReportBatch", reflect.TypeFor[dispatchTargetBatch]()},
		{"BuildTargetReport", reflect.TypeFor[dispatchTargetReport]()},
		{"BuildTargetSelection", reflect.TypeFor[dispatchTargetSelection]()},
		{"BuildTestCase", reflect.TypeFor[dispatchTestCase]()},
		{"BuildReportMember", reflect.TypeFor[dispatchReportMember]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			if _, published := readPublishedSchemas(t)[tc.schema]; published {
				t.Fatalf("Dispatch now publishes %s: read the published schema instead of the copy vendored at 41cfdd26 and delete testdata/contracts/dispatch-14048-41cfdd26", tc.schema)
			}
			raw, err := os.ReadFile(filepath.Join("testdata", "contracts", "dispatch-14048-41cfdd26", tc.schema+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var schema publishedSchema
			if err := json.Unmarshal(raw, &schema); err != nil {
				t.Fatal(err)
			}
			if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
				t.Fatalf("%s is not a closed object", tc.schema)
			}
			properties, required := shapeFields(tc.typ)
			published := schemaProperties(schema)
			publishedRequired := slices.Clone(schema.Required)
			slices.Sort(publishedRequired)
			if !slices.Equal(properties, published) {
				t.Fatalf("%s holds %v where the mirror reads %v", tc.schema, published, properties)
			}
			if !slices.Equal(required, publishedRequired) {
				t.Fatalf("%s requires %v where the mirror requires %v", tc.schema, publishedRequired, required)
			}
		})
	}
}
