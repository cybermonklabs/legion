// as_of_client_refusal_test.go holds the refusal of a read at a cut whose answer would leave out
// the kind of an issue's document to a client that reads such an answer wrong
// (refuseOldClientAtCut, asOfClientOf): which User-Agent is refused, under which client and form,
// and with what message; that each of the six reads that can leave out a document's kind refuses
// it at a cut from as_of and from a token; that every other read and every other client is served
// as before; that each refusal is logged and counted; and that the six reads, and no other,
// describe it. One world (newClientRefusalWorld) holds a Verification document that a Markdown
// upload converted after the cut, whose kind at the cut no record gives, and which puts that
// reason on all six reads, with the fixtures of as_of_converted_document_test.go.
package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The messages of the refusal to each client, written out here and not read from the server, so a
// message that drifted from them fails.
const (
	piEnvoyRefusal = "this read at a past time leaves out the kind of a document, which pi-envoy reads right only from release 21.107.1 on, " +
		"and this client names an older pi-envoy or a build from source: update pi-envoy with omp plugin install @sjawhar/pi-envoy"
	claudeEnvoyRefusal = "this read at a past time leaves out the kind of a document, which claude-envoy reads right only from release 6.110.1 on, " +
		"and this client names an older claude-envoy or a build from source: update claude-envoy with " +
		"claude plugin marketplace update legion-plugins, then claude plugin update claude-envoy@legion-plugins"
	codexEnvoyRefusal = "this read at a past time leaves out the kind of a document, which codex-envoy reads right only from release 6.110.1 on, " +
		"and this client names an older codex-envoy or a build from source: install codex-envoy again with " +
		"codex plugin marketplace add cybermonklabs/legion, then codex plugin add codex-envoy@legion-plugins"
	unnamedClientRefusal = "this read at a past time leaves out the kind of a document, which the Envoy plugins read right only from " +
		"pi-envoy 21.107.1, claude-envoy 6.110.1 and codex-envoy 6.110.1 on, and this client names none of their releases: " +
		"update the plugin that runs it (pi-envoy: omp plugin install @sjawhar/pi-envoy; " +
		"claude-envoy: claude plugin marketplace update legion-plugins, then claude plugin update claude-envoy@legion-plugins; " +
		"codex-envoy: codex plugin marketplace add cybermonklabs/legion, then codex plugin add codex-envoy@legion-plugins), " +
		"or, for a program that is no Envoy plugin, send a User-Agent that names it"
)

// clientRefusalMessages is the message of the refusal to each client the counter names.
var clientRefusalMessages = map[string]string{
	"pi-envoy":     piEnvoyRefusal,
	"claude-envoy": claudeEnvoyRefusal,
	"codex-envoy":  codexEnvoyRefusal,
	"unnamed":      unnamedClientRefusal,
}

// The classes of the inventory's rows: what each header stands for.
const (
	classFirstNamed = "the first release that named itself"
	classBelowFixed = "the release below the first fixed one"
	classFirstFixed = "the first fixed release"
	classLater      = "a release after the first fixed one"
	classBun        = "Bun's default alone"
	classSource     = "a build from source"
	classServed     = "a client no plugin release reads wrong as"
)

// clientRefusalRow is one User-Agent header of the inventory: its class, whether a read at a cut
// that leaves out a document's kind refuses it, and the client and the form the refusal's counter
// names it by, both empty for a header that names no plugin and is not Bun's default.
type clientRefusalRow struct {
	class, header string
	refused       bool
	client, form  string
}

// message is the refusal's message to the row's client, empty for a client that is served.
func (row clientRefusalRow) message() string {
	if !row.refused {
		return ""
	}
	return clientRefusalMessages[row.client]
}

// skillScenariosUserAgent is the program and pi-legion package release sent by
// packages/pi-legion/scripts/skill-scenarios/production-dispatch.ts (SKILL_SCENARIOS_USER_AGENT).
// Keep this served-client fixture in sync with that value and packages/pi-legion/package.json.
const skillScenariosUserAgent = "legion-skill-scenarios/18.14.1"

