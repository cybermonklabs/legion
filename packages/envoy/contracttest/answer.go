// Package contracttest holds a program's tests to the contracts it writes (docs/contracts.md at the
// repository root). Answer checks one answer a handler test wrote against the writer's emitted
// OpenAPI document, as the document states it. Cases runs a case table, the one table of a rule
// that both languages run, against the Go side of that rule. Its TypeScript twin is
// @legion/test-fixtures/contracts.
//
// It imports only the standard library, github.com/santhosh-tekuri/jsonschema/v6 and
// github.com/sjawhar/envoy/testcheckout, within the envoy module that the daemon replaces.
// The daemon's tests can therefore import it too.
package contracttest

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// documentURL is where Answer's compiler holds the document, so each reference of the document
// resolves within it.
const documentURL = "urn:contracttest:document"

// Answer checks body, the answer a handler test wrote with status to a request of method to path,
// against the operation and the status the OpenAPI document declares, as the document states it:
// a closed schema stays closed, and an open one takes a member it does not declare. It fails t
// naming the member that does not match. The document is the writer's emitted document, and its
// schemas are JSON Schema 2020-12, with the formats it names asserted.
//
// path is a concrete path, such as /things/first, on the template the document declares for method
// (routeOf): a literal segment before a parameter, at the first segment where two templates differ.
// The answer is the one the operation declares at status, else at the range of status (2XX), else
// at default; where none is declared, Answer fails naming the method, the path and the status. A
// response that declares no content takes only no body, empty bytes. A response that declares
// content takes a body that holds to one of its media types: a JSON type (application/json, or a
// type ending +json) is read as one JSON value, a text/* type as UTF-8 text, and any other type as
// its bytes, each held to the schema the type declares, if any. So a text/plain answer is checked
// as text, and is no answer with no content: it takes no empty body.
func Answer(t testing.TB, document []byte, method, path string, status int, body []byte) {
	t.Helper()
	doc, err := documentOf(document)
	if err != nil {
		t.Fatalf("contracttest: %v", err)
		return
	}
	if problem := doc.answerProblem(method, path, status, body); problem != "" {
		t.Errorf("contracttest: %s", problem)
	}
}

// openAPIDocument is one document Answer read, with the schemas it compiled from it.
type openAPIDocument struct {
	paths    map[string]any
	mu       sync.Mutex
	compiler *jsonschema.Compiler
	schemas  map[string]*jsonschema.Schema
}

// documents holds each document Answer read, by the sha256 of its bytes, so a test that checks
// many answers against one document reads and compiles it once.
var documents sync.Map

func documentOf(document []byte) (*openAPIDocument, error) {
	key := sha256.Sum256(document)
	if found, ok := documents.Load(key); ok {
		return found.(*openAPIDocument), nil
	}
	read, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		return nil, fmt.Errorf("the document is no JSON: %w", err)
	}
	object, isObject := read.(map[string]any)
	if !isObject {
		return nil, fmt.Errorf("the document is no JSON object")
	}
	paths, _ := object["paths"].(map[string]any)
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	compiler.AssertFormat()
	if err := compiler.AddResource(documentURL, object); err != nil {
		return nil, fmt.Errorf("load the document: %w", err)
	}
	found, _ := documents.LoadOrStore(key, &openAPIDocument{paths: paths, compiler: compiler, schemas: map[string]*jsonschema.Schema{}})
	return found.(*openAPIDocument), nil
}

// answerProblem is how body is not an answer the document declares, or "" where it is one.
func (doc *openAPIDocument) answerProblem(method, path string, status int, body []byte) string {
	method = strings.ToUpper(method)
	template, found := routeOf(doc.paths, method, path)
	if !found {
		return fmt.Sprintf("the document declares no operation %s %s, so it declares no answer %d of it", method, path, status)
	}
	request := fmt.Sprintf("%s %s (%s %s in the document)", method, path, method, template)
	operations, _ := doc.paths[template].(map[string]any)
	operation, _ := operations[strings.ToLower(method)].(map[string]any)
	responses, _ := operation["responses"].(map[string]any)
	code := ""
	for _, candidate := range []string{strconv.Itoa(status), strconv.Itoa(status/100) + "XX", "default"} {
		if _, declared := responses[candidate]; declared {
			code = candidate
			break
		}
	}
	if code == "" {
		return fmt.Sprintf("%s declares no answer %d", request, status)
	}
	response, _ := responses[code].(map[string]any)
	content, _ := response["content"].(map[string]any)
	if len(content) == 0 {
		if len(body) > 0 {
			return fmt.Sprintf("%s answers %d with no content, and the answer holds %d bytes: %q", request, status, len(body), body)
		}
		return ""
	}
	mediaTypes := slices.Sorted(maps.Keys(content))
	if len(body) == 0 {
		return fmt.Sprintf("%s answers %d with %s, and the answer has no body", request, status, strings.Join(mediaTypes, " or "))
	}
	var problems []string
	for _, mediaType := range mediaTypes {
		declared, _ := content[mediaType].(map[string]any)
		problem := doc.mediaTypeProblem([]string{"paths", template, strings.ToLower(method), "responses", code, "content", mediaType}, declared, mediaType, body)
		if problem == "" {
			return ""
		}
		problems = append(problems, problem)
	}
	return fmt.Sprintf("the answer %d of %s holds to no media type the document declares there:\n%s", status, request, strings.Join(problems, "\n"))
}

