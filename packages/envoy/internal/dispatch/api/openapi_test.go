package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
)

var openAPIVersions = []apiVersion{apiV1, apiV2}

type openAPIDocumentForTest struct {
	Paths      map[string]map[string]openAPIOperationForTest `json:"paths"`
	Components struct {
		Schemas      map[string]json.RawMessage `json:"schemas"`
		RefusalCodes map[string]any             `json:"x-refusal-codes"`
	} `json:"components"`
}

type openAPIOperationForTest struct {
	ID           string         `json:"operationId"`
	TestHook     bool           `json:"x-test-hook"`
	RefusalCodes map[string]any `json:"x-refusal-codes"`
}

var renderedOpenAPI = sync.OnceValues(RenderOpenAPI)

func renderOpenAPI(t testing.TB, version apiVersion) []byte {
	t.Helper()
	files, err := renderedOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	for _, file := range files {
		if file.Version == int(version) {
			return file.Bytes
		}
	}
	t.Fatalf("RenderOpenAPI rendered no /api/v%d document", version)
	return nil
}

func readOpenAPI(t testing.TB, version apiVersion) ([]byte, openAPIDocumentForTest) {
	t.Helper()
	raw := renderOpenAPI(t, version)
	var document openAPIDocumentForTest
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	return raw, document
}

func eachOpenAPIVersion(t *testing.T, check func(t *testing.T, version apiVersion)) {
	for _, version := range openAPIVersions {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) { check(t, version) })
	}
}

// The documents are committed artifacts and a generator's input, so two runs on one tree must
// write the same bytes: a map walked in its own order would make every run a diff, and no reader
// could tell a real change from the walk.
func TestOpenAPIDocumentIsTheSameBytesEveryRun(t *testing.T) {
	t.Parallel()
	first, err := RenderOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	second, err := RenderOpenAPI()
	if err != nil {
		t.Fatalf("RenderOpenAPI: %v", err)
	}
	if len(first) != len(openAPIVersions) || len(second) != len(first) {
		t.Fatalf("two runs rendered %d and %d documents, want one per version, %d", len(first), len(second), len(openAPIVersions))
	}
	for index := range first {
		if !bytes.Equal(first[index].Bytes, second[index].Bytes) {
			t.Errorf("two runs wrote different bytes for the /api/v%d document: %d and %d bytes",
				first[index].Version, len(first[index].Bytes), len(second[index].Bytes))
		}
		if !bytes.HasSuffix(first[index].Bytes, []byte("\n")) {
			t.Errorf("the /api/v%d document does not end with a newline", first[index].Version)
		}
	}
}

// Every reference resolves to a schema the document declares. An unresolved one is a type a
// generator renders as `unknown` or refuses outright, and nothing else in the pipeline would say
// which reference it was.
// If this test fails because it is brittle, delete it.
func TestOpenAPIDocumentDeclaresEverySchemaItReferences(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		tree, document := readOpenAPITreeOf(t, version)
		references := map[string]bool{}
		walkOpenAPI(tree, "", func(_ string, node map[string]any) {
			if reference, isString := node["$ref"].(string); isString {
				references[reference] = true
			}
		})
		if len(references) == 0 {
			t.Fatal("the document holds no reference at all, so this test would pass on an empty document")
		}
		var unresolved []string
		for reference := range references {
			name, inComponents := strings.CutPrefix(reference, "#/components/schemas/")
			if !inComponents {
				unresolved = append(unresolved, reference+": not a component schema reference")
				continue
			}
			if _, declared := document.Components.Schemas[name]; !declared {
				unresolved = append(unresolved, reference+": no such schema")
			}
		}
		sort.Strings(unresolved)
		if len(unresolved) > 0 {
			t.Fatalf("references the document does not declare:\n\t%s", strings.Join(unresolved, "\n\t"))
		}
	})
}

func readOpenAPITree(t testing.TB) (any, openAPIDocumentForTest) {
	t.Helper()
	return readOpenAPITreeOf(t, apiV1)
}

func readOpenAPITreeOf(t testing.TB, version apiVersion) (any, openAPIDocumentForTest) {
	t.Helper()
	raw, document := readOpenAPI(t, version)
	var tree any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatalf("read the emitted /api/v%d document: %v", version, err)
	}
	return tree, document
}

func walkOpenAPI(node any, path string, visit func(path string, m map[string]any)) {
	switch value := node.(type) {
	case map[string]any:
		visit(path, value)
		for key, child := range value {
			walkOpenAPI(child, path+"/"+key, visit)
		}
	case []any:
		for index, child := range value {
			walkOpenAPI(child, fmt.Sprintf("%s/%d", path, index), visit)
		}
	}
}

