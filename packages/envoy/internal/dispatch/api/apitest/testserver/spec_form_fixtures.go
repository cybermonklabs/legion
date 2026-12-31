//go:build testhooks

package testserver

import (
	"cmp"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type SpecFormTree struct {
	Handler  http.Handler
	Database *store.Store
	Deps     core.Deps
	Root     string
	Outside  string
}

func NewSpecFormTree(t *testing.T, options TestServerOptions) SpecFormTree {
	t.Helper()
	handler, database, deps := NewTestServer(t, options)
	return SeedSpecFormTree(t, handler, database, deps)
}

func SeedSpecFormTree(t *testing.T, handler http.Handler, database *store.Store, deps core.Deps) SpecFormTree {
	t.Helper()
	apitest.SeedPeople(t, database, "ada.lovelace@example.com")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ACME", "name": "Acme"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project ACME: status=%d body=%s", response.Code, response.Body.String())
	}
	root := apitest.CreateFormIssue(t, handler, "", "The root of the written account", "# The Spec\n\nThe design of the written account.\n")
	if root.Key != "ACME-1" {
		t.Fatalf("the first issue of ACME is %s, want ACME-1", root.Key)
	}
	outside := apitest.CreateFormIssue(t, handler, "", "A tree of some other work", "# Outside\n\nA plan of some other work.\n")
	return SpecFormTree{Handler: handler, Database: database, Deps: deps, Root: root.Key, Outside: outside.Key}
}