// clientRefusalInventory is one row per User-Agent header: each form of each plugin (the plugin's
// own, its hooks' and its dispatch command's) at the first release that named itself (21.39.0,
// 6.39.0), the release below its first fixed one, its first fixed release and a later one; Bun's
// default; each build from source in each form; and each client the refusal serves.
var clientRefusalInventory = []clientRefusalRow{
	{classFirstNamed, "pi-envoy/21.39.0", true, "pi-envoy", "plugin"},
	{classBelowFixed, "pi-envoy/21.107.0", true, "pi-envoy", "plugin"},
	{classFirstFixed, "pi-envoy/21.107.1", false, "pi-envoy", "plugin"},
	{classLater, "pi-envoy/21.113.0", false, "pi-envoy", "plugin"},
	{classFirstNamed, "dispatch/21.39.0 (@sjawhar/pi-envoy)", true, "pi-envoy", "dispatch"},
	{classBelowFixed, "dispatch/21.107.0 (@sjawhar/pi-envoy)", true, "pi-envoy", "dispatch"},
	{classFirstFixed, "dispatch/21.107.1 (@sjawhar/pi-envoy)", false, "pi-envoy", "dispatch"},
	{classLater, "dispatch/21.113.0 (@sjawhar/pi-envoy)", false, "pi-envoy", "dispatch"},

	{classFirstNamed, "claude-envoy/6.39.0", true, "claude-envoy", "plugin"},
	{classBelowFixed, "claude-envoy/6.110.0", true, "claude-envoy", "plugin"},
	{classFirstFixed, "claude-envoy/6.110.1", false, "claude-envoy", "plugin"},
	{classLater, "claude-envoy/6.115.1", false, "claude-envoy", "plugin"},
	{classFirstNamed, "claude-envoy-hooks/6.39.0", true, "claude-envoy", "hooks"},
	{classBelowFixed, "claude-envoy-hooks/6.110.0", true, "claude-envoy", "hooks"},
	{classFirstFixed, "claude-envoy-hooks/6.110.1", false, "claude-envoy", "hooks"},
	{classLater, "claude-envoy-hooks/6.115.1", false, "claude-envoy", "hooks"},
	{classFirstNamed, "dispatch/6.39.0 (@sjawhar/claude-envoy)", true, "claude-envoy", "dispatch"},
	{classBelowFixed, "dispatch/6.110.0 (@sjawhar/claude-envoy)", true, "claude-envoy", "dispatch"},
	{classFirstFixed, "dispatch/6.110.1 (@sjawhar/claude-envoy)", false, "claude-envoy", "dispatch"},
	{classLater, "dispatch/6.115.1 (@sjawhar/claude-envoy)", false, "claude-envoy", "dispatch"},

	{classFirstNamed, "codex-envoy/6.39.0", true, "codex-envoy", "plugin"},
	{classBelowFixed, "codex-envoy/6.110.0", true, "codex-envoy", "plugin"},
	{classFirstFixed, "codex-envoy/6.110.1", false, "codex-envoy", "plugin"},
	{classLater, "codex-envoy/7.0.0", false, "codex-envoy", "plugin"},
	{classFirstNamed, "codex-envoy-hooks/6.39.0", true, "codex-envoy", "hooks"},
	{classBelowFixed, "codex-envoy-hooks/6.110.0", true, "codex-envoy", "hooks"},
	{classFirstFixed, "codex-envoy-hooks/6.110.1", false, "codex-envoy", "hooks"},
	{classLater, "codex-envoy-hooks/7.0.0", false, "codex-envoy", "hooks"},
	{classFirstNamed, "dispatch/6.39.0 (@sjawhar/codex-envoy)", true, "codex-envoy", "dispatch"},
	{classBelowFixed, "dispatch/6.110.0 (@sjawhar/codex-envoy)", true, "codex-envoy", "dispatch"},
	{classFirstFixed, "dispatch/6.110.1 (@sjawhar/codex-envoy)", false, "codex-envoy", "dispatch"},
	{classLater, "dispatch/7.0.0 (@sjawhar/codex-envoy)", false, "codex-envoy", "dispatch"},

	{classBun, "Bun/1.3.4", true, "unnamed", "bun"},
	{classBun, "Bun/1.1.38", true, "unnamed", "bun"},

	{classSource, "pi-envoy/16.12.1", true, "pi-envoy", "source"},
	{classSource, "dispatch/16.12.1 (@sjawhar/pi-envoy)", true, "pi-envoy", "source"},
	{classSource, "claude-envoy/1.0.0", true, "claude-envoy", "source"},
	{classSource, "claude-envoy-hooks/1.0.0", true, "claude-envoy", "source"},
	{classSource, "dispatch/1.0.0 (@sjawhar/claude-envoy)", true, "claude-envoy", "source"},
	{classSource, "codex-envoy/1.0.0", true, "codex-envoy", "source"},
	{classSource, "codex-envoy-hooks/1.0.0", true, "codex-envoy", "source"},
	{classSource, "dispatch/1.0.0 (@sjawhar/codex-envoy)", true, "codex-envoy", "source"},
	{classSource, "dispatch/0.0.0-dev (source)", true, "unnamed", "source"},

	// The web app, in a browser, and any other program that names itself.
	{classServed, "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36", false, "", ""},
	{classServed, "Mozilla/5.0", false, "", ""},
	{classServed, "", false, "", ""},
	{classServed, "dispatch-client/1.4.2", false, "", ""},
	{classServed, skillScenariosUserAgent, false, "", ""},
	{classServed, "dispatch/21.39.0 (@acme/release-tools)", false, "", ""},
	// A plugin's form whose release does not read as three numbers.
	{classServed, "pi-envoy/main", false, "pi-envoy", "plugin"},
	{classServed, "claude-envoy-hooks/dev", false, "claude-envoy", "hooks"},
	{classServed, "dispatch/next (@sjawhar/codex-envoy)", false, "codex-envoy", "dispatch"},
	{classServed, "codex-envoy/6.110", false, "codex-envoy", "plugin"},
}

