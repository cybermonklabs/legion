// Package contractshape checks a CI-lane producer's output against the lane's example of its kind.
// The comparison is by shape: the set of (JSON path, JSON type) pairs of the envelope, and of the
// payload where the kind's payload is the producer's own, must equal the example's set. A path names
// each object key in turn and collapses every array index to "[]", so `{"steps":[{"n":1},{"n":2}]}`
// gives (.steps, array), (.steps[], object) and (.steps[].n, number) once each; where the example
// holds two types at one path (a value null in one place and a string in another), the output must
// hold both.
//
// The examples are packages/envoy/contractshape/ci_lane_examples/<kind>.json, embedded here and
// exported to Bazel as //packages/envoy/contractshape:ci_lane_examples. The PR that adds a lane kind
// checks in its example and tests its producer with Check.
package contractshape

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
)

// Pair is one (path, type) of a JSON document. Path is "." for the document itself, ".key" for a key
// of it, ".key.inner" below that, and "[]" for any element of an array (".[]" at the top, ".key[]"
// below). Type is object, array, string, number, bool or null.
type Pair struct {
	Path, Type string
}

func (p Pair) String() string { return "(" + p.Path + ", " + p.Type + ")" }

// Shape is the set of pairs of doc, less every pair at or below one of the exempt paths. A doc that is
// not one JSON value (not JSON, or more after its first value) gives the single pair
// (".", "invalid JSON: <error>"), which no example holds.
func Shape(doc json.RawMessage, exempt []string) map[Pair]bool {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return map[Pair]bool{{Path: ".", Type: "invalid JSON: " + err.Error()}: true}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return map[Pair]bool{{Path: ".", Type: "invalid JSON: more after the first value"}: true}
	}
	out := map[Pair]bool{}
	walk(".", value, exempt, out)
	return out
}

// walk adds the pairs of value at path and below to out. An exempt path stops the walk there, so
// nothing at or below it is added.
func walk(path string, value any, exempt []string, out map[Pair]bool) {
	for _, e := range exempt {
		if path == e || strings.HasPrefix(path, e+".") || strings.HasPrefix(path, e+"[]") {
			return
		}
	}
	switch v := value.(type) {
	case map[string]any:
		out[Pair{path, "object"}] = true
		for key, inner := range v {
			child := path + "." + key
			if path == "." {
				child = "." + key
			}
			walk(child, inner, exempt, out)
		}
	case []any:
		out[Pair{path, "array"}] = true
		for _, inner := range v {
			walk(path+"[]", inner, exempt, out)
		}
	case string:
		out[Pair{path, "string"}] = true
	case json.Number:
		out[Pair{path, "number"}] = true
	case bool:
		out[Pair{path, "bool"}] = true
	case nil:
		out[Pair{path, "null"}] = true
	}
}

// diff is the pairs of want that got lacks, and the pairs of got that want lacks, each sorted.
func diff(want, got map[Pair]bool) (missing, extra []Pair) {
	less := func(a, b Pair) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return strings.Compare(a.Type, b.Type)
	}
	for _, p := range slices.SortedFunc(maps.Keys(want), less) {
		if !got[p] {
			missing = append(missing, p)
		}
	}
	for _, p := range slices.SortedFunc(maps.Keys(got), less) {
		if !want[p] {
			extra = append(extra, p)
		}
	}
	return missing, extra
}

// Check fails t with each pair of kind's example that the output lacks and each pair the output holds
// that the example lacks: the envelope always, and the payload unless kind's payload is GitHub's body
// (githubBodyKinds), in which case payload is not read. For the other kinds the envelope must carry
// its payload as a string, and payload must be exactly that string. A kind with no example fails t.
func Check(t testing.TB, kind string, envelope []byte, payload []byte) {
	t.Helper()
	example, err := Example(kind)
	if err != nil {
		t.Fatalf("contractshape: %v", err)
		return
	}
	compare := func(part string, want, got json.RawMessage, exempt []string) {
		t.Helper()
		missing, extra := diff(Shape(want, exempt), Shape(got, exempt))
		for _, p := range missing {
			t.Errorf("contractshape: %s %s: missing %s, which the example holds", kind, part, p)
		}
		for _, p := range extra {
			t.Errorf("contractshape: %s %s: extra %s, which the example lacks", kind, part, p)
		}
	}
	compare("envelope", example.Envelope, envelope, nil)
	if githubBodyKinds[kind] {
		return
	}
	var carried struct {
		Payload *string `json:"payload"`
	}
	if err := json.Unmarshal(envelope, &carried); err != nil || carried.Payload == nil {
		t.Errorf("contractshape: %s: the envelope carries no payload string", kind)
		return
	}
	if payload == nil {
		t.Errorf("contractshape: %s: no payload given; the payload of this kind is compared with its example", kind)
		return
	}
	if *carried.Payload != string(payload) {
		t.Errorf("contractshape: %s: the payload given is not the payload the envelope carries", kind)
	}
	compare("payload", example.Payload, payload, example.Exempt)
}

// githubBodyKinds are the kinds whose payload is GitHub's delivery body byte for byte: Check compares
// their envelope alone (the body's shape is GitHub's, and W1-B's tests hold it byte for byte). A
// workflow_run marker is not one: its payload is the listener's own.
var githubBodyKinds = map[string]bool{
	"workflow_job": true,
	"workflow_run": true,
	"check_run":    true,
	"check_suite":  true,
	"status":       true,
}
