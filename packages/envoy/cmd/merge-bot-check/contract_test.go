package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// Compare the checker mirrors with the properties and required fields in Dispatch's schemas.

const publishedSchemas = "../../../contracts/schemas/dispatch-openapi-v2/components/schemas"

// internalSchemas holds the schemas of GET /api/internal/merge-bot/target-reports, which merge-bot-check reads.
const internalSchemas = "../../../contracts/schemas/dispatch-openapi-internal/components/schemas"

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

func readPublishedSchema(t *testing.T, dir, name string) publishedSchema {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name+".json"))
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
		dir    string
		schema string
		typ    reflect.Type
	}{
		{publishedSchemas, "MergeBotStagingsV2", reflect.TypeFor[dispatchStagings]()},
		{publishedSchemas, "MergeBotStagingV2", reflect.TypeFor[dispatchStaging]()},
		{publishedSchemas, "MergeBotStagingPushV2", reflect.TypeFor[dispatchStagingPush]()},
		{publishedSchemas, "BaseRun", reflect.TypeFor[dispatchBaseRun]()},
		{publishedSchemas, "MergeBotMainRunV2", reflect.TypeFor[dispatchMainRun]()},
		{publishedSchemas, "MergeBotBuildRunV2", reflect.TypeFor[dispatchBuildRun]()},
		{publishedSchemas, "MergeBotBuildJobV2", reflect.TypeFor[dispatchBuildJob]()},
		{publishedSchemas, "MergeBotBuildPodV2", reflect.TypeFor[dispatchBuildPod]()},
		{publishedSchemas, "BuildContainerEnd", reflect.TypeFor[dispatchBuildContainerEnd]()},
		{publishedSchemas, "BuildObjectRef", reflect.TypeFor[dispatchBuildObject]()},
		{publishedSchemas, "MergeBotBuildResultV2", reflect.TypeFor[dispatchBuildResult]()},
		{publishedSchemas, "MergeBotBuildBaseRunV2", reflect.TypeFor[dispatchBuildBaseRun]()},
		{publishedSchemas, "MergeBotMemberV2", reflect.TypeFor[dispatchStagingMember]()},
		{publishedSchemas, "MergeBotRankV2", reflect.TypeFor[dispatchMemberRank]()},
		{publishedSchemas, "MergeBotRankedV2", reflect.TypeFor[dispatchMemberRanked]()},
		{publishedSchemas, "MergeBotRankBaseV2", reflect.TypeFor[dispatchRankBase]()},
		{publishedSchemas, "MergeBotStagingCancelV2", reflect.TypeFor[dispatchStagingCancel]()},
		{publishedSchemas, "MergeBotStagingLeftV2", reflect.TypeFor[dispatchStagingLeft]()},
		{publishedSchemas, "MergeBotRetryPairV2", reflect.TypeFor[dispatchRetryPair]()},
		{publishedSchemas, "MergeBotJournalV2", reflect.TypeFor[dispatchJournal]()},
		{publishedSchemas, "MergeBotJournalEntryV2", reflect.TypeFor[dispatchJournalEntry]()},
		{publishedSchemas, "MergeBotJournalLayerV2", reflect.TypeFor[dispatchJournalLayer]()},
		{internalSchemas, "MergeBotTargetReportsPage", reflect.TypeFor[dispatchTargetReports]()},
		{internalSchemas, "BuildTargetReportBatch", reflect.TypeFor[dispatchTargetBatch]()},
		{internalSchemas, "BuildTargetReport", reflect.TypeFor[dispatchTargetReport]()},
		{internalSchemas, "BuildTargetSelection", reflect.TypeFor[dispatchTargetSelection]()},
		{internalSchemas, "BuildTestCase", reflect.TypeFor[dispatchTestCase]()},
		{internalSchemas, "BuildReportMember", reflect.TypeFor[dispatchReportMember]()},
	} {
		t.Run(tc.schema, func(t *testing.T) {
			t.Parallel()
			schema := readPublishedSchema(t, tc.dir, tc.schema)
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

// The staging route's answer that legion#15158's handler gave at 5088277b, recorded by a scratch
// test of that head for build-shadow's pass.json stagings, reads clean through the closed mirror:
// each field the producer emits is one the mirror holds, a build staging's main_runs sit on the
// staging, and a GitHub staging carries none.
func TestTheStagingAnswer5088277bGaveReadsCleanThroughTheMirror(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "build-shadow", "staging-route-5088277b.json"))
	if err != nil {
		t.Fatal(err)
	}
	stagings, g := readDispatchStagings("the recorded staging route", raw)
	if len(g) != 0 {
		t.Fatalf("the recorded answer does not read clean through the mirror: %v", g)
	}
	runs := map[string]int{}
	for _, s := range stagings {
		runs[s.Tester+" "+s.ID] = len(s.MainRuns)
		for _, run := range s.MainRuns {
			if run.Commit == "" || run.IntendedAt.IsZero() || run.Build.Result == nil || len(run.Build.Jobs) == 0 {
				t.Errorf("staging %s's main run %+v lacks its commit, launch, result or Jobs", s.ID, run)
			}
		}
	}
	want := map[string]int{
		"github 01a2a77e-4700-7000-8000-000000000003": 0,
		"build 01a2a77e-4500-7000-8000-000000000001":  1,
		"build 01a2a77e-4600-7000-8000-000000000002":  0,
	}
	if !maps.Equal(runs, want) {
		t.Fatalf("the recorded answer holds main runs %v, want %v", runs, want)
	}
	var shape struct {
		Stagings []map[string]json.RawMessage `json:"stagings"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatal(err)
	}
	for _, s := range shape.Stagings {
		_, held := s["main_runs"]
		if github := string(s["tester"]) == `"github"`; held == github {
			t.Errorf("staging %s (tester %s) holds main_runs %t", s["id"], s["tester"], held)
		}
	}
}
