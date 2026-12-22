//go:build e2e

// The size driver's document and API helpers (plan_task_size_live_test.go): the plans it writes,
// its writes and reads through Dispatch's API and store, and the checks of what those reads give.
package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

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

// storedBlockTypeVersion is the highest version of the disposable store's block types: the version
// this source's own build installs, since its migrations raise every block type to it.
func storedBlockTypeVersion(t *testing.T, conn *pgx.Conn) int {
	t.Helper()
	var version int
	if err := conn.QueryRow(t.Context(), `select coalesce(max((attributes->>'version')::int), 0) from graph_nodes
		where kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false)`).Scan(&version); err != nil {
		t.Fatalf("read the disposable store's block-type version: %v", err)
	}
	return version
}

// sizeTask is one plan_task block of a plan this driver writes: its id, its size as the block's
// opening line spells it ("" for none), and its text.
type sizeTask struct {
	id, size, body string
}

// withSize is task holding size instead.
func withSize(task sizeTask, size string) sizeTask {
	task.size = size
	return task
}

// sizeCount is the whole number of minutes size spells, as a JSON number and the daemon's plan
// read write it: the digits before the one `m` of the form a version-16 build stored, or the
// digits alone.
func sizeCount(size string) string {
	return strings.TrimSuffix(size, "m")
}

// sizeUnitForm is size as a build that cannot create size writes it: the count followed by one
// `m`, the form a version-16 build stored, or none where size is "".
func sizeUnitForm(size string) string {
	if size == "" {
		return ""
	}
	return sizeCount(size) + "m"
}

// sizeOpening is task's opening line as the plan document writes it, naming sizeSteps.
func sizeOpening(task sizeTask) string {
	attribute := ""
	if task.size != "" {
		attribute = ` size="` + task.size + `"`
	}
	return ":::plan_task{#" + task.id + ` steps="` + sizeSteps + `"` + attribute + "}"
}

// sizeMarkdown is the plan.md of tasks, in order, as the plan document writes them.
func sizeMarkdown(tasks ...sizeTask) string {
	blocks := make([]string, len(tasks))
	for index, task := range tasks {
		blocks[index] = sizeOpening(task) + "\n" + task.body + "\n:::\n"
	}
	return strings.Join(blocks, "\n")
}

// sizePlan is a plan.md whose one task, a, holds size, or none where size is "".
func sizePlan(size string) string {
	return sizeMarkdown(sizeTask{"a", size, sizeBody})
}

// sizeOp is the edit that gives the task block id sizeSteps and size, as the edit route takes a
// typed block's attributes: size as a JSON number where its text is one, and otherwise as the JSON
// string of its text; an empty size gives none, which removes it.
func sizeOp(id, size string) map[string]any {
	attributes := map[string]any{"steps": sizeSteps}
	if size != "" {
		var number json.Number
		if json.Unmarshal([]byte(size), &number) == nil {
			attributes["size"] = number
		} else {
			attributes["size"] = size
		}
	}
	return map[string]any{"op": "retype", "block": id, "type": "plan_task", "attributes": attributes}
}

// sizeEdit is a person's edit of the attributes of the task block id of the document artifact,
// which gives it size (sizeOp).
func sizeEdit(r *ownerStepsRig, artifact, id, size string) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, sizeOp(id, size))
}

// sizeQuoteEdit is a person's quote-anchored edit of the document artifact that replaces the text
// find with with.
func sizeQuoteEdit(r *ownerStepsRig, artifact, find, with string) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, map[string]any{"op": "replace", "find": find, "with": with})
}

// sizeRewrite is a person's quote-anchored edit of the document artifact that rewrites the task
// whose text is task.body, under its own id, as task: a replace of that text whose with is the
// task's whole block.
func sizeRewrite(r *ownerStepsRig, artifact string, task sizeTask) (int, []byte) {
	r.t.Helper()
	return sizeQuoteEdit(r, artifact, task.body, strings.TrimSuffix(sizeMarkdown(task), "\n"))
}

// sizeInsert is a person's insert of task at the end of the document artifact.
func sizeInsert(r *ownerStepsRig, artifact string, task sizeTask) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, map[string]any{"op": "insert", "after": "end", "markdown": sizeMarkdown(task)})
}

