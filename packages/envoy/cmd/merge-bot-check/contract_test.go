package main

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The contract test holds each mirror shape against Dispatch's published contract: the required
// list and the property set must be the producer's, so a field the producer requires cannot be
// read as optional and a field the producer does not serve cannot be invented. The fields the
// checkers read ahead of the producer are listed in testdata/contracts/ahead-of-the-producer.json
// with the commit they were read at, and this test fails once the published schema holds one of
// them, so the mirror is reconciled instead of drifting.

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
		{"MergeBotRankV2", reflect.TypeFor[dispatchMemberRank]()},
		{"MergeBotRankedV2", reflect.TypeFor[dispatchMemberRanked]()},
		{"MergeBotRankBaseV2", reflect.TypeFor[dispatchRankBase]()},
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
			if _, err := os.Stat(filepath.Join(publishedSchemas, tc.schema+".json")); err == nil {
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

// pr15158Schemas is Dispatch's staging route as legion#15158 publishes it at 5088277b, the head
// that emits tester, pushes[].build and main_runs: the schemas are vendored in
// testdata/contracts/dispatch-15158-5088277b.
const pr15158Schemas = "testdata/contracts/dispatch-15158-5088277b"

type vendoredSchema struct {
	AdditionalProperties *bool                      `json:"additionalProperties"`
	Required             []string                   `json:"required"`
	Properties           map[string]json.RawMessage `json:"properties"`
}

// schemaRef is the vendored schema a property names, through $ref, items.$ref or an anyOf branch,
// or "" where it names none.
func schemaRef(raw json.RawMessage) string {
	var property struct {
		Ref   string `json:"$ref"`
		Items *struct {
			Ref string `json:"$ref"`
		} `json:"items"`
		AnyOf []struct {
			Ref string `json:"$ref"`
		} `json:"anyOf"`
	}
	if json.Unmarshal(raw, &property) != nil {
		return ""
	}
	ref := property.Ref
	if property.Items != nil {
		ref = property.Items.Ref
	}
	for _, branch := range property.AnyOf {
		ref = cmp.Or(ref, branch.Ref)
	}
	name, _ := strings.CutPrefix(ref, "#/components/schemas/")
	if _, err := os.Stat(filepath.Join(pr15158Schemas, name+".json")); name == "" || err != nil {
		return ""
	}
	return name
}

// mirrorElem is the struct a mirror field holds, through pointers and lists.
func mirrorElem(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	return typ
}

// The build-shadow, build-run and goal readers read the staging route's tester, pushes[].build and
// main_runs, which this branch's Dispatch does not serve and legion#15158 serves at 5088277b. The
// test walks the vendored schemas from MergeBotStagingV2 through each $ref and holds each mirror
// shape it reaches to the schema: the same properties, and a field required where the producer
// requires it. It must reach every vendored schema, so a schema no mirror holds fails. A field
// the ahead-of-the-producer list names for another producer, such as the second run's named and
// named_of, is one legion#15158 does not publish: the walk adds it to the schema it names.
func TestStagingShapesHoldTheSchemasPR15158Publishes(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(pr15158Schemas)
	if err != nil || len(entries) == 0 {
		t.Fatalf("the vendored schemas are unreadable or none (%v), so this test enumerated nothing", err)
	}
	ahead := readAheadOfProducer(t)
	reached := map[string]reflect.Type{}
	var walk func(name string, typ reflect.Type)
	walk = func(name string, typ reflect.Type) {
		if seen, ok := reached[name]; ok {
			if seen != typ {
				t.Errorf("%s is held by two mirror shapes, %s and %s", name, seen, typ)
			}
			return
		}
		reached[name] = typ
		raw, err := os.ReadFile(filepath.Join(pr15158Schemas, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var schema vendoredSchema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		if schema.AdditionalProperties == nil || *schema.AdditionalProperties {
			t.Errorf("%s is not a closed object", name)
		}
		properties, required := shapeFields(typ)
		published := slices.Sorted(maps.Keys(schema.Properties))
		publishedRequired := slices.Clone(schema.Required)
		for _, field := range ahead.Fields {
			if field.Schema != name || field.Producer == "legion#15158" {
				continue
			}
			if slices.Contains(published, field.Field) {
				t.Errorf("legion#15158's %s now holds %s, which the ahead-of-the-producer list names for %s: delete the entry", name, field.Field, field.Producer)
			}
			published = append(published, field.Field)
			if field.Required {
				publishedRequired = append(publishedRequired, field.Field)
			}
		}
		slices.Sort(published)
		slices.Sort(publishedRequired)
		if !slices.Equal(properties, published) {
			t.Errorf("legion#15158's %s holds %v where the mirror %s reads %v", name, published, typ, properties)
		}
		if !slices.Equal(required, publishedRequired) {
			t.Errorf("legion#15158's %s requires %v where the mirror %s requires %v", name, publishedRequired, typ, required)
		}
		fields := map[string]reflect.Type{}
		for _, field := range strictFields(typ) {
			fields[field.name] = field.typ
		}
		for _, property := range published {
			ref := schemaRef(schema.Properties[property])
			if ref == "" {
				continue
			}
			field, held := fields[property]
			if !held {
				continue
			}
			walk(ref, mirrorElem(field))
		}
	}
	walk("MergeBotStagingV2", reflect.TypeFor[dispatchStaging]())
	for _, entry := range entries {
		if name, _ := strings.CutSuffix(entry.Name(), ".json"); reached[name] == nil {
			t.Errorf("no mirror shape reaches the vendored %s", name)
		}
	}
}

// The staging route's answer that legion#15158's handler gave at 5088277b, recorded by a scratch
// test of that head for three stagings, reads clean through the closed mirror:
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
