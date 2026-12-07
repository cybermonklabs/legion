package agentloop

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// A Final schema outside the strict structured-output subset is a request the loop will not
// make: the model call that would have carried a schema the provider cannot enforce is never
// made, and the error names the JSON path of the node at fault and what is wrong with it, so the
// caller fixes the schema.
func TestAFinalSchemaOutsideTheStrictSubsetIsRefused(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	for _, c := range []struct {
		name  string
		final string
		want  string
	}{{
		name: "a property left out of required",
		// The daemon's own reply form, as it was on the run that proved this: the
		// schema rode in output_config.format and bound nothing.
		final: `{"type":"object","properties":{"kind":{"type":"string"},"needs":{"type":"string"}},` +
			`"required":["kind"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.needs: optional property (not in required)",
	}, {
		name: "a type union",
		final: `{"type":"object","properties":{"needs":{"type":["string","null"]}},` +
			`"required":["needs"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.needs: a type union (type is an array)",
	}, {
		name: "an anyOf union",
		final: `{"type":"object","properties":{"needs":{"anyOf":[{"type":"string"},{"type":"null"}]}},` +
			`"required":["needs"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.needs: an anyOf union (a node of a Final schema takes one type)",
	}, {
		name:  "a node with no type",
		final: `{"type":"object","properties":{"x":{}},"required":["x"],"additionalProperties":false}`,
		want:  "agentloop: the request's final schema: properties.x: no type (a node of a Final schema takes one type)",
	}, {
		name:  "an enum with no type",
		final: `{"type":"object","properties":{"x":{"enum":["a","b"]}},"required":["x"],"additionalProperties":false}`,
		want:  "agentloop: the request's final schema: properties.x: no type (a node of a Final schema takes one type)",
	}, {
		name:  "a root with no additionalProperties false",
		final: `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`,
		want:  "agentloop: the request's final schema: the root: no additionalProperties: false",
	}, {
		name: "an object that takes properties it does not name",
		final: `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],` +
			`"additionalProperties":true}`,
		want: "agentloop: the request's final schema: the root: additionalProperties is true, want false",
	}, {
		name: "a nested object with an optional property",
		final: `{"type":"object","properties":{"seen":{"type":"object",` +
			`"properties":{"at":{"type":"string"},"by":{"type":"string"}},"required":["at"],"additionalProperties":false}},` +
			`"required":["seen"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.seen.properties.by: optional property (not in required)",
	}, {
		name: "an array whose items take properties they do not name",
		final: `{"type":"object","properties":{"steps":{"type":"array","items":` +
			`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}}},` +
			`"required":["steps"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.steps.items: no additionalProperties: false",
	}, {
		name: "an array whose items are a union",
		final: `{"type":"object","properties":{"steps":{"type":"array","items":{"type":["string","null"]}}},` +
			`"required":["steps"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.steps.items: a type union (type is an array)",
	}, {
		name: "an array with no items schema",
		final: `{"type":"object","properties":{"steps":{"type":"array"}},` +
			`"required":["steps"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.steps: an array with no items schema",
	}, {
		name: "a definition with an optional property",
		final: `{"type":"object","properties":{"step":{"$ref":"#/$defs/step"}},"required":["step"],` +
			`"additionalProperties":false,"$defs":{"step":{"type":"object",` +
			`"properties":{"name":{"type":"string"},"note":{"type":"string"}},"required":["name"],"additionalProperties":false}}}`,
		// The path is the one the caller writes the schema in, through the $ref rather
		// than to the definition it names.
		want: "agentloop: the request's final schema: properties.step.properties.note: optional property (not in required)",
	}, {
		name: "a definition no $ref names",
		final: `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],` +
			`"additionalProperties":false,"definitions":{"step":{"type":"object",` +
			`"properties":{"name":{"type":"string"}},"required":["name"]}}}`,
		want: "agentloop: the request's final schema: definitions.step: no additionalProperties: false",
	}, {
		name: "a definition inside a definition of the same name",
		final: `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],` +
			`"additionalProperties":false,"$defs":{"z":{"type":"string","$defs":{"z":{"type":"string","minLength":1}}}}}`,
		// The inner z is named by its own place below the outer one, so the walk of the
		// outer z does not take it for itself and pass it over.
		want: `agentloop: the request's final schema: $defs.z.$defs.z: unsupported keyword "minLength"`,
	}, {
		name: "a recursive schema",
		final: `{"type":"object","properties":{"node":{"$ref":"#/$defs/node"}},"required":["node"],` +
			`"additionalProperties":false,"$defs":{"node":{"type":"object",` +
			`"properties":{"next":{"$ref":"#/$defs/node"}},"required":["next"],"additionalProperties":false}}}`,
		want: `agentloop: the request's final schema: properties.node.properties.next: a recursive schema, which comes back to "#/$defs/node"`,
	}, {
		name: "a recursive schema through a definition below a definition",
		final: `{"type":"object","properties":{"p":{"$ref":"#/$defs/a"}},"required":["p"],` +
			`"additionalProperties":false,"$defs":{"a":{"type":"object",` +
			`"properties":{"a1":{"$ref":"#/$defs/n"},"a2":{"$ref":"#/$defs/n/$defs/d"}},"required":["a1","a2"],"additionalProperties":false},` +
			`"n":{"type":"object","properties":{},"additionalProperties":false,"$defs":{"d":{"type":"object",` +
			`"properties":{"back":{"$ref":"#/$defs/a"}},"required":["back"],"additionalProperties":false}}}}}`,
		// Every a holds an a2, which is a d, whose back is an a again. The walk comes to
		// d through a2, not through the $defs of n, so it finds the cycle at back.
		want: `agentloop: the request's final schema: properties.p.properties.a2.properties.back: a recursive schema, which comes back to "#/$defs/a"`,
	}, {
		name: "a recursive schema that comes back on a property",
		final: `{"type":"object","properties":{"p":{"$ref":"#/$defs/a/properties/x"}},"required":["p"],` +
			`"additionalProperties":false,"$defs":{"a":{"type":"object",` +
			`"properties":{"x":{"type":"object","properties":{"y":{"$ref":"#/$defs/a"}},"required":["y"],"additionalProperties":false}},` +
			`"required":["x"],"additionalProperties":false}}}`,
		// Every x holds a y, which is an a, which holds an x again. The walk comes to x
		// through the $ref of p, then to x a second time as a property of a, so the node
		// at the path is the property x and not a $ref.
		want: `agentloop: the request's final schema: properties.p.properties.y.properties.x: a recursive schema, which comes back to "#/$defs/a/properties/x"`,
	}, {
		name: "a $ref that names nothing",
		final: `{"type":"object","properties":{"step":{"$ref":"#/$defs/step"}},"required":["step"],` +
			`"additionalProperties":false}`,
		want: `agentloop: the request's final schema: properties.step: $ref "#/$defs/step" names nothing in this schema`,
	}, {
		name: "a constraint neither provider compiles",
		final: `{"type":"object","properties":{"answer":{"type":"string","minLength":1}},` +
			`"required":["answer"],"additionalProperties":false}`,
		want: `agentloop: the request's final schema: properties.answer: unsupported keyword "minLength"`,
	}, {
		name: "an array constraint the SDK strips before the call",
		final: `{"type":"object","properties":{"steps":{"type":"array","minItems":2,"items":{"type":"string"}}},` +
			`"required":["steps"],"additionalProperties":false}`,
		want: `agentloop: the request's final schema: properties.steps: unsupported keyword "minItems"`,
	}, {
		name: "a format one of the providers does not know",
		final: `{"type":"object","properties":{"home":{"type":"string","format":"uri"}},` +
			`"required":["home"],"additionalProperties":false}`,
		want: "agentloop: the request's final schema: properties.home: unsupported format uri",
	}, {
		name:  "a root that is not an object",
		final: `{"type":"array","items":{"type":"string"}}`,
		want:  "agentloop: the request's final schema: the root: the schema itself is not an object",
	}, {
		name: "a root that is one $ref, as a schema generator writes it",
		final: `{"$ref":"#/$defs/reply","$defs":{"reply":{"type":"object",` +
			`"properties":{"answer":{"type":"string"}},"required":["answer"],"additionalProperties":false}}}`,
		want: "agentloop: the request's final schema: the root: the schema itself is a $ref, not an object",
	}} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, s, AnthropicMessages, 1)
			f.req.Final = json.RawMessage(c.final)
			result, err := Run(context.Background(), f.req)
			if err == nil {
				t.Fatalf("the request ran, with result %+v", result)
			}
			if err.Error() != c.want {
				t.Errorf("the error is\n%q\nwant\n%q", err, c.want)
			}
			if !reflect.DeepEqual(result, Result{}) {
				t.Errorf("the result is %+v, want nothing", result)
			}
		})
	}
	if n := len(s.requests()); n != 0 {
		t.Errorf("%d model calls were made, want none: a schema the provider cannot enforce is never sent", n)
	}
}

