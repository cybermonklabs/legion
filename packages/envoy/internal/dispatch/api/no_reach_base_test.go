package api

import (
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/testprereq"
)

// removedOnPurpose is each part of the fork point's API that a change took away on purpose, with
// the reason or the pull request that did: a person's decision that the regression the test below
// would report is none. A key names the part as the test's failure names it: `<METHOD> <path>` for
// an operation, with a space and `<in> <name>` for one of its parameters, ` body` for its request
// body or ` <status>` for one of its answers; `<Schema>` for a component schema; and
// `<Schema>.<field>` for one of its fields. An entry is read before each failure the test would
// report about that part, and an entry that names nothing the fork point served is logged as one
// that can come out, never failed: once the change it was written for merges, every later fork
// point is past it, and a failure there would fail every merge group until another change took
// the entry out.
var removedOnPurpose = map[string]string{}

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
// The fork point's document is read from the repository's history, so the test needs a checkout
// that holds the named commit, which no build of an older server needs: it carries no build tag,
// and envoy-go-race-api, which runs this package, fetches the commit and names it before its test
// step. Without BASELINE_SHA it skips off GitHub Actions and fails on it (testprereq.Require).
// removedOnPurpose waives a part a change took away on purpose.
func TestNoRouteOrFieldTheForkPointServedIsGone(t *testing.T) {
	t.Parallel()
	testprereq.Require(t, strings.TrimSpace(os.Getenv(testbaseline.Variable)) != "", "envoy-go-race-api",
		"%s must name the fork point, whose committed OpenAPI document this test reads", testbaseline.Variable)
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
	logWaiversPastTheForkPoint(t, base)
	// regressed reports what a part of the fork point's API lost, unless removedOnPurpose names it.
	regressed := func(part, format string, args ...any) {
		t.Helper()
		if _, waived := removedOnPurpose[part]; !waived {
			t.Errorf(format, args...)
		}
	}

	table := map[string]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		table[strings.ToLower(route.Method)+" "+route.Pattern] = true
	}
	for path, operations := range base.paths {
		for method, served := range operations {
			name := strings.ToUpper(method) + " " + path
			if !table[method+" "+path] {
				regressed(name, "%s was a route of the fork point's table and is no route of this one", name)
			}
			answered, held := now.paths[path][method]
			if !held {
				regressed(name, "%s was served at the fork point and this build's document declares no such operation", name)
				continue
			}
			for parameter, shape := range served.parameters {
				switch current, declared := answered.parameters[parameter]; {
				case !declared:
					regressed(name+" "+parameter, "%s took the parameter %s at the fork point and takes it no longer", name, parameter)
				case current != shape:
					regressed(name+" "+parameter, "%s's parameter %s was %s at the fork point and is %s now", name, parameter, shape, current)
				}
			}
			if served.body != answered.body {
				regressed(name+" body", "%s took the body %s at the fork point and takes %s now", name, served.body, answered.body)
			}
			for status, shape := range served.responses {
				switch current, declared := answered.responses[status]; {
				case !declared:
					regressed(name+" "+status, "%s answered %s at the fork point and declares no such answer now", name, status)
				case current != shape:
					regressed(name+" "+status, "%s's %s answer was %s at the fork point and is %s now", name, status, shape, current)
				}
			}
		}
	}
	for name, declared := range base.schemas {
		answered, held := now.schemas[name]
		if !held {
			regressed(name, "the schema %s was declared at the fork point and is declared no longer", name)
			continue
		}
		if len(declared.properties) == 0 && declared.whole != answered.whole {
			regressed(name, "the schema %s was %s at the fork point and is %s now", name, declared.whole, answered.whole)
		}
		for field, shape := range declared.properties {
			switch current, kept := answered.properties[field]; {
			case !kept:
				regressed(name+"."+field, "%s.%s was a field at the fork point and has disappeared", name, field)
			case current != shape:
				regressed(name+"."+field, "%s.%s was %s at the fork point and is %s now", name, field, shape, current)
			}
		}
		for _, field := range declared.required {
			if !slices.Contains(answered.required, field) {
				regressed(name+"."+field, "%s.%s was required at the fork point and is required no longer", name, field)
			}
		}
	}
}

// logWaiversPastTheForkPoint logs each entry of removedOnPurpose that names no part of the fork
// point's document base: an operation, one of its parameters, its body or one of its answers, a
// schema, or one of its fields or required fields. Such an entry waives nothing any more, because
// the fork point has moved past the change it was written for, so it can come out of the list. A
// key is registered for every part the test can report a failure under, so every failure can be
// waived: an operation's body whether or not the fork point declared one.
func logWaiversPastTheForkPoint(t *testing.T, base servedDocument) {
	t.Helper()
	served := map[string]bool{}
	for path, operations := range base.paths {
		for method, operation := range operations {
			name := strings.ToUpper(method) + " " + path
			served[name] = true
			for parameter := range operation.parameters {
				served[name+" "+parameter] = true
			}
			served[name+" body"] = true
			for status := range operation.responses {
				served[name+" "+status] = true
			}
		}
	}
	for name, schema := range base.schemas {
		served[name] = true
		for field := range schema.properties {
			served[name+"."+field] = true
		}
		for _, field := range schema.required {
			served[name+"."+field] = true
		}
	}
	for part, why := range removedOnPurpose {
		if !served[part] {
			t.Logf("removedOnPurpose waives %s (%s), which the fork point did not serve: the entry can come out", part, why)
		}
	}
}

// servedDocument is an OpenAPI document as this test compares two of them: each operation's
// parameters, body and answers, and each schema's fields, every one as its shape.
type servedDocument struct {
	paths   map[string]map[string]servedOperation
	schemas map[string]servedSchema
}

// servedOperation is one method of one path: its parameters by "<in> <name>", its request body's
// shape, and its answers' shapes by status.
type servedOperation struct {
	parameters map[string]string
	body       string
	responses  map[string]string
}

// servedSchema is one component schema: the shape of each field, the fields it requires, and
// the shape of the whole schema, which is what a schema of no fields is compared by.
type servedSchema struct {
	properties map[string]string
	required   []string
	whole      string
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
			read := servedOperation{parameters: map[string]string{}, responses: map[string]string{}}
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
		read := servedSchema{properties: map[string]string{}, required: schema.Required, whole: schemaShape(t, body)}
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
// cmd/dispatch's older-build census tool reads the commit it builds.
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
