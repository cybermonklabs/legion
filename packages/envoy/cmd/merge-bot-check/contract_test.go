package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
)

// Compare the checker mirrors with the properties and required fields in Dispatch's schemas.

// publishedDocument is Dispatch's /api/v2 OpenAPI document, which the build writes.
const publishedDocument = "../../../contracts/generated/dispatch-api-v2/openapi.json"

var publishedBytes = sync.OnceValues(func() ([]byte, error) {
	if os.Getenv("TEST_SRCDIR") != "" {
		return os.ReadFile(publishedDocument)
	}
	files, err := app.RenderOpenAPI()
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Name == api.OpenAPIV2Document {
			return file.Bytes, nil
		}
	}
	return nil, fmt.Errorf("this build renders no %s document", api.OpenAPIV2Document)
})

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
	raw, err := publishedBytes()
	if err != nil {
		t.Fatalf("Dispatch's published contract is the required-field source, and it could not be read or rendered: %v", err)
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
		{"MergeBotRankV2", reflect.TypeFor[dispatchMemberRank]()},
		{"MergeBotRankedV2", reflect.TypeFor[dispatchMemberRanked]()},
		{"MergeBotRankBaseV2", reflect.TypeFor[dispatchRankBase]()},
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

// The staging route's answer that legion#15158's handler gave at 5088277b, recorded by a scratch
// test of that head for build-shadow's pass.json stagings, reads clean through the closed mirror:
// each field the producer emits is one the mirror holds, a build staging's main_runs sit on the
// staging, and a GitHub staging carries none. The recording predates the members that the staging
// route added later, each staging's tested_at and each push's completed_at, timed_out and cancel,
// so the mirror finds exactly those absent and nothing else.
func TestTheStagingAnswer5088277bGaveReadsCleanThroughTheMirror(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "build-shadow", "staging-route-5088277b.json"))
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Stagings []struct {
			Pushes []json.RawMessage `json:"pushes"`
		} `json:"stagings"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	var later []string
	for i, s := range recorded.Stagings {
		later = append(later, fmt.Sprintf("stagings[%d].tested_at", i))
		for j := range s.Pushes {
			for _, member := range []string{"completed_at", "timed_out", "cancel"} {
				later = append(later, fmt.Sprintf("stagings[%d].pushes[%d].%s", i, j, member))
			}
		}
	}
	stagings, g := readDispatchStagings("the recorded staging route", raw)
	var absent []string
	var other gaps
	for _, x := range g {
		if x.reason == "is absent" && slices.Contains(later, x.path) {
			absent = append(absent, x.path)
			continue
		}
		other = append(other, x)
	}
	if len(other) != 0 {
		t.Fatalf("the recorded answer does not read clean through the mirror: %v", other)
	}
	slices.Sort(absent)
	if !slices.Equal(absent, slices.Sorted(slices.Values(later))) {
		t.Fatalf("the recorded answer lacks %v, want each later member absent: %v", absent, later)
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

// A push's cancel gives its reason and named as Dispatch stored them. Lost work that an earlier
// build stored has a null reason and null named (not known), and the mirror reads that clean; a
// stored empty list (names none) stays an empty list, apart from null.
func TestTheMirrorReadsACancelsStoredReasonAndNamesAsStored(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		reason any
		named  any
		want   string
	}{
		{"stored by an earlier build", nil, nil, `{"named":null,"reason":null}`},
		{"stored with no names", "outside_cancel", []any{}, `{"named":[],"reason":"outside_cancel"}`},
		{"stored with names", "runs_again", []any{json.Number("101")}, `{"named":[101],"reason":"runs_again"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := readStrictFixture(t, "dispatch-stagings.json")
			var cancel map[string]any
			for _, s := range tree.(map[string]any)["stagings"].([]any) {
				for _, p := range s.(map[string]any)["pushes"].([]any) {
					if c, held := p.(map[string]any)["cancel"].(map[string]any); held && cancel == nil {
						cancel = c
					}
				}
			}
			if cancel == nil {
				t.Fatal("the fixture holds no push with a cancel, so this test reads nothing")
			}
			cancel["reason"], cancel["named"] = tc.reason, tc.named
			stagings, g := readDispatchStagings("the staging route", mustJSON(t, tree))
			if len(g) != 0 {
				t.Fatalf("the cancel %s does not read clean through the mirror: %v", tc.name, g)
			}
			var got string
			for _, s := range stagings {
				for _, p := range s.Pushes {
					if p.Cancel != nil && got == "" {
						got = string(mustJSON(t, map[string]any{"reason": p.Cancel.Reason, "named": p.Cancel.Named}))
					}
				}
			}
			if got != tc.want {
				t.Errorf("the mirror reads the cancel %s as %s, want %s", tc.name, got, tc.want)
			}
		})
	}
}
