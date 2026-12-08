//go:build e2e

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

// TestPlanTaskSizeLive uses real Dispatch executables over one disposable database, then boots
// the whole daemon against the candidate writer. The claimant holds an implementer working;
// nothing completes or stops that task. Only GitHub, the listener and the worker runtime outside
// the document/registration path are the ownerStepsRig's stand-ins. No model is called.
// The candidate executable is the same source with only its embedded manifest version raised.
// scripts/e2e/plan-task-size.sh accepts both binary paths and an optional prebuilt driver.
func TestPlanTaskSizeLive(t *testing.T) {
	t.Parallel()
	proof := newLiveProof(t, "scripts/e2e/plan-task-size.sh")
	root := requiredSizeInput(t, testbuild.RootEnv)
	reader := requiredSizeInput(t, "LEGION_E2E_SIZE_READER_BINARY")
	writer := requiredSizeInput(t, "LEGION_E2E_SIZE_WRITER_BINARY")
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
	var authored string
	var versions []string
	proof.step("c-size-document", func() {
		schema := readSizeSchema(doc)
		size, branches := schema.attribute(t, "plan_task", "size"), schema.attribute(t, "check", "branches")
		if size.Kind != "string" || size.Default != nil {
			t.Fatalf("reader size schema %+v, want an optional string with no default", size)
		}
		proof.note("reader schema version %d: plan_task.size=%+v check.branches=%+v", schema.Version, size, branches)
		plain := doc.document("reader-size.md", sizePlan(""))
		before := readSizeDocument(doc, conn, plain, 1)
		status, body := sizeEdit(doc, plain, "1h30m")
		proof.note("reader introduction: HTTP %d %s", status, body)
		if status != http.StatusBadRequest || !strings.Contains(string(body), "cannot write it yet") || !strings.Contains(string(body), "size") {
			t.Fatalf("reader size introduction = %d %s, want a staged-size refusal", status, body)
		}
		if after := readSizeDocument(doc, conn, plain, 1); !reflect.DeepEqual(after, before) {
			t.Fatalf("reader refusal wrote a document: before %+v, after %+v", before, after)
		}
		count := sizeArtifactCount(t, conn, key)
		status, body = doc.dispatchRequest(http.MethodPost, "/api/v1/issues/"+key+"/artifacts",
			map[string]string{"name": "reader-refused.md", "content": sizePlan("1h30m")}, "X-Dispatch-User", "step-records")
		proof.note("reader creation: HTTP %d %s", status, body)
		if status != http.StatusBadRequest || !strings.Contains(string(body), "cannot write it yet") || sizeArtifactCount(t, conn, key) != count {
			t.Fatalf("reader size creation = %d %s, want refusal with no artifact written", status, body)
		}
		if size.Since != branches.Since || size.CreatableSince != branches.CreatableSince || size.Since != schema.Version || size.CreatableSince != schema.Version+1 {
			t.Fatalf("reader schema %d: size %+v, branches %+v; want matching staging at reader/create-next versions", schema.Version, size, branches)
		}
		if !d.stop() {
			t.Fatal("stop the reader before raising its disposable store")
		}
		raiseSizeStore(t, conn, size.CreatableSince)
		d.binary = writer
		d.start()
		if got := readSizeSchema(doc).Version; got != size.CreatableSince {
			t.Fatalf("candidate writer serves schema %d, want %d: both embedded and store versions must be raised", got, size.CreatableSince)
		}
		proof.note("candidate writer actually serves schema version %d", size.CreatableSince)
		authored = doc.document("size-values.md", sizePlan("1h30m"))
		versions = []string{"1h30m"}
		requireSizeDocument(doc, conn, authored, 1, versions[0])
		for _, value := range []string{"45m", "", "2h", "1m", "10000m", "0h1m", "1h0m", "1h60m", "00045m"} {
			status, body := sizeEdit(doc, authored, value)
			proof.note("writer size %q: HTTP %d %s", value, status, body)
			if status != http.StatusOK {
				t.Fatalf("writer size %q = %d %s, want 200", value, status, body)
			}
			versions = append(versions, value)
			requireSizeDocument(doc, conn, authored, len(versions), value)
		}
		for index, value := range []string{"2d", "0m", "-1m", "10001m", "1.5h", "30s", "", "0h0m", "+1m", "166h41m", "999999999999999999999999999999999m"} {
			before := readSizeDocument(doc, conn, authored, len(versions))
			// An empty size is present here, unlike sizeEdit's intentional removal.
			status, body := doc.dispatchRequest(http.MethodPost, "/api/v1/artifacts/"+authored+"/edits", map[string]any{
				"ops": []map[string]any{sizeOp(value, true)},
			}, "X-Dispatch-User", "step-records")
			requireSizeRefusal(t, "edit", value, status, body)
			if after := readSizeDocument(doc, conn, authored, len(versions)); !reflect.DeepEqual(after, before) {
				t.Fatalf("invalid size %q changed live text/token/version, stored versions or typed attributes: before %+v, after %+v", value, before, after)
			}
			count := sizeArtifactCount(t, conn, key)
			status, body = doc.dispatchRequest(http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
				"name": fmt.Sprintf("invalid-size-%d.md", index), "content": ":::plan_task{#a size=\"" + value + "\"}\nMake the change.\n:::\n",
			}, "X-Dispatch-User", "step-records")
			requireSizeRefusal(t, "create", value, status, body)
			if after := sizeArtifactCount(t, conn, key); after != count {
				t.Fatalf("invalid size %q created an artifact: count %d -> %d", value, count, after)
			}
		}
		// The ordinary reader must also read each stored authored spelling and the live value
		// written by the candidate. Its own schema remains clamped to the reader version.
		if !d.stop() {
			t.Fatal("stop the candidate writer")
		}
		d.binary = reader
		d.start()
		if got := readSizeSchema(doc).Version; got != schema.Version {
			t.Fatalf("reader serves %d, want %d", got, schema.Version)
		}
		for index, value := range versions {
			observation := readSizeDocument(doc, conn, authored, index+1)
			requireSizeValue(t, observation.Stored.Markdown, observation.Stored.Blocks, value)
		}
		requireSizeDocument(doc, conn, authored, len(versions), versions[len(versions)-1])
		if !d.stop() {
			t.Fatal("stop the reader")
		}
		d.binary = writer
		d.start()
		if got := readSizeSchema(doc).Version; got != size.CreatableSince {
			t.Fatalf("writer serves %d, want %d", got, size.CreatableSince)
		}
	})
	proof.step("c-size-plan", func() {
		r := newOwnerStepsRig(t, proof, d, 1, config.Project{})
		artifact := r.document("plan.md", sizePlan("45m"))
		status, body := r.registerPlan(artifact, 1)
		requireSizeRegistration(t, 1, status, body)
		r.openGate(phase.Implementing)
		implementer := r.worker(claim.RoleImplementer)
		_ = implementer.take()
		before := observeSizeRun(r, implementer)
		if before.State != string(supervise.StateWorking) || before.Session == "" || before.Entry == 0 || before.Worker != implementer.token {
			t.Fatalf("implementer is not held at a working entry of its own claim %s: %+v", implementer.token, before)
		}
		first := readSizeDocument(r, conn, artifact, 1)
		requireSizeValue(t, first.Live.Markdown, first.Live.Blocks, "45m")
		r.editPlan(artifact, sizeOp("1h30m", true), 2)
		second := requireSizeDocument(r, conn, artifact, 2, "1h30m")
		if first.Live.Token == second.Live.Token || strings.Replace(first.Live.Markdown, `size="45m"`, `size="1h30m"`, 1) != second.Live.Markdown {
			t.Fatalf("version 2 did not change only size: before %+v, after %+v", first.Live, second.Live)
		}
		status, body = r.registerPlan(artifact, 2)
		requireSizeRegistration(t, 2, status, body)
		var registered int
		if err := r.st.Pool().QueryRow(t.Context(), `select max(version) from issue_plans where issue = $1`, r.key).Scan(&registered); err != nil || registered != 2 {
			t.Fatalf("registered plan version = %d, %v; want 2", registered, err)
		}
		// Registration commits before it answers; observe the unchanged identities, then watch
		// the normal settle interval for an asynchronous replacement or unsolicited task.
		if after := observeSizeRun(r, implementer); !reflect.DeepEqual(after, before) {
			t.Fatalf("size-only registration changed running identity: before %+v, after %+v", before, after)
		}
		select {
		case prompt := <-implementer.prompts:
			t.Fatalf("size-only registration sent the working implementer a task: %q", prompt.Message)
		case <-time.After(liveSettle):
		}
		after := observeSizeRun(r, implementer)
		if !reflect.DeepEqual(after, before) {
			t.Fatalf("size-only registration later changed running identity: before %+v, after %+v", before, after)
		}
		r.note("registered version %d; authored size 45m -> 1h30m; running identity before=%+v after=%+v", registered, before, after)
	})
}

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