func UploadFormDocument(t *testing.T, handler http.Handler, issue, name, markdown string) model.Artifact {
	t.Helper()
	owner := "/api/v1/issues/" + issue + "/artifacts"
	response := apitest.SessionRequest(t, handler, http.MethodPost, owner, map[string]any{
		"name": name, "content": markdown, "actor": apitest.SessionActor(),
		"precondition": apitest.UploadBaseNamed(t, handler, owner, name),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s to %s: status=%d body=%s", name, issue, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[core.ArtifactUploadResponseForTest](t, response).Artifact
}

type approvalRequestRead struct {
	Ask      *model.Ask                   `json:"ask"`
	SpecForm *core.SpecFormSummaryForTest `json:"spec_form"`
}

func RequireFormRequestOpened(t *testing.T, response *httptest.ResponseRecorder) approvalRequestRead {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("request approval: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[approvalRequestRead](t, response)
	if read.Ask == nil {
		t.Fatalf("request approval answered no ask: %s", response.Body.String())
	}
	return read
}

type FormFault struct {
	Name, Node    string
	Kind          specform.Kind
	Clean, Broken string
	Excerpt       string
	Rule, Detail  string
	SteLong       string
}

var FormFaults = []FormFault{
	{Name: "three sentences", Node: "store-comment", Kind: specform.KindStatement,
		Clean:  "Dispatch stores each comment.",
		Broken: "Dispatch stores each comment. Dispatch indexes each comment. Dispatch shows each comment.",
		Rule:   "sentences", Detail: "it has 3 sentences, and a statement has one or two"},
	{Name: "a sentence of 26 words", Node: "refuse-write", Kind: specform.KindStatement,
		Clean:  "Dispatch refuses a write that breaks the document schema.",
		Broken: "Dispatch refuses a write of the whole text of a document when that text breaks the document schema, and it answers with one named error code.",
		Rule:   "sentence-words", Detail: `a sentence has 26 words, and a sentence has at most 25: "Dispatch refuses a write of the whole text"`,
		SteLong: `ASD-STE100 does not permit a sentence of more than 25 words: "26 words"`},
	{Name: "a hard finding of ASD-STE100", Node: "check-upload", Kind: specform.KindStatement,
		Clean:  "Dispatch checks each upload.",
		Broken: "Dispatch performs a validation of each upload.",
		Rule:   "ste100-nominalization", Detail: `ASD-STE100 does not permit an action frozen into a noun: "performs a validation"`},
	{Name: "a link to an issue", Node: "keep-answer", Kind: specform.KindStatement,
		Clean:  "Dispatch keeps each answer.",
		Broken: "Dispatch keeps each answer, as dispatch://ACME-12 asks.",
		Rule:   "dispatch-link", Detail: `it links to a record of Dispatch: "dispatch://ACME-12"`},
	{Name: "an incident", Node: "restart-listener", Kind: specform.KindStatement,
		Clean:  "Envoy restarts its listener when the listener stops.",
		Broken: "Envoy restarts its listener after incident INC-2041.",
		Rule:   "incident", Detail: `it names an incident: "incident INC-2041". Dispatch reads these forms as the name of an incident: #<n>, number <n>, a key such as INC-<n> and a date`},
	{Name: "a pull request", Node: "store-message", Kind: specform.KindStatement,
		Clean:  "Envoy stores each message.",
		Broken: "Envoy stores each message, as pull request #4031 makes it do.",
		Rule:   "pull-request", Detail: `it names a pull request: "pull request #4031". Dispatch reads these forms as the name of a pull request: #<n>, number <n>, <owner>/<repo>#<n> and its address`},
	{Name: "a person in a claim", Node: "approve-change", Kind: specform.KindClaim,
		Clean:  "Each change waits for its approval before it lands.",
		Broken: "Ada Lovelace approves each change before it lands.",
		Rule:   "person", Detail: `it names a person: "Ada Lovelace"`},
}

func (f FormFault) Document(body string) string {
	switch f.Kind {
	case specform.KindClaim:
		return fmt.Sprintf("# Spec\n\n:::check{#%s}\n%s\n:::\n", f.Node, body)
	case specform.KindProcedure:
		return fmt.Sprintf("# Spec\n\n:::check{#%s run=%q}\nDispatch keeps each record.\n:::\n", f.Node, body)
	case specform.KindDefinition, specform.KindLine:
		return apitest.SpecWithTerms(body)
	}
	return fmt.Sprintf("# Spec\n\n:::requirement{#%s}\n%s\n:::\n", f.Node, body)
}

func (f FormFault) Revise(t *testing.T, handler http.Handler, issue apitest.FormIssue) {
	t.Helper()
	if f.Kind != specform.KindProcedure {
		apitest.ReviseDocument(t, handler, issue.PrimaryArtifactID, f.Clean, f.Broken, 2)
		return
	}
	UploadFormDocument(t, handler, issue.Key, "spec.md", f.Document(f.Broken))
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
}

func (f FormFault) Lines(version int) []string {
	lines := []string{fmt.Sprintf("- %s %s in spec.md version %d: %s.", f.Kind, f.Node, version, f.Detail)}
	if f.SteLong != "" {
		lines = append(lines, fmt.Sprintf("- %s %s in spec.md version %d: %s.", f.Kind, f.Node, version, f.SteLong))
	}
	return lines
}

func (f FormFault) Findings(issue apitest.FormIssue, version int) []core.SpecFormFindingForTest {
	finding := func(rule specform.Rule, detail string) core.SpecFormFindingForTest {
		return core.SpecFormFindingForTest{
			Document: "spec.md", ArtifactID: issue.PrimaryArtifactID, Version: version,
			Finding: specform.Finding{
				Node: f.Node, Kind: f.Kind, Where: fmt.Sprintf("spec.md version %d", version),
				Rule: rule, Detail: detail, Excerpt: cmp.Or(f.Excerpt, f.Broken),
			},
		}
	}
	findings := []core.SpecFormFindingForTest{finding(specform.Rule(f.Rule), f.Detail)}
	if f.SteLong != "" {
		findings = append(findings, finding("ste100-long-sentence", f.SteLong))
	}
	return findings
}

func ReopenFormIssue(t *testing.T, tree SpecFormTree, issue string) int {
	t.Helper()
	apitest.CloseIssue(t, tree.Handler, issue)
	seq := apitest.LastIssueSeq(t, tree.Database, issue)
	if response := apitest.DispatchRequest(t, tree.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "todo"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("reopen %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return seq
}

func RequireLeftResolved(t *testing.T, handler http.Handler, database *store.Store, issue string, seq int, ask, line string, actor model.Actor) {
	t.Helper()
	got := ReadBlockAsk(t, handler, ask)
	if got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != "resolved" {
		t.Fatalf("request %s = %s %#v, want resolved with kind resolved", ask, got.State, got.Resolution)
	}
	if got.Resolution.Reason != apitest.RestoreReason(line) {
		t.Fatalf("request %s reason =\n%s\nwant\n%s", ask, got.Resolution.Reason, apitest.RestoreReason(line))
	}
	if got.Resolution.Actor.Kind != actor.Kind || got.Resolution.Actor.ID != actor.ID {
		t.Fatalf("request %s resolved by %#v, want %#v", ask, got.Resolution.Actor, actor)
	}
	if opened := apitest.AskEventsAfter(t, database, issue, seq, ask, "ask.opened"); opened != 0 {
		t.Fatalf("request %s has %d ask.opened events after the reopen, want none", ask, opened)
	}
	if resolved := apitest.AskEventsAfter(t, database, issue, seq, ask, "ask.resolved"); resolved != 1 {
		t.Fatalf("request %s has %d ask.resolved events after the reopen, want 1", ask, resolved)
	}
}