// inventoryRow is the inventory's row of header, and fails the test where it holds none.
func inventoryRow(t *testing.T, header string) clientRefusalRow {
	t.Helper()
	index := slices.IndexFunc(clientRefusalInventory, func(row clientRefusalRow) bool { return row.header == header })
	if index < 0 {
		t.Fatalf("the inventory holds no row of %q", header)
	}
	return clientRefusalInventory[index]
}

// TestTheClientRefusalTableNamesEachFormAndItsFirstFixedRelease: each User-Agent of the inventory
// reads as its row says: refused or served, under its client and its form, and refused with its
// client's message. Each form of each plugin is held at the first release that named itself, the
// release below its first fixed one, its first fixed release and a later one.
func TestTheClientRefusalTableNamesEachFormAndItsFirstFixedRelease(t *testing.T) {
	t.Parallel()
	headers := map[string]bool{}
	classes := map[string]int{}
	for _, row := range clientRefusalInventory {
		if headers[row.header] {
			t.Errorf("the inventory holds the User-Agent %q twice", row.header)
		}
		headers[row.header] = true
		classes[row.client+" "+row.form+" "+row.class]++
		got := asOfClientOf(row.header)
		message := ""
		if got.refused {
			message = got.message()
		}
		if got.refused != row.refused || got.client != row.client || got.form != row.form || message != row.message() {
			t.Errorf("the User-Agent %q (%s) reads refused %t, client %q, form %q and message %q; want refused %t, client %q, form %q and message %q",
				row.header, row.class, got.refused, got.client, got.form, message, row.refused, row.client, row.form, row.message())
		}
	}
	for _, form := range []struct{ client, form string }{
		{"pi-envoy", "plugin"}, {"pi-envoy", "dispatch"},
		{"claude-envoy", "plugin"}, {"claude-envoy", "hooks"}, {"claude-envoy", "dispatch"},
		{"codex-envoy", "plugin"}, {"codex-envoy", "hooks"}, {"codex-envoy", "dispatch"},
	} {
		for _, class := range []string{classFirstNamed, classBelowFixed, classFirstFixed, classLater} {
			if held := classes[form.client+" "+form.form+" "+class]; held != 1 {
				t.Errorf("the inventory holds %d rows of %s's %s form at %s, want one", held, form.client, form.form, class)
			}
		}
	}
}

// clientRefusalRead is one of the six reads that can leave out the kind of a document, as the
// world reads it: its route, its target, and kind, the member that names the converted
// Verification document's unknown kind in the read's Dispatch-As-Of-Absent at the cut.
type clientRefusalRead struct {
	route, target, kind string
}

// theReadsThatLeaveOutAnUnknownKind are the routes whose answer at a cut can leave out the kind of
// an issue's document, written out here and not read from asof.AbsentFields, so a route that joins
// them or leaves them is a decision made here on purpose.
var theReadsThatLeaveOutAnUnknownKind = []string{
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/issues/{key}/artifacts/{slug}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/issues/{key}",
	"GET /api/v1/inbox",
}

// clientRefusalWorld is a server for one test of this file with the broker that answers alice's
// read-only token cut at the world's cut, its project, which gates the criteria and the spec, and
// one issue of it with an ask that waits on alice. Before the cut the issue holds a Verification
// document stored as a file whose version 2 holds neither text nor bytes, and a plan stored as a
// picture in the file store whose artifact.created no record holds; after the cut a Markdown
// upload under each name made it the issue's document of that role. No record gives whether the
// Verification document was a document at the cut, so each of the six reads leaves out its kind,
// or the approval its gate line copies from it. The plan held bytes then, so its text and its
// blocks are refused 400 NOT_DOCUMENT at the cut. notes.md, a document, and data.txt, a file whose
// artifact.created gives its kind, read with their kind at the cut, as the spec does.
type clientRefusalWorld struct {
	rig                                   *asOfRig
	project, issue, owner                 string
	verification, plan, notes, data, spec string
	cut                                   asof.Cut
	// token is alice's read-only token cut at the cut.
	token asOfReader
}