func TestSessionMoveOpenAPIRequiresMoveBodyAndNoSessionQuery(t *testing.T) {
	t.Parallel()
	tree, _ := readOpenAPITreeOf(t, apiV2)
	root := tree.(map[string]any)
	for name, fields := range map[string][]string{
		"SessionMoveConsumeInput": {"sandbox_uid", "session_id", "person"},
		"SessionMoveReserveInput": {"sandbox_uid", "registration_proof"},
		"SessionMoveAssignInput":  {"sandbox_uid", "session_id", "person", "generation"},
	} {
		schema := openAPIAt(root, "components", "schemas", name)
		required := openAPIRequiredOf(t, name, schema)
		for _, field := range fields {
			if !slices.Contains(required, field) {
				t.Errorf("%s requires %v, want %s", name, required, field)
			}
		}
	}
	for _, path := range []string{"/api/v2/session-moves", "/api/v2/session-moves/consume", "/api/v2/session-moves/assign"} {
		item := openAPIAt(root, "paths", path)
		post := openAPIAt(item, "post")
		if post == nil {
			t.Errorf("OpenAPI is missing POST %s", path)
			continue
		}
		for _, level := range []map[string]any{item, post} {
			parameters, _ := level["parameters"].([]any)
			for _, raw := range parameters {
				parameter, _ := raw.(map[string]any)
				if parameter["name"] == "session" {
					t.Errorf("POST %s lists a session parameter: %v", path, parameter)
				}
			}
		}
	}
}

// A status that answers a richer refusal (routeShape.Refusals) is answered with writeError's plain
// body too, by the same handler: an issue PATCH answers 409 ISSUE_CHANGED and ISSUE_CLOSED beside
// 409 FOREIGN_CHILD_OPEN. The default answer covers only the statuses the document does not name,
// so such a status must name the plain body itself, beside the rich one, and must not require a
// body to match exactly one of them, since the rich body carries code and error as well.
// If this test fails because it is brittle, delete it.
func TestARefusalStatusAlsoAnswersThePlainErrorBody(t *testing.T) {
	t.Parallel()
	for _, version := range openAPIVersions {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			raw := renderOpenAPI(t, version)
			read, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			document := read.(map[string]any)
			compiler := jsonschema.NewCompiler()
			compiler.DefaultDraft(jsonschema.Draft2020)
			location := fmt.Sprintf("https://example.com/plain-refusals-v%d.json", version)
			if err := compiler.AddResource(location, document); err != nil {
				t.Fatal(err)
			}
			contract := &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
			checked := 0
			for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
				if route.Version != version {
					continue
				}
				for _, refusal := range route.richRefusals(route.Shape) {
					checked++
					status := fmt.Sprint(refusal.Status)
					schema := contract.schemaAt(t, "paths", route.Pattern, strings.ToLower(route.Method),
						"responses", status, "content", "application/json", "schema")
					body := map[string]any{"code": "REFUSED", "error": "The request was refused."}
					if err := schema.Validate(body); err != nil {
						t.Errorf("%s %s %s rejects a plain refusal: %v", route.Method, route.Pattern, status, err)
					}
					body["error"] = float64(1)
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s %s accepts a non-string refusal message", route.Method, route.Pattern, status)
					}
				}
			}
			if checked == 0 {
				t.Fatal("no route declares a refusal, so this test read nothing")
			}
		})
	}
}

// A route the decoder reads, at /api/v2 and at a both-version row's /api/v1 path alike, answers its
// refusal of an undeclared query key at 400 (QueryKeyUnknownBody), and its handler answers plain
// refusals at 400 too: the commits row's 400 STEP_INPUT and INVALID_JSON at both of its paths. The
// default answer covers only the statuses the document does not name, so each operation whose 400
// names QueryKeyUnknownBody names ErrorBody beside it, in an anyOf, since the rich body carries
// code and error as well.
// If this test fails because it is brittle, delete it.
func TestAnUndeclaredQueryKeyStatusAlsoAnswersThePlainErrorBody(t *testing.T) {
	t.Parallel()
	unknown, plain := SchemaPrefix+"QueryKeyUnknownBody", SchemaPrefix+"ErrorBody"
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		tree, _ := readOpenAPITreeOf(t, version)
		paths, _ := tree.(map[string]any)["paths"].(map[string]any)
		checked := 0
		for _, pattern := range slices.Sorted(maps.Keys(paths)) {
			item, _ := paths[pattern].(map[string]any)
			for _, method := range slices.Sorted(maps.Keys(item)) {
				operation, _ := item[method].(map[string]any)
				schema := openAPIAt(operation, "responses", "400", "content", "application/json", "schema")
				encoded, err := json.Marshal(schema)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(encoded), `"`+unknown+`"`) {
					continue
				}
				checked++
				refs := openAPIAnyOfRefs(schema)
				if !slices.Contains(refs, unknown) || !slices.Contains(refs, plain) {
					t.Errorf("%s %s answers 400 with %s, want an anyOf that holds %s beside %s",
						strings.ToUpper(method), pattern, encoded, plain, unknown)
				}
			}
		}
		if checked == 0 {
			t.Fatalf("no operation of the /api/v%d document answers 400 with %s, so this test read nothing", version, unknown)
		}
	})
}

