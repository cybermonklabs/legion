package api

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// TestFirstLoadGoldensMatchTheirSchemas holds each answer of the new issue page's first-load
// reads to the 200 response schema its operation declares in the committed /api/v1 document
// (OpenAPIDocumentPath), which TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites holds to the
// emitter, so what the clients' rendered types say is what each route answers:
//
//   - every golden of testdata/first_load/, the defaults' (firstLoadDefaults, recorded at the base)
//     and the options' (the fixtures TestFirstLoadOptionsAnswerTheirShape writes), each of which
//     must exist;
//   - and an empty answer of each default and each option, read from an issue with no checks, no
//     comments, no messages, no asks and no requirements, the events below its first, and the
//     sessions an id no session holds names. An answer that holds no row matches the default's
//     shape and the option's both, which is why the operation's 200 is an anyOf of them and no
//     oneOf (routeAnswer.Narrowed).
func TestFirstLoadGoldensMatchTheirSchemas(t *testing.T) {
	t.Parallel()
	contract := newFirstLoadContract(t)
	t.Run("goldens", func(t *testing.T) {
		names := make([]string, 0, len(firstLoadDefaults))
		for _, row := range firstLoadDefaults {
			names = append(names, row.name)
		}
		for _, row := range firstLoadOptionRows() {
			if row.fixture != "" {
				names = append(names, row.fixture)
			}
		}
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				path := filepath.Join(firstLoadGoldens, name+".json")
				text, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("read %s: %v", path, err)
				}
				read, err := jsonschema.UnmarshalJSON(bytes.NewReader(text))
				if err != nil {
					t.Fatalf("read %s: %v", path, err)
				}
				golden, isObject := read.(map[string]any)
				if !isObject {
					t.Fatalf("%s is no JSON object", path)
				}
				request, _ := golden["request"].(string)
				target, cut := strings.CutPrefix(request, "GET ")
				if !cut {
					t.Fatalf("%s names the request %q, want a GET", path, request)
				}
				contract.holdBody(t, target, golden["body"])
			})
		}
	})
	t.Run("empty answers", func(t *testing.T) {
		w := seedEmptyFirstLoadWorld(t)
		issue := func(suffix string) string { return "/api/v1/issues/" + firstLoadEmptyIssue + suffix }
		for _, target := range []string{
			issue("/results"), issue("/results?results=drawn"), issue("/results?results=standing"), issue("/results?results=none"),
			issue("/results?check_words=none"), issue("/results?results=standing&check_words=none"),
			issue("/results?check=" + firstLoadDrawn), issue("/results?check=" + firstLoadDrawn + "&results=none"),
			issue(""), issue("?artifacts=brief"),
			"/api/v1/agents?id=ses-nobody", "/api/v1/agents?role=nobody",
			issue("/events?limit=200&order=desc&before=1"), issue("/events?limit=200&order=desc&before=1&fields=marks"),
			issue("/events?limit=1&order=desc&before=1"), issue("/events?limit=1&order=desc&before=1&fields=marks"),
			issue("/comments"), issue("/comments?limit=20&person=in&order=activity"),
			issue("/comments?limit=20&person=in&order=activity&replies=heads"),
			issue("/messages"), issue("/messages?outline=true"), issue("/messages?limit=20&person=in&order=activity"),
			issue("/messages?limit=20&person=in&order=activity&replies=heads"),
			issue("/asks?state=all"), issue("/asks?state=all&words=none"), issue("/asks?limit=20&thread=1&order=activity"),
			issue("/asks?limit=20&thread=1&order=activity&replies=heads"),
			issue("/coverage"), issue("/coverage?words=none"),
			issue("/decisions"), issue("/decisions?outline=true"),
		} {
			t.Run(target, func(t *testing.T) {
				answer := w.read(t, firstLoadPerson, target, nil)
				if answer.status != http.StatusOK {
					t.Fatalf("GET %s answered %d %s, want 200", target, answer.status, firstLoadAbbreviate(answer.body))
				}
				if !firstLoadHoldsNoRow(firstLoadDecode(t, target, answer.body)) {
					t.Fatalf("GET %s answered %s, which holds a row: the empty world is not empty", target, firstLoadAbbreviate(answer.body))
				}
				body, err := jsonschema.UnmarshalJSON(bytes.NewReader(answer.body))
				if err != nil {
					t.Fatalf("read the answer of GET %s: %v", target, err)
				}
				contract.holdBody(t, target, body)
			})
		}
	})
}