// strictRun is a Final schema inside the subset — a nested object, an array of objects, an enum
// and a format — and the reply it asks for.
const (
	strictRunSchema = `{"type":"object","properties":{` +
		`"kind":{"type":"string","enum":["answered","not_answered"]},` +
		`"text":{"type":"string"},` +
		`"steps":{"type":"array","items":{"type":"object",` +
		`"properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}},` +
		`"seen":{"type":"object","properties":{"at":{"type":"string","format":"date-time"}},` +
		`"required":["at"],"additionalProperties":false}},` +
		`"required":["kind","text","steps","seen"],"additionalProperties":false}`
	strictRunAnswer = `{"kind":"answered","text":"plum","steps":[{"name":"read"}],"seen":{"at":"2026-11-07T00:00:00Z"}}`
)

// A Final schema inside the subset is a run like any other: the call is made, the schema rides to
// the provider as it was written, and the reply comes back as the object.
func TestAStrictFinalSchemaRuns(t *testing.T) {
	t.Parallel()
	s := newStandIn(t, anthropicStream("end_turn", anthropicUsage{Input: 9, Output: 12}, anthropicText(strictRunAnswer)))
	f := newFixture(t, s, AnthropicMessages, 1)
	f.req.Final = json.RawMessage(strictRunSchema)
	result, err := Run(context.Background(), f.req)
	if err != nil {
		t.Fatal(err)
	}
	if result.Fault != "" {
		t.Fatalf("fault %q: %s", result.Fault, result.Detail)
	}
	if !sameJSON(t, result.Value, []byte(strictRunAnswer)) {
		t.Errorf("the value is %s, want %s", result.Value, strictRunAnswer)
	}
	got := s.requests()
	if len(got) != 1 {
		t.Fatalf("%d model calls, want 1", len(got))
	}
	var body struct {
		OutputConfig struct {
			Format struct {
				Schema json.RawMessage `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	if err := json.Unmarshal(got[0].body, &body); err != nil {
		t.Fatal(err)
	}
	if schema := body.OutputConfig.Format.Schema; !sameJSON(t, schema, []byte(strictRunSchema)) {
		t.Errorf("the call's output_config format schema is %s, want the request's %s", schema, strictRunSchema)
	}
}

// Every shape the subset allows is accepted, including the ones no caller in this repository
// writes yet: a definition reached through a $ref, a definition reached through two, a
// definition below the root beside one of the same name at the root, a definition that names the
// node whose $defs holds it, an empty object, and the annotations that constrain nothing.
func TestTheStrictSubsetAcceptsWhatBothProvidersEnforce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		final string
	}{{
		name: "a definition reached through a $ref",
		final: `{"type":"object","title":"A plan","properties":{"step":{"$ref":"#/$defs/step","description":"the one step"}},` +
			`"required":["step"],"additionalProperties":false,"$defs":{"step":{"type":"object",` +
			`"properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}}}`,
	}, {
		name: "the same definition named twice",
		final: `{"type":"object","properties":{"first":{"$ref":"#/$defs/step"},"second":{"$ref":"#/$defs/step"}},` +
			`"required":["first","second"],"additionalProperties":false,"$defs":{"step":{"type":"object",` +
			`"properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}}}`,
	}, {
		name: "a definition below the root that names the root's definition of the same name",
		// The $ref names the root's y, a string, and not the y it sits in, so it is no
		// recursive schema.
		final: `{"type":"object","properties":{"a":{"type":"object","additionalProperties":false,` +
			`"$defs":{"y":{"type":"object","properties":{"c":{"$ref":"#/$defs/y"}},"required":["c"],"additionalProperties":false}}}},` +
			`"required":["a"],"additionalProperties":false,"$defs":{"y":{"type":"string"}}}`,
	}, {
		name: "a definition that names the node whose $defs holds it",
		// n names no property, so no instance of it holds anything: a definition is not
		// inside the node whose $defs holds it, and d naming n is no recursive schema.
		final: `{"type":"object","properties":{"p":{"$ref":"#/$defs/n/$defs/d"}},"required":["p"],` +
			`"additionalProperties":false,"$defs":{"n":{"type":"object","properties":{},"additionalProperties":false,` +
			`"$defs":{"d":{"type":"object","properties":{"q":{"$ref":"#/$defs/n"}},"required":["q"],"additionalProperties":false}}}}}`,
	}, {
		name: "an object that names no property",
		final: `{"type":"object","properties":{"free":{"type":"object","additionalProperties":false}},` +
			`"required":["free"],"additionalProperties":false}`,
	}, {
		name: "an enum of plain values of each kind",
		final: `{"type":"object","properties":{"level":{"type":"integer","enum":[1,2,3]},` +
			`"ok":{"type":"boolean"},"nothing":{"type":"null"},` +
			`"flag":{"type":"boolean","enum":[true,false]},"none":{"type":"null","enum":[null]},` +
			`"tags":{"type":"array","items":{"type":"string","enum":["red","green"]}}},` +
			`"required":["level","ok","nothing","flag","none","tags"],"additionalProperties":false}`,
	}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if err := strictFinal(json.RawMessage(c.final)); err != nil {
				t.Errorf("the schema was refused: %v", err)
			}
		})
	}
}

// chainLinks is n definitions, link0 to link(n-1), each of which names the next twice, and link
// n, the last link, whose schema is last: a walk that went on at every $ref each time it met one
// would read the last link 2^n times.
func chainLinks(n int, last string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `"link%d":{"type":"object","properties":{"a":{"$ref":"#/$defs/link%d"},"b":{"$ref":"#/$defs/link%d"}},`+
			`"required":["a","b"],"additionalProperties":false},`, i, i+1, i+1)
	}
	fmt.Fprintf(&b, `"link%d":%s`, n, last)
	return b.String()
}

