//go:build e2e

package daemon

// The initial reader case runs real Dispatch processes, the full daemon and the actual CLI. The
// previous Dispatch build creates and migrates the database, the build under test migrates it
// forward and serves the daemon and CLI, then the previous release's unchanged CLI and daemon
// client read from the current server, and last the previous Dispatch build runs again. It reuses
// public admission and agent-boundary fixtures; it never seeds workflow progress.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// composedPreviousReaderOverlay is the one _test.go file scripts/e2e/composed-workflows.sh adds to
// the previous producer's archive, which compiles that release's unchanged PlanDocument for the
// reader case; the driver records its hash apart from the production sources.
const composedPreviousReaderOverlay = "packages/daemon/internal/dispatch/composed_previous_reader_test.go"

func TestComposedWorkflowsLive(t *testing.T) {
	// Not parallel: a live proof on the one NATS server LEGION_E2E_NATS_URL names: it writes Dispatch's
	// and the daemon's logs and its captures into the one directory LEGION_E2E_COMPOSED_EVIDENCE names,
	// which a proof beside it would share.
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("scripts/e2e/composed-workflows.sh supplies the real services")
	}
	cases := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases == "" {
		cases = "readers"
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(cases, ",") {
		if name != "readers" || seen[name] {
			t.Fatalf("unknown, unavailable or duplicate composed-workflows case %q", name)
		}
		seen[name] = true
	}
	for _, name := range strings.Split(cases, ",") {
		t.Run(name, composedReaders)
	}
}