// sizeEdits is a person's edit of the document artifact through Dispatch's edit route, with the
// one operation op.
func sizeEdits(r *ownerStepsRig, artifact string, op map[string]any) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops": []map[string]any{op},
	}, "X-Dispatch-User", "step-records")
}

// sizeCreate is a person's upload of markdown as a new document name on issue.
func sizeCreate(r *ownerStepsRig, issue, name, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]string{"name": name, "content": markdown}, "X-Dispatch-User", "step-records")
}

// sizeReplace is a person's upload of markdown over the document name of issue, replacing its text
// from token, the document's token.
func sizeReplace(r *ownerStepsRig, issue, name, token, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": markdown, "precondition": map[string]string{"document": token},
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

// sizeWritten records Dispatch's answer to a write, what, and fails the test unless it is status
// want, answering the number of the version the write stored.
func sizeWritten(r *ownerStepsRig, what string, want, status int, body []byte) int {
	r.t.Helper()
	r.note("%s: HTTP %d %s", what, status, body)
	var answer struct {
		Version *struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if status != want || json.Unmarshal(body, &answer) != nil || answer.Version == nil || answer.Version.Number < 1 {
		r.t.Fatalf("%s = %d %s, want %d and the version it stored", what, status, body, want)
	}
	return answer.Version.Number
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
	got.Typed = readSizePlan(r, fmt.Sprintf("version %d of %s", version, artifact), artifact, version)
	if got.Stored.Number != version || got.Typed.Version != version || got.Live.Token == "" || got.Live.Unsettled || got.Current.Unsettled {
		r.t.Fatalf("an unsettled or incomplete read of %s at version %d: %+v", artifact, version, got)
	}
	return got
}

// readSizePlan is the daemon's plan read of version of artifact (dispatch.HTTPClient.PlanDocument,
// which decodes Dispatch's answer as versionBlockAnswer), which must succeed; what names the read.
func readSizePlan(r *ownerStepsRig, what, artifact string, version int) dispatch.DocumentVersion {
	r.t.Helper()
	typed, err := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil)).PlanDocument(r.t.Context(), artifact, version)
	if err != nil {
		r.t.Fatalf("%s: the daemon's plan read (versionBlockAnswer) of version %d: %v", what, version, err)
	}
	return typed
}

// requireWrittenSizes reads artifact at version, its newest, which a build of this source wrote
// (what names the write), and fails the test unless it is settled at that version, its live text,
// /api/v2's read and the version are the plan sizeMarkdown writes for tasks, the live text,
// /api/v2's read, the blocks read and the version list each task's size as the JSON number it
// counts (requireTaskSizes), and the daemon's plan read holds the same (requireTypedSizes). It
// records the reads and answers them.
func requireWrittenSizes(r *ownerStepsRig, conn *pgx.Conn, what, artifact string, version int, tasks ...sizeTask) sizeDocumentObservation {
	r.t.Helper()
	got := readSizeDocument(r, conn, artifact, version)
	if got.Live.Version != version || got.Current.Version != version || got.Current.Token != got.Live.Token {
		r.t.Fatalf("%s: the live text of %s is not its version %d: %+v", what, artifact, version, got)
	}
	want := sizeMarkdown(tasks...)
	for _, text := range []struct{ read, markdown string }{
		{"the live text", got.Live.Markdown},
		{"/api/v2's document read", got.Current.Markdown},
		{fmt.Sprintf("version %d", version), got.Stored.Markdown},
	} {
		if text.markdown != want {
			r.t.Fatalf("%s: %s of %s = %q, want %q", what, text.read, artifact, text.markdown, want)
		}
	}
	requireTaskSizes(r.t, what+": the live text", got.Live.Blocks, tasks...)
	requireTaskSizes(r.t, what+": /api/v2's document read", got.Current.Blocks, tasks...)
	requireTaskSizes(r.t, what+": GET /api/v1/artifacts/{id}/blocks", got.Listed, tasks...)
	requireTaskSizes(r.t, fmt.Sprintf("%s: version %d", what, version), got.Stored.Blocks, tasks...)
	requireTypedSizes(r.t, what, got.Typed, tasks...)
	r.note("%s: %s version %d holds %s in its text and gives each size as a JSON number in the live text, /api/v2's read, the blocks read, the version read and the daemon's plan read; token %s; stored versions %s",
		what, artifact, version, sizeOpenings(tasks), got.Live.Token, got.StoredRows)
	return got
}

