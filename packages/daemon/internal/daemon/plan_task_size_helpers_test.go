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

func requireSizeSchema(r *ownerStepsRig, version int) {
	r.t.Helper()
	if got := readSizeSchema(r).Version; got != version {
		r.t.Fatalf("Dispatch %s serves block schema version %d, want %d", r.dispatch.binary, got, version)
	}
}

type sizeTask struct {
	id, size, body string
}

func withSize(task sizeTask, size string) sizeTask {
	task.size = size
	return task
}

func sizeCount(size string) string {
	return strings.TrimSuffix(size, "m")
}

func sizeUnitForm(size string) string {
	if size == "" {
		return ""
	}
	return sizeCount(size) + "m"
}

func sizeOpening(task sizeTask) string {
	attribute := ""
	if task.size != "" {
		attribute = ` size="` + task.size + `"`
	}
	return ":::plan_task{#" + task.id + ` steps="` + sizeSteps + `"` + attribute + "}"
}

func sizeMarkdown(tasks ...sizeTask) string {
	blocks := make([]string, len(tasks))
	for index, task := range tasks {
		blocks[index] = sizeOpening(task) + "\n" + task.body + "\n:::\n"
	}
	return strings.Join(blocks, "\n")
}

func sizePlan(size string) string {
	return sizeMarkdown(sizeTask{"a", size, sizeBody})
}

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

func sizeEdit(r *ownerStepsRig, artifact, id, size string) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, sizeOp(id, size))
}

func sizeQuoteEdit(r *ownerStepsRig, artifact, find, with string) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, map[string]any{"op": "replace", "find": find, "with": with})
}

func sizeRewrite(r *ownerStepsRig, artifact string, task sizeTask) (int, []byte) {
	r.t.Helper()
	return sizeQuoteEdit(r, artifact, task.body, strings.TrimSuffix(sizeMarkdown(task), "\n"))
}

func sizeInsert(r *ownerStepsRig, artifact string, task sizeTask) (int, []byte) {
	r.t.Helper()
	return sizeEdits(r, artifact, map[string]any{"op": "insert", "after": "end", "markdown": sizeMarkdown(task)})
}

func sizeEdits(r *ownerStepsRig, artifact string, op map[string]any) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops": []map[string]any{op},
	}, "X-Dispatch-User", "step-records")
}

func sizeCreate(r *ownerStepsRig, issue, name, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts",
		map[string]string{"name": name, "content": markdown}, "X-Dispatch-User", "step-records")
}

func sizeReplace(r *ownerStepsRig, issue, name, token, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{
		"name": name, "content": markdown, "precondition": map[string]string{"document": token},
	}, "X-Dispatch-User", "step-records")
}

func sizeRoundTrip(r *ownerStepsRig, markdown string) (int, []byte) {
	r.t.Helper()
	return r.dispatchRequest(http.MethodPost, "/api/v2/markdown-round-trips", map[string]string{"markdown": markdown},
		"X-Dispatch-User", "step-records")
}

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

type sizeBlock struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes []struct {
		Name  string          `json:"name"`
		Value json.RawMessage `json:"value"`
		Kind  string          `json:"kind"`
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
	Current    sizeText
	Listed     []sizeBlock
	Stored     sizeStored
	StoredRows string
	Typed      dispatch.DocumentVersion
}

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

func readSizePlan(r *ownerStepsRig, what, artifact string, version int) dispatch.DocumentVersion {
	r.t.Helper()
	typed, err := dispatch.New(r.dispatch.base, api.DaemonAPIVersion(), dispatch.BearerTransport(r.dispatch.token, nil)).PlanDocument(r.t.Context(), artifact, version)
	if err != nil {
		r.t.Fatalf("%s: the daemon's plan read (versionBlockAnswer) of version %d: %v", what, version, err)
	}
	return typed
}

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

func requireSizeDocument(r *ownerStepsRig, conn *pgx.Conn, artifact string, version int, size string) sizeDocumentObservation {
	r.t.Helper()
	return requireWrittenSizes(r, conn, fmt.Sprintf("version %d of %s", version, artifact), artifact, version, sizeTask{"a", size, sizeBody})
}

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

func sizeShown(size string) string {
	if size == "" {
		return "none"
	}
	return "the JSON number " + sizeCount(size)
}

func sizeOpenings(tasks []sizeTask) string {
	openings := make([]string, len(tasks))
	for index, task := range tasks {
		openings[index] = sizeOpening(task)
	}
	return strings.Join(openings, " and ")
}

func sizeCounts(tasks []sizeTask) string {
	counts := make([]string, len(tasks))
	for index, task := range tasks {
		counts[index] = "task " + task.id + "'s size " + sizeShown(task.size)
	}
	return strings.Join(counts, " and ")
}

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

func requireRefusedUnchanged(r *ownerStepsRig, conn *pgx.Conn, what, rule, artifact string, held sizeDocumentObservation, status int, body []byte) {
	r.t.Helper()
	requireSizeRefusal(r, what, rule, status, body)
	if after := readSizeDocument(r, conn, artifact, held.Stored.Number); !reflect.DeepEqual(after, held) {
		r.t.Fatalf("%s changed the live text, its token or version, the stored versions or the attributes: before %+v, after %+v", what, held, after)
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
