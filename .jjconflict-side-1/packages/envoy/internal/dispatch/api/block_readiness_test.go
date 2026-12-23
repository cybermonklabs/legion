package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const readinessRouteBlock = "a1234567-1234-4234-8234-123456789abc"

type readinessAnswer struct {
	Node struct {
		Type    string         `json:"type"`
		Attrs   map[string]any `json:"attrs"`
		Content []struct {
			Type    string `json:"type"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"content"`
	} `json:"node"`
	Ask       *model.TextAsk    `json:"ask"`
	Document  string            `json:"document"`
	Admission map[string]string `json:"admission"`
}

var readinessDocumentVersion = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func readinessTarget(artifactID, blockID string) string {
	return fmt.Sprintf("/api/v2/artifacts/%s/blocks/%s/readiness?schema_version=%d&schema_creatable=%d",
		artifactID, blockID, pmdoc.SchemaVersion(), pmdoc.SchemaCreatable())
}

func readinessRequest(t *testing.T, handler http.Handler, target string) readinessAnswer {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s, want 200", target, response.Code, response.Body.String())
	}
	return decodeBody[readinessAnswer](t, response)
}

func requireReadinessAdmission(t *testing.T, answer readinessAnswer, state, code, otherwise string) {
	t.Helper()
	want := map[string]string{"state": state}
	if code != "" {
		want["code"] = code
	}
	if otherwise != "" {
		want["otherwise"] = otherwise
	}
	if !maps.Equal(answer.Admission, want) {
		t.Fatalf("admission = %v, want exactly %v", answer.Admission, want)
	}
}

func readinessRequirementDocument(t *testing.T, handler http.Handler) (model.Issue, model.Artifact) {
	t.Helper()
	issue := createArtifactIssue(t, handler)
	artifact := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "readiness.md",
		":::requirement{#"+readinessRouteBlock+"}\nKeep the record.\n:::\n").Artifact
	return issue, artifact
}

func TestBlockReadinessRouteAnswersTheAuthoritativeBlockAndAsk(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	issue := createArtifactIssue(t, handler)
	artifact := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "readiness.md",
		":::ask{#"+readinessRouteBlock+" urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Now.\n- Hold: Later.\n:::\n").Artifact
	settleDocumentNow(t, deps.Docs.(*docs.Service), database, artifact.ID)
	target := readinessTarget(artifact.ID, readinessRouteBlock)
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("readiness: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	answer := decodeBody[readinessAnswer](t, response)
	if answer.Node.Type != "ask" || answer.Node.Attrs["blockId"] != readinessRouteBlock ||
		answer.Node.Attrs["multiple"] != false || len(answer.Node.Content) != 2 ||
		answer.Node.Content[0].Content[0].Text != "Ship it?" {
		t.Fatalf("readiness node = %+v, want the selected ask's ProseMirror node", answer.Node)
	}
	if answer.Ask == nil || answer.Ask.BlockID != readinessRouteBlock || answer.Ask.State != "open" {
		t.Fatalf("readiness ask = %+v, want this block's open ask", answer.Ask)
	}
	requireReadinessAdmission(t, answer, "writable", "", "")
	if !readinessDocumentVersion.MatchString(answer.Document) {
		t.Fatalf("document = %q, want the authoritative tree's SHA-256", answer.Document)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil || len(fields) != 4 {
		t.Fatalf("readiness fields = %v (%v), want node, ask, document and admission", fields, err)
	}
	if again := readinessRequest(t, handler, target); again.Document != answer.Document {
		t.Fatalf("unchanged document answered %q then %q", answer.Document, again.Document)
	}
}

func TestBlockReadinessRouteAnswersAClosedIssueReadOnly(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	issue, artifact := readinessRequirementDocument(t, handler)
	if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = $1`, issue.Key); err != nil {
		t.Fatal(err)
	}
	answer := readinessRequest(t, handler, readinessTarget(artifact.ID, readinessRouteBlock))
	if answer.Node.Type != "requirement" || answer.Ask != nil {
		t.Fatalf("closed readiness = %+v, want the requirement and no ask", answer)
	}
	requireReadinessAdmission(t, answer, "read_only", "", "")
}

// A person's sign-in and a broker-issued token acting as that same person read one block's
// readiness: the person is answered writable and the token read_only, which is what the document
// socket admits each (TestADocumentSocketAdmitsABrokerTokenAsItsSession answers a token's socket
// readonly), since only a person's connection writes.
//
// Control: admitsWriting without the caller's kind, the rule before readiness took the caller,
// answers the token writable, and the row fails on the token's admission.
func TestBlockReadinessRouteAnswersEachCallerWhatItsSocketAdmits(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	_, artifact := readinessRequirementDocument(t, rig.handler)
	target := readinessTarget(artifact.ID, readinessRouteBlock)
	requireReadinessAdmission(t, readinessRequest(t, rig.handler, target), "writable", "", "")
	caller := newBrokerCaller(t)
	const token = "a-token-acting-as-its-person"
	rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
	response := rig.serve(caller.presenting(t, http.MethodGet, target, token, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("readiness under a broker token: status=%d body=%s, want 200", response.Code, response.Body.String())
	}
	requireReadinessAdmission(t, decodeBody[readinessAnswer](t, response), "read_only", "", "")
}

func TestBlockReadinessRouteAnswersARetiredDocumentAsTheSocketsRefusal(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, query, otherwise string
		closed                 bool
	}{
		{name: "admitted page", otherwise: "writable"},
		{name: "closed issue", closed: true, otherwise: "read_only"},
		{name: "unadmitted page", query: "schema_version=0&schema_creatable=1", otherwise: "read_only"},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			issue, artifact := readinessRequirementDocument(t, handler)
			if test.closed {
				if _, err := database.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = $1`, issue.Key); err != nil {
					t.Fatal(err)
				}
			}
			target := readinessTarget(artifact.ID, readinessRouteBlock)
			if test.query != "" {
				base, _, _ := strings.Cut(target, "?")
				target = base + "?" + test.query
			}
			before := readinessRequest(t, handler, target)
			requireReadinessAdmission(t, before, test.otherwise, "", "")
			retireTestDocument(t, database, artifact.ID)
			answer := readinessRequest(t, handler, target)
			if answer.Node.Type != "requirement" || !readinessDocumentVersion.MatchString(answer.Document) {
				t.Fatalf("retired readiness = %+v, want its node and content version still served", answer)
			}
			requireReadinessAdmission(t, answer, "refused", "DOCUMENT_RETIRED", test.otherwise)
		})
	}
}

