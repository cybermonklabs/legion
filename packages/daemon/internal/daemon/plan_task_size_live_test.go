//go:build e2e

// The live proof's driver of a plan task's size, its estimate as a whole number of minutes:
// Dispatch reads it from block schema version 16 and creates it only from 18, the plan document
// writes it as a base-10 integer (size="90"), each API read of a typed block's attributes gives it
// as a JSON number, and Legion takes a later version of a plan that changes only a running task's
// size without restarting that task. scripts/e2e/plan-task-size.sh builds this driver with
// `-tags e2e` and owns the nats-server it runs against; it starts no database, and the PostgreSQL
// is the server LEGION_TEST_PG_DSN names.
//
// Dispatch is two real executables of one source that the caller builds: the ordinary build, at
// the source's own manifest version, and the candidate writer, the same source with only its
// embedded manifest's version raised to size's creatable_since. They run in turn over one
// disposable database, whose block types this driver raises to the writer's version before the
// writer boots. The daemon is the whole daemon, booted at the candidate writer over the
// owner-steps rig (ownerStepsRig), whose claimant holds an implementer working; nothing completes
// or stops that task. What is stood in for lies outside the document and the registration:
// GitHub, Envoy's listener and the panes, which the package's fake runtime launches and the driver
// plays. No model is called. Where the caller names the dispatch command of the pi-envoy release
// Legion's pods run (sizeDispatchCLIEnv), the driver also reads the document that holds size 90
// with that command's `doc-read --blocks`.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// sizeSince and sizeCreatableSince are the block schema versions that read and create a plan
// task's size: every build from 16 reads it, and the build of 18, the version that creates check's
// branches, is the first that creates it, so no build creates a size before every build serving
// the store reads one.
const (
	sizeSince          = 16
	sizeCreatableSince = 18
)

// sizeMost is the most minutes a size holds, Dispatch's contracts.MinutesAttributeMax; it holds one
// at least.
const sizeMost = 10000

// sizeSteps is the steps attribute of the one task, a, of every plan this driver writes.
const sizeSteps = "implementer reviewer"

// sizeDispatchCLIEnv names the optional dispatch command of the pi-envoy release Legion's pods run,
// an executable the caller gives, such as a wrapper that runs that release's dist/dispatch.js with
// bun. Unset, the deployed command's read of the document stays a person's record.
const sizeDispatchCLIEnv = "LEGION_E2E_SIZE_DISPATCH_CLI"

var (
	// sizeRule is the words of Dispatch's refusal of a size that is no whole number of minutes
	// from 1 to sizeMost, in a read and in a write.
	sizeRule = fmt.Sprintf("must be a whole number of minutes from 1 to %d", sizeMost)
	// sizeStaged is the words of the ordinary build's refusal of a write that adds a size to a
	// task that holds none: it reads a size and creates none.
	sizeStaged = `this Dispatch build reads attribute "size" of typed block "plan_task" but cannot write it yet`
)

// sizeChanges is each size the candidate writer gives task a after it creates the plan with 90,
// in order: a change, the removal (""), then a middle value, the least and the most.
var sizeChanges = []string{"45", "", "120", "1", "10000"}

// sizeRefused is each size every write of the candidate writer must refuse: a duration with a
// unit, zero, a sign, more than sizeMost and a fraction.
var sizeRefused = []string{"1h30m", "90m", "0", "-1", "+5", "10001", "1.5", "30s"}

