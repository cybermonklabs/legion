package contractshape

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

type Pair struct {
	Path, Type string
}

func (p Pair) String() string { return "(" + p.Path + ", " + p.Type + ")" }

func Shape(doc json.RawMessage, exempt []string) map[Pair]bool {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return map[Pair]bool{{Path: ".", Type: "invalid JSON: " + err.Error()}: true}
	}
	out := map[Pair]bool{}
	walk(".", value, exempt, out)
	return out
}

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
	if payload == nil {
		t.Errorf("contractshape: %s: no payload given; the payload of this kind is compared with its example", kind)
		return
	}
	compare("payload", example.Payload, payload, example.Exempt)
}

var githubBodyKinds = map[string]bool{
	"workflow_job": true,
	"workflow_run": true,
	"check_run":    true,
	"check_suite":  true,
	"status":       true,
}
