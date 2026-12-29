//go:build e2e

package daemon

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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedPreviousReaderOverlay = "packages/daemon/internal/dispatch/composed_previous_reader_test.go"

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it writes Dispatch's and the daemon's logs and its captures into the one directory LEGION_E2E_COMPOSED_EVIDENCE names, which a proof beside it would share.
func TestComposedWorkflowsLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("scripts/e2e/composed-workflows.sh supplies the real services")
	}
	cases := os.Getenv("LEGION_E2E_COMPOSED_CASES")
	if cases == "" {
		cases = "readers"
	}
	available := map[string]func(*testing.T){
		"readers":                       composedReaders,
		"child-wait-defaults":           func(t *testing.T) { composedChildWaitDefaults(t, true) },
		"needs":                         composedNeeds,
		"unplanned-takeover":            composedUnplannedTakeover,
		"handover":                      composedHandover,
		"subset":                        composedSubset,
		"outside-verified-close":        composedOutsideGrantDeliversVerifiedClose,
		"review-pass-first":             composedReviewPassFirst,
		"review-pass-merge-only":        composedReviewPassMergeOnly,
		"review-pass-ci-ok":             composedReviewPassCIOK,
		"review-pass-ci-ok-after-merge": composedReviewPassCIOKAfterMerge,
	}
	seen := map[string]bool{}
	for _, name := range strings.Split(cases, ",") {
		if available[name] == nil || seen[name] {
			t.Fatalf("unknown, unavailable or duplicate composed-workflows case %q", name)
		}
		seen[name] = true
	}
	for _, name := range strings.Split(cases, ",") {
		t.Run(name, available[name])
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
	found := false
	issueCreatableSince := 0
	for _, typ := range schema.Types {
		if typ.Name == "plan_task" {
			issue, ok := typ.Attributes["issue"]
			issueCreatableSince = issue.CreatableSince
			found = ok && issue.Kind == "issue" && issue.Since == 17 && schema.Version >= issue.Since && issueCreatableSince <= schema.Version
		}
	}
	if !found {
		t.Fatalf("installed reader schema lost the issue kind or its writer: want since 17 and creatable_since at most the served %d: %s", schema.Version, schemaBody)
	}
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
	read, err := dispatch.New(r.baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(r.scratch.token, nil)).PlanDocument(context.Background(), artifact, 1)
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

	r.addLabel(parent.Key, asSession, "legion")
	grant := r.admit(parent.Key)
	status, answer := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant(), Issue: parent.Key, ArtifactID: artifact, Version: 1,
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(answer), "PLAN_REFUSED") || !strings.Contains(string(answer), "one role") {
		t.Fatalf("registering the retained steps declaration = %d %s; want a refusal requiring a role", status, answer)
	}
	composedCapture(t, "readers-registration-refused.json", map[string]any{"status": status, "body": json.RawMessage(answer)})
	delegated := r.create(asPerson, "Existing delegated parser issue", map[string]any{"parent": parent.Key})
	if delegated.Parent == nil || *delegated.Parent != parent.Key {
		t.Fatalf("Dispatch created delegated issue %+v; want parent %s", delegated, parent.Key)
	}
	delegatedRef := "dispatch://" + delegated.Key
	native := r.uploadDocument(parent.Key, "native-binding.md", ":::plan_task{#child role=\"implementer\" needs=\"\" merges=\"true\" issue=\""+delegatedRef+"\"}\nBuild the parser.\n:::\n")
	status, answer = r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant(), Issue: parent.Key, ArtifactID: native, Version: 1,
	}, false)
	if status != http.StatusConflict || !strings.Contains(string(answer), "PLAN_REFUSED") || !strings.Contains(string(answer), delegated.Key) ||
		!strings.Contains(string(answer), "separate merge") {
		t.Fatalf("registering the native delegated task with a separate merge = %d %s; want a child-specific refusal", status, answer)
	}
	after := r.d.state()
	if after.Issues[parent.Key].Phase != phase.Admitted {
		t.Fatalf("refused binding advanced source: %+v", after.Issues[parent.Key])
	}
	for _, key := range []string{child.Key, delegated.Key} {
		if _, exists := after.Issues[key]; exists {
			t.Fatalf("refused binding started %s", key)
		}
	}
	composedCapture(t, "readers-native-registration-refused.json", map[string]any{"status": status, "body": json.RawMessage(answer)})
	const runnable = ":::plan_task{#build role=\"implementer\" needs=\"\" merges=\"false\"}\nBuild the parser.\n:::\n"
	runnableArtifact := r.uploadDocument(parent.Key, "native-plan.md", runnable)
	status, answer = r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: grant(), Issue: parent.Key, ArtifactID: runnableArtifact, Version: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("registering the native plan = %d %s; want HTTP 200", status, answer)
	}
	workflow, err := dispatch.New(r.baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(r.scratch.token, nil)).WorkflowSnapshot(t.Context(), parent.Key)
	if err != nil {
		t.Fatalf("reading the selected native plan: %v", err)
	}
	if workflow.Plan == nil || workflow.Plan.ArtifactID == nil || *workflow.Plan.ArtifactID != runnableArtifact ||
		workflow.Plan.Version == nil || *workflow.Plan.Version != 1 || len(workflow.Plan.Tasks) != 1 {
		t.Fatalf("Dispatch selected %+v; want one runnable task in version 1 of %s", workflow.Plan, runnableArtifact)
	}
	if task := workflow.Plan.Tasks[0]; task.ID != "build" || task.Role != "implementer" || len(task.Needs) != 0 {
		t.Fatalf("Dispatch selected %+v; want build as a single implementer with no prerequisites", task)
	}
	composedCapture(t, "readers-native-registration.json", map[string]any{"status": status, "body": json.RawMessage(answer), "plan": workflow.Plan})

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

	decoded := filepath.Join(t.TempDir(), "previous-plan-document.json")
	reader := exec.CommandContext(testwait.Context(t), previousReader, "-test.run", "^TestComposedWorkflowsPreviousPlanDocument$", "-test.count", "1", "-test.v")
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
	for i := range read.Blocks {
		block := &read.Blocks[i]
		if want := parent.Key + "/binding-md#" + block.ID + "@1"; block.BlockID != want {
			t.Fatalf("current client read block ID %q, want %q", block.BlockID, want)
		}
		block.BlockID = ""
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

	composedPreviousDispatchRefusesNewerContent(t, board, artifact, previousRoot, previous)

	composedCapture(t, "readers-complete.json", map[string]any{
		"case": "readers", "complete": true, "reader_schema": schema.Version, "creatable_since": issueCreatableSince,
		"writer":            "the testhooks server binary, which creates the issue scalar without a test hook",
		"previous_producer": composedPinnedWriter, "execution_writers": false,
		"database_created_by":                composedPinnedWriter,
		"previous_readers_on_current_server": []string{"dispatch doc-read", "dispatch doc-read --blocks", "daemon dispatch.PlanDocument"},
		"previous_reader_overlay":            composedPreviousReaderOverlay,
	})
}

