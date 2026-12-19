package contracttest_test

//ci:reads packages/test-fixtures/testdata/cases/answer-route.json TestAnswerRoutesAsTheSharedRouteTableSays reads it through contracttest.Cases, by its path from the repository's root
//ci:reads packages/test-fixtures/testdata/cases/integer-bounds-and-null-lists.json TestIntegerBoundsAndNullListsAsSharedCases reads it through contracttest.Cases, by its path from the repository's root

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/contracttest"
	"github.com/sjawhar/envoy/contracttest/internal/fixturedoc"
)

// The rows of contracttest.Answer read the fixture contract, the document of the contracts-fixture
// entry of the fixture register, which fixturedoc builds here in this process, as the entry's
// emitter step writes it: an open answer (Thing, GET /things/{id}), a closed one (Receipt, POST
// /things), an open set (Thing.state), a no-content answer (DELETE /things/{id}) and a text/plain
// one (GET /things/{id}/note). The TypeScript twin of these rows is the answer table of
// packages/test-fixtures/src/contracts.test.ts.

// fixtureDocument is the fixture contract's document.
func fixtureDocument(t *testing.T) []byte {
	t.Helper()
	document, err := fixturedoc.Document()
	if err != nil {
		t.Fatalf("build the fixture contract: %v", err)
	}
	return document
}

// failures is a testing.TB that records what Answer fails with instead of failing the test, so a
// row can assert that Answer fails and on what.
type failures struct {
	testing.TB
	messages []string
}

func (f *failures) Helper() {}

func (f *failures) Errorf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}

func (f *failures) Fatalf(format string, args ...any) {
	f.messages = append(f.messages, fmt.Sprintf(format, args...))
}

// answer runs Answer on body through a failures of its own, and returns what it failed with.
func answer(t *testing.T, document []byte, method, path string, status int, body string) []string {
	t.Helper()
	recorded := &failures{TB: t}
	contracttest.Answer(recorded, document, method, path, status, []byte(body))
	return recorded.messages
}

// takes fails t where Answer failed on body.
func takes(t *testing.T, document []byte, method, path string, status int, body string) {
	t.Helper()
	if failed := answer(t, document, method, path, status, body); len(failed) > 0 {
		t.Errorf("Answer refused %s %s %d %q:\n%s", method, path, status, body, strings.Join(failed, "\n"))
	}
}

// refuses fails t unless Answer failed on body once, with a message holding each of named.
func refuses(t *testing.T, document []byte, method, path string, status int, body string, named ...string) {
	t.Helper()
	failed := answer(t, document, method, path, status, body)
	if len(failed) != 1 {
		t.Fatalf("Answer failed %d times on %s %s %d %q, want once: %q", len(failed), method, path, status, body, failed)
	}
	for _, name := range named {
		if !strings.Contains(failed[0], name) {
			t.Errorf("Answer's failure on %s %s %d %q does not name %s:\n%s", method, path, status, body, name, failed[0])
		}
	}
}

func TestAnswerTakesAMemberAnOpenSchemaDoesNotDeclare(t *testing.T) {
	document := fixtureDocument(t)
	takes(t, document, http.MethodGet, "/things/first", http.StatusOK,
		`{"id": "first", "count": 1, "state": "new", "label": {"key": "colour"}, "added": true}`)
}

// The negative control: Answer with a helper that removes additionalProperties before it checks
// takes the added member, and this row fails.
func TestAnswerRefusesAMemberAClosedSchemaDoesNotDeclareNamingIt(t *testing.T) {
	document := fixtureDocument(t)
	takes(t, document, http.MethodPost, "/things", http.StatusCreated, `{"id": "receipt", "label": {"key": "colour"}}`)
	refuses(t, document, http.MethodPost, "/things", http.StatusCreated,
		`{"id": "receipt", "label": {"key": "colour"}, "added": true}`, "'added'")
	// Label is closed in the open answer too, as the document states it.
	refuses(t, document, http.MethodGet, "/things/first", http.StatusOK,
		`{"id": "first", "count": 1, "state": "new", "label": {"key": "colour", "added": 1}}`, "/label", "'added'")
}

func TestAnswerRefusesAMissingOrMistypedMemberNamingIt(t *testing.T) {
	document := fixtureDocument(t)
	for _, row := range []struct {
		name, method, path string
		status             int
		body               string
		named              []string
	}{
		{"the open schema's missing member", http.MethodGet, "/things/first", http.StatusOK,
			`{"id": "first", "state": "new"}`, []string{"'count'"}},
		{"the open schema's mistyped member", http.MethodGet, "/things/first", http.StatusOK,
			`{"id": "first", "count": "one", "state": "new"}`, []string{"/count", "integer"}},
		{"the closed schema's missing member", http.MethodPost, "/things", http.StatusCreated,
			`{"label": {"key": "colour"}}`, []string{"'id'"}},
		{"the closed schema's mistyped member", http.MethodPost, "/things", http.StatusCreated,
			`{"id": 7, "label": {"key": "colour"}}`, []string{"/id", "string"}},
		{"a member's missing member", http.MethodPost, "/things", http.StatusCreated,
			`{"id": "receipt", "label": {}}`, []string{"/label", "'key'"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			refuses(t, document, row.method, row.path, row.status, row.body, row.named...)
		})
	}
}

func TestAnswerTakesAValueOfAnOpenSetItsListDoesNotName(t *testing.T) {
	document := fixtureDocument(t)
	takes(t, document, http.MethodGet, "/things/first", http.StatusOK, `{"id": "first", "count": 1, "state": "archived"}`)
	refuses(t, document, http.MethodGet, "/things/first", http.StatusOK, `{"id": "first", "count": 1, "state": 2}`, "/state", "string")
}

