package contractshape

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// recorder is a testing.TB that keeps what Check reports instead of failing the test.
type recorder struct {
	testing.TB
	errors []string
	fatal  bool
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
	r.fatal = true
}

// An example whose array holds an element with a null and one with a string at the same key gives
// both pairs at the one collapsed path; an output with the null alone lacks the string pair. Two
// elements of one shape give one pair each.
func TestShapeCollapsesArrayIndexesAndKeepsBothTypes(t *testing.T) {
	example := Shape(json.RawMessage(`[{"a": null}, {"a": "x"}]`), nil)
	want := map[Pair]bool{{".", "array"}: true, {".[]", "object"}: true, {".[].a", "null"}: true, {".[].a", "string"}: true}
	if missing, extra := diff(want, example); len(missing) != 0 || len(extra) != 0 {
		t.Errorf("the example's shape lacks %v and holds %v beyond the four pairs", missing, extra)
	}
	missing, extra := diff(example, Shape(json.RawMessage(`[{"a": null}, {"a": null}]`), nil))
	if len(missing) != 1 || missing[0] != (Pair{".[].a", "string"}) || len(extra) != 0 {
		t.Errorf("an output of nulls alone: missing %v, extra %v; want missing (.[].a, string) alone", missing, extra)
	}
	nested := Shape(json.RawMessage(`{"steps": [{"n": 1}, {"n": 2}]}`), nil)
	if len(nested) != 4 || !nested[Pair{".steps[].n", "number"}] {
		t.Errorf("two steps of one shape give %v, want (., object) (.steps, array) (.steps[], object) (.steps[].n, number)", nested)
	}
}

// An exempt path is left out with all it holds; its siblings are kept.
func TestShapeLeavesOutAnExemptPath(t *testing.T) {
	got := Shape(json.RawMessage(`{"body": {"x": [1]}, "bodyless": 2}`), []string{".body"})
	want := map[Pair]bool{{".", "object"}: true, {".bodyless", "number"}: true}
	if missing, extra := diff(want, got); len(missing) != 0 || len(extra) != 0 {
		t.Errorf("shape with .body exempt lacks %v and holds %v", missing, extra)
	}
}

// A document with more after its first JSON value is not one JSON value: its shape is the invalid
// pair alone, which no example holds.
func TestShapeRefusesMoreAfterTheFirstValue(t *testing.T) {
	for _, doc := range []string{`{"a":1} not json at all`, `{"a":1}{"b":"x"}`} {
		got := Shape(json.RawMessage(doc), nil)
		if len(got) != 1 || got[Pair{".", "object"}] || got[Pair{".a", "number"}] {
			t.Errorf("Shape(%q) = %v, want the invalid pair alone", doc, got)
		}
	}
}

