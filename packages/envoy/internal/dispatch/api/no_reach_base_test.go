//go:build basebuild

package api

import (
	"encoding/json"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

// TestNoRouteOrFieldTheForkPointServedIsGone is the half of c-no-regression that needs the build
// before this child: every route the table held at the fork point, and every field of every shape
// it declared, read against what this build's table answers.
//
// The fork point is the commit BASELINE_SHA names (testbaseline.Commit): `git merge-base
// origin/main HEAD` for a branch that lands on main, the parent's head for a child stacked on it.
// What it served is the OpenAPI document it committed (OpenAPIDocumentPath), which is the render
// of its route table: a document that differs from its render fails declaredShapesUnchanged at
// the commit that wrote it. This build's side is the render of its own table, taken now, so
// nothing committed beside this test can stand in for what the table answers. A route of the
// fork point that this table no longer serves fails here, and so does a schema, a field or a
// query parameter it no longer declares, a field that is no longer required, and any of them
// whose shape moved. A route, a schema or a field this child added is no regression and is not
// read.
//
// A fork point from before the testhooks tag held the test hooks in its public document, each
// operation marked x-test-hook; they now have a document of their own, which only the testhooks
// build renders (OpenAPITestHooksDocumentPath). So each operation the fork point marked, and each
// schema only those operations reached, is read against that document where this build has it, held
// to everything above as a route is, and is skipped, counted in the log, where it has none: the
// production build serves no hook.
//
// It runs under the build tag `basebuild` because it reads the repository's history: a checkout
// that does not hold the named commit (a shallow clone, an archive) has nothing to read, which is
// the reason cmd/dispatch's older-build test reads its base the same way.
func TestNoRouteOrFieldTheForkPointServedIsGone(t *testing.T) {
	t.Parallel()
	root := gitOutput(t, ".", "rev-parse", "--show-toplevel")
	commit := testbaseline.Commit(t)
	base := decodeServedDocument(t, "the fork point's document", []byte(gitOutput(t, root, "show", commit+":"+OpenAPIDocumentPath)))
	now := decodeServedDocument(t, "this build's render", renderOpenAPI(t, apiV1))
	t.Logf("the fork point is %s: %d paths and %d schemas, against %d paths and %d schemas now",
		commit, len(base.paths), len(base.schemas), len(now.paths), len(now.schemas))
	if len(base.paths) < 100 || len(base.schemas) < 100 {
		t.Fatalf("the fork point's document holds %d paths and %d schemas, which is too few to be the document",
			len(base.paths), len(base.schemas))
	}

	var hooks *servedDocument
	if openAPIHookDocuments > 0 {
		rendered := decodeServedDocument(t, "this build's test hooks' document", renderOpenAPIAt(t, OpenAPITestHooksDocumentPath))
		hooks = &rendered
	}
	hookOnly := base.hookOnlySchemas()
	skippedOperations, skippedSchemas := 0, 0
	table := map[string]bool{}
	for _, route := range (&server{deps: everyRouteDeps()}).routes() {
		table[strings.ToLower(route.Method)+" "+route.Pattern] = true
	}
	for path, operations := range base.paths {
		for method, served := range operations {
			name := strings.ToUpper(method) + " " + path
			current := now
			if served.testHook {
				if hooks == nil {
					skippedOperations++
					continue
				}
				current = *hooks
			}
			if !table[method+" "+path] {
				t.Errorf("%s was a route of the fork point's table and is no route of this one", name)
			}
			answered, held := current.paths[path][method]
			if !held {
				t.Errorf("%s was served at the fork point and this build's document declares no such operation", name)
				continue
			}
			for parameter, shape := range served.parameters {
				switch current, declared := answered.parameters[parameter]; {
				case !declared:
					t.Errorf("%s took the parameter %s at the fork point and takes it no longer", name, parameter)
				case current != shape:
					t.Errorf("%s's parameter %s was %s at the fork point and is %s now", name, parameter, shape, current)
				}
			}
			if served.body != answered.body {
				t.Errorf("%s took the body %s at the fork point and takes %s now", name, served.body, answered.body)
			}
			for status, shape := range served.responses {
				switch current, declared := answered.responses[status]; {
				case !declared:
					t.Errorf("%s answered %s at the fork point and declares no such answer now", name, status)
				case current != shape:
					t.Errorf("%s's %s answer was %s at the fork point and is %s now", name, status, shape, current)
				}
			}
		}
	}
	for name, declared := range base.schemas {
		current := now
		if hookOnly[name] {
			if hooks == nil {
				skippedSchemas++
				continue
			}
			current = *hooks
		}
		answered, held := current.schemas[name]
		if !held {
			t.Errorf("the schema %s was declared at the fork point and is declared no longer", name)
			continue
		}
		if len(declared.properties) == 0 && declared.whole != answered.whole {
			t.Errorf("the schema %s was %s at the fork point and is %s now", name, declared.whole, answered.whole)
		}
		for field, shape := range declared.properties {
			switch current, kept := answered.properties[field]; {
			case !kept:
				t.Errorf("%s.%s was a field at the fork point and has disappeared", name, field)
			case current != shape:
				t.Errorf("%s.%s was %s at the fork point and is %s now", name, field, shape, current)
			}
		}
		for _, field := range declared.required {
			if !slices.Contains(answered.required, field) {
				t.Errorf("%s.%s was required at the fork point and is required no longer", name, field)
			}
		}
	}
	if skippedOperations > 0 || skippedSchemas > 0 {
		t.Logf("this build renders no test hooks' document, so %d operations the fork point marked x-test-hook "+
			"and %d schemas only they reached were not read", skippedOperations, skippedSchemas)
	}
}

// servedDocument is an OpenAPI document as this test compares two of them: each operation's
// parameters, body and answers, and each schema's fields, every one as its shape.
type servedDocument struct {
	paths   map[string]map[string]servedOperation
	schemas map[string]servedSchema
}

// servedOperation is one method of one path: its parameters by "<in> <name>", its request body's
// shape, and its answers' shapes by status; whether it is marked x-test-hook; and the schemas it
// refers to.
type servedOperation struct {
	parameters map[string]string
	body       string
	responses  map[string]string
	testHook   bool
	refs       []string
}

// servedSchema is one component schema: the shape of each field, the fields it requires, and
// the shape of the whole schema, which is what a schema of no fields is compared by; and the
// schemas it refers to.
type servedSchema struct {
	properties map[string]string
	required   []string
	whole      string
	refs       []string
}

// servedSchemaRef is a reference to a component schema, as an emitted document writes one.
var servedSchemaRef = regexp.MustCompile(`"\$ref":\s*"#/components/schemas/([^"]+)"`)

// servedRefs are the names of the component schemas a schema or an operation refers to.
func servedRefs(raw json.RawMessage) []string {
	var names []string
	for _, match := range servedSchemaRef.FindAllSubmatch(raw, -1) {
		names = append(names, string(match[1]))
	}
	return names
}

// hookOnlySchemas names each schema of the document that its operations marked x-test-hook reach,
// through every reference on the way, and no other operation reaches.
func (d servedDocument) hookOnlySchemas() map[string]bool {
	hook, public := map[string]bool{}, map[string]bool{}
	var reach func(name string, into map[string]bool)
	reach = func(name string, into map[string]bool) {
		if into[name] {
			return
		}
		into[name] = true
		for _, next := range d.schemas[name].refs {
			reach(next, into)
		}
	}
	for _, operations := range d.paths {
		for _, operation := range operations {
			into := public
			if operation.testHook {
				into = hook
			}
			for _, name := range operation.refs {
				reach(name, into)
			}
		}
	}
	only := map[string]bool{}
	for name := range hook {
		if !public[name] {
			only[name] = true
		}
	}
	return only
}

// decodeServedDocument reads one OpenAPI document into the shapes it declares.
func decodeServedDocument(t *testing.T, what string, document []byte) servedDocument {
	t.Helper()
	var raw struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(document, &raw); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	served := servedDocument{paths: map[string]map[string]servedOperation{}, schemas: map[string]servedSchema{}}
	for path, operations := range raw.Paths {
		served.paths[path] = map[string]servedOperation{}
		for method, body := range operations {
			var operation struct {
				TestHook   bool `json:"x-test-hook"`
				Parameters []struct {
					Name   string          `json:"name"`
					In     string          `json:"in"`
					Schema json.RawMessage `json:"schema"`
				} `json:"parameters"`
				RequestBody *struct {
					Content map[string]struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
				Responses map[string]struct {
					Content map[string]struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			}
			if err := json.Unmarshal(body, &operation); err != nil {
				t.Fatalf("decode %s %s of %s: %v", method, path, what, err)
			}
			read := servedOperation{parameters: map[string]string{}, responses: map[string]string{}, testHook: operation.TestHook, refs: servedRefs(body)}
			for _, parameter := range operation.Parameters {
				read.parameters[parameter.In+" "+parameter.Name] = schemaShape(t, parameter.Schema)
			}
			if operation.RequestBody != nil {
				read.body = schemaShape(t, operation.RequestBody.Content["application/json"].Schema)
			}
			for status, response := range operation.Responses {
				read.responses[status] = schemaShape(t, response.Content["application/json"].Schema)
			}
			served.paths[path][method] = read
		}
	}
	for name, body := range raw.Components.Schemas {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		}
		if err := json.Unmarshal(body, &schema); err != nil {
			t.Fatalf("decode the schema %s of %s: %v", name, what, err)
		}
		read := servedSchema{properties: map[string]string{}, required: schema.Required, whole: schemaShape(t, body), refs: servedRefs(body)}
		for field, shape := range schema.Properties {
			read.properties[field] = schemaShape(t, shape)
		}
		served.schemas[name] = read
	}
	return served
}

// schemaShape is a JSON schema as its shape: the schema with every description taken out, in
// the one spelling json.Marshal gives it (object keys sorted). A description is prose about a
// field and no part of what a reader of it decodes, so rewording one is no change of shape.
func schemaShape(t *testing.T, schema json.RawMessage) string {
	t.Helper()
	if len(schema) == 0 {
		return "none"
	}
	var value any
	if err := json.Unmarshal(schema, &value); err != nil {
		t.Fatalf("decode a schema: %v", err)
	}
	var strip func(any) any
	strip = func(value any) any {
		switch typed := value.(type) {
		case map[string]any:
			delete(typed, "description")
			for key, inner := range typed {
				typed[key] = strip(inner)
			}
		case []any:
			for index, inner := range typed {
				typed[index] = strip(inner)
			}
		}
		return value
	}
	shape, err := json.Marshal(strip(value))
	if err != nil {
		t.Fatalf("encode a schema's shape: %v", err)
	}
	return string(shape)
}

// gitOutput runs one git command in dir and answers what it printed, trimmed, as
// cmd/dispatch's older-build test reads the commit it builds.
func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}