// chainSchema is a Final schema whose one property names link0, the first of a chain of n links
// (chainLinks) the last of which is a string, with extra, more definitions, after them.
func chainSchema(n int, extra string) string {
	return `{"type":"object","properties":{"first":{"$ref":"#/$defs/link0"}},"required":["first"],` +
		`"additionalProperties":false,"$defs":{` + chainLinks(n, `{"type":"string"}`) + extra + `}}`
}

// schemaNodes is how many schema nodes schema holds, counted from its JSON alone: the root, and
// each object at a value of properties, at items and at a value of $defs. A $ref is no way into a
// node here, so each node counts once however many $refs name it.
func schemaNodes(t *testing.T, schema string) int {
	t.Helper()
	var root any
	if err := json.Unmarshal([]byte(schema), &root); err != nil {
		t.Fatalf("the fixture is no JSON: %v", err)
	}
	var count func(node any) int
	count = func(node any) int {
		m, ok := node.(map[string]any)
		if !ok {
			return 0
		}
		n := 1 + count(m["items"])
		for _, keyword := range []string{"properties", "$defs"} {
			members, _ := m[keyword].(map[string]any)
			for _, member := range members {
				n += count(member)
			}
		}
		return n
	}
	return count(root)
}

// A chain of definitions each of which names the next twice is walked once for each definition,
// not once for each way through it: the walk checks each node of the schema once, as many nodes as
// the schema holds, for two links and for twenty-four, which a walk that went on at every $ref
// each time would read 2^24 times over. Both get the verdict two links get, accepted, or refused
// with the same error where a definition after the chain is out of the subset.
func TestAChainOfDefinitionsIsWalkedOnceForEachDefinition(t *testing.T) {
	t.Parallel()
	// The root, first, the three links and their four properties.
	if n := schemaNodes(t, chainSchema(2, "")); n != 9 {
		t.Fatalf("a chain of 2 links holds %d schema nodes by schemaNodes' count, want 9", n)
	}
	for _, c := range []struct {
		name  string
		extra string
		want  string
	}{
		{name: "a chain inside the subset"},
		{name: "a chain with a definition out of the subset after it",
			extra: `,"unused":{"type":"string","minLength":1}`, want: `$defs.unused: unsupported keyword "minLength"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			for _, n := range []int{2, 24} {
				schema := chainSchema(n, c.extra)
				var s strictSchema
				err := s.walk(json.RawMessage(schema))
				got := ""
				if err != nil {
					got = err.Error()
				}
				if got != c.want {
					t.Errorf("a chain of %d links gets the error %q, want %q", n, got, c.want)
				}
				// Fatal, so a walk that went on at every $ref fails here at two links and is
				// never made to walk twenty-four.
				if want := schemaNodes(t, schema); s.checked != want {
					t.Fatalf("a chain of %d links had %d nodes checked, want %d: each node of the schema once", n, s.checked, want)
				}
			}
		})
	}
}

// heldChainSchema is a Final schema whose property first names link0, the first of a chain of n
// links (chainLinks) the last of which names d, a definition the root's property z holds, and d
// names z. z names no property, so no instance of it holds anything, and the schema is not
// recursive, though a walk that took the definitions of z for nodes inside z would come to d
// again while it was inside d.
func heldChainSchema(n int) string {
	return `{"type":"object","properties":{"first":{"$ref":"#/$defs/link0"},` +
		`"z":{"type":"object","properties":{},"additionalProperties":false,"$defs":{"d":{"type":"object",` +
		`"properties":{"to":{"$ref":"#/properties/z"}},"required":["to"],"additionalProperties":false}}}},` +
		`"required":["first","z"],"additionalProperties":false,"$defs":{` +
		chainLinks(n, `{"type":"object","properties":{"to":{"$ref":"#/properties/z/$defs/d"}},`+
			`"required":["to"],"additionalProperties":false}`) + `}}`
}

// A chain of definitions each of which names the next twice is walked once for each definition
// also where its last link names a definition that names the node holding it: the walk checks
// each node of the schema once, as many nodes as the schema holds, for two links and for
// twenty-four, which a walk that read the chain again each time it came to it would read 2^24
// times over, and accepts both.
func TestAChainThatEndsAtADefinitionNamingItsHolderIsWalkedOnceForEachDefinition(t *testing.T) {
	t.Parallel()
	for _, n := range []int{2, 24} {
		schema := heldChainSchema(n)
		var s strictSchema
		err := s.walk(json.RawMessage(schema))
		if err != nil {
			t.Errorf("a chain of %d links was refused: %v", n, err)
		}
		// Fatal, so a walk that read the chain again at every $ref fails here at two links and
		// is never made to walk twenty-four.
		if want := schemaNodes(t, schema); s.checked != want {
			t.Fatalf("a chain of %d links had %d nodes checked, want %d: each node of the schema once", n, s.checked, want)
		}
	}
}

// A schema that is no JSON object at all is refused before anything is read out of it.
func TestAFinalThatIsNoSchemaIsRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		final string
		want  string
	}{
		{name: "a fragment", final: `{"type":"object",`, want: "unexpected end of JSON input"},
		{name: "a string", final: `"an object"`, want: "the root: not a JSON object"},
		{name: "a boolean schema", final: `true`, want: "the root: not a JSON object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := strictFinal(json.RawMessage(c.final))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the error is %v, want %q in it", err, c.want)
			}
		})
	}
}

// A member that names no keyword is refused by name at the JSON path of the node that holds it,
// at the root and in a nested property alike, and a union keyword is refused in its own words,
// which say what a node of a Final schema takes instead.
func TestAnUnknownSchemaMemberIsRefusedWithItsPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		final string
		want  string
	}{{
		name: "pattern at the root",
		final: `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"],` +
			`"additionalProperties":false,"pattern":"^a"}`,
		want: `the root: unsupported keyword "pattern"`,
	}, {
		name: "minLength in a nested property",
		final: `{"type":"object","properties":{"seen":{"type":"object",` +
			`"properties":{"by":{"type":"string","minLength":1}},"required":["by"],"additionalProperties":false}},` +
			`"required":["seen"],"additionalProperties":false}`,
		want: `properties.seen.properties.by: unsupported keyword "minLength"`,
	}, {
		name: "oneOf",
		final: `{"type":"object","properties":{"needs":{"oneOf":[{"type":"string"},{"type":"null"}]}},` +
			`"required":["needs"],"additionalProperties":false}`,
		want: "properties.needs: an oneOf union (a node of a Final schema takes one type)",
	}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			err := strictFinal(json.RawMessage(c.final))
			if err == nil || err.Error() != c.want {
				t.Errorf("the error is %v, want %q", err, c.want)
			}
		})
	}
}