// withPayload is envelope with its payload string set to payload.
func withPayload(t *testing.T, envelope json.RawMessage, payload []byte) []byte {
	t.Helper()
	var env map[string]any
	if err := json.Unmarshal(envelope, &env); err != nil {
		t.Fatal(err)
	}
	env["payload"] = string(payload)
	out, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A marker envelope whose payload has object_id renamed objectid fails Check naming both: the
// example's pair missing and the output's pair extra. The example's own payload passes. A payload
// argument that is not the payload the envelope carries fails, whatever its shape.
func TestCheckNamesARenamedField(t *testing.T) {
	example, err := Example("workflow_run.marker")
	if err != nil {
		t.Fatal(err)
	}
	own := new(bytes.Buffer)
	if err := json.Compact(own, example.Payload); err != nil {
		t.Fatal(err)
	}
	clean := &recorder{TB: t}
	Check(clean, "workflow_run.marker", withPayload(t, example.Envelope, own.Bytes()), own.Bytes())
	if len(clean.errors) != 0 {
		t.Fatalf("the example's own envelope and payload fail Check: %v", clean.errors)
	}
	var payload map[string]any
	if err := json.Unmarshal(example.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	payload["objectid"] = payload["object_id"]
	delete(payload, "object_id")
	renamed, _ := json.Marshal(payload)
	r := &recorder{TB: t}
	Check(r, "workflow_run.marker", withPayload(t, example.Envelope, renamed), renamed)
	all := strings.Join(r.errors, "\n")
	if len(r.errors) != 2 || !strings.Contains(all, "missing (.object_id, string)") || !strings.Contains(all, "extra (.objectid, string)") {
		t.Errorf("Check of the renamed payload reported:\n%s\nwant (.object_id, string) missing and (.objectid, string) extra, alone", all)
	}
	r = &recorder{TB: t}
	Check(r, "workflow_run.marker", withPayload(t, example.Envelope, renamed), own.Bytes())
	if all := strings.Join(r.errors, "\n"); !strings.Contains(all, "is not the payload the envelope carries") {
		t.Errorf("a payload argument other than the envelope's passed Check:\n%s", all)
	}
}

// An example that exempts the whole payload is refused: it would leave nothing to compare.
func TestAnExampleMayNotExemptTheWholePayload(t *testing.T) {
	raw := []byte(`{"envelope": {"payload": "{}"}, "payload": {"a": 1}, "exempt_paths": ["payload"]}`)
	if _, err := parseExample("whole", raw); err == nil || !strings.Contains(err.Error(), "leaves out the whole payload") {
		t.Errorf("an example that exempts the whole payload: %v, want a refusal", err)
	}
	if _, err := parseExample("part", []byte(`{"envelope": {"payload": "{}"}, "payload": {"a": 1}, "exempt_paths": ["payload.a"]}`)); err != nil {
		t.Errorf("control: an example that exempts payload.a is refused: %v", err)
	}
}

// A kind whose payload is the producer's own needs its payload; a kind whose payload is GitHub's body
// is checked on its envelope alone.
func TestCheckComparesThePayloadOfTheProducersOwnKindsAlone(t *testing.T) {
	marker, err := Example("workflow_run.marker")
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{TB: t}
	Check(r, "workflow_run.marker", marker.Envelope, nil)
	if len(r.errors) != 1 || !strings.Contains(r.errors[0], "no payload given") {
		t.Errorf("a marker checked without its payload reported %v, want one 'no payload given'", r.errors)
	}
	job, err := Example("workflow_job")
	if err != nil {
		t.Fatal(err)
	}
	r = &recorder{TB: t}
	Check(r, "workflow_job", job.Envelope, []byte(`{"not":"GitHub's body"}`))
	if len(r.errors) != 0 {
		t.Errorf("a workflow_job's payload was compared: %v", r.errors)
	}
	r = &recorder{TB: t}
	Check(r, "no_such_kind", job.Envelope, nil)
	if !r.fatal {
		t.Errorf("a kind with no example did not fail Check: %v", r.errors)
	}
}

// recordedBody reads a recorded GitHub body (scripts/fixtures/github/recorded) as raw bytes and
// decoded.
func recordedBody(t *testing.T, name string) ([]byte, map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "scripts", "fixtures", "github", "recorded", name))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	return raw, body
}

// The envelopes the listener builds for the recorded workflow_job and workflow_run bodies, and for a
// workflow_run marker, match their kinds' examples; the marker's payload, the listener's own, too.
func TestEachMergedKindsEnvelopeMatchesItsExample(t *testing.T) {
	for _, tc := range []struct{ kind, event, file string }{
		{"workflow_job", contracts.GithubWorkflowJob, "workflow_job-completed.json"},
		{"workflow_run", contracts.GithubWorkflowRun, "workflow_run-completed.json"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			raw, body := recordedBody(t, tc.file)
			input := contracts.GithubEnvelopeInput{Event: tc.event, Delivery: "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b", Body: body, EventID: "9f2c4e1a7b3d4f60a1c2e3f405162738", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}
			envelope, err := json.Marshal(contracts.GithubCIEnvelope(input, raw))
			if err != nil {
				t.Fatal(err)
			}
			Check(t, tc.kind, envelope, nil)
		})
	}
	t.Run("workflow_run.marker", func(t *testing.T) {
		_, body := recordedBody(t, "workflow_run-completed.json")
		input := contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowRun, Delivery: "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b", Body: body, EventID: "9f2c4e1a7b3d4f60a1c2e3f405162738", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}
		marker := contracts.GithubCIMarkerEnvelope(input, 1310720, "too large")
		envelope, err := json.Marshal(marker)
		if err != nil {
			t.Fatal(err)
		}
		Check(t, "workflow_run.marker", envelope, []byte(marker.Payload))
	})
}
