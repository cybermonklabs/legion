package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// Compare the checker mirrors with the properties and required fields in Dispatch's schemas.

const publishedSchemas = "../../../contracts/schemas/dispatch-openapi-v2/components/schemas"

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

func readPublishedSchema(t *testing.T, name string) publishedSchema {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(publishedSchemas, name+".json"))
	if err != nil {
		t.Fatalf("Dispatch's published contract is the required-field source, and it is unreadable: %v", err)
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

func TestMirrorShapesHoldDispatchsPublishedContract(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		schema string
		typ    reflect.Type
	}{
		{"MergeBotStagingsV2", reflect.TypeFor[dispatchStagings]()},
		{"MergeBotStagingV2", reflect.TypeFor[dispatchStaging]()},
		{"MergeBotStagingPushV2", reflect.TypeFor[dispatchStagingPush]()},
		{"MergeBotStagingPushCancelV2", reflect.TypeFor[dispatchStagingPushCancel]()},
		{"MergeBotStagingPushCancelWorkV2", reflect.TypeFor[dispatchStagingPushCancelWork]()},
		{"BaseRun", reflect.TypeFor[dispatchBaseRun]()},
		{"MergeBotMainRunV2", reflect.TypeFor[dispatchMainRun]()},
		{"MergeBotBuildRunV2", reflect.TypeFor[dispatchBuildRun]()},
		{"MergeBotBuildJobV2", reflect.TypeFor[dispatchBuildJob]()},
		{"MergeBotBuildPodV2", reflect.TypeFor[dispatchBuildPod]()},
		{"BuildContainerEnd", reflect.TypeFor[dispatchBuildContainerEnd]()},
		{"BuildObjectRef", reflect.TypeFor[dispatchBuildObject]()},
		{"MergeBotBuildResultV2", reflect.TypeFor[dispatchBuildResult]()},
		{"MergeBotBuildBaseRunV2", reflect.TypeFor[dispatchBuildBaseRun]()},
		{"MergeBotMemberV2", reflect.TypeFor[dispatchStagingMember]()},
		{"MergeBotStagingCancelV2", reflect.TypeFor[dispatchStagingCancel]()},
		{"MergeBotStagingLeftV2", reflect.TypeFor[dispatchStagingLeft]()},
		{"MergeBotRetryPairV2", reflect.TypeFor[dispatchRetryPair]()},
		{"MergeBotJournalV2", reflect.TypeFor[dispatchJournal]()},
		{"MergeBotJournalEntryV2", reflect.TypeFor[dispatchJournalEntry]()},
		{"MergeBotJournalLayerV2", reflect.TypeFor[dispatchJournalLayer]()},
		{"MergeBotTargetReportsV2", reflect.TypeFor[dispatchTargetReports]()},
		{"BuildTargetReportBatch", reflect.TypeFor[dispatchTargetBatch]()},
		{"BuildTargetReport", reflect.TypeFor[dispatchTargetReport]()},
		{"BuildTargetSelection", reflect.TypeFor[dispatchTargetSelection]()},
		{"BuildTestCase", reflect.TypeFor[dispatchTestCase]()},
		{"BuildReportMember", reflect.TypeFor[dispatchReportMember]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			schema := readPublishedSchema(t, tc.schema)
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