// firstLoadEmptyIssue is the issue of the empty world (seedEmptyFirstLoadWorld).
const firstLoadEmptyIssue = firstLoadProject + "-1"

// seedEmptyFirstLoadWorld starts a server as seedFirstLoadWorld does and writes one issue that
// holds nothing but what its creation writes: a spec that marks no requirement, and no
// Verification document, comment, message or ask.
func seedEmptyFirstLoadWorld(t *testing.T) *firstLoadWorld {
	t.Helper()
	options := resultsGitHubOptions(t, map[string]bool{firstLoadRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	options.envoyURL = firstLoadListener(t)
	handler, database, _, served := newRegisteredTestServer(t, options)
	firstLoadWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": firstLoadProject, "name": "First load"}, "alice", http.StatusCreated)
	setDefaultRepository(t, handler, firstLoadProject, firstLoadRepo)
	firstLoadWrite(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": firstLoadProject, "title": "Nothing yet", "spec": "# Nothing yet\n\nNo requirement is marked.\n", "force": true,
	}, "alice", http.StatusCreated)
	awaitBackgroundWrites(t, served)
	awaitSettledDocuments(t, database)
	return &firstLoadWorld{handler: handler, database: database, served: served}
}

// firstLoadHoldsNoRow is whether answer, one of the empty world's, holds no row of what the read
// lists: an empty list, or an object whose checks, requirements, threads and entries are each
// empty where it carries them. The issue read is an object that lists none of those, and holds no
// row either.
func firstLoadHoldsNoRow(answer any) bool {
	switch answer := answer.(type) {
	case []any:
		return len(answer) == 0
	case map[string]any:
		for _, key := range []string{"checks", "requirements", "threads", "entries", "open_asks", "children"} {
			if rows, held := answer[key].([]any); held && len(rows) != 0 {
				return false
			}
		}
		return true
	}
	return false
}

// firstLoadContract is the committed /api/v1 document compiled as the route tour compiles the
// /api/v2 one (tourContract), to hold a body to the 200 response schema of the operation a
// request's path names.
type firstLoadContract struct {
	*tourContract
}

// newFirstLoadContract reads the committed /api/v1 document (OpenAPIDocumentPath).
func newFirstLoadContract(t *testing.T) firstLoadContract {
	t.Helper()
	location, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(OpenAPIDocumentPath)))
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(location)
	if err != nil {
		t.Fatalf("open the committed /api/v1 document: %v", err)
	}
	defer file.Close()
	read, err := jsonschema.UnmarshalJSON(file)
	if err != nil {
		t.Fatalf("read the committed /api/v1 document: %v", err)
	}
	document, isObject := read.(map[string]any)
	if !isObject {
		t.Fatalf("the committed /api/v1 document is no JSON object")
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatalf("load the committed /api/v1 document: %v", err)
	}
	return firstLoadContract{&tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}}
}

// holdBody fails t unless body, a 200 answer to GET target, holds to the 200 application/json
// schema of the operation whose path target's path matches: the path of the document with as many
// segments, each a parameter or the same word, and of those the one with the most words.
func (contract firstLoadContract) holdBody(t *testing.T, target string, body any) {
	t.Helper()
	path, _, _ := strings.Cut(target, "?")
	segments := strings.Split(path, "/")
	paths, _ := contract.document["paths"].(map[string]any)
	pattern, words := "", -1
	for candidate := range paths {
		parts := strings.Split(candidate, "/")
		if len(parts) != len(segments) {
			continue
		}
		matched, count := true, 0
		for index, part := range parts {
			switch {
			case strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}"):
			case part == segments[index]:
				count++
			default:
				matched = false
			}
		}
		if matched && count > words {
			pattern, words = candidate, count
		}
	}
	if pattern == "" {
		t.Fatalf("the /api/v1 document declares no path GET %s matches", path)
	}
	schema := contract.schemaAt(t, "paths", pattern, "get", "responses", "200", "content", "application/json", "schema")
	if err := schema.Validate(body); err != nil {
		t.Errorf("the answer of GET %s holds to no 200 schema GET %s declares:\n%v", target, pattern, err)
	}
}