func TestAnswerTakesNoBodyWhereTheResponseDeclaresNoContent(t *testing.T) {
	document := fixtureDocument(t)
	takes(t, document, http.MethodDelete, "/things/first", http.StatusNoContent, "")
	refuses(t, document, http.MethodDelete, "/things/first", http.StatusNoContent, "{}", "204", "no content", "2 bytes")
}

// The note is text/plain, a type the document declares: Answer reads the body as text and holds it
// to its schema, a string, and does not read it as JSON, which "a note" is not, nor as an answer
// with no content, which takes no body.
func TestAnswerChecksANonJSONAnswerByItsMediaType(t *testing.T) {
	document := fixtureDocument(t)
	takes(t, document, http.MethodGet, "/things/first/note", http.StatusOK, "a note")
	refuses(t, document, http.MethodGet, "/things/first/note", http.StatusOK, "\xff\xfe", "text/plain", "no UTF-8 text")
	refuses(t, document, http.MethodGet, "/things/first/note", http.StatusOK, "", "text/plain", "no body")
	// A JSON answer is read as JSON: the same text is no JSON.
	refuses(t, document, http.MethodGet, "/things/first", http.StatusOK, "a note", "application/json", "no JSON")
}

func TestAnswerFailsOnAnUnknownOperationNamingIt(t *testing.T) {
	document := fixtureDocument(t)
	refuses(t, document, http.MethodPut, "/things/first", http.StatusOK, "{}", "PUT /things/first", "200")
	refuses(t, document, http.MethodGet, "/nowhere", http.StatusOK, "{}", "GET /nowhere", "200")
}

func TestAnswerFailsOnAnUnknownStatusNamingIt(t *testing.T) {
	document := fixtureDocument(t)
	refuses(t, document, http.MethodGet, "/things/first", http.StatusNotFound, "{}", "GET /things/first", "404")
}

// A request to a concrete path is on the template with a literal segment where another holds a
// parameter: the fixture contract with GET /things/latest beside GET /things/{id}, which answers a
// Receipt, holds an answer to /things/latest to the closed Receipt, not to the open Thing.
func TestAnswerHoldsAPathToALiteralTemplateBeforeAParameterizedOne(t *testing.T) {
	var document map[string]any
	if err := json.Unmarshal(fixtureDocument(t), &document); err != nil {
		t.Fatal(err)
	}
	paths := document["paths"].(map[string]any)
	created := paths["/things"].(map[string]any)["post"].(map[string]any)["responses"].(map[string]any)["201"]
	paths["/things/latest"] = map[string]any{"get": map[string]any{"responses": map[string]any{"200": created}}}
	derived, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}
	takes(t, derived, http.MethodGet, "/things/latest", http.StatusOK, `{"id": "receipt", "label": {"key": "colour"}}`)
	refuses(t, derived, http.MethodGet, "/things/latest", http.StatusOK, `{"id": "latest", "count": 1, "state": "new"}`, "'count'")
}

// The route rule both helpers run, held by one table that the TypeScript answer's rows read too:
// each case's input is a document's paths, as templates and the methods each declares, and a
// request; its want is the template the request is on, or null.
func TestAnswerRoutesAsTheSharedRouteTableSays(t *testing.T) {
	contracttest.Cases(t, "packages/test-fixtures/testdata/cases/answer-route.json", routeCase)
}

// routeCase is the template the request of input is on, or nil.
func routeCase(t *testing.T, input json.RawMessage) any {
	var read struct {
		Paths        map[string][]string `json:"paths"`
		Method, Path string
	}
	if err := json.Unmarshal(input, &read); err != nil {
		t.Fatalf("read the case's input: %v", err)
	}
	paths := map[string]any{}
	for template, methods := range read.Paths {
		operations := map[string]any{}
		for _, method := range methods {
			operations[method] = map[string]any{}
		}
		paths[template] = operations
	}
	if template, found := contracttest.RouteOf(paths, read.Method, read.Path); found {
		return template
	}
	return nil
}

// The rules of docs/contracts.md, "Integer bounds and null lists", held by one table that the
// rows `integer bounds and null lists` of packages/contracts/scripts/contracts-ajv.test.ts read
// too. Each case's input body is an answer to GET /things/{id}, the fixture's open Thing, whose
// list is never null, whose nullable_list may be, and whose count has a maximum. Its want is
// whether the fixture contract takes the answer and, where it does, the answer the writer's own
// Thing sends after reading it: Answer checks it against the document fixturedoc builds, and
// fixturedoc.Thing reads and writes it. The input's typescriptReport is the TypeScript rows'
// alone, which run the report on the document with count's maximum as it names; Go reads no
// report.
func TestIntegerBoundsAndNullListsAsSharedCases(t *testing.T) {
	document := fixtureDocument(t)
	contracttest.Cases(t, "packages/test-fixtures/testdata/cases/integer-bounds-and-null-lists.json", func(t *testing.T, input json.RawMessage) any {
		var read struct {
			Body json.RawMessage `json:"body"`
		}
		if err := json.Unmarshal(input, &read); err != nil {
			t.Fatalf("read the case's input: %v", err)
		}
		if refused := answer(t, document, http.MethodGet, "/things/first", http.StatusOK, string(read.Body)); len(refused) > 0 {
			t.Logf("Answer refused the answer: %s", strings.Join(refused, "\n"))
			return map[string]any{"accepted": false}
		}
		var thing fixturedoc.Thing
		if err := json.Unmarshal(read.Body, &thing); err != nil {
			t.Fatalf("the writer's Thing cannot read the answer Answer took: %v", err)
		}
		return map[string]any{"accepted": true, "body": thing}
	})
}