var committedOpenAPIEntries = sync.OnceValues(func() (map[apiVersion][]byte, error) {
	documents := make(map[apiVersion][]byte, len(openAPIVersions))
	for _, version := range openAPIVersions {
		path := filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(openAPIDocumentPathOf(version)))
		data, err := openapifiles.Read(path)
		if err != nil {
			return nil, err
		}
		documents[version] = data
	}
	return documents, nil
})

func committedOpenAPIOf(t testing.TB, version apiVersion) []byte {
	t.Helper()
	documents, err := committedOpenAPIEntries()
	if err != nil {
		t.Fatalf("read the committed /api/v%d document: %v", version, err)
	}
	return documents[version]
}

// An `enum` tag states the values a field takes, and for a slice field those are the values of
// its elements. jsonschema-go puts the tag's enum on the schema of the field it is written on,
// which for a []string is the array, and a document that said so would promise a client one of
// those strings where the route takes a list of them: ProjectGatedStepsInput.steps was generated
// as `"decisions" | "criteria" | "spec" | null` until openAPIEnumOntoItems moved it. So every
// enum of the document sits where its Go field says, and a reader of the schema can tell which.
// The whole document is walked rather than the top-level properties of its component schemas,
// since the emitter moves a query parameter's enum (queryParameters) and a nested object's by
// the same call, and an enum left on an array there reads the same way to a client.
// If this test fails because it is brittle, delete it.
func TestEveryEnumSitsWhereItsGoFieldPutsIt(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		tree, _ := readOpenAPITreeOf(t, version)
		read := 0
		var misplaced []string
		const workspacePath = "/components/schemas/AttemptPlanTask/properties/workspace"
		workspaceSeen := false
		walkOpenAPI(tree, "", func(path string, node map[string]any) {
			if version == apiV2 && path == workspacePath {
				workspaceSeen = true
				want := []any{"issue", "worktree", "pod"}
				if got, _ := node["enum"].([]any); !slices.Equal(got, want) {
					t.Errorf("%s enum = %v, want %v", path, got, want)
				}
			}
			if enum, carried := node["enum"].([]any); carried {
				read++
				if openAPITypeHolds(node["type"], "array") {
					misplaced = append(misplaced, fmt.Sprintf("%s is an array and carries the enum "+
						"%v on the array itself: a list's values are its items', so the document says "+
						"the field is one of them rather than a list of them", path, enum))
				}
			}
			if items, nested := node["items"].(map[string]any); nested {
				if _, carried := items["enum"]; carried && !openAPITypeHolds(node["type"], "array") {
					misplaced = append(misplaced, fmt.Sprintf("%s carries an enum on its items and is no array", path))
				}
			}
		})
		if version == apiV2 && !workspaceSeen {
			t.Errorf("the workflow attempt schema has no workspace at %s", workspacePath)
		}
		sort.Strings(misplaced)
		for _, found := range misplaced {
			t.Error(found)
		}
		if read == 0 {
			t.Fatal("the document declares no enum at all, so this test proves nothing")
		}
	})
}

// JSON Schema 2020-12 §6.5.3 says the entries of an object's `required` are unique, so a
// document that lists one twice is invalid however kindly a generator reads it: the one in hand
// (openapi-typescript 7.13.0) accepts it, and a stricter consumer need not. The emitter would
// repeat a name wherever a shaped read shadows a field of the row it embeds, since the
// reflector walks the embedded struct's fields into the object beside the shadowing one and
// both reach interceptProp under the same json name. The emitted tree is walked whole rather
// than its component schemas alone: a request body's nested objects are written where they
// stand and carry a required of their own.
// If this test fails because it is brittle, delete it.
func TestNoSchemaRequiresOneNameTwice(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		tree, _ := readOpenAPITreeOf(t, version)
		read := 0
		var repeated []string
		walkOpenAPI(tree, "", func(path string, node map[string]any) {
			required, isList := node["required"].([]any)
			if !isList {
				return
			}
			read++
			seen := map[string]bool{}
			for _, entry := range required {
				name, isString := entry.(string)
				if !isString {
					continue
				}
				if seen[name] {
					repeated = append(repeated, fmt.Sprintf("%s requires %s twice", path, name))
				}
				seen[name] = true
			}
		})
		sort.Strings(repeated)
		for _, found := range repeated {
			t.Error(found)
		}
		if read == 0 {
			t.Fatal("the document declares no required at all, so this test proves nothing")
		}
	})
}