func composedPreviousDispatchRefusesNewerContent(t *testing.T, current *scratchDispatch, artifact, previousRoot, previous string) {
	t.Helper()
	ctx := t.Context()
	currentDB, err := pgx.Connect(ctx, current.database)
	if err != nil {
		t.Fatalf("open the current Dispatch fixture database: %v", err)
	}
	defer currentDB.Close(context.Background())
	var markdown string
	var update []byte
	if err := currentDB.QueryRow(ctx, `
		select v.markdown, u.update
		from artifact_versions v join doc_updates u on u.artifact_id = v.artifact_id and u.version = v.doc_update_version
		where v.artifact_id = $1 and v.number = 1 and u.version = 1 and u.content_changed
		  and not exists (select 1 from doc_checkpoints where artifact_id = $1)
		  and (select count(*) from doc_updates where artifact_id = $1) = 1`, artifact).Scan(&markdown, &update); err != nil {
		t.Fatalf("read the current document's written version and single initial live update: %v", err)
	}
	compatible := strings.Replace(markdown, ` issue="dispatch://ACME-2"`, "", 1)
	if compatible == markdown || len(update) == 0 {
		t.Fatal("the current fixture did not store the newer issue attribute and its live update")
	}

	old := startScratchDispatchOn(t, scratchDispatchOptions{
		root: previousRoot, binary: previous,
		log: evidenceFile(t, filepath.Join(composedEvidence(t), "dispatch-previous-refusal.log")),
	})
	scratchProject(t, old.base, "ACME", "acme/widgets")
	for _, title := range []string{"Service boundary", "Parser implementation"} {
		dispatchCallAs(t, old.base, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "ACME", "title": title, "spec": "The reader fixture.\n",
		}, nil, asPerson)
	}
	var uploaded struct {
		Artifact struct{ ID string }
		Version  struct{ Number int }
	}
	dispatchCallAs(t, old.base, http.MethodPost, "/api/v1/issues/ACME-1/artifacts", map[string]string{
		"name": "binding.md", "content": compatible,
	}, &uploaded, asPerson)
	if uploaded.Artifact.ID == "" || uploaded.Version.Number != 1 {
		t.Fatalf("the previous Dispatch did not create version 1 of the compatible document: %+v", uploaded)
	}
	ref := dispatch.DocumentRef("ACME-1", false, "binding-md")
	path := "/api/v1/artifacts/" + uploaded.Artifact.ID + "/versions/1?blocks=true"
	reader := &personHandoverRig{t: t, baseURL: old.base}
	shell := cliShell{t: t, dir: t.TempDir(), session: "composed-previous-refusal", base: old.base,
		token: reader.mintPersonalToken("composed-previous-refusal", "person")}
	status, answer := dispatchAnswerAs(t, old.base, http.MethodGet, path, nil, asPerson)
	if status != http.StatusOK || !strings.Contains(string(answer), "Build the parser.") {
		t.Fatalf("previous Dispatch could not read the compatible fixture: HTTP %d %s", status, answer)
	}
	out, code := shell.bun(nil, dispatchCLI(previousRoot), "doc-read", "--ref", ref)
	if code != 0 || !strings.Contains(string(out.stdout), "Build the parser.") {
		t.Fatalf("previous CLI could not read the compatible fixture: %d %s %s", code, out.stdout, out.stderr)
	}
	if !old.stop() {
		t.Fatal("previous Dispatch did not stop before replacing its fixture's stored content")
	}

	oldDB, err := pgx.Connect(ctx, old.database)
	if err != nil {
		t.Fatalf("open the previous Dispatch fixture database: %v", err)
	}
	defer oldDB.Close(context.Background())
	var copied int
	if err := oldDB.QueryRow(ctx, `
		with stored as (
			update artifact_versions set markdown = $2
			where artifact_id = $1 and number = 1 returning doc_update_version
		), live as (
			update doc_updates u set update = $3 from stored
			where u.artifact_id = $1 and u.version = stored.doc_update_version and u.content_changed
			returning 1
		)
		select count(*)::int from live`, uploaded.Artifact.ID, markdown, update).Scan(&copied); err != nil || copied != 1 {
		t.Fatalf("copy the newer document into the previous schema: %d live rows, error %v", copied, err)
	}
	old.start()

	status, answer = dispatchAnswerAs(t, old.base, http.MethodGet, path, nil, asPerson)
	var refusal struct{ Code string }
	if err := json.Unmarshal(answer, &refusal); err != nil || status != http.StatusConflict || refusal.Code != "DOC_NEWER_CONTENT" {
		t.Fatalf("previous Dispatch version read returned HTTP %d %s (%v), want 409 DOC_NEWER_CONTENT", status, answer, err)
	}
	composedCapture(t, "readers-previous-refusal.json", map[string]any{
		"method": http.MethodGet, "path": path, "status": status, "body": json.RawMessage(answer),
	})
	out, code = shell.bun(nil, dispatchCLI(previousRoot), "doc-read", "--ref", ref)
	if code == 0 || !strings.Contains(string(out.stdout)+string(out.stderr), "DOC_NEWER_CONTENT") {
		t.Fatalf("previous CLI lost refusal: %d %s %s", code, out.stdout, out.stderr)
	}
	composedCapture(t, "readers-previous-cli.json", map[string]any{"exit": code, "stdout": string(out.stdout), "stderr": string(out.stderr)})
}