// requireSizeDocument is requireWrittenSizes of the plan sizePlan writes for size.
func requireSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, size string) sizeDocumentObservation {
	r.t.Helper()
	return requireWrittenSizes(r, conn, fmt.Sprintf("version %d of %s", version, artifact), artifact, version, sizeTask{"a", size, sizeBody})
}

// requireStoredSizes reads document, which the version-16 build stored, through each API read that
// lists a block's attributes: the live document's text read with blocks=true, its blocks read and
// /api/v2's document read with include=text,blocks, and, for each version it stored, the version
// reads and the daemon's plan read (requireVersionSizes). It fails the test unless each lists the
// document's tasks with their sizes as the JSON numbers their stored spellings count.
func requireStoredSizes(r *ownerStepsRig, document sizeStoredDocument) {
	r.t.Helper()
	what := fmt.Sprintf("the read of %s, which version 16 stored with size=%q", document.name, document.tasks[0].size)
	var live, current sizeText
	var listed []sizeBlock
	for _, read := range []struct {
		path string
		into any
	}{
		{"/api/v1/artifacts/" + document.id + "/text?blocks=true", &live},
		{"/api/v2/artifacts/" + document.id + "?include=text,blocks", &current},
		{"/api/v1/artifacts/" + document.id + "/blocks", &listed},
	} {
		if err := r.personRead(read.path, read.into); err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
	}
	requireTaskSizes(r.t, what+": its text read", live.Blocks, document.tasks...)
	requireTaskSizes(r.t, what+": /api/v2's document read", current.Blocks, document.tasks...)
	requireTaskSizes(r.t, what+": GET /api/v1/artifacts/{id}/blocks", listed, document.tasks...)
	for version := 1; version <= document.versions; version++ {
		requireVersionSizes(r, what, document.id, version, document.tasks...)
	}
	r.note("%s: the text read, the blocks read, /api/v2's document read, each of its %d version reads and the daemon's plan read of each give %s",
		what, document.versions, sizeCounts(document.tasks))
}

// requireVersionSizes reads version of artifact through GET
// /api/v1/artifacts/{id}/versions/{n}?blocks=true, /api/v2's version read with include=blocks and
// the daemon's plan read (readSizePlan), and fails the test unless each holds tasks with their
// sizes as the JSON numbers, and the decimal text, they count; what names the read. It answers the
// version as the first read gives it.
func requireVersionSizes(r *ownerStepsRig, what, artifact string, version int, tasks ...sizeTask) sizeStored {
	r.t.Helper()
	var stored sizeStored
	var current struct {
		Blocks []sizeBlock `json:"blocks"`
	}
	for _, read := range []struct {
		path string
		into any
	}{
		{fmt.Sprintf("/api/v1/artifacts/%s/versions/%d?blocks=true", artifact, version), &stored},
		{fmt.Sprintf("/api/v2/artifacts/%s/versions/%d?include=blocks", artifact, version), &current},
	} {
		if err := r.personRead(read.path, read.into); err != nil {
			r.t.Fatalf("%s: %v", what, err)
		}
	}
	if stored.Number != version {
		r.t.Fatalf("%s: the read of version %d answers version %d", what, version, stored.Number)
	}
	requireTaskSizes(r.t, fmt.Sprintf("%s: version %d", what, version), stored.Blocks, tasks...)
	requireTaskSizes(r.t, fmt.Sprintf("%s: /api/v2's read of version %d", what, version), current.Blocks, tasks...)
	requireTypedSizes(r.t, fmt.Sprintf("%s: version %d", what, version), readSizePlan(r, what, artifact, version), tasks...)
	return stored
}