func openAPITypeHolds(declared any, want string) bool {
	switch value := declared.(type) {
	case string:
		return value == want
	case []any:
		return slices.Contains(value, any(want))
	}
	return false
}

func openAPIRequiredOf(t *testing.T, name string, schema map[string]any) []string {
	t.Helper()
	held, carried := schema["required"].([]any)
	if !carried {
		return nil
	}
	required := make([]string, 0, len(held))
	for _, property := range held {
		text, isText := property.(string)
		if !isText {
			t.Errorf("%s requires %v, which is no property name", name, property)
			continue
		}
		required = append(required, text)
	}
	sort.Strings(required)
	return required
}

func openAPIAt(node map[string]any, path ...string) map[string]any {
	for _, key := range path {
		node, _ = node[key].(map[string]any)
	}
	return node
}

func openAPIAnyOfRefs(schema map[string]any) []string {
	alternatives, _ := schema["anyOf"].([]any)
	refs := make([]string, 0, len(alternatives))
	for _, alternative := range alternatives {
		if ref, isRef := alternative.(map[string]any)["$ref"].(string); isRef {
			refs = append(refs, ref)
		}
	}
	return refs
}

// R1 of dispatch://INFRA-4071/spec: one item has one shape. The 201 answer the /api/v2 document
// gives POST /api/v2/projects holds exactly the members of an item of GET /api/v2/projects's page,
// each $ref followed to the schema it names, default_assignee among them, the default the create
// stored. A create that answers a project under another name of a member (default_repo),
// or with a member the list's item
// does not hold, fails here.
// If this test fails because it is brittle, delete it.
func TestTheV2CreateOfAProjectAnswersTheItemItsListPages(t *testing.T) {
	t.Parallel()
	var document map[string]any
	if err := json.Unmarshal(committedOpenAPIOf(t, apiV2), &document); err != nil {
		t.Fatalf("read the committed /api/v2 document: %v", err)
	}
	resolve := func(schema map[string]any) map[string]any {
		for {
			reference, names := schema["$ref"].(string)
			if !names {
				return schema
			}
			schema = openAPIAt(document, "components", "schemas", strings.TrimPrefix(reference, SchemaPrefix))
		}
	}
	answer := func(method, status string) map[string]any {
		return resolve(openAPIAt(document, "paths", "/api/v2/projects", method, "responses", status, "content", "application/json", "schema"))
	}
	membersOf := func(schema map[string]any) []string {
		properties, _ := schema["properties"].(map[string]any)
		return slices.Sorted(maps.Keys(properties))
	}
	created := membersOf(answer("post", "201"))
	listed := membersOf(resolve(openAPIAt(answer("get", "200"), "properties", "items", "items")))
	if len(listed) == 0 {
		t.Fatalf("the /api/v2 document declares no members of an item of GET /api/v2/projects's page")
	}
	if !slices.Equal(created, listed) {
		t.Errorf("POST /api/v2/projects answers 201 the members %v, and an item of GET /api/v2/projects's page "+
			"holds %v: one project has one shape at /api/v2", created, listed)
	}
	if !slices.Contains(created, "default_assignee") {
		t.Errorf("POST /api/v2/projects answers 201 the members %v, without default_assignee, the default the create stored", created)
	}
}

