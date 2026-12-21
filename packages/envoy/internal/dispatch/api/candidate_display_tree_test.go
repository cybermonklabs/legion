package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// treeAnswers is what each method of the tree type T answers for each input, directly and through
// encoding/json, written as text that names no type: two types' answers are equal exactly where
// the two behave alike. The inputs are none, nothing, bytes encoding/json escapes (<, > and &),
// bytes it compacts (whitespace), and bytes that are not JSON. A decode runs into an empty target
// and into one that already holds a value with spare capacity, and the answer holds that target's
// bytes and every byte of the array it held before the call. InlineJSONSchema answers nothing, so
// its answer is whether it returns.
func treeAnswers[T ~[]byte]() []string {
	inputs := [][]byte{
		nil,
		{},
		[]byte(`{"type":"text","text":"<a> & <b>"}`),
		[]byte("{ \"type\" :\n\t\"doc\" }"),
		[]byte(`{"type":`),
	}
	var out []string
	note := func(what string, b []byte, err error) {
		text := "no error"
		if err != nil {
			// A json.MarshalerError names the type; the error it wraps does not.
			if inner := errors.Unwrap(err); inner != nil {
				err = inner
			}
			text = err.Error()
		}
		out = append(out, fmt.Sprintf("%s: %q, %s", what, b, text))
	}
	methods := func(t reflect.Type) string {
		names := make([]string, t.NumMethod())
		for i := range names {
			names[i] = t.Method(i).Name
		}
		return strings.Join(names, " ")
	}
	out = append(out, "methods: "+methods(reflect.TypeFor[T]()), "pointer methods: "+methods(reflect.TypeFor[*T]()))
	for i, in := range inputs {
		v := T(in)
		if m, ok := any(v).(json.Marshaler); ok {
			b, err := m.MarshalJSON()
			note(fmt.Sprintf("%d MarshalJSON", i), b, err)
		}
		b, err := json.Marshal(v)
		note(fmt.Sprintf("%d json.Marshal", i), b, err)
		b, err = json.Marshal(struct {
			F T `json:"f,omitempty"`
		}{v})
		note(fmt.Sprintf("%d json.Marshal of a field", i), b, err)

		var empty T
		if u, ok := any(&empty).(json.Unmarshaler); ok {
			err := u.UnmarshalJSON(in)
			note(fmt.Sprintf("%d UnmarshalJSON into an empty target", i), empty, err)
		}
		held := make([]byte, 3, 64)
		copy(held, "old")
		target := T(held)
		if u, ok := any(&target).(json.Unmarshaler); ok {
			err := u.UnmarshalJSON(in)
			note(fmt.Sprintf("%d UnmarshalJSON into a held target", i), target, err)
			note(fmt.Sprintf("%d the array the held target had", i), held[:cap(held)], nil)
		}
		var field struct {
			F T `json:"f"`
		}
		err = json.Unmarshal(append(append([]byte(`{"f":`), in...), '}'), &field)
		note(fmt.Sprintf("%d json.Unmarshal into a field", i), field.F, err)
	}
	var zero T
	if s, ok := any(zero).(interface{ JSONSchemaBytes() ([]byte, error) }); ok {
		b, err := s.JSONSchemaBytes()
		note("JSONSchemaBytes", b, err)
	}
	if s, ok := any(zero).(interface{ InlineJSONSchema() }); ok {
		out = append(out, "InlineJSONSchema "+howCallEnds(s.InlineJSONSchema))
	}
	return out
}

// howCallEnds answers how call ends: it returns, or it panics with a value, which it names.
func howCallEnds(call func()) (end string) {
	defer func() {
		if value := recover(); value != nil {
			end = fmt.Sprintf("panics with %v", value)
		}
	}()
	call()
	return "returns"
}

// Each of these is displaymodel.DisplayTree with one method changed, as a copy that drifted would
// be: treeAnswers must tell each from the type it copies.
type (
	treeCompacting  json.RawMessage
	treeCopying     json.RawMessage
	treeRedescribed json.RawMessage
	treeUninlined   json.RawMessage
	treePanicking   json.RawMessage
)