// mediaTypeProblem is how body is not of mediaType, whose media type object the document declares
// at the pointer of at's tokens, or "" where it is.
func (doc *openAPIDocument) mediaTypeProblem(at []string, declared map[string]any, mediaType string, body []byte) string {
	var value any
	switch {
	case isJSON(mediaType):
		read, err := jsonschema.UnmarshalJSON(bytes.NewReader(body))
		if err != nil {
			return fmt.Sprintf("%s: the answer is no JSON: %v", mediaType, err)
		}
		value = read
	case strings.HasPrefix(mediaType, "text/") && !utf8.Valid(body):
		return fmt.Sprintf("%s: the answer is no UTF-8 text", mediaType)
	default:
		value = string(body)
	}
	if _, modelled := declared["schema"]; !modelled {
		return ""
	}
	schema, err := doc.schemaAt(append(at, "schema"))
	if err != nil {
		return fmt.Sprintf("%s: %v", mediaType, err)
	}
	if err := schema.Validate(value); err != nil {
		return fmt.Sprintf("%s: %v", mediaType, err)
	}
	return ""
}

// isJSON reports whether mediaType names JSON: application/json, or a type ending +json.
func isJSON(mediaType string) bool {
	mediaType, _, _ = strings.Cut(mediaType, ";")
	mediaType = strings.TrimSpace(mediaType)
	return mediaType == "application/json" || strings.HasSuffix(mediaType, "+json")
}

// schemaAt is the schema at the JSON pointer of path's tokens in the document, compiled once.
func (doc *openAPIDocument) schemaAt(path []string) (*jsonschema.Schema, error) {
	var pointer strings.Builder
	for _, token := range path {
		pointer.WriteString("/" + url.PathEscape(strings.NewReplacer("~", "~0", "/", "~1").Replace(token)))
	}
	doc.mu.Lock()
	defer doc.mu.Unlock()
	if schema, compiled := doc.schemas[pointer.String()]; compiled {
		return schema, nil
	}
	schema, err := doc.compiler.Compile(documentURL + "#" + pointer.String())
	if err != nil {
		return nil, fmt.Errorf("compile the document's schema at %s: %w", pointer.String(), err)
	}
	doc.schemas[pointer.String()] = schema
	return schema, nil
}

// routeOf is the template of paths, a document's paths, that a request of method to path is on:
// of the templates that declare method and whose segments match path's, a literal segment matching
// itself and a parameter ({id}) any one segment that is not empty, the one that holds a literal
// segment where the others hold a parameter, at the first segment where they differ. A query or a
// fragment is no part of the path. It answers false where no template matches.
func routeOf(paths map[string]any, method, path string) (string, bool) {
	path, _, _ = strings.Cut(path, "?")
	path, _, _ = strings.Cut(path, "#")
	segments := strings.Split(path, "/")
	var best []string
	bestTemplate := ""
	for template, operations := range paths {
		declared, _ := operations.(map[string]any)
		if _, has := declared[strings.ToLower(method)]; !has {
			continue
		}
		parts := strings.Split(template, "/")
		if !matches(parts, segments) {
			continue
		}
		if best == nil || moreLiteral(parts, best) || (!moreLiteral(best, parts) && template < bestTemplate) {
			best, bestTemplate = parts, template
		}
	}
	return bestTemplate, best != nil
}

// isParameter reports whether segment is a template's parameter, such as {id}.
func isParameter(segment string) bool {
	return len(segment) > 2 && strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}")
}

// matches reports whether the template of parts matches the path of segments.
func matches(parts, segments []string) bool {
	if len(parts) != len(segments) {
		return false
	}
	for index, part := range parts {
		if isParameter(part) {
			if segments[index] == "" {
				return false
			}
		} else if part != segments[index] {
			return false
		}
	}
	return true
}

// moreLiteral reports whether template a holds a literal segment where b holds a parameter, at the
// first segment where the two differ in that.
func moreLiteral(a, b []string) bool {
	for index := range a {
		if aParameter, bParameter := isParameter(a[index]), isParameter(b[index]); aParameter != bParameter {
			return !aParameter
		}
	}
	return false
}