// TestTheIssueBodiesDescribeTheDueDateAsANullableDay holds both committed OpenAPI documents to
// describing due_date on the create and PATCH request bodies of v1 and v2 as the openAPIDay
// fragment beside null (never {}), and on Issue and the issue list's row (IssueSummary in v1,
// IssueListItemV2 in v2) as a nullable string listed in required.
// If this test fails because it is brittle, delete it.
func TestTheIssueBodiesDescribeTheDueDateAsANullableDay(t *testing.T) {
	t.Parallel()
	const dayPattern = "^[0-9]{4}-[0-9]{2}-[0-9]{2}$"
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		var document map[string]any
		if err := json.Unmarshal(committedOpenAPIOf(t, version), &document); err != nil {
			t.Fatalf("read the committed /api/v%d document: %v", version, err)
		}
		resolve := func(schema map[string]any) map[string]any {
			for {
				ref, ok := schema["$ref"].(string)
				if !ok {
					return schema
				}
				schema = openAPIAt(document, "components", "schemas", strings.TrimPrefix(ref, SchemaPrefix))
			}
		}
		prefix := versionPrefix(version)
		for _, op := range []struct {
			path   string
			method string
		}{
			{path: prefix + "/issues", method: "post"},
			{path: prefix + "/issues/{key}", method: "patch"},
		} {
			bodySchema := resolve(openAPIAt(document, "paths", op.path, op.method, "requestBody", "content", "application/json", "schema"))
			dueDate := openAPIAt(bodySchema, "properties", "due_date")
			if dueDate == nil {
				t.Errorf("%s %s requestBody has no due_date property", strings.ToUpper(op.method), op.path)
				continue
			}
			anyOf, ok := dueDate["anyOf"].([]any)
			if !ok || len(anyOf) != 2 {
				t.Errorf("%s %s due_date = %v, want anyOf of the openAPIDay fragment and null (never {})", strings.ToUpper(op.method), op.path, dueDate)
				continue
			}
			foundDay, foundNull := false, false
			for _, arm := range anyOf {
				m, _ := arm.(map[string]any)
				if m["type"] == "null" {
					foundNull = true
				}
				if m["type"] == "string" && m["format"] == "date" && m["pattern"] == dayPattern {
					foundDay = true
				}
			}
			if !foundDay || !foundNull {
				t.Errorf("%s %s due_date anyOf = %v, want string(format=date,pattern=%s) and null", strings.ToUpper(op.method), op.path, anyOf, dayPattern)
			}
		}

		issueSchemas := []string{"Issue", "IssueSummary"}
		if version == apiV2 {
			issueSchemas = []string{"Issue", "IssueListItemV2"}
		}
		for _, name := range issueSchemas {
			schema := openAPIAt(document, "components", "schemas", name)
			if schema == nil {
				t.Errorf("components.schemas has no %s", name)
				continue
			}
			dueDate := openAPIAt(schema, "properties", "due_date")
			if dueDate == nil {
				t.Errorf("components.schemas.%s has no due_date property", name)
				continue
			}
			if !openAPITypeHolds(dueDate["type"], "string") || !openAPITypeHolds(dueDate["type"], "null") {
				t.Errorf("components.schemas.%s.properties.due_date = %v, want nullable string", name, dueDate)
			}
			if required := openAPIRequiredOf(t, name, schema); !slices.Contains(required, "due_date") {
				t.Errorf("components.schemas.%s.required does not list due_date: %v", name, required)
			}
		}
		if version == apiV2 {
			itemSchema := openAPIAt(document, "components", "schemas", "IssueListItemV2")
			lastEventID := openAPIAt(itemSchema, "properties", "last_event_id")
			if lastEventID == nil || !openAPITypeHolds(lastEventID["type"], "integer") || !openAPITypeHolds(lastEventID["type"], "null") {
				t.Errorf("components.schemas.IssueListItemV2.properties.last_event_id = %v, want nullable integer", lastEventID)
			}
			if required := openAPIRequiredOf(t, "IssueListItemV2", itemSchema); !slices.Contains(required, "last_event_id") {
				t.Errorf("components.schemas.IssueListItemV2.required does not list last_event_id: %v", required)
			}
			pageSchema := openAPIAt(document, "components", "schemas", "IssueListPageV2")
			total := openAPIAt(pageSchema, "properties", "total")
			if total == nil || !openAPITypeHolds(total["type"], "integer") || !openAPITypeHolds(total["type"], "null") {
				t.Errorf("components.schemas.IssueListPageV2.properties.total = %v, want nullable integer", total)
			}
		}
	})
}

type (
	rawFieldTwiceE struct {
		X json.RawMessage `json:"x"`
	}
	rawFieldTwiceD struct{ rawFieldTwiceE }
	rawFieldTwiceC struct {
		rawFieldTwiceE
		rawFieldTwiceD
	}
	rawFieldShadowF struct {
		Z string          `json:"z"`
		N json.RawMessage `json:"n"`
	}
	rawFieldShadowG struct {
		rawFieldShadowF
		N json.RawMessage `json:"n"`
	}
)