func TestBlockReadinessRouteUsesSocketSchemaParameters(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, artifact := readinessRequirementDocument(t, handler)
	base, _, _ := strings.Cut(readinessTarget(artifact.ID, readinessRouteBlock), "?")
	for _, test := range []struct{ query, state string }{
		{query: fmt.Sprintf("schema_version=%d", pmdoc.SchemaVersion()), state: "writable"},
		{query: "schema_version=not-a-number", state: "read_only"},
		{query: "schema_version=0&schema_creatable=1", state: "read_only"},
		{query: fmt.Sprintf("schema_version=%d&schema_creatable=0", pmdoc.SchemaVersion()), state: "read_only"},
		{query: fmt.Sprintf("schema_version=%d&schema_creatable=", pmdoc.SchemaVersion()), state: "read_only"},
	} {
		t.Run(test.query, func(t *testing.T) {
			requireReadinessAdmission(t, readinessRequest(t, handler, base+"?"+test.query), test.state, "", "")
		})
	}
}

func TestBlockReadinessRouteRefusesAMissingBlockWithACode(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, artifact := readinessRequirementDocument(t, handler)
	response := dispatchRequest(t, handler, http.MethodGet, readinessTarget(artifact.ID, "b7654321-4321-4321-8321-cba987654321"), nil, "alice")
	if response.Code != http.StatusNotFound {
		t.Fatalf("missing block: status=%d body=%s, want 404", response.Code, response.Body.String())
	}
	if code := decodeBody[struct {
		Code string `json:"code"`
	}](t, response).Code; code != "BLOCK_NOT_FOUND" {
		t.Fatalf("missing block code = %q, want BLOCK_NOT_FOUND", code)
	}
}

func TestBlockReadinessRouteRefusesTheSameCallerAsADocumentRead(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	_, artifact := readinessRequirementDocument(t, handler)
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+artifact.ID+"/blocks/"+readinessRouteBlock, nil, "")
	response := dispatchRequest(t, handler, http.MethodGet, readinessTarget(artifact.ID, readinessRouteBlock), nil, "")
	if read.Code != http.StatusUnauthorized || response.Code != read.Code {
		t.Fatalf("block read=%d readiness=%d %s, want both refused 401", read.Code, response.Code, response.Body.String())
	}
	type refusal struct {
		Code string `json:"code"`
	}
	if readCode, readinessCode := decodeBody[refusal](t, read).Code, decodeBody[refusal](t, response).Code; readCode != readinessCode {
		t.Fatalf("block read refusal=%q readiness refusal=%q, want the same refusal", readCode, readinessCode)
	}
}

func TestBlockReadinessAdmissionSchemaIsATaggedUnion(t *testing.T) {
	t.Parallel()
	document, _ := readOpenAPITreeOf(t, apiV2)
	admission := openAPIAt(document.(map[string]any), "components", "schemas", "BlockAdmission")
	if arms, _ := admission["oneOf"].([]any); len(arms) != 3 {
		t.Fatalf("admission schema = %v, want oneOf writable, read_only and refused", admission)
	}
	const location = "https://dispatch.example/readiness.openapi.json"
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	if err := compiler.AddResource(location, document); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(location + "#/components/schemas/BlockAdmission")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		body string
		want bool
	}{
		{body: `{"state":"writable"}`, want: true},
		{body: `{"state":"read_only"}`, want: true},
		{body: `{"state":"refused","code":"DOCUMENT_RETIRED","otherwise":"writable"}`, want: true},
		{body: `{"state":"refused","code":"DOCUMENT_RETIRED","otherwise":"read_only"}`, want: true},
		{body: `{"state":"refused","otherwise":"writable"}`},
		{body: `{"state":"refused","code":"DOCUMENT_RETIRED"}`},
		{body: `{"state":"refused","code":"OTHER","otherwise":"writable"}`},
		{body: `{"state":"refused","code":"DOCUMENT_RETIRED","otherwise":"refused"}`},
		{body: `{"state":"writable","code":"DOCUMENT_RETIRED"}`},
		{body: `{"state":"writable","otherwise":"writable"}`},
		{body: `{"state":"read_only","code":"DOCUMENT_RETIRED"}`},
		{body: `{"state":"read_only","otherwise":"read_only"}`},
		{body: `{"state":"unknown"}`},
		{body: `{}`},
	} {
		t.Run(test.body, func(t *testing.T) {
			value, err := jsonschema.UnmarshalJSON(strings.NewReader(test.body))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(value); (err == nil) != test.want {
				t.Fatalf("admission %s: validation error = %v, want valid %t", test.body, err, test.want)
			}
		})
	}
}