type sizeAttribute struct {
	Kind           string `json:"kind"`
	Since          int    `json:"since"`
	CreatableSince int    `json:"creatable_since"`
	Default        any    `json:"default"`
}

type sizeSchema struct {
	Version int `json:"version"`
	Types   []struct {
		Name       string                   `json:"name"`
		Attributes map[string]sizeAttribute `json:"attributes"`
	} `json:"types"`
}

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

func readSizeSchema(r *ownerStepsRig) sizeSchema {
	r.t.Helper()
	var schema sizeSchema
	if err := r.personRead("/api/v1/schema/blocks", &schema); err != nil {
		r.t.Fatal(err)
	}
	return schema
}

func raiseSizeStore(t *testing.T, conn *pgx.Conn, version int) {
	t.Helper()
	// The same disposable-store raise as cmd/dispatch/older_build_test.go. Install reads
	// the store's type-node version, not the candidate binary's embedded version alone.
	result, err := conn.Exec(t.Context(), `update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
		where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`, version)
	if err != nil || result.RowsAffected() == 0 {
		t.Fatalf("raise disposable block-type versions: %v (%d rows)", err, result.RowsAffected())
	}
}

func sizePlan(value string) string {
	attribute := ""
	if value != "" {
		attribute = ` size="` + value + `"`
	}
	return ":::plan_task{#a steps=\"implementer reviewer\"" + attribute + "}\nMake the change.\n:::\n"
}