// TestARawFieldRowIsToldToTheStructThatDeclaresItsField holds rawFieldMatch to its three answers
// for a property its carrier reaches more than once: one struct reached twice takes its row once;
// a shadow alike its embedded field is refused, naming both structs, where a row names either; and
// the same shadow takes no row, and is no refusal, where no row names either.
// If this test fails because it is brittle, delete it.
func TestARawFieldRowIsToldToTheStructThatDeclaresItsField(t *testing.T) {
	t.Parallel()
	row := rawField{Fragment: openAPITimestamp, Nullable: true}
	twiceE, twiceC := reflect.TypeOf(rawFieldTwiceE{}), reflect.TypeOf(rawFieldTwiceC{})
	shadowF, shadowG := reflect.TypeOf(rawFieldShadowF{}), reflect.TypeOf(rawFieldShadowG{})

	key, named, err := rawFieldMatch(twiceC, "x", twiceE.Field(0), map[rawFieldKeyOf]rawField{{twiceE, "x"}: row})
	if err != nil || !named || key != (rawFieldKeyOf{twiceE, "x"}) {
		t.Errorf("rawFieldTwiceC's x answered (%v, %v, %v), want the row of rawFieldTwiceE's x and no error", key, named, err)
	}

	_, named, err = rawFieldMatch(shadowG, "n", shadowG.Field(1), map[rawFieldKeyOf]rawField{{shadowF, "n"}: row})
	if err == nil || named {
		t.Errorf("rawFieldShadowG's n with a row of rawFieldShadowF's answered (named %v, error %v), want a refusal", named, err)
	} else {
		for _, declarer := range []reflect.Type{shadowF, shadowG} {
			if !strings.Contains(err.Error(), declarer.String()) {
				t.Errorf("the refusal %q does not name %s", err, declarer)
			}
		}
	}

	key, named, err = rawFieldMatch(shadowG, "n", shadowG.Field(1), map[rawFieldKeyOf]rawField{})
	if err != nil || named || key != (rawFieldKeyOf{}) {
		t.Errorf("rawFieldShadowG's n with no row answered (%v, %v, %v), want no row and no error", key, named, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestWriteRecipientObjectSchemasKeepTheirNames(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		emitter, _ := newOpenAPIEmitter(version, nil)
		original, err := emitter.schema(model.Project{})
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(original["$ref"].(string), SchemaPrefix)
		components := emitter.reflector.SpecEns().ComponentsEns()
		want := maps.Clone(components.Schemas[name])
		properties := maps.Clone(want["properties"].(map[string]any))
		properties["write_recipients"] = map[string]any{"$ref": SchemaPrefix + "WriteRecipients"}
		want["properties"] = properties
		for attempt := range 3 {
			answer, err := emitter.recipientAnswer(original)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(answer, original) {
				t.Fatalf("attempt %d renamed the answer %v to %v", attempt, original, answer)
			}
			if !reflect.DeepEqual(components.Schemas[name], want) {
				t.Fatalf("attempt %d changed %s beyond its optional write_recipients member: got %v, want %v",
					attempt, name, components.Schemas[name], want)
			}
			if _, err := emitter.schema([]model.Project{}); err != nil {
				t.Fatal(err)
			}
		}
		if !reflect.DeepEqual(components.Schemas[name], want) {
			t.Fatalf("reflecting another root lost %s's optional write_recipients member", name)
		}
	})
}

type (
	openAPISharedLeaf struct {
		Name string `json:"name"`
	}
	openAPIFirstRoot struct {
		Leaf openAPISharedLeaf `json:"leaf"`
	}
	openAPISecondRoot struct {
		Leaves []openAPISharedLeaf `json:"leaves"`
		Spare  *openAPISharedLeaf  `json:"spare,omitempty"`
	}
)

// TestALaterRootRefersToWhatAnEarlierRootDeclared: a root the emitter reflects after another
// that declared a type it reaches refers to that declaration rather than walking the type again
// (referDeclared), and the emitter then declares what the two roots declare each alone.
func TestALaterRootRefersToWhatAnEarlierRootDeclared(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		fresh := func() *openAPIEmitter {
			emitter, _ := newOpenAPIEmitter(version, nil)
			return emitter
		}
		declares := func(emitter *openAPIEmitter, roots ...any) map[string]map[string]any {
			t.Helper()
			for _, root := range roots {
				if _, err := emitter.schema(root); err != nil {
					t.Fatal(err)
				}
			}
			if len(emitter.failures) > 0 {
				t.Fatalf("the emit failed: %v", emitter.failures)
			}
			return emitter.reflector.SpecEns().ComponentsEns().Schemas
		}
		both := declares(fresh(), openAPIFirstRoot{}, openAPISecondRoot{})
		apart := declares(fresh(), openAPIFirstRoot{})
		maps.Copy(apart, declares(fresh(), openAPISecondRoot{}))
		if !reflect.DeepEqual(both, apart) {
			t.Errorf("the two roots reflected by one emitter declare %v, want what each declares alone: %v", both, apart)
		}
	})
}