// newClientRefusalWorld writes the world on project, with registry as the server's metrics (nil
// for none).
func newClientRefusalWorld(t *testing.T, project string, registry *metrics.Registry) *clientRefusalWorld {
	t.Helper()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	memory := filestest.NewMemory()
	rig := &asOfRig{brokerTokenRig: newBrokerTokenRigOn(t, testServerOptions{
		store: database, envoyURL: newAsOfListener(t), testHooks: true, files: memory, metrics: registry,
	}), key: newBrokerCaller(t)}
	asOfWrite(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Old clients at a cut"}, "alice")
	asOfWrite(t, rig.handler, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", map[string]any{"assignee": "alice"}, "alice")
	issue := asOfIssue(t, rig.handler, map[string]any{
		"project": project, "title": "Documents whose kind no record gives", "spec": "# Spec\n\nApprove this.\n",
	})
	w := &clientRefusalWorld{rig: rig, project: project, issue: issue.Key, owner: "/api/v1/issues/" + issue.Key, spec: issue.PrimaryArtifactID}
	publishGatedSteps(t, rig.handler, project, []string{model.GatedStepCriteria, model.GatedStepSpec})
	createIssueAsk(t, rig.handler, issue.Key, "Do the checks hold?")
	w.verification = seedRoleFileAsAnEarlierUpload(t, database, rig.served.deps.Events, memory, issue.Key, "verification.md", "file",
		"text/plain; charset=utf-8", []byte("The checks, typed in an editor.\n"), false, true)
	seedEmptyVersion(t, database, w.verification, "verification.md")
	w.plan = seedRoleFileAsAnEarlierUpload(t, database, rig.served.deps.Events, memory, issue.Key, "plan.md", "image",
		"image/png", pngBytes("the plan, drawn"), true, false)
	w.notes = asOfUpload(t, rig.handler, w.owner, "notes.md", "# Notes\n\nNever a file.\n").ID
	uploaded := multipartRequest(t, rig.handler, w.owner+"/artifacts", map[string]string{"name": "data.txt"}, "data.txt", "text/plain",
		[]byte("Never a document.\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload data.txt: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	w.data = decodeBody[uploadedArtifact](t, uploaded).Artifact.ID
	rig.settle(t)
	w.cut = rig.cut(t)
	awaitDatabasePast(t, database, w.cut.Time())

	convertWithMarkdown(t, rig.handler, w.owner, "verification.md", "# Verification\n\nThe checks as Markdown.\n")
	convertWithMarkdown(t, rig.handler, w.owner, "plan.md", "# Plan\n\nThe plan as Markdown.\n")
	rig.settle(t)
	w.token = rig.cutCaller(t, w.cut)
	return w
}

// reads are the six reads of the world, one for each of theReadsThatLeaveOutAnUnknownKind.
func (w *clientRefusalWorld) reads() []clientRefusalRead {
	return []clientRefusalRead{
		{"GET /api/v1/artifacts/{id}", "/api/v1/artifacts/" + w.verification, "/kind"},
		{"GET /api/v1/issues/{key}/artifacts/{slug}", w.owner + "/artifacts/verification-md", "/kind"},
		{"GET /api/v1/issues/{key}/artifacts", w.owner + "/artifacts", "/*/kind"},
		{"GET /api/v1/projects/{key}/artifacts", "/api/v1/projects/" + w.project + "/artifacts", "/*/kind"},
		{"GET /api/v1/issues/{key}", w.owner, "/artifacts/*/kind"},
		{"GET /api/v1/inbox", "/api/v1/inbox?project=" + w.project, "/*/approval_gate/*/approval"},
	}
}

// read sends GET target as alice, by the test identity's header, with userAgent as its
// User-Agent ("" sends the header empty), and keeps the answer.
func (w *clientRefusalWorld) read(t *testing.T, userAgent, target string) asOfAnswer {
	t.Helper()
	return w.send(newDispatchRequest(t, http.MethodGet, target, nil, "alice"), userAgent)
}

// readAtCut is read with as_of at the world's cut.
func (w *clientRefusalWorld) readAtCut(t *testing.T, userAgent, target string) asOfAnswer {
	t.Helper()
	return w.read(t, userAgent, withAsOf(t, target, w.cut))
}

// readWithCutToken sends GET target with alice's read-only token cut at the world's cut, a fresh
// proof and userAgent, and keeps the answer.
func (w *clientRefusalWorld) readWithCutToken(t *testing.T, userAgent, target string) asOfAnswer {
	t.Helper()
	return w.send(w.rig.key.presenting(t, http.MethodGet, target, w.token.token, nil), userAgent)
}

// send serves request with userAgent as its User-Agent and keeps the answer.
func (w *clientRefusalWorld) send(request *http.Request, userAgent string) asOfAnswer {
	request.Header.Set("User-Agent", userAgent)
	response := w.rig.serve(request)
	return asOfAnswer{status: response.Code, header: response.Header().Clone(), body: bytes.Clone(response.Body.Bytes())}
}

// servedAtCutProblem says how answer differs from an answer at the world's cut that names kind
// among the members it leaves out, and is empty when it is one: 200, naming the cut in
// Dispatch-As-Of and kind in Dispatch-As-Of-Absent.
func (w *clientRefusalWorld) servedAtCutProblem(answer asOfAnswer, kind string) string {
	switch {
	case answer.status != http.StatusOK:
		return fmt.Sprintf("answers %d %s, want 200", answer.status, abbreviateAnswer(answer.body))
	case answer.header.Get(contracts.DispatchAsOfHeader) != w.cut.String():
		return fmt.Sprintf("names the cut %q in %s, want %s", answer.header.Get(contracts.DispatchAsOfHeader), contracts.DispatchAsOfHeader, w.cut)
	case !slices.Contains(absentPointers(answer.header.Get(contracts.DispatchAsOfAbsentHeader)), kind):
		return fmt.Sprintf("names %q absent, want %s among them: the world puts the unknown kind on the read",
			answer.header.Get(contracts.DispatchAsOfAbsentHeader), kind)
	}
	return ""
}

// clientRefusalProblem says how answer differs from the refusal of an old client with message,
// and is empty when it is that refusal: 400 AS_OF_CLIENT_NOT_SERVED with that message, and neither
// Dispatch-As-Of nor Dispatch-As-Of-Absent, since a refusal answers no question about the past.
func clientRefusalProblem(answer asOfAnswer, message string) string {
	var refusal refusalAnswer
	_ = json.Unmarshal(answer.body, &refusal)
	switch {
	case answer.status != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfClientNotServed:
		return fmt.Sprintf("answers %d %s, want 400 %s", answer.status, abbreviateAnswer(answer.body), contracts.DispatchAsOfClientNotServed)
	case refusal.Error != message:
		return fmt.Sprintf("refuses with the message %q, want %q", refusal.Error, message)
	case answer.header.Get(contracts.DispatchAsOfHeader) != "" || answer.header.Get(contracts.DispatchAsOfAbsentHeader) != "":
		return fmt.Sprintf("refuses with %s %q and %s %q, want neither", contracts.DispatchAsOfHeader, answer.header.Get(contracts.DispatchAsOfHeader),
			contracts.DispatchAsOfAbsentHeader, answer.header.Get(contracts.DispatchAsOfAbsentHeader))
	}
	return ""
}

// TestAnOldReaderIsRefusedOnEachReadThatLeavesOutAnUnknownKindAtACut: a pi-envoy release below
// the first fixed one is refused each of the six reads at a cut whose answer would leave out the
// kind of a document, at a cut from as_of and at the cut of a read-only token alike: 400
// AS_OF_CLIENT_NOT_SERVED with its row's message, and no header of a past-time answer.
func TestAnOldReaderIsRefusedOnEachReadThatLeavesOutAnUnknownKindAtACut(t *testing.T) {
	t.Parallel()
	w := newClientRefusalWorld(t, "ACRB", nil)
	row := inventoryRow(t, "pi-envoy/21.107.0")
	for _, source := range []struct {
		name string
		read func(t *testing.T, userAgent, target string) asOfAnswer
	}{
		{"as_of", w.readAtCut},
		{"token", w.readWithCutToken},
	} {
		t.Run(source.name, func(t *testing.T) {
			for _, read := range w.reads() {
				if problem := clientRefusalProblem(source.read(t, row.header, read.target), row.message()); problem != "" {
					t.Errorf("%s with User-Agent %q at the cut: %s", read.route, row.header, problem)
				}
			}
		})
	}
}

// TestEachRefusedFormIsRefusedOnOneRouteAndServedOutsideThem: each refused User-Agent of the
// inventory, taking the six reads in turn, is refused its read at the cut with its row's message,
// and is served that read at no cut and the bytes of the Verification document's version 1 at the
// cut, which leave out no kind.
func TestEachRefusedFormIsRefusedOnOneRouteAndServedOutsideThem(t *testing.T) {
	t.Parallel()
	w := newClientRefusalWorld(t, "ACRC", nil)
	reads := w.reads()
	version := "/api/v1/artifacts/" + w.verification + "/versions/1"
	refused := 0
	for _, row := range clientRefusalInventory {
		if !row.refused {
			continue
		}
		read := reads[refused%len(reads)]
		refused++
		if problem := clientRefusalProblem(w.readAtCut(t, row.header, read.target), row.message()); problem != "" {
			t.Errorf("%s with User-Agent %q (%s) at the cut: %s", read.route, row.header, row.class, problem)
		}
		if now := w.read(t, row.header, read.target); now.status != http.StatusOK {
			t.Errorf("%s with User-Agent %q at no cut answers %d %s, want 200", read.route, row.header, now.status, abbreviateAnswer(now.body))
		}
		if bytesThen := w.readAtCut(t, row.header, version); bytesThen.status != http.StatusOK {
			t.Errorf("GET %s with User-Agent %q at the cut answers %d %s, want 200: a version's bytes leave out no kind",
				version, row.header, bytesThen.status, abbreviateAnswer(bytesThen.body))
		}
	}
	if refused < len(reads) {
		t.Fatalf("the inventory holds %d refused User-Agents, fewer than the %d reads", refused, len(reads))
	}
}

// TestTheFirstFixedReleaseOfEachPluginIsServedAtACut: each form of each plugin at its first fixed
// release, and the skill-scenarios capture program, read each of the six reads at the cut as a read
// with no User-Agent does, via both as_of and a cut token: 200, naming the cut, and naming absent
// the members that read names, the unknown kind among them.
func TestTheFirstFixedReleaseOfEachPluginIsServedAtACut(t *testing.T) {
	t.Parallel()
	w := newClientRefusalWorld(t, "ACRD", nil)
	var fixed []clientRefusalRow
	for _, row := range clientRefusalInventory {
		if row.class == classFirstFixed {
			fixed = append(fixed, row)
		}
	}
	if len(fixed) != 8 {
		t.Fatalf("the inventory holds %d first fixed releases, want one for each of the 8 forms", len(fixed))
	}
	served := append(fixed, inventoryRow(t, skillScenariosUserAgent))
	for _, source := range []struct {
		name string
		read func(t *testing.T, userAgent, target string) asOfAnswer
	}{
		{"as_of", w.readAtCut},
		{"token", w.readWithCutToken},
	} {
		t.Run(source.name, func(t *testing.T) {
			for _, read := range w.reads() {
				reference := source.read(t, "", read.target)
				if problem := w.servedAtCutProblem(reference, read.kind); problem != "" {
					t.Fatalf("%s with no User-Agent at the cut: %s", read.route, problem)
				}
				want := absentPointers(reference.header.Get(contracts.DispatchAsOfAbsentHeader))
				for _, row := range served {
					answer := source.read(t, row.header, read.target)
					if problem := w.servedAtCutProblem(answer, read.kind); problem != "" {
						t.Errorf("%s with User-Agent %q (%s) at the cut: %s", read.route, row.header, row.class, problem)
						continue
					}
					if got := absentPointers(answer.header.Get(contracts.DispatchAsOfAbsentHeader)); !slices.Equal(got, want) {
						t.Errorf("%s with User-Agent %q at the cut names %q absent, want %q, what a read with no User-Agent names",
							read.route, row.header, got, want)
					}
				}
			}
		})
	}
}

// TestAnOldReaderIsServedWhereNoKindIsUnknown: a refused User-Agent reads at the cut, on the read
// of one document, a document whose kind the records at the cut give: data.txt, a file whose
// artifact.created records it, the issue's spec, and notes.md, whose version 1 stores markdown.
// Each answers 200 at the cut, with its kind.
func TestAnOldReaderIsServedWhereNoKindIsUnknown(t *testing.T) {
	t.Parallel()
	w := newClientRefusalWorld(t, "ACRE", nil)
	row := inventoryRow(t, "pi-envoy/21.107.0")
	for _, document := range []struct{ name, id string }{
		{"data.txt, a file whose artifact.created gives its kind", w.data},
		{"the issue's spec", w.spec},
		{"notes.md, a document whose version 1 stores markdown", w.notes},
	} {
		target := "/api/v1/artifacts/" + document.id
		answer := w.readAtCut(t, row.header, target)
		if answer.status != http.StatusOK || answer.header.Get(contracts.DispatchAsOfHeader) != w.cut.String() {
			t.Errorf("GET %s, %s, with User-Agent %q at the cut, where no kind is unknown: answers %d %s naming the cut %q, want 200 naming %s",
				target, document.name, row.header, answer.status, abbreviateAnswer(answer.body), answer.header.Get(contracts.DispatchAsOfHeader), w.cut)
			continue
		}
		if absent := absentPointers(answer.header.Get(contracts.DispatchAsOfAbsentHeader)); slices.Contains(absent, "/kind") {
			t.Errorf("GET %s, %s, at the cut names %q absent, want its kind given", target, document.name, absent)
		}
	}
}

// TestTheClientRefusalStaysOffOtherReads: a refused User-Agent is refused nothing else. At the
// cut, the plan's text and its blocks, which held bytes then, answer 400 NOT_DOCUMENT as they did,
// and a search and the Verification document's version 1 answer 200. No /api/v2 read answers the
// code, at no cut, with as_of or with a token cut at the cut, and the code renders under no name
// of /api/v2. A browser's User-Agent and an empty one are served each of the six reads at the cut.
func TestTheClientRefusalStaysOffOtherReads(t *testing.T) {
	t.Parallel()
	w := newClientRefusalWorld(t, "ACRF", nil)
	refused := inventoryRow(t, "pi-envoy/21.107.0")

	t.Run("text and blocks", func(t *testing.T) {
		for _, target := range []string{"/api/v1/artifacts/" + w.plan + "/text", w.owner + "/artifacts/plan-md/blocks"} {
			requireRefusedAtCut(t, fmt.Sprintf("GET %s with User-Agent %q at the cut", target, refused.header),
				w.readAtCut(t, refused.header, target), http.StatusBadRequest, "NOT_DOCUMENT")
		}
	})

	t.Run("search and version bytes", func(t *testing.T) {
		fillTextVersionsPast(t, w.rig.database, w.cut)
		for _, target := range []string{
			"/api/v1/search/results?" + keywords("checks").Encode(),
			"/api/v1/artifacts/" + w.verification + "/versions/1",
		} {
			answer := w.readAtCut(t, refused.header, target)
			if answer.status != http.StatusOK || answer.header.Get(contracts.DispatchAsOfHeader) != w.cut.String() {
				t.Errorf("GET %s with User-Agent %q at the cut answers %d %s naming the cut %q, want 200 naming %s",
					target, refused.header, answer.status, abbreviateAnswer(answer.body), answer.header.Get(contracts.DispatchAsOfHeader), w.cut)
			}
		}
	})

	t.Run("/api/v2", func(t *testing.T) {
		if apicode.AsOfClientNotServed.InV2() {
			t.Errorf("%s renders under /api/v2, which answers no read at a cut", contracts.DispatchAsOfClientNotServed)
		}
		for _, target := range []string{
			"/api/v2/artifacts/" + w.verification,
			"/api/v2/issues/" + w.issue + "/artifacts?slug=verification-md",
			"/api/v2/issues/" + w.issue + "/artifacts",
			"/api/v2/projects/" + w.project + "/artifacts",
			"/api/v2/issues/" + w.issue,
			"/api/v2/asks?state=open",
		} {
			for _, way := range []struct {
				name   string
				answer asOfAnswer
			}{
				{"at no cut", w.read(t, refused.header, target)},
				{"with as_of", w.readAtCut(t, refused.header, target)},
				{"with a token cut at the cut", w.readWithCutToken(t, refused.header, target)},
			} {
				var refusal refusalAnswer
				_ = json.Unmarshal(way.answer.body, &refusal)
				if refusal.Code == contracts.DispatchAsOfClientNotServed {
					t.Errorf("GET %s %s with User-Agent %q answers %d %s: /api/v2 never answers %s",
						target, way.name, refused.header, way.answer.status, abbreviateAnswer(way.answer.body), contracts.DispatchAsOfClientNotServed)
				}
			}
		}
	})

	t.Run("a browser and an empty header", func(t *testing.T) {
		for _, header := range []string{"Mozilla/5.0", ""} {
			for _, read := range w.reads() {
				if problem := w.servedAtCutProblem(w.readAtCut(t, header, read.target), read.kind); problem != "" {
					t.Errorf("%s with User-Agent %q at the cut: %s", read.route, header, problem)
				}
			}
		}
	})
}

// clientRefusalCounterLines are the sample lines of the refusal's counter in registry, sorted.
func clientRefusalCounterLines(registry *metrics.Registry) []string {
	var lines []string
	for _, line := range strings.Split(string(registry.Text(asOfClientRefusalsMetric)), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	slices.Sort(lines)
	return lines
}

// clientRefusalLogLines are the refusal's log lines logged holds, in order.
func clientRefusalLogLines(logged *logBuffer) []string {
	var lines []string
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, asOfClientRefusalMessage) {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestAClientRefusalIsLoggedAndCounted: each refusal of an old client counts once in
// envoy_dispatch_as_of_client_refusals_total under its client and its form, and logs one line
// that names the route, the client, the form and the User-Agent; the request's line says 400 and
// where its cut came from. A read served to a first fixed release at the cut, and one served to a
// refused client at no cut, count nothing and log no refusal.
func TestAClientRefusalIsLoggedAndCounted(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	registry := metrics.New()
	w := newClientRefusalWorld(t, "ACRG", registry)
	reads := map[string]clientRefusalRead{}
	for _, read := range w.reads() {
		reads[read.route] = read
	}
	logged := captureLog(t)
	type step struct {
		header, route string
		// cut is where the read's cut comes from: as_of, token, or "" for none.
		cut     string
		refused bool
		// client and form are what the refusal's line and counter name.
		client, form string
	}
	run := func(t *testing.T, s step) {
		t.Helper()
		target := reads[s.route].target
		accessBefore, refusalsBefore := len(accessLines(t, logged)), len(clientRefusalLogLines(logged))
		var answer asOfAnswer
		switch s.cut {
		case "as_of":
			answer = w.readAtCut(t, s.header, target)
		case "token":
			answer = w.readWithCutToken(t, s.header, target)
		default:
			answer = w.read(t, s.header, target)
		}
		wantStatus := http.StatusOK
		if s.refused {
			wantStatus = http.StatusBadRequest
		}
		if answer.status != wantStatus {
			t.Errorf("%s with User-Agent %q (cut %q) answers %d %s, want %d", s.route, s.header, s.cut, answer.status, abbreviateAnswer(answer.body), wantStatus)
		}
		access := accessLines(t, logged)[accessBefore:]
		if len(access) != 1 {
			t.Errorf("%s with User-Agent %q wrote %d request lines, want one:\n%s", s.route, s.header, len(access), strings.Join(access, "\n"))
		} else {
			status, _ := horizontest.Field(access[0], "status")
			cut, found := horizontest.Field(access[0], "cut")
			if status != fmt.Sprint(wantStatus) || cut != s.cut || found != (s.cut != "") {
				t.Errorf("%s with User-Agent %q: the request's line names status %q and cut %q, want %d and %q: %s",
					s.route, s.header, status, cut, wantStatus, s.cut, access[0])
			}
		}
		refusals := clientRefusalLogLines(logged)[refusalsBefore:]
		switch {
		case !s.refused && len(refusals) != 0:
			t.Errorf("%s with User-Agent %q is served, and logged a refusal: %s", s.route, s.header, strings.Join(refusals, "\n"))
		case s.refused && len(refusals) != 1:
			t.Errorf("%s with User-Agent %q is refused, and logged %d refusal lines, want one:\n%s", s.route, s.header, len(refusals), strings.Join(refusals, "\n"))
		case s.refused:
			for key, want := range map[string]string{"route": s.route, "client": s.client, "form": s.form, "user_agent": s.header} {
				if got, _ := horizontest.Field(refusals[0], key); got != want {
					t.Errorf("%s with User-Agent %q: the refusal's line names %s %q, want %q: %s", s.route, s.header, key, got, want, refusals[0])
				}
			}
		}
	}

	for _, s := range []step{
		{"pi-envoy/21.107.0", "GET /api/v1/artifacts/{id}", "as_of", true, "pi-envoy", "plugin"},
		{"claude-envoy-hooks/6.110.0", "GET /api/v1/issues/{key}", "token", true, "claude-envoy", "hooks"},
		{"dispatch/6.39.0 (@sjawhar/codex-envoy)", "GET /api/v1/inbox", "as_of", true, "codex-envoy", "dispatch"},
		{"Bun/1.3.4", "GET /api/v1/issues/{key}/artifacts", "token", true, "unnamed", "bun"},
		{"dispatch/0.0.0-dev (source)", "GET /api/v1/projects/{key}/artifacts", "as_of", true, "unnamed", "source"},
		{"pi-envoy/16.12.1", "GET /api/v1/issues/{key}/artifacts/{slug}", "token", true, "pi-envoy", "source"},
		{"pi-envoy/21.107.0", "GET /api/v1/inbox", "token", true, "pi-envoy", "plugin"},
	} {
		run(t, s)
	}
	want := []string{
		asOfClientRefusalsMetric + `{client="claude-envoy",form="hooks"} 1`,
		asOfClientRefusalsMetric + `{client="codex-envoy",form="dispatch"} 1`,
		asOfClientRefusalsMetric + `{client="pi-envoy",form="plugin"} 2`,
		asOfClientRefusalsMetric + `{client="pi-envoy",form="source"} 1`,
		asOfClientRefusalsMetric + `{client="unnamed",form="bun"} 1`,
		asOfClientRefusalsMetric + `{client="unnamed",form="source"} 1`,
	}
	if got := clientRefusalCounterLines(registry); !slices.Equal(got, want) {
		t.Errorf("the counter's lines are %q, want %q", got, want)
	}

	for _, s := range []step{
		{header: "pi-envoy/21.107.1", route: "GET /api/v1/artifacts/{id}", cut: "as_of"},
		{header: "claude-envoy/6.110.1", route: "GET /api/v1/inbox", cut: "token"},
		{header: "pi-envoy/21.107.0", route: "GET /api/v1/issues/{key}"},
	} {
		run(t, s)
	}
	if got := clientRefusalCounterLines(registry); !slices.Equal(got, want) {
		t.Errorf("after reads served, the counter's lines are %q, want %q: a served read counts nothing", got, want)
	}
}

// TestEachReadThatLeavesOutAnUnknownKindDescribesTheClientRefusal: the routes whose entries in
// asof.AbsentFields carry the reason of a document's unknown kind (asof.ReasonArtifactKind) are
// exactly the six, and those, and no other /api/v1 operation, name AS_OF_CLIENT_NOT_SERVED in the
// OpenAPI document the routes render.
func TestEachReadThatLeavesOutAnUnknownKindDescribesTheClientRefusal(t *testing.T) {
	t.Parallel()
	want := slices.Sorted(slices.Values(theReadsThatLeaveOutAnUnknownKind))
	var carrying []string
	for route, fields := range asof.AbsentFields {
		if slices.ContainsFunc(fields, func(field asof.AbsentField) bool { return field.Reason == asof.ReasonArtifactKind() }) {
			carrying = append(carrying, route)
		}
	}
	slices.Sort(carrying)
	if !slices.Equal(carrying, want) {
		t.Errorf("the routes whose absent fields carry the reason of a document's unknown kind are %q, want %q", carrying, want)
	}

	var document struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(renderOpenAPI(t, apiV1), &document); err != nil {
		t.Fatalf("decode the rendered /api/v1 document: %v", err)
	}
	var naming []string
	for path, item := range document.Paths {
		for method, raw := range item {
			var operation struct {
				Description string `json:"description"`
			}
			if json.Unmarshal(raw, &operation) != nil {
				continue
			}
			if strings.Contains(operation.Description, contracts.DispatchAsOfClientNotServed) {
				naming = append(naming, strings.ToUpper(method)+" "+path)
			}
		}
	}
	for _, name := range want {
		if !slices.Contains(naming, name) {
			t.Errorf("%s can leave out the kind of a document at a cut, and its OpenAPI description does not name %s: "+
				"add asOfClientRefusalAtACut to the AtACut of its route file", name, contracts.DispatchAsOfClientNotServed)
		}
	}
	for _, name := range naming {
		if !slices.Contains(want, name) {
			t.Errorf("%s names %s in its OpenAPI description, and its answer at a cut leaves out no document's kind",
				name, contracts.DispatchAsOfClientNotServed)
		}
	}
}