func composedReaders(t *testing.T) {
	previous := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH")
	previousRoot := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_ROOT")
	if previous == "" || previousRoot == "" {
		t.Fatal("reader proof requires a real previous Dispatch build and CLI")
	}
	previousReader := os.Getenv("LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER")
	if previousReader == "" {
		t.Fatal("reader proof requires the previous daemon client's reader, built from the previous archive")
	}
	// The previous build's Dispatch creates and migrates the scratch database and the build under
	// test then migrates it forward, since production's database was made by earlier releases. A
	// migration edited after the previous release carries a replaces line naming that release's
	// text, so both builds accept what the previous build recorded; a database the build under
	// test creates from empty records the edited text, which the previous build refuses at start.
	root := liveCLICheckout(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: previousRoot, binary: previous, natsURL: os.Getenv(liveNATSURLEnv),
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "dispatch.log")),
	})
	board.stop()
	board.binary = testbuild.EnvoyBinary(t, "./cmd/dispatch")
	board.dir = filepath.Join(root, "packages", "envoy")
	board.webDist = filepath.Join(root, "packages", "dispatch", "web", "dist")
	board.start()
	r := composedRig(t, board)
	parent := r.create(asPerson, "Service boundary", nil)
	child := r.create(asPerson, "Parser implementation", nil)
	if parent.Key != "ACME-1" || child.Key != "ACME-2" {
		t.Fatal("the neutral fixture's issue keys changed")
	}
	documentRef := dispatch.DocumentRef(parent.Key, false, "binding-md")
	reference := "dispatch://" + child.Key
	markdown := ":::plan_task{#child steps=\"implementer\" issue=\"" + reference + "\"}\nBuild the parser.\n:::\n"
	artifacts := "/api/v1/issues/" + parent.Key + "/artifacts"
	schemaBody := composedHTTP(t, r, "readers-schema.json", http.MethodGet, "/api/v1/schema/blocks", nil, http.StatusOK)
	var schema struct {
		Version int `json:"version"`
		Types   []struct {
			Name       string `json:"name"`
			Attributes map[string]struct {
				Kind           string `json:"kind"`
				Since          int    `json:"since"`
				CreatableSince int    `json:"creatable_since"`
			} `json:"attributes"`
		} `json:"types"`
	}
	if err := json.Unmarshal(schemaBody, &schema); err != nil {
		t.Fatal(err)
	}
	// The issue scalar is read from 17 and created only from the version after the one the server
	// serves, whichever later release raised the schema since.
	found := false
	for _, typ := range schema.Types {
		if typ.Name == "plan_task" {
			issue, ok := typ.Attributes["issue"]
			found = ok && issue.Kind == "issue" && issue.Since == 17 && schema.Version >= issue.Since && issue.CreatableSince == schema.Version+1
		}
	}
	if !found {
		t.Fatalf("installed reader schema lost the issue kind or staging: want since 17 and creatable_since %d, the version after the served %d: %s", schema.Version+1, schema.Version, schemaBody)
	}
	refused := composedHTTP(t, r, "readers-first-write-refused.json", http.MethodPost, artifacts,
		map[string]any{"name": "binding.md", "content": markdown}, http.StatusBadRequest)
	if !strings.Contains(string(refused), "cannot write it yet") {
		t.Fatalf("first introduction lost its creation refusal: %s", refused)
	}

	// The existing server test hook models the next writer. It is explicit in the provenance,
	// changes no schema declaration, and is never enabled in a production process.
	r.scratch.stop()
	original := append([]string(nil), r.scratch.env...)
	r.scratch.env = append(r.scratch.env, "DISPATCH_TEST_HOOKS=1", "DISPATCH_TEST_CREATE_STAGED=1")
	r.scratch.start()
	token := r.mintPersonalToken("composed-reader", "person")
	shell := cliShell{t: t, dir: t.TempDir(), session: "composed-reader", base: r.baseURL, token: token}
	out, code := shell.bun(nil, dispatchCLI(root), "artifact", "--issue", parent.Key, "--name", "binding.md", "--content", markdown)
	if code != 0 {
		t.Fatalf("actual writer CLI exited %d: %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-writer-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	var listed struct {
		Documents []struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"documents"`
	}
	dispatchCallAs(t, r.baseURL, http.MethodGet, "/api/v1/issues/"+parent.Key+"/summary", nil, &listed, asPerson)
	artifact := ""
	for _, document := range listed.Documents {
		if document.Slug == "binding-md" {
			artifact = document.ID
		}
	}
	if artifact == "" {
		t.Fatal("writer created no binding document")
	}
	r.scratch.stop()
	r.scratch.env = original
	r.scratch.start()

	versionPath := "/api/v1/artifacts/" + artifact + "/versions/1?blocks=true"
	body := composedHTTP(t, r, "readers-version-blocks.json", http.MethodGet, versionPath, nil, http.StatusOK)
	var version struct {
		Markdown string `json:"markdown"`
		Blocks   []struct {
			ID         string                               `json:"id"`
			From       int                                  `json:"from"`
			To         int                                  `json:"to"`
			Attributes []struct{ Name, Kind, Value string } `json:"attributes"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(body, &version); err != nil {
		t.Fatal(err)
	}
	issueFound, stepsFound := false, false
	for _, block := range version.Blocks {
		for _, attribute := range block.Attributes {
			issueFound = issueFound || block.ID == "child" && attribute.Name == "issue" && attribute.Kind == "issue" && attribute.Value == reference
			stepsFound = stepsFound || block.ID == "child" && attribute.Name == "steps" && attribute.Kind == "string" && attribute.Value == "implementer"
		}
	}
	if !issueFound || !stepsFound {
		t.Fatalf("actual version lost issue or older attributes: %s", body)
	}
	read, err := dispatch.New(r.baseURL, dispatch.BearerTransport(r.scratch.token, nil)).PlanDocument(context.Background(), artifact, 1)
	if err != nil {
		t.Fatal(err)
	}
	blocks := make([]planwords.Block, len(read.Blocks))
	for i, block := range read.Blocks {
		blocks[i] = planwords.Block(block)
	}
	qualified, err := planwords.FromBlocks(artifact, documentRef, read.Version, blocks)
	if err != nil {
		t.Fatal(err)
	}
	if len(qualified.Tasks) != 1 || qualified.Tasks[0].IssueRef != reference {
		t.Fatalf("client dropped qualified workflow binding: %+v", qualified)
	}
	out, code = shell.bun(nil, dispatchCLI(root), "doc-read", "--ref", documentRef, "--blocks")
	if code != 0 || !strings.Contains(string(out.stdout), "  issue: "+reference) {
		t.Fatalf("reader CLI lost issue: exit %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	before := r.d.state()
	if _, exists := before.Issues[child.Key]; exists {
		t.Fatal("writing a document assigned child execution")
	}

	// Public admission creates the owner, then the actual register_plan handler must refuse the
	// retained declaration. No alias may fall through to an unrelated default task.
	r.addLabel(parent.Key, asSession, "legion")
	grant := r.admit(parent.Key)
	status, answer := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant(), Issue: parent.Key, ArtifactID: artifact, Version: 1,
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(answer), "PLAN_REFUSED") || !strings.Contains(string(answer), reference) {
		t.Fatalf("unsupported declaration executed or disappeared: %d %s", status, answer)
	}
	after := r.d.state()
	if after.Issues[parent.Key].Phase != phase.Admitted {
		t.Fatalf("refused binding advanced source: %+v", after.Issues[parent.Key])
	}
	if _, exists := after.Issues[child.Key]; exists {
		t.Fatal("refused binding started the child")
	}
	composedCapture(t, "readers-registration-refused.json", map[string]any{"status": status, "body": json.RawMessage(answer)})

	// Old clients, new server: model.BlockAttributeValue.Kind is a string on the wire, not a closed
	// enum, so the previous release's unchanged CLI and daemon client read the version this server's
	// handler produced. Each must keep the block's id, its text, the exact issue value and the older
	// steps, compared with that handler's own answer rather than with a hand-written copy.
	served, rendering := map[string]string{}, ""
	for _, block := range version.Blocks {
		if block.ID != "child" {
			continue
		}
		if block.From < 0 || block.To < block.From || block.To > len(version.Markdown) {
			t.Fatalf("actual version answered a block range outside its markdown: %s", body)
		}
		rendering = version.Markdown[block.From:block.To]
		for _, attribute := range block.Attributes {
			served[attribute.Name] = attribute.Value
		}
	}
	if !strings.HasPrefix(rendering, ":::plan_task{#child ") || !strings.Contains(rendering, ` steps="implementer"`) ||
		!strings.Contains(rendering, ` issue="`+reference+`"`) || !strings.HasSuffix(rendering, "\nBuild the parser.\n:::") {
		t.Fatalf("actual version rendered the task block without its id, text or attributes: %q", rendering)
	}
	previousShell := shell
	previousShell.dir = t.TempDir()
	out, code = previousShell.bun(nil, dispatchCLI(previousRoot), "doc-read", "--ref", documentRef)
	if code != 0 || !strings.Contains(string(out.stdout), rendering) {
		t.Fatalf("previous CLI did not read the current server's task block %q: exit %d %s %s", rendering, code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli-current-server.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	out, code = previousShell.bun(nil, dispatchCLI(previousRoot), "doc-read", "--ref", documentRef, "--blocks")
	if code != 0 || !strings.Contains(string(out.stdout), "\nchild plan_task (") || !strings.Contains(string(out.stdout), "\nDocument version: 1") {
		t.Fatalf("previous CLI did not list the current server's typed blocks: exit %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli-blocks-current-server.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})

	// The previous daemon client is that release's PlanDocument, compiled from the previous archive
	// with only composedPreviousReaderOverlay added. The scratch agent token reaches it through its
	// private environment, never an argument or a capture.
	decoded := filepath.Join(t.TempDir(), "previous-plan-document.json")
	reader := exec.CommandContext(t.Context(), previousReader, "-test.run", "^TestComposedWorkflowsPreviousPlanDocument$", "-test.count", "1", "-test.v")
	reader.Dir = filepath.Join(previousRoot, "packages", "daemon", "internal", "dispatch")
	reader.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"LEGION_E2E_COMPOSED_READ_URL=" + r.baseURL, "LEGION_E2E_COMPOSED_READ_TOKEN=" + r.scratch.token,
		"LEGION_E2E_COMPOSED_READ_ARTIFACT=" + artifact, "LEGION_E2E_COMPOSED_READ_VERSION=1",
		"LEGION_E2E_COMPOSED_READ_OUT=" + decoded,
	}
	readerLog, err := reader.CombinedOutput()
	if err != nil || !strings.Contains(string(readerLog), "--- PASS: TestComposedWorkflowsPreviousPlanDocument") {
		t.Fatalf("previous daemon client did not read the current version: %v\n%s", err, readerLog)
	}
	written, err := os.ReadFile(decoded)
	if err != nil {
		t.Fatal(err)
	}
	var previousRead dispatch.DocumentVersion
	if err := json.Unmarshal(written, &previousRead); err != nil {
		t.Fatal(err)
	}
	var previousTask dispatch.DocumentBlock
	for _, block := range previousRead.Blocks {
		if block.ID == "child" {
			previousTask = block
		}
	}
	if previousRead.ArtifactID != artifact || previousRead.IssueKey != parent.Key || previousRead.Version != 1 ||
		previousTask.Type != "plan_task" || previousTask.Text != "Build the parser." ||
		previousTask.Attributes["issue"] != reference || previousTask.Attributes["steps"] != "implementer" ||
		!maps.Equal(previousTask.Attributes, served) || !reflect.DeepEqual(previousRead, read) {
		t.Fatalf("previous daemon client changed the current version's data: read %s, served %v, current client %+v", written, served, read)
	}
	composedCapture(t, "readers-previous-daemon-client-current-server.json", map[string]any{
		"producer": composedPinnedWriter, "overlay": composedPreviousReaderOverlay,
		"read": json.RawMessage(written), "log": string(readerLog),
	}, r.baseURL, "http://dispatch.example")

	r.scratch.stop()
	r.scratch.binary = previous
	r.scratch.dir = filepath.Join(previousRoot, "packages", "envoy")
	r.scratch.start()
	older := composedHTTP(t, r, "readers-previous-refusal.json", http.MethodGet, versionPath, nil, http.StatusConflict)
	if !strings.Contains(string(older), "DOC_NEWER_CONTENT") {
		t.Fatalf("previous build did not refuse newer content: %s", older)
	}
	out, code = shell.bun(nil, dispatchCLI(previousRoot), "doc-read", "--ref", documentRef)
	if code == 0 || !strings.Contains(string(out.stdout)+string(out.stderr), "DOC_NEWER_CONTENT") {
		t.Fatalf("previous CLI lost refusal: %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
	composedCapture(t, "readers-complete.json", map[string]any{
		"case": "readers", "complete": true, "reader_schema": schema.Version, "creatable_since": schema.Version + 1,
		"writer":            "same testhooks server binary with DISPATCH_TEST_HOOKS=1 and DISPATCH_TEST_CREATE_STAGED=1",
		"previous_producer": composedPinnedWriter, "execution_writers": false,
		"database_created_by":                composedPinnedWriter,
		"previous_readers_on_current_server": []string{"dispatch doc-read", "dispatch doc-read --blocks", "daemon dispatch.PlanDocument"},
		"previous_reader_overlay":            composedPreviousReaderOverlay,
	})
}