// TestPlanTaskSizeLive proves c-size-document's and c-size-plan's parts that a program drives. The
// ordinary build reads size and refuses to create one, and refuses a size in the unit form in a
// parse and in a write. The candidate writer creates, changes and removes a size, every API read
// giving it as a JSON number, and the deployed dispatch command, where the caller names one, lists
// every block of the document that holds size 90; the writer refuses every value outside the
// integer form with no stored change, and the ordinary build then reads every version the writer
// stored. Over the candidate writer, a plan whose second version changes only a running task's
// size is taken, and the task, its step, its phase entry and its worker stay as they were.
func TestPlanTaskSizeLive(t *testing.T) {
	t.Parallel()
	proof := newLiveProof(t, "scripts/e2e/plan-task-size.sh")
	root := requiredSizeInput(t, testbuild.RootEnv)
	reader := requiredSizeInput(t, "LEGION_E2E_SIZE_READER_BINARY")
	writer := requiredSizeInput(t, "LEGION_E2E_SIZE_WRITER_BINARY")
	cli := ""
	if os.Getenv(sizeDispatchCLIEnv) != "" {
		cli = requiredSizeInput(t, sizeDispatchCLIEnv)
	}
	options := scratchDispatchOptions{root: root, binary: reader}
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		options.log = evidenceFile(t, filepath.Join(filepath.Dir(log), "dispatch.log"))
	}
	d := startScratchDispatchOn(t, options)
	key := createScratchDispatchIssue(t, d.base)
	doc := &ownerStepsRig{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t}, dispatch: d, walkIssue: walkIssue{key: key}}}
	conn, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	proof.step("c-size-document", func() {
		schema := readSizeSchema(doc)
		size := schema.attribute(t, "plan_task", "size")
		proof.note("ordinary build %s serves block schema version %d: plan_task.size %+v", reader, schema.Version, size)
		if size.Kind != "minutes" || size.Default != nil {
			t.Fatalf("the ordinary build's plan_task.size = %+v, want an optional minutes attribute with no default", size)
		}
		ordinaryRefusesSize(doc, conn, key)
		if size.Since != sizeSince || size.CreatableSince != sizeCreatableSince || schema.Version < size.Since || schema.Version >= size.CreatableSince {
			t.Fatalf("the ordinary build at version %d: plan_task.size %+v, want since %d, at or below the version, and creatable_since %d, above it",
				schema.Version, size, sizeSince, sizeCreatableSince)
		}

		if !d.stop() {
			t.Fatal("stop the ordinary build before raising its disposable store")
		}
		raiseSizeStore(t, conn, size.CreatableSince)
		d.binary = writer
		d.start()
		requireSizeSchema(doc, size.CreatableSince)
		proof.note("candidate writer %s serves block schema version %d, which creates size", writer, size.CreatableSince)
		plan, sizes := candidateWritesSize(doc, conn, key, cli)

		// The ordinary build reads every version the candidate stored, and the live document, at its
		// own version over the raised store.
		if !d.stop() {
			t.Fatal("stop the candidate writer")
		}
		d.binary = reader
		d.start()
		requireSizeSchema(doc, schema.Version)
		for index, held := range sizes {
			read := readSizeDocument(doc, conn, plan, index+1)
			requireSizeVersion(t, fmt.Sprintf("the ordinary build's read of version %d", index+1), read, held)
		}
		requireSizeDocument(doc, conn, plan, len(sizes), sizes[len(sizes)-1])
		proof.note("the ordinary build at version %d reads the %d versions the candidate stored, sizes %q", schema.Version, len(sizes), sizes)

		if !d.stop() {
			t.Fatal("stop the ordinary build")
		}
		d.binary = writer
		d.start()
		requireSizeSchema(doc, size.CreatableSince)
	})
	proof.step("c-size-plan", func() {
		r := newOwnerStepsRig(t, proof, d, 1, config.Project{})
		artifact := r.document("plan.md", sizePlan("45"))
		status, body := r.registerPlan(artifact, 1)
		requireSizeRegistration(r, 1, status, body)
		r.openGate(phase.Implementing)
		implementer := r.worker(claim.RoleImplementer)
		_ = implementer.take()
		before := observeSizeRun(r, implementer)
		if before.State != string(supervise.StateWorking) || before.Session == "" || before.Entry == 0 || before.Worker != implementer.token {
			t.Fatalf("the implementer is not held working at an entry of its own claim %s: %+v", implementer.token, before)
		}
		first := requireSizeDocument(r, conn, artifact, 1, "45")
		r.editPlan(artifact, sizeOp("90"), 2)
		second := requireSizeDocument(r, conn, artifact, 2, "90")
		if first.Live.Token == second.Live.Token || strings.Replace(first.Live.Markdown, `size="45"`, `size="90"`, 1) != second.Live.Markdown {
			t.Fatalf("version 2 changes more than task a's size: version 1 %+v, version 2 %+v", first.Live, second.Live)
		}
		status, body = r.registerPlan(artifact, 2)
		requireSizeRegistration(r, 2, status, body)
		var registered int
		if err := r.st.Pool().QueryRow(t.Context(), `select max(version) from issue_plans where issue = $1`, r.key).Scan(&registered); err != nil || registered != 2 {
			t.Fatalf("registered plan version = %d, %v; want 2", registered, err)
		}
		// Registration commits before it answers; read the identities at once, then watch the
		// settle interval for a later replacement or a task sent to the agent at work.
		if after := observeSizeRun(r, implementer); !reflect.DeepEqual(after, before) {
			t.Fatalf("the size-only version changed the running task: before %+v, after %+v", before, after)
		}
		select {
		case prompt := <-implementer.prompts:
			t.Fatalf("the size-only version sent the working implementer a task: %q", prompt.Message)
		case <-time.After(liveSettle):
		}
		after := observeSizeRun(r, implementer)
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("the size-only version later changed the running task: before %+v, after %+v", before, after)
		}
		r.note("registered version %d; task a's size 45 -> 90; running task before=%+v after=%+v", registered, before, after)
	})
}