func sizeOp(value string, present bool) map[string]any {
	attrs := map[string]any{"steps": "implementer reviewer"}
	if present {
		attrs["size"] = value
	}
	return map[string]any{"op": "retype", "block": "a", "type": "plan_task", "attributes": attrs}
}

func sizeEdit(r *ownerStepsRig, artifact, value string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops": []map[string]any{sizeOp(value, value != "")},
	}, "X-Dispatch-User", "step-records")
}

type sizeBlock struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
		Kind  string `json:"kind"`
	} `json:"attributes"`
}

type sizeText struct {
	Markdown  string      `json:"markdown"`
	Token     string      `json:"token"`
	Version   int         `json:"version"`
	Unsettled bool        `json:"unsettled"`
	Blocks    []sizeBlock `json:"blocks"`
}

type sizeStored struct {
	Markdown string      `json:"markdown"`
	Number   int         `json:"number"`
	Blocks   []sizeBlock `json:"blocks"`
}

type sizeDocumentObservation struct {
	Live       sizeText
	Stored     sizeStored
	StoredRows string
	Typed      dispatch.DocumentVersion
}

func readSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int) sizeDocumentObservation {
	r.t.Helper()
	var got sizeDocumentObservation
	if err := r.personRead("/api/v1/artifacts/"+artifact+"/text?blocks=true", &got.Live); err != nil {
		r.t.Fatal(err)
	}
	if err := r.personRead(fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifact, version), &got.Stored); err != nil {
		r.t.Fatal(err)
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
	if got.Stored.Number != version || got.Typed.Version != version || got.Live.Token == "" || got.Live.Unsettled {
		r.t.Fatalf("unsettled or incomplete size observation: %+v", got)
	}
	return got
}

func requireSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, value string) sizeDocumentObservation {
	r.t.Helper()
	got := readSizeDocument(r, conn, artifact, version)
	if got.Live.Version != version || got.Live.Markdown != got.Stored.Markdown {
		r.t.Fatalf("live/version mismatch: %+v", got)
	}
	requireSizeValue(r.t, got.Live.Markdown, got.Live.Blocks, value)
	requireSizeValue(r.t, got.Stored.Markdown, got.Stored.Blocks, value)
	if len(got.Typed.Blocks) != 1 {
		r.t.Fatalf("typed plan read: %+v", got.Typed)
	}
	held, present := got.Typed.Blocks[0].Attributes["size"]
	if held != value || present != (value != "") {
		r.t.Fatalf("typed size %q present=%t, want authored %q", held, present, value)
	}
	r.note("document %s live/stored/typed version %d size=%q token=%s stored=%s", artifact, version, value, got.Live.Token, got.StoredRows)
	return got
}

func requireSizeValue(t *testing.T, markdown string, blocks []sizeBlock, value string) {
	t.Helper()
	if markdown != sizePlan(value) {
		t.Fatalf("size markdown = %q, want authored %q", markdown, sizePlan(value))
	}
	var task *sizeBlock
	for index := range blocks {
		if blocks[index].ID == "a" && blocks[index].Type == "plan_task" {
			if task != nil {
				t.Fatal("typed block a is listed twice")
			}
			task = &blocks[index]
		}
	}
	if task == nil {
		t.Fatalf("size typed blocks = %+v, want plan_task a", blocks)
	}
	present := false
	for _, attr := range task.Attributes {
		if attr.Name != "size" {
			continue
		}
		present = true
		if attr.Kind != "string" || attr.Value != value {
			t.Fatalf("size typed attribute = %+v, want string %q", attr, value)
		}
	}
	if present != (value != "") {
		t.Fatalf("size presence = %t, want %t", present, value != "")
	}
}

func requireSizeRefusal(t *testing.T, operation, value string, status int, body []byte) {
	t.Helper()
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		t.Fatal(err)
	}
	t.Logf("writer invalid %s size %q: HTTP %d %s", operation, value, status, body)
	if status != http.StatusBadRequest || refusal.Code == "" || !strings.Contains(refusal.Error, "size") || strings.Contains(refusal.Error, "cannot write it yet") {
		t.Fatalf("invalid %s size %q = %d %s, want common size-validation refusal with staging enabled", operation, value, status, body)
	}
}

func sizeArtifactCount(t *testing.T, conn *pgx.Conn, issue string) int {
	t.Helper()
	var count int
	if err := conn.QueryRow(t.Context(), `select count(*) from artifacts where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func requireSizeRegistration(t *testing.T, version, status int, body string) {
	t.Helper()
	t.Logf("register_plan version %d: HTTP %d %s", version, status, body)
	if status != http.StatusOK {
		t.Fatalf("size plan registration at version %d = %d %s, want 200", version, status, body)
	}
	var got api.PlanRegisterResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Plan.Version != version || len(got.Plan.Tasks) != 1 || got.Plan.Tasks[0].ID != "a" || !slices.Equal(got.Plan.Tasks[0].Steps, []string{"implementer", "reviewer"}) {
		t.Fatalf("size plan registration = %s, want version %d and unchanged task a steps", body, version)
	}
	if version == 2 && !slices.Equal(got.Plan.Tasks[0].Running, []api.RunningStep{{Kind: "step", Place: 1, Role: "implementer"}}) {
		t.Fatalf("size-only registration no longer names the same running step: %s", body)
	}
}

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
		r.t.Fatalf("worker API/store differ: API %+v, store %+v", view, got)
	}
	return got
}