// requireTaskSizes fails the test unless blocks list each of tasks once as a plan_task, its size
// of kind minutes and given as the JSON number of minutes its spelling counts (sizeCount), or with
// no size where it holds none.
func requireTaskSizes(t *testing.T, what string, blocks []sizeBlock, tasks ...sizeTask) {
	t.Helper()
	for _, want := range tasks {
		var task *sizeBlock
		for index := range blocks {
			if blocks[index].ID == want.id && blocks[index].Type == "plan_task" {
				if task != nil {
					t.Fatalf("%s lists task %s twice: %+v", what, want.id, blocks)
				}
				task = &blocks[index]
			}
		}
		if task == nil {
			t.Fatalf("%s lists no plan_task %s: %+v", what, want.id, blocks)
		}
		var held json.RawMessage
		for _, attribute := range task.Attributes {
			if attribute.Name != "size" {
				continue
			}
			if attribute.Kind != "minutes" {
				t.Fatalf("%s: task %s's size is of kind %q, want minutes", what, want.id, attribute.Kind)
			}
			held = attribute.Value
		}
		if string(held) != sizeCount(want.size) {
			shown := "none"
			if held != nil {
				shown = "the JSON value " + string(held)
			}
			t.Fatalf("%s: task %s's size is %s, want %s", what, want.id, shown, sizeShown(want.size))
		}
	}
}

// requireTypedSizes fails the test unless the daemon's plan read typed holds tasks alone, each
// with its size as the decimal text of the minutes its spelling counts, or with none.
func requireTypedSizes(t *testing.T, what string, typed dispatch.DocumentVersion, tasks ...sizeTask) {
	t.Helper()
	if len(typed.Blocks) != len(tasks) {
		t.Fatalf("%s: the daemon's plan read holds %+v, want the tasks %+v alone", what, typed, tasks)
	}
	for _, want := range tasks {
		index := slices.IndexFunc(typed.Blocks, func(block dispatch.DocumentBlock) bool { return block.ID == want.id })
		if index < 0 {
			t.Fatalf("%s: the daemon's plan read holds no task %s: %+v", what, want.id, typed)
		}
		held, present := typed.Blocks[index].Attributes["size"]
		if held != sizeCount(want.size) || present != (want.size != "") {
			t.Fatalf("%s: the daemon's plan read holds task %s's size %q (present %t), want %s", what, want.id, held, present, sizeShown(want.size))
		}
	}
}

// sizeShown is size as a failure or a note names it: the JSON number it counts, or none.
func sizeShown(size string) string {
	if size == "" {
		return "none"
	}
	return "the JSON number " + sizeCount(size)
}

// sizeOpenings is each of tasks' opening lines, as a note names them.
func sizeOpenings(tasks []sizeTask) string {
	openings := make([]string, len(tasks))
	for index, task := range tasks {
		openings[index] = sizeOpening(task)
	}
	return strings.Join(openings, " and ")
}

// sizeCounts is each of tasks' sizes, as a note names them.
func sizeCounts(tasks []sizeTask) string {
	counts := make([]string, len(tasks))
	for index, task := range tasks {
		counts[index] = "task " + task.id + "'s size " + sizeShown(task.size)
	}
	return strings.Join(counts, " and ")
}

// requireSizeRefusal records Dispatch's answer to a write, what, and fails the test unless it is
// 400 with a code, naming size and saying rule.
func requireSizeRefusal(r *ownerStepsRig, what, rule string, status int, body []byte) {
	r.t.Helper()
	r.note("%s: HTTP %d %s", what, status, body)
	var refusal struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &refusal); err != nil {
		r.t.Fatalf("%s = %d %s, which is no refusal: %v", what, status, body, err)
	}
	if status != http.StatusBadRequest || refusal.Code == "" || !strings.Contains(refusal.Error, `"size"`) || !strings.Contains(refusal.Error, rule) {
		r.t.Fatalf("%s = %d %s, want 400 naming size and saying %q", what, status, body, rule)
	}
}

// requireRefusedUnchanged is requireSizeRefusal of a write, what, of the document artifact, which
// read as held before it, and fails the test unless the document still reads as held: its live
// text, token and version, its stored versions, every read's attributes and the daemon's plan read.
func requireRefusedUnchanged(r *ownerStepsRig, conn *pgx.Conn, what, rule, artifact string, held sizeDocumentObservation, status int, body []byte) {
	r.t.Helper()
	requireSizeRefusal(r, what, rule, status, body)
	if after := readSizeDocument(r, conn, artifact, held.Stored.Number); !reflect.DeepEqual(after, held) {
		r.t.Fatalf("%s changed the live text, its token or version, the stored versions or the attributes: before %+v, after %+v", what, held, after)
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