func TestInvocationRefusalSchemasAcceptStepsOnlyOnV2KeyedWrites(t *testing.T) {
	t.Parallel()
	for _, version := range openAPIVersions {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			raw := renderOpenAPI(t, version)
			read, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				t.Fatal(err)
			}
			document := read.(map[string]any)
			t.Run("request_headers", func(t *testing.T) {
				testInvocationRequestHeaders(t, version, document)
			})
			if version == apiV1 {
				read, err := jsonschema.UnmarshalJSON(bytes.NewReader(committedOpenAPIOf(t, apiV1)))
				if err != nil {
					t.Fatal(err)
				}
				committed := read.(map[string]any)
				if !reflect.DeepEqual(document["paths"], committed["paths"]) ||
					!reflect.DeepEqual(document["components"], committed["components"]) {
					t.Error("invocation refusal schemas changed the v1 contract")
				}
				return
			}
			compiler := jsonschema.NewCompiler()
			compiler.DefaultDraft(jsonschema.Draft2020)
			location := fmt.Sprintf("https://example.com/dispatch-v%d.json", version)
			if err := compiler.AddResource(location, document); err != nil {
				t.Fatal(err)
			}
			contract := &tourContract{location: location, document: document, compiler: compiler, compiled: map[string]*jsonschema.Schema{}}
			prefix := versionPrefix(version)
			for _, row := range []struct {
				path, method, status, body string
				keyed                      bool
			}{
				{prefix + "/issues/{key}/comments", "post", "default", `{"code":"NOT_AUTHOR","error":"refused"}`, true},
				{prefix + "/issues/{key}/comments", "post", "400", `{"code":"QUERY_KEY_UNKNOWN","error":"refused","key":"unknown","declared":[]}`, true},
				{prefix + "/issues/{key}", "patch", "409", `{"code":"PARENT_STATUS_CONFLICT","error":"refused","issues":[],"changed":[]}`, true},
				{prefix + "/issues/{key}", "get", "default", `{"code":"ISSUE_NOT_FOUND","error":"refused"}`, false},
			} {
				schema := contract.schemaAt(t, "paths", row.path, row.method, "responses", row.status, "content", "application/json", "schema")
				var body map[string]any
				if err := json.Unmarshal([]byte(row.body), &body); err != nil {
					t.Fatal(err)
				}
				if err := schema.Validate(body); err != nil {
					t.Fatalf("%s %s %s without steps: %v", row.method, row.path, row.status, err)
				}
				body["steps"] = []any{map[string]any{"key": "note", "state": "answered", "status": float64(201)}}
				err := schema.Validate(body)
				if row.keyed {
					if err != nil {
						t.Errorf("%s %s %s rejects durable steps: %v", row.method, row.path, row.status, err)
					}
					body["steps"] = []any{map[string]any{"key": "note", "state": "recovered", "status": nil}}
					if err := schema.Validate(body); err != nil {
						t.Errorf("%s %s rejects a nullable stored status: %v", row.method, row.path, err)
					}
					body["steps"] = []any{map[string]any{"key": "note", "state": "answered", "status": float64(201), "response": "private"}}
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s accepts private step members", row.method, row.path)
					}
					body["steps"] = nil
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s accepts null steps rather than an array", row.method, row.path)
					}
					delete(body, "steps")
					body["unexpected"] = true
					if err := schema.Validate(body); err == nil {
						t.Errorf("%s %s no longer closes its refusal object", row.method, row.path)
					}
				} else if err == nil {
					t.Errorf("%s %s gained invocation steps on a read", row.method, row.path)
				}
			}
		})
	}
}