// ordinaryRefusesSize is the ordinary build's part of c-size-document on issue, each answer
// recorded. It refuses to add a size, in an edit giving one to the task of a document that holds
// none and in the creation of a document that holds one, and each refusal leaves the document and
// the issue's documents as they were. It reads the integer form and refuses the unit form a build
// of the duration grammar writes, in the parse an upload makes of a text alone and in the creation
// of a document.
func ordinaryRefusesSize(r *ownerStepsRig, conn *pgx.Conn, issue string) {
	t := r.t
	t.Helper()
	plain := r.document("ordinary-size.md", sizePlan(""))
	before := readSizeDocument(r, conn, plain, 1)
	status, body := sizeEdit(r, plain, "90")
	requireSizeRefusal(r, "the ordinary build's edit adding", "90", sizeStaged, status, body)
	if after := readSizeDocument(r, conn, plain, 1); !reflect.DeepEqual(after, before) {
		t.Fatalf("the ordinary build's refused edit changed the document: before %+v, after %+v", before, after)
	}
	count := sizeArtifactCount(t, conn, issue)
	status, body = sizeCreate(r, issue, "ordinary-refused.md", "90")
	requireSizeRefusal(r, "the ordinary build's creation holding", "90", sizeStaged, status, body)
	if after := sizeArtifactCount(t, conn, issue); after != count {
		t.Fatalf("the ordinary build's refused creation of a size wrote a document: %d documents, then %d", count, after)
	}

	status, body = sizeRoundTrip(r, sizePlan("90"))
	r.note("the ordinary build's parse of size=\"90\": HTTP %d %s", status, body)
	var parsed struct {
		Markdown string `json:"markdown"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &parsed) != nil || parsed.Markdown != sizePlan("90") {
		t.Fatalf("the ordinary build's parse of size=\"90\" = %d %s, want 200 and the text as it was given", status, body)
	}
	status, body = sizeRoundTrip(r, sizePlan("90m"))
	requireSizeRefusal(r, "the ordinary build's parse of", "90m", sizeRule, status, body)
	status, body = sizeCreate(r, issue, "ordinary-unit.md", "90m")
	requireSizeRefusal(r, "the ordinary build's creation holding", "90m", sizeRule, status, body)
	if after := sizeArtifactCount(t, conn, issue); after != count {
		t.Fatalf("the ordinary build's refused creation of a size in the unit form wrote a document: %d documents, then %d", count, after)
	}
}

// candidateWritesSize is the candidate writer's part of c-size-document on issue: it creates the
// plan size-values.md with size 90, which cli, the deployed dispatch command where the caller
// names one, reads with doc-read --blocks (readSizeBlocksWithCLI); it gives task a each size of
// sizeChanges in turn through the edit route, reading every version through each API read, and
// then refuses each size of sizeRefused in a replacement of the document's text, in an edit and in
// the creation of another document, leaving the document, its versions and the issue's documents
// as they were. It answers the plan's id and the size of each version it stored, in order.
func candidateWritesSize(r *ownerStepsRig, conn *pgx.Conn, issue, cli string) (string, []string) {
	t := r.t
	t.Helper()
	plan := r.document("size-values.md", sizePlan("90"))
	sizes := []string{"90"}
	created := requireSizeDocument(r, conn, plan, 1, "90")
	if cli == "" {
		r.note("%s is unset: the deployed dispatch command's doc-read --blocks of the document that holds size=\"90\" was not run, and stays a person's record", sizeDispatchCLIEnv)
	} else {
		readSizeBlocksWithCLI(r, cli, issue, "size-values.md", created.Listed)
	}
	for _, size := range sizeChanges {
		status, body := sizeEdit(r, plan, size)
		r.note("the candidate's edit giving size %q: HTTP %d %s", size, status, body)
		if status != http.StatusOK {
			t.Fatalf("the candidate's edit giving size %q = %d %s, want 200", size, status, body)
		}
		sizes = append(sizes, size)
		requireSizeDocument(r, conn, plan, len(sizes), size)
	}
	for index, size := range sizeRefused {
		before := readSizeDocument(r, conn, plan, len(sizes))
		for _, write := range []struct {
			name string
			send func() (int, []byte)
		}{
			{"the candidate's replacement holding", func() (int, []byte) { return sizeReplace(r, issue, "size-values.md", before.Live.Token, size) }},
			{"the candidate's edit giving", func() (int, []byte) { return sizeEdit(r, plan, size) }},
		} {
			status, body := write.send()
			requireSizeRefusal(r, write.name, size, sizeRule, status, body)
			if after := readSizeDocument(r, conn, plan, len(sizes)); !reflect.DeepEqual(after, before) {
				t.Fatalf("%s size %q changed the live text, its token or version, the stored versions or the attributes: before %+v, after %+v",
					write.name, size, before, after)
			}
		}
		count := sizeArtifactCount(t, conn, issue)
		status, body := sizeCreate(r, issue, fmt.Sprintf("refused-size-%d.md", index), size)
		requireSizeRefusal(r, "the candidate's creation holding", size, sizeRule, status, body)
		if after := sizeArtifactCount(t, conn, issue); after != count {
			t.Fatalf("the candidate's refused creation holding size %q wrote a document: %d documents, then %d", size, count, after)
		}
	}
	return plan, sizes
}

// readSizeBlocksWithCLI runs cli, the dispatch command of the release Legion's pods run, as an omp
// session's shell runs it (cliShell) with the running Dispatch's base and agent token:
// `doc-read --issue <issue> --artifact <name> --blocks`. It records the command, its exit status
// and both its streams, and fails the test unless the command exits 0 and prints, for each block
// GET /api/v1/artifacts/{id}/blocks listed, a line whose first word is that block's id.
func readSizeBlocksWithCLI(r *ownerStepsRig, cli, issue, name string, listed []sizeBlock) {
	r.t.Helper()
	args := []string{"doc-read", "--issue", issue, "--artifact", name, "--blocks"}
	shell := cliShell{t: r.t, dir: r.t.TempDir(), session: "ses_size_reader", base: r.dispatch.base, token: r.dispatch.token}
	out, code := shell.run(nil, cli, args...)
	r.note("%s %s: exit %d\nstdout:\n%s\nstderr:\n%s", cli, strings.Join(args, " "), code, out.stdout, out.stderr)
	if code != 0 {
		r.t.Fatalf("the deployed dispatch command's doc-read --blocks of %s exited %d", name, code)
	}
	printed := map[string]bool{}
	for _, line := range strings.Split(string(out.stdout), "\n") {
		if words := strings.Fields(line); len(words) > 0 {
			printed[words[0]] = true
		}
	}
	for _, block := range listed {
		if !printed[block.ID] {
			r.t.Fatalf("the deployed dispatch command's doc-read --blocks of %s prints no line for block %s (%s), which GET /api/v1/artifacts/{id}/blocks lists",
				name, block.ID, block.Type)
		}
	}
}

// requiredSizeInput is the absolute path the environment variable name holds, which must name one.
func requiredSizeInput(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("%s is required; see scripts/e2e/plan-task-size.sh", name)
	}
	absolute, err := filepath.Abs(value)
	if err != nil {
		t.Fatal(err)
	}
	return absolute
}

// sizeAttribute is one attribute of a typed block as GET /api/v1/schema/blocks declares it.
type sizeAttribute struct {
	Kind           string `json:"kind"`
	Since          int    `json:"since"`
	CreatableSince int    `json:"creatable_since"`
	Default        any    `json:"default"`
}

// sizeSchema is the block schema GET /api/v1/schema/blocks serves: its version and each typed
// block's attributes.
type sizeSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name       string                   `json:"name"`
		Attributes map[string]sizeAttribute `json:"attributes"`
	} `json:"types"`
}

// attribute is the attribute name of the typed block block, which the schema must declare.
func (s sizeSchema) attribute(t *testing.T, block, name string) sizeAttribute {
	t.Helper()
	for _, typ := range s.Types {
		if typ.Name == block {
			if attr, ok := typ.Attributes[name]; ok {
				return attr
			}
		}
	}
	t.Fatalf("schema %d declares no %s.%s", s.Version, block, name)
	return sizeAttribute{}
}

// readSizeSchema is the block schema the running Dispatch serves.
func readSizeSchema(r *ownerStepsRig) sizeSchema {
	r.t.Helper()
	var schema sizeSchema
	if err := r.personRead("/api/v1/schema/blocks", &schema); err != nil {
		r.t.Fatal(err)
	}
	return schema
}

// requireSizeSchema fails the test unless the running Dispatch serves block schema version
// version: a candidate writer whose embedded manifest alone was raised serves the store's version,
// since pmdoc.Install reads the store's schema.
func requireSizeSchema(r *ownerStepsRig, version int) {
	r.t.Helper()
	if got := readSizeSchema(r).Version; got != version {
		r.t.Fatalf("Dispatch %s serves block schema version %d, want %d", r.dispatch.binary, got, version)
	}
}

// raiseSizeStore raises every block type of the disposable store to version, as the migration of
// that version's release does, with the update of packages/envoy/cmd/dispatch/older_build_test.go.
func raiseSizeStore(t *testing.T, conn *pgx.Conn, version int) {
	t.Helper()
	result, err := conn.Exec(t.Context(), `update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
		where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`, version)
	if err != nil || result.RowsAffected() == 0 {
		t.Fatalf("raise the disposable store's block types to version %d: %v (%d rows)", version, err, result.RowsAffected())
	}
}

// sizePlan is a plan.md whose one task, a, names sizeSteps and holds size, written as the plan
// document writes it, or holds none where size is "".
func sizePlan(size string) string {
	attribute := ""
	if size != "" {
		attribute = ` size="` + size + `"`
	}
	return ":::plan_task{#a steps=\"" + sizeSteps + "\"" + attribute + "}\nMake the change.\n:::\n"
}

// sizeOp is the edit that gives task a sizeSteps and size, as the edit route takes a typed block's
// attributes: size as a JSON number where its text is one, and otherwise as the JSON string of its
// text; an empty size gives none, which removes it.
func sizeOp(size string) map[string]any {
	attributes := map[string]any{"steps": sizeSteps}
	if size != "" {
		var number json.Number
		if json.Unmarshal([]byte(size), &number) == nil {
			attributes["size"] = number
		} else {
			attributes["size"] = size
		}
	}
	return map[string]any{"op": "retype", "block": "a", "type": "plan_task", "attributes": attributes}
}

// sizeEdit is a person's edit of the document artifact that gives task a size (sizeOp).
func sizeEdit(r *ownerStepsRig, artifact, size string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops": []map[string]any{sizeOp(size)},
	}, "X-Dispatch-User", "step-records")
}

// sizeCreate is a person's upload of the plan sizePlan writes for size as a new document name on
// issue.
func sizeCreate(r *ownerStepsRig, issue, name, size string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]string{"name": name, "content": sizePlan(size)}, "X-Dispatch-User", "step-records")
}

// sizeReplace is a person's upload of the plan sizePlan writes for size over the document name of
// issue, replacing its text from token, the document's token.
func sizeReplace(r *ownerStepsRig, issue, name, token, size string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": sizePlan(size), "precondition": map[string]string{"document": token},
	}, "X-Dispatch-User", "step-records")
}

// sizeRoundTrip is the parse an upload makes of markdown alone (POST /api/v2/markdown-round-trips),
// which writes nothing and reads markdown as a replacement over a document that already holds what
// markdown holds, so an element this build reads but cannot create yet is no refusal there.
func sizeRoundTrip(r *ownerStepsRig, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v2/markdown-round-trips", map[string]string{"markdown": markdown},
		"X-Dispatch-User", "step-records")
}

// sizeBlock is a block as a read lists it, each typed attribute's value as its raw JSON: a JSON
// number for a size, and a JSON string for every other kind.
type sizeBlock struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
		Kind  string          `json:"kind"`
	} `json:"attributes"`
}

// sizeText is a document's live text as GET /api/v1/artifacts/{id}/text?blocks=true, and /api/v2's
// document read with include=text,blocks, answer it.
type sizeText struct {
	Markdown  string      `json:"markdown"`
	Token     string      `json:"token"`
	Version   int         `json:"version"`
	Unsettled bool        `json:"unsettled"`
	Blocks    []sizeBlock `json:"blocks"`
}

// sizeStored is one stored version as GET /api/v1/artifacts/{id}/versions/{n}?blocks=true answers
// it.
type sizeStored struct {
	Markdown string      `json:"markdown"`
	Number   int         `json:"number"`
	Blocks   []sizeBlock `json:"blocks"`
}

// sizeDocumentObservation is every read of a document and one version of it: the live text (Live),
// /api/v2's document read (Current), GET /api/v1/artifacts/{id}/blocks (Listed), the stored version
// (Stored), every stored version's row (StoredRows) and the daemon's plan read of the version
// (Typed).
type sizeDocumentObservation struct {
	Live       sizeText
	Current    sizeText
	Listed     []sizeBlock
	Stored     sizeStored
	StoredRows string
	Typed      dispatch.DocumentVersion
}

// readSizeDocument reads artifact, and its version, through every read sizeDocumentObservation
// holds, and fails the test unless each read answers that version and the live text is settled.
func readSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int) sizeDocumentObservation {
	r.t.Helper()
	var got sizeDocumentObservation
	for _, read := range []struct {
		path string
		into any
	}{
		{"/api/v1/artifacts/" + artifact + "/text?blocks=true", &got.Live},
		{"/api/v2/artifacts/" + artifact + "?include=text,blocks", &got.Current},
		{"/api/v1/artifacts/" + artifact + "/blocks", &got.Listed},
		{fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifact, version), &got.Stored},
	} {
		if err := r.personRead(read.path, read.into); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := conn.QueryRow(r.t.Context(), `select coalesce(jsonb_agg(jsonb_build_object('number', number, 'markdown', markdown,
		'document_token', document_token) order by number), '[]'::jsonb)::text from artifact_versions where artifact_id = $1`, artifact).Scan(&got.StoredRows); err != nil {
		r.t.Fatal(err)
	}
	var err error
	got.Typed, err = dispatch.New(r.dispatch.base, dispatch.BearerTransport(r.dispatch.token, nil)).PlanDocument(r.t.Context(), artifact, version)
	if err != nil {
		r.t.Fatal(err)
	}
	if got.Stored.Number != version || got.Typed.Version != version || got.Live.Token == "" || got.Live.Unsettled || got.Current.Unsettled {
		r.t.Fatalf("an unsettled or incomplete read of %s at version %d: %+v", artifact, version, got)
	}
	return got
}

// requireSizeDocument reads artifact at version, its newest, and fails the test unless the live
// text, /api/v2's read, the blocks read, the stored version and the daemon's plan read each hold
// size as sizePlan writes it, every attribute list giving it as a JSON number, or hold none where
// size is "". It records the reads and answers them.
func requireSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, size string) sizeDocumentObservation {
	r.t.Helper()
	got := readSizeDocument(r, conn, artifact, version)
	if got.Live.Version != version || got.Current.Version != version || got.Live.Markdown != got.Stored.Markdown ||
		got.Current.Markdown != got.Stored.Markdown || got.Current.Token != got.Live.Token {
		r.t.Fatalf("the live text of %s is not its version %d: %+v", artifact, version, got)
	}
	requireSizeValue(r.t, "the live text", got.Live.Markdown, got.Live.Blocks, size)
	requireSizeValue(r.t, "/api/v2's document read", got.Current.Markdown, got.Current.Blocks, size)
	requireSizeValue(r.t, "GET /api/v1/artifacts/{id}/blocks", got.Live.Markdown, got.Listed, size)
	requireSizeVersion(r.t, fmt.Sprintf("version %d", version), got, size)
	r.note("%s version %d: size %s in the live text, /api/v2's read, the blocks read, the version read and the daemon's plan read; token %s; stored versions %s",
		artifact, version, sizeShown(size), got.Live.Token, got.StoredRows)
	return got
}

// requireSizeVersion fails the test unless the stored version got read, and the daemon's plan read
// of it, hold size: the version's attribute list as a JSON number, and the plan read as the
// number's decimal text.
func requireSizeVersion(t *testing.T, what string, got sizeDocumentObservation, size string) {
	t.Helper()
	requireSizeValue(t, what, got.Stored.Markdown, got.Stored.Blocks, size)
	if len(got.Typed.Blocks) != 1 {
		t.Fatalf("%s: the daemon's plan read holds %+v, want task a alone", what, got.Typed)
	}
	held, present := got.Typed.Blocks[0].Attributes["size"]
	if held != size || present != (size != "") {
		t.Fatalf("%s: the daemon's plan read holds size %q (present %t), want %s", what, held, present, sizeShown(size))
	}
}

// requireSizeValue fails the test unless markdown is the plan sizePlan writes for size and blocks
// list task a once, its size of kind minutes and given as the JSON number of minutes size spells,
// or list it with no size where size is "".
func requireSizeValue(t *testing.T, what, markdown string, blocks []sizeBlock, size string) {
	t.Helper()
	if markdown != sizePlan(size) {
		t.Fatalf("%s: markdown = %q, want %q", what, markdown, sizePlan(size))
	}
	var task *sizeBlock
	for index := range blocks {
		if blocks[index].ID == "a" && blocks[index].Type == "plan_task" {
			if task != nil {
				t.Fatalf("%s lists task a twice: %+v", what, blocks)
			}
			task = &blocks[index]
		}
	}
	if task == nil {
		t.Fatalf("%s lists no plan_task a: %+v", what, blocks)
	}
	var held json.RawMessage
	for _, attribute := range task.Attributes {
		if attribute.Name != "size" {
			continue
		}
		if attribute.Kind != "minutes" {
			t.Fatalf("%s: task a's size is of kind %q, want minutes", what, attribute.Kind)
		}
		held = attribute.Value
	}
	if string(held) != size {
		shown := "none"
		if held != nil {
			shown = "the JSON value " + string(held)
		}
		t.Fatalf("%s: task a's size is %s, want %s", what, shown, sizeShown(size))
	}
}

// sizeShown is size as a failure or a note names it: the JSON number it spells, or none.
func sizeShown(size string) string {
	if size == "" {
		return "none"
	}
	return "the JSON number " + size
}

// requireSizeRefusal records Dispatch's answer to write of size, and fails the test unless it is
// 400 with a code, naming size and saying rule.
func requireSizeRefusal(r *ownerStepsRig, write, size, rule string, status int, body []byte) {
	r.t.Helper()
	r.note("%s size %q: HTTP %d %s", write, size, status, body)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		r.t.Fatalf("%s size %q = %d %s, which is no refusal: %v", write, size, status, body, err)
	}
	if status != http.StatusBadRequest || refusal.Code == "" || !strings.Contains(refusal.Error, `"size"`) || !strings.Contains(refusal.Error, rule) {
		r.t.Fatalf("%s size %q = %d %s, want 400 naming size and saying %q", write, size, status, body, rule)
	}
}

// sizeArtifactCount is how many documents issue holds in Dispatch's store.
func sizeArtifactCount(t *testing.T, conn *pgx.Conn, issue string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(t.Context(), `select count(*) from artifacts where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// requireSizeRegistration records register_plan's answer to version of the walk's issue's plan,
// and fails the test unless the daemon took that version with task a and its steps, and, for the
// second version, still names the implementer's step as the act task a stands at.
func requireSizeRegistration(r *ownerStepsRig, version, status int, body string) {
	r.t.Helper()
	r.note("register_plan of version %d: HTTP %d %s", version, status, body)
	if status != http.StatusOK {
		r.t.Fatalf("register_plan of the plan's version %d = %d %s, want 200", version, status, body)
	}
	var got api.PlanRegisterResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		r.t.Fatal(err)
	}
	if got.Plan.Version != version || len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ID != "a" || !slices.Equal(got.Plan.Tasks[0].Steps, strings.Fields(sizeSteps)) {
		r.t.Fatalf("register_plan of version %d took %s, want that version with task a and its steps", version, body)
	}
	if version == 2 && !slices.Equal(got.Plan.Tasks[0].Running, []api.RunningStep{{Kind: "step", Place: 1, Role: "implementer"}}) {
		r.t.Fatalf("register_plan of the size-only version no longer names the implementer's step running: %s", body)
	}
}

// sizeRunObservation is where task a of the walk's issue stands and who works it: the task's row
// and its steps' rows, the implementer's phase row and entry, the worker its row names, the
// claim's token, session, state and locator, the step starts, and the runtime's launches of the
// claim.
type sizeRunObservation struct {
	Task    string
	Steps   string
	Phases  string
	Entry   int64
	Worker  claim.Token
	Token   claim.Token
	Session string
	State   string
	Locator string
	Spawn   int
	Resume  int
	Starts  []string
}

// observeSizeRun reads sizeRunObservation of worker, the implementer, from the daemon's store,
// its runtime and its operator API, which must agree with the store.
func observeSizeRun(r *ownerStepsRig, worker *stepClaimant) sizeRunObservation {
	r.t.Helper()
	got := sizeRunObservation{Task: r.taskRow("a"), Token: worker.token, Spawn: r.launchCount(worker.token, "Spawn"), Resume: r.launchCount(worker.token, "Resume"), Starts: r.stepStarts()}
	if err := r.st.Pool().QueryRow(r.t.Context(), `select coalesce(jsonb_agg(to_jsonb(s) order by position), '[]'::jsonb)::text
		from plan_steps s where issue = $1 and task = 'a'`, r.key).Scan(&got.Steps); err != nil {
		r.t.Fatal(err)
	}
	// An empty claim on the row names the role's own token (record.WorkerClaimOfRow).
	var row record.PhaseRow
	var token string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select to_jsonb(p)::text, entry, step_task, claim from phases p where issue = $1 and role = 'implementer'`, r.key).Scan(&got.Phases, &got.Entry, &row.StepTask, &token); err != nil {
		r.t.Fatal(err)
	}
	row.Claim = claim.Token(token)
	var err error
	if got.Worker, err = record.WorkerClaimOfRow(r.project, r.key, claim.RoleImplementer, row); err != nil {
		r.t.Fatalf("resolve the implementer's worker from its phases row %+v: %v", row, err)
	}
	if err := r.st.Pool().QueryRow(r.t.Context(), `select session, state, coalesce(locator::text, '') from claims where token = $1`, string(worker.token)).Scan(&got.Session, &got.State, &got.Locator); err != nil {
		r.t.Fatal(err)
	}
	view := r.d.claim(worker.token)
	if view.Session != got.Session || view.State != got.State {
		r.t.Fatalf("the operator API and the store differ on the implementer: API %+v, store %+v", view, got)
	}
	return got
}