// strict.go holds no part of a schema in a value of no type: no identifier any, no empty
// interface and no map whose value is either, so each keyword is read into a field of the type it
// takes or refused, and none is read as whatever JSON value it happens to be.
func TestStrictGoHoldsNoUntypedSchemaNode(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "strict.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	untyped := func(e ast.Expr) bool {
		switch e := e.(type) {
		case *ast.Ident:
			return e.Name == "any"
		case *ast.InterfaceType:
			return e.Methods == nil || len(e.Methods.List) == 0
		}
		return false
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.MapType:
			if untyped(n.Value) {
				t.Errorf("%s: a map whose value is untyped", fset.Position(n.Pos()))
				return false
			}
		case *ast.Ident:
			if untyped(n) {
				t.Errorf("%s: the identifier any", fset.Position(n.Pos()))
			}
		case *ast.InterfaceType:
			if untyped(n) {
				t.Errorf("%s: an empty interface", fset.Position(n.Pos()))
			}
		}
		return true
	})
}

// schemaNode has a field for each keyword of strictKeywords and for no other name, so the list
// and the struct that reads a node say the same: a keyword with no field would be refused as
// unknown, and a field with no keyword would read a member the list does not allow.
func TestTheSchemaNodeHasAFieldForEachKeyword(t *testing.T) {
	t.Parallel()
	var names []string
	node := reflect.TypeFor[schemaNode]()
	for i := range node.NumField() {
		field := node.Field(i)
		if !field.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" {
			name = field.Name
		}
		names = append(names, name)
	}
	for _, name := range names {
		if !slices.Contains(strictKeywords, name) {
			t.Errorf("schemaNode reads %q, which is no keyword of strictKeywords", name)
		}
	}
	for _, keyword := range strictKeywords {
		if !slices.Contains(names, keyword) {
			t.Errorf("strictKeywords holds %q, which no field of schemaNode reads", keyword)
		}
	}
}