func testInvocationRequestHeaders(t *testing.T, version apiVersion, document map[string]any) {
	t.Helper()
	names := []string{
		contracts.IdempotencyKeyHeader,
		contracts.DispatchInvocationIDHeader,
		contracts.DispatchInvocationDigestHeader,
	}
	for _, route := range openAPIRoutes(version) {
		operation := openAPIAt(document, "paths", route.Pattern, strings.ToLower(route.Method))
		parameters, _ := operation["parameters"].([]any)
		headers := map[string]map[string]any{}
		for _, raw := range parameters {
			parameter := raw.(map[string]any)
			name, _ := parameter["name"].(string)
			if !slices.Contains(names, name) {
				continue
			}
			if parameter["in"] != "header" {
				t.Errorf("%s %s declares %s outside the headers", route.Method, route.Pattern, name)
			}
			if headers[name] != nil {
				t.Errorf("%s %s declares %s twice", route.Method, route.Pattern, name)
			}
			headers[name] = parameter
		}
		for _, name := range names {
			parameter, present := headers[name]
			want := version == apiV2 && keyedMethod(route)
			if present != want {
				t.Errorf("%s %s declares %s: %t, want %t", route.Method, route.Pattern, name, present, want)
			}
			required := parameter["required"] == true
			if want := route.RequiresRequestKey && name == contracts.IdempotencyKeyHeader; required != want {
				t.Errorf("%s %s requires the %s header: %t, want %t", route.Method, route.Pattern, name, required, want)
			}
		}
	}
	if version != apiV2 {
		return
	}
	operation := openAPIAt(document, "paths", "/api/v2/issues/{key}/comments", "post")
	parameters, _ := operation["parameters"].([]any)
	for _, row := range []struct {
		name    string
		valid   []string
		invalid []string
	}{
		{
			name:  contracts.IdempotencyKeyHeader,
			valid: []string{"a", "Step-1:._9", `"Step-1:._9"`, strings.Repeat("k", 128), `"` + strings.Repeat("k", 128) + `"`, " \t\"step\"\t "},
			invalid: []string{
				"", `""`, `"step`, `step"`, `"step\"key"`, `"step\\key"`, "step/key", "step key",
				"step,other", `"step";p=1`, "étape", strings.Repeat("k", 129), `"` + strings.Repeat("k", 129) + `"`, "step\n",
			},
		},
		{
			name:  contracts.DispatchInvocationIDHeader,
			valid: []string{"a", "Invocation-1:._9", strings.Repeat("i", 128)},
			invalid: []string{
				"", `"invocation"`, " invocation", "invocation ", "invocation/step", "invocation,other",
				"invocation;v=1", "invocation\t", "invocation\n", "invocación", strings.Repeat("i", 129),
			},
		},
		{
			name:  contracts.DispatchInvocationDigestHeader,
			valid: []string{strings.Repeat("0", 64), strings.Repeat("abcdef", 10) + "abcd", strings.Repeat("ABCDEF", 10) + "ABCD", strings.Repeat("aB09", 16)},
			invalid: []string{
				"", strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("g", 64),
				" " + strings.Repeat("a", 64), `"` + strings.Repeat("a", 64) + `"`, strings.Repeat("é", 64), strings.Repeat("a", 64) + "\n",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var schema map[string]any
			for _, raw := range parameters {
				parameter := raw.(map[string]any)
				if parameter["name"] == row.name && parameter["in"] == "header" {
					schema, _ = parameter["schema"].(map[string]any)
				}
			}
			if schema == nil {
				t.Fatalf("POST /api/v2/issues/{key}/comments declares no %s header schema", row.name)
			}
			compiler := jsonschema.NewCompiler()
			compiler.DefaultDraft(jsonschema.Draft2020)
			const location = "https://example.com/header.json"
			if err := compiler.AddResource(location, schema); err != nil {
				t.Fatal(err)
			}
			compiled, err := compiler.Compile(location)
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range row.valid {
				if err := compiled.Validate(value); err != nil {
					t.Errorf("%s rejects valid value %q: %v", row.name, value, err)
				}
			}
			for _, value := range row.invalid {
				if err := compiled.Validate(value); err == nil {
					t.Errorf("%s accepts malformed value %q", row.name, value)
				}
			}
			if err := compiled.Validate(float64(1)); err == nil {
				t.Errorf("%s accepts a number instead of header text", row.name)
			}
		})
	}
}

func TestSignedRetroRatingOpenAPI(t *testing.T) {
	t.Parallel()
	_, legacy := readOpenAPI(t, apiV1)
	for _, name := range []string{"Submission", "Receipt"} {
		if _, exists := legacy.Components.Schemas[name]; exists {
			t.Errorf("v1 unexpectedly advertises a signed report %s", name)
		}
	}
	_, signed := readOpenAPI(t, apiV2)
	for _, name := range []string{"Submission", "Receipt"} {
		var schema struct {
			Properties map[string]struct {
				Type any `json:"type"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(signed.Components.Schemas[name], &schema); err != nil {
			t.Fatalf("v2 %s: %v", name, err)
		}
		for field, kind := range map[string]string{"rating": "integer", "rating_reason": "string"} {
			value := schema.Properties[field].Type
			if !openAPITypeHolds(value, kind) || !openAPITypeHolds(value, "null") || slices.Contains(schema.Required, field) {
				t.Errorf("v2 %s.%s type = %v, required = %v, want optional %s or null", name, field, value, schema.Required, kind)
			}
		}
	}
}
