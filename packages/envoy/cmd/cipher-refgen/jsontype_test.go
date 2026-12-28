package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// jsonTypeOf is what the reference prints for a field of this Go type, read the way refgen reads
// it: the expression alone, with no package around it, since every rule this test covers decides
// on the expression's own shape.
func jsonTypeOf(t *testing.T, goType string) (string, error) {
	t.Helper()
	e, err := parser.ParseExpr(goType)
	if err != nil {
		t.Fatalf("%s is no Go type: %v", goType, err)
	}
	g := &graph{src: &source{fset: token.NewFileSet()}}
	var field jsonField
	return g.jsonType(g.src, &ast.File{}, e, &field)
}

// TestJSONTypeNamesTheTypesItKnows holds each rule that turns a Go type into the words the
// reference prints. uuid.UUID is here because policyfile.Change.ID is one and nothing else in the
// documented bodies was; without a rule refgen refuses the whole docs target. The control is the
// last case: a type no rule names, and no struct behind it, must be refused — without it a rule
// that answered something for everything would pass every case above.
func TestJSONTypeNamesTheTypesItKnows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ goType, want string }{
		{"uuid.UUID", "string (UUID)"},
		{"time.Time", "string (RFC 3339 time)"},
		{"json.RawMessage", "any JSON value"},
		{"string", "string"},
		{"bool", "boolean"},
		{"int64", "number"},
		{"[]uuid.UUID", "array of string (UUID)s"},
		{"map[string]uuid.UUID", "object of string (UUID) values"},
	} {
		got, err := jsonTypeOf(t, c.goType)
		if err != nil || got != c.want {
			t.Errorf("a field of %s reads as %q, %v; want %q", c.goType, got, err, c.want)
		}
	}

	got, err := jsonTypeOf(t, "nothing.Known")
	if err == nil || !strings.Contains(err.Error(), "cannot name this field's JSON type") {
		t.Fatalf("a type no rule names read as %q, %v; want a refusal, or this test cannot fail on a rule that matches anything", got, err)
	}
}