func (t treeCompacting) MarshalJSON() ([]byte, error) {
	b, err := displaymodel.DisplayTree(t).MarshalJSON()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = json.Compact(&out, b)
	return out.Bytes(), err
}

func (t *treeCompacting) UnmarshalJSON(data []byte) error {
	return (*displaymodel.DisplayTree)(t).UnmarshalJSON(data)
}

func (t treeCompacting) JSONSchemaBytes() ([]byte, error) {
	return displaymodel.DisplayTree(t).JSONSchemaBytes()
}

func (treeCompacting) InlineJSONSchema() {}

func (t treeCopying) MarshalJSON() ([]byte, error) { return displaymodel.DisplayTree(t).MarshalJSON() }

func (t *treeCopying) UnmarshalJSON(data []byte) error {
	*t = bytes.Clone(data)
	return nil
}

func (t treeCopying) JSONSchemaBytes() ([]byte, error) {
	return displaymodel.DisplayTree(t).JSONSchemaBytes()
}

func (treeCopying) InlineJSONSchema() {}

func (t treeRedescribed) MarshalJSON() ([]byte, error) {
	return displaymodel.DisplayTree(t).MarshalJSON()
}

func (t *treeRedescribed) UnmarshalJSON(data []byte) error {
	return (*displaymodel.DisplayTree)(t).UnmarshalJSON(data)
}

func (treeRedescribed) JSONSchemaBytes() ([]byte, error) {
	return json.Marshal(map[string]any{"type": "object"})
}

func (treeRedescribed) InlineJSONSchema() {}

func (t treeUninlined) MarshalJSON() ([]byte, error) {
	return displaymodel.DisplayTree(t).MarshalJSON()
}

func (t *treeUninlined) UnmarshalJSON(data []byte) error {
	return (*displaymodel.DisplayTree)(t).UnmarshalJSON(data)
}

func (t treeUninlined) JSONSchemaBytes() ([]byte, error) {
	return displaymodel.DisplayTree(t).JSONSchemaBytes()
}

func (t treePanicking) MarshalJSON() ([]byte, error) {
	return displaymodel.DisplayTree(t).MarshalJSON()
}

func (t *treePanicking) UnmarshalJSON(data []byte) error {
	return (*displaymodel.DisplayTree)(t).UnmarshalJSON(data)
}

func (t treePanicking) JSONSchemaBytes() ([]byte, error) {
	return displaymodel.DisplayTree(t).JSONSchemaBytes()
}

func (treePanicking) InlineJSONSchema() { panic("an InlineJSONSchema that does something") }

// TestTheCandidatesTreeTypeAnswersAsDisplayTreeDoes: the API fills a candidate's first-line tree
// (refs.Candidate.FirstLineTree) through a pointer converted to *displaymodel.DisplayTree, and
// every encoder, decoder and schema emitter that meets the field reads refs.DisplayTree's own
// methods. So refs.DisplayTree answers every input exactly as displaymodel.DisplayTree does, with
// the same methods: a 409 answer's candidate and the OpenAPI documents stay the bytes they were.
func TestTheCandidatesTreeTypeAnswersAsDisplayTreeDoes(t *testing.T) {
	t.Parallel()
	want := treeAnswers[displaymodel.DisplayTree]()
	if got := treeAnswers[refs.DisplayTree](); !slices.Equal(got, want) {
		t.Fatalf("refs.DisplayTree answers\n%s\nwhere displaymodel.DisplayTree answers\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for name, answers := range map[string][]string{
		"a MarshalJSON that compacts":     treeAnswers[treeCompacting](),
		"an UnmarshalJSON that copies":    treeAnswers[treeCopying](),
		"a JSONSchemaBytes of its own":    treeAnswers[treeRedescribed](),
		"no InlineJSONSchema":             treeAnswers[treeUninlined](),
		"an InlineJSONSchema that panics": treeAnswers[treePanicking](),
	} {
		if slices.Equal(answers, want) {
			t.Errorf("a copy with %s answers as displaymodel.DisplayTree does, so this test would miss that drift", name)
		}
	}
}
