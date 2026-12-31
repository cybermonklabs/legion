package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestTheBoardsWorkflowAnswerHoldsToDispatchsContract reads the live board's answer to GET
// /api/v2/issues/{key}/workflow against the contract Dispatch publishes for it (contracts/schemas/dispatch-openapi-v2,
// IssueWorkflowSnapshot), and reads it again through the daemon's own client, while the board's state changes: an
// issue it does not hold, an in-flight issue whose plan the daemon never published, the plan the daemon publishes, a
// step record, the launches the daemon binds to its run and retires, a stored status event and a blocker that ends.
// A control first shows the contract check refuses an answer with an unknown field, with no approval, with a revision
// that is no number and with a plan task whose needs are no list.
func TestTheBoardsWorkflowAnswerHoldsToDispatchsContract(t *testing.T) {
	t.Parallel()
	contract := newWorkflowContract(t)
	board := newLiveDispatch(t, "ACME")
	const key, blocker, unheld = "ACME-1", "ACME-2", "ACME-3"
	board.place(key, "in_progress", "", true)
	board.place(blocker, "todo", "", true)
	board.block(key, []string{blocker})
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)

	read := func(what string) map[string]any {
		t.Helper()
		status, raw := boardAnswer(t, board, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil)
		if status != http.StatusOK {
			t.Fatalf("%s: GET the workflow of %s = %d %s, want 200", what, key, status, raw)
		}
		if faults := contract.check("IssueWorkflowSnapshot", raw); len(faults) != 0 {
			t.Fatalf("%s: the board's workflow answer breaks the IssueWorkflowSnapshot contract:\n%s\nanswer: %s", what, strings.Join(faults, "\n"), raw)
		}
		return decodeAnswer(t, raw)
	}
	snapshot := func(what string) dispatch.WorkflowSnapshot {
		t.Helper()
		got, err := client.WorkflowSnapshot(t.Context(), key)
		if err != nil {
			t.Fatalf("%s: the daemon's client reads the workflow of %s: %v", what, key, err)
		}
		return got
	}

	first := read("the unpublished plan")
	for name, broken := range map[string]func(map[string]any){
		"an unknown field":            func(a map[string]any) { a["unknown_field"] = true },
		"no approval":                 func(a map[string]any) { delete(a, "approval") },
		"a revision that is no count": func(a map[string]any) { a["revision"] = "seven" },
		"a plan task whose needs are no list": func(a map[string]any) {
			a["plan"].(map[string]any)["tasks"].([]any)[0].(map[string]any)["needs"] = 5
		},
	} {
		changed, err := json.Marshal(first)
		if err != nil {
			t.Fatal(err)
		}
		answer := decodeAnswer(t, changed)
		broken(answer)
		raw, err := json.Marshal(answer)
		if err != nil {
			t.Fatal(err)
		}
		if faults := contract.check("IssueWorkflowSnapshot", raw); len(faults) == 0 {
			t.Fatalf("control: the contract check passes an answer with %s, so it cannot see a broken answer", name)
		}
	}

	if status, raw := boardAnswer(t, board, http.MethodGet, "/api/v2/issues/"+unheld+"/workflow", nil); status != http.StatusNotFound ||
		len(contract.check("ErrorBody", raw)) != 0 || !strings.Contains(string(raw), `"code":"`+dispatch.IssueNotFound+`"`) {
		t.Fatalf("GET the workflow of %s, an issue the board does not hold = %d %s, want 404 %s", unheld, status, raw, dispatch.IssueNotFound)
	}
	if _, err := client.WorkflowSnapshot(t.Context(), unheld); !dispatch.Missing(err) {
		t.Fatalf("the daemon's client reads the workflow of %s, which the board does not hold, with %v; want a missing issue", unheld, err)
	}

	derived := snapshot("the unpublished plan")
	if derived.Plan == nil || derived.Plan.ID != workflow.PlanID(key, 1) || derived.Plan.Generation != 1 || derived.Plan.Source != "default" ||
		!derived.PositionalPlan() {
		t.Fatalf("an in-flight issue whose plan the daemon never published answers plan %+v, want the positional default plan %s",
			derived.Plan, workflow.PlanID(key, 1))
	}
	if derived.Issue != key || derived.Project != "ACME" || !derived.Open || derived.Status != "in_progress" || !derived.Labeled ||
		derived.Admission.Eligible || !slices.Equal(derived.Admission.BlockedBy, []string{blocker}) || derived.Approval.Required ||
		derived.Parent != nil || len(derived.Tasks) != 0 || derived.PlanTask == nil || derived.PlanTask.Key != "@plan" || len(derived.Attempts) != 0 {
		t.Fatalf("the workflow of %s while %s blocks it = %+v", key, blocker, derived)
	}

	plan := workflow.PlanID(key, 2)
	daemon := map[string]any{"kind": "session", "id": dispatch.DaemonSession(key)}
	if status, raw := boardAnswer(t, board, http.MethodPut, "/api/v1/issues/"+key+"/plans/"+plan, map[string]any{"actor": daemon,
		"generation": 2, "source": "default", "tasks": []any{map[string]any{"id": "default", "steps": []string{"implement", "review"},
			"needs": []string{}}}}); status != http.StatusOK {
		t.Fatalf("publish plan %s = %d %s", plan, status, raw)
	}
	const step = "6f1c2a4e-1b9d-5c3e-8f00-0a1b2c3d4e5f"
	if status, raw := boardAnswer(t, board, http.MethodPut, "/api/v1/issues/"+key+"/steps/"+step, map[string]any{"actor": daemon,
		"task": "default", "step": 1, "kind": "step", "role": "implementer", "type": "implementation", "agent": "implementer",
		"generation": 2, "session": "ses_implementer", "started_at": time.Now().UTC().Format(time.RFC3339Nano)}); status != http.StatusOK {
		t.Fatalf("write step %s = %d %s", step, status, raw)
	}
	binding := report.Binding{Session: "ses_implementer", Start: 1, BindingID: "0a6f0f7e-6c2e-4a4f-9b0e-3f1d2c3b4a59"}
	if err := client.BindReportLaunch(t.Context(), key, step, 1, binding); err != nil {
		t.Fatalf("bind launch 1 of run %s: %v", step, err)
	}
	if err := client.BindReportLaunch(t.Context(), key, step, 1, binding); err != nil {
		t.Fatalf("bind launch 1 of run %s again with the same binding: %v", step, err)
	}
	other := binding
	other.BindingID = "1b7f1f8e-7d3e-4b5f-8c1f-4e2d3c4b5a60"
	if err := client.BindReportLaunch(t.Context(), key, step, 1, other); !dispatchRefusalIs(err, http.StatusConflict, "RUN_REPORT_CONFLICT") {
		t.Fatalf("bind launch 1 of run %s to another binding: %v, want 409 RUN_REPORT_CONFLICT", step, err)
	}
	if err := client.BindReportLaunch(t.Context(), key, step, 2, other); err != nil {
		t.Fatalf("bind launch 2 of run %s: %v", step, err)
	}
	const route = "?report_write_route=" + report.DurableWriteRoute
	if status, raw := boardAnswer(t, board, http.MethodPut, "/api/v2/issues/"+key+"/runs/"+step+"/launches/4"+route, map[string]any{
		"session": "ses_implementer", "start": 1, "binding_id": "not-a-uuid"}); status != http.StatusBadRequest ||
		len(contract.check("ErrorBody", raw)) != 0 {
		t.Fatalf("bind a launch whose binding is no UUID = %d %s, want 400 and an error body", status, raw)
	}
	if status, raw := boardAnswer(t, board, http.MethodPut, "/api/v2/issues/"+key+"/runs/"+step+"/launches/3"+route, map[string]any{
		"session": "ses_implementer", "start": 1, "binding_id": binding.BindingID}); status != http.StatusOK ||
		len(contract.check("Confirmation", raw)) != 0 {
		t.Fatalf("bind launch 3 of run %s = %d %s, want 200 and a Confirmation", step, status, raw)
	}
	retired, err := client.RetireReportLaunch(t.Context(), key, step, 1)
	if err != nil {
		t.Fatalf("retire launch 1 of run %s: %v", step, err)
	}
	if status, raw := boardAnswer(t, board, http.MethodDelete, "/api/v2/issues/"+key+"/runs/"+step+"/launches/1", nil); status != http.StatusOK ||
		len(contract.check("Retirement", raw)) != 0 {
		t.Fatalf("retire launch 1 of run %s again = %d %s (first answer %+v), want 200 and a Retirement", step, status, raw, retired)
	}
	changed, err := json.Marshal(map[string]any{"id": 9001, "issue_key": key, "project": "ACME", "seq": 7, "type": "issue.updated",
		"actor": map[string]any{"kind": "user", "id": "operator"}, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{"key": key, "status": "in_progress"}})
	if err != nil {
		t.Fatal(err)
	}
	board.storeEvent(key, 9001, changed)
	board.place(blocker, "done", "", true)

	published := read("the published plan")
	tasks := published["plan"].(map[string]any)["tasks"].([]any)
	if steps := tasks[0].(map[string]any)["steps"]; !reflect.DeepEqual(steps, []any{"implement", "review"}) {
		t.Fatalf("the published plan's task answers steps %v, want the steps the daemon published", steps)
	}
	now := snapshot("the published plan")
	if now.Plan == nil || now.Plan.ID != plan || now.Plan.Generation != 2 || !now.PositionalPlan() || now.Revision != 7 ||
		!now.Admission.Eligible || len(now.Admission.BlockedBy) != 0 || now.Approval.Revision != 7 {
		t.Fatalf("after the publication, the stored event at 7 and the blocker's end, the workflow of %s = %+v", key, now)
	}
	if now.People == nil || now.People.Status.Value != "in_progress" || now.People.Status.IssueRevision != 7 ||
		now.People.Status.Changed == nil || now.People.Status.Changed.EventID != 9001 || now.People.Status.Changed.Sequence != 7 {
		t.Fatalf("the people of %s = %+v, want the status in_progress set by event 9001 at 7", key, now.People)
	}
	if len(now.Attempts) != 1 || now.Attempts[0].ID != step || now.Attempts[0].Definition.ID != "default" || now.Attempts[0].Current {
		t.Fatalf("the attempts of %s = %+v, want the step record %s", key, now.Attempts, step)
	}
	launches := now.Attempts[0].Launches
	if len(launches) != 3 || launches[0].Number != 1 || !launches[0].Retired || launches[1].Number != 2 || launches[1].Retired ||
		launches[2].Number != 3 || launches[1].Session != "ses_implementer" {
		t.Fatalf("the launches of run %s = %+v, want 1 retired, and 2 and 3 bound to ses_implementer", step, launches)
	}

	board.refuseWorkflowReads(key, true)
	if status, raw := boardAnswer(t, board, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil); status != http.StatusServiceUnavailable {
		t.Fatalf("GET the workflow of %s while the board refuses it = %d %s, want 503", key, status, raw)
	}
	board.refuseWorkflowReads(key, false)
	read("the workflow read the board no longer refuses")
}

// TestTheBoardServesACreatedIssuesHistoryFromItsFirstRevision walks, through the daemon's own client and the walk its
// reconcile makes of a task issue it has read no history of (intake.ReadTaskMissedStops from revision 0), the history
// of an issue the board holds from create, through the last_seq the board shows, before and after the daemon comments
// on it and writes its status. A control first shows the same walk refuses an issue the board holds from place alone,
// as Dispatch never holds one: it shows revision 1 and serves no event of it.
func TestTheBoardServesACreatedIssuesHistoryFromItsFirstRevision(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ACME")
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	walk := func(key string) (dispatch.Issue, error) {
		t.Helper()
		issue, err := client.IssueRow(t.Context(), key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		_, err = intake.ReadTaskMissedStops(t.Context(), client.EventsPage, key, 0, issue.LastSeq)
		return issue, err
	}

	const placed, created = "ACME-1", "ACME-2"
	board.place(placed, "in_progress", "", true)
	if issue, err := walk(placed); err == nil || !strings.Contains(err.Error(), "Dispatch history of "+placed+" is unavailable at revision 1") {
		t.Fatalf("control: the walk of %s, placed, through revision %d = %v, want its history unavailable at revision 1", placed, issue.LastSeq, err)
	}

	board.create(created, "in_progress", "", true)
	issue, err := walk(created)
	if err != nil || issue.LastSeq != 1 || issue.Status != "in_progress" {
		t.Fatalf("the walk of %s, created, through revision %d at %s = %v, want revision 1 in_progress read", created, issue.LastSeq, issue.Status, err)
	}
	if err := client.PostComment(t.Context(), created, "the daemon's note", "note-1"); err != nil {
		t.Fatalf("comment on %s: %v", created, err)
	}
	if issue, err = walk(created); err != nil || issue.LastSeq != 2 {
		t.Fatalf("the walk of %s after a comment through revision %d = %v, want revisions 1 and 2 read", created, issue.LastSeq, err)
	}
	if _, err := client.SetStatusAt(t.Context(), issue, "testing"); err != nil {
		t.Fatalf("write the status of %s: %v", created, err)
	}
	if issue, err = walk(created); err != nil || issue.LastSeq != 3 || issue.Status != "testing" {
		t.Fatalf("the walk of %s after a status write through revision %d at %s = %v, want revisions 1 to 3 read at testing", created, issue.LastSeq, issue.Status, err)
	}
	events, err := client.EventsAfter(t.Context(), created, 0)
	if err != nil {
		t.Fatalf("read the history of %s: %v", created, err)
	}
	var kinds []string
	for _, raw := range events {
		var event struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		if held, found, err := client.IssueEvent(t.Context(), created, event.ID); err != nil || !found || !bytes.Equal(bytes.TrimSpace(held), bytes.TrimSpace(raw)) {
			t.Fatalf("read event %d of %s by its id = %s, %t, %v, want the event its history holds, %s", event.ID, created, held, found, err, raw)
		}
		kinds = append(kinds, event.Type)
	}
	if want := []string{"issue.created", "comment.created", "issue.updated"}; !slices.Equal(kinds, want) {
		t.Fatalf("the history of %s holds %q, want %q", created, kinds, want)
	}
}

func boardAnswer(t *testing.T, board *liveDispatch, method, path string, body any) (int, []byte) {
	t.Helper()
	var sent []byte
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		sent = raw
	}
	answer := httptest.NewRecorder()
	board.ServeHTTP(answer, httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(sent)))
	return answer.Code, answer.Body.Bytes()
}

func decodeAnswer(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var answer map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("decode the answer %s: %v", raw, err)
	}
	return answer
}

func dispatchRefusalIs(err error, status int, code string) bool {
	var refusal *dispatch.Error
	return errors.As(err, &refusal) && refusal.Status == status && refusal.Code == code
}

// workflowContract checks a JSON answer against the component schemas of Dispatch's OpenAPI contract. It reads each
// keyword those schemas use and reports any other keyword as a fault, so a schema it cannot read fails the test
// rather than passing unread.
type workflowContract struct {
	t      *testing.T
	dir    string
	loaded map[string]map[string]any
}

func newWorkflowContract(t *testing.T) *workflowContract {
	t.Helper()
	return &workflowContract{t: t, dir: filepath.Join("..", "..", "..", "contracts", "schemas", "dispatch-openapi-v2", "components", "schemas"),
		loaded: map[string]map[string]any{}}
}

func (c *workflowContract) schema(name string) map[string]any {
	c.t.Helper()
	if held, ok := c.loaded[name]; ok {
		return held
	}
	raw, err := os.ReadFile(filepath.Join(c.dir, name+".json"))
	if err != nil {
		c.t.Fatalf("read the contract schema %s: %v", name, err)
	}
	schema := decodeAnswer(c.t, raw)
	c.loaded[name] = schema
	return schema
}

func (c *workflowContract) check(name string, raw []byte) []string {
	c.t.Helper()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return []string{"the answer is no JSON: " + err.Error()}
	}
	var faults []string
	c.walk(value, c.schema(name), name, &faults)
	return faults
}

var (
	workflowContractUUID     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	workflowContractKeywords = []string{"$ref", "type", "properties", "additionalProperties", "required", "items", "format", "anyOf", "enum",
		"description", "minimum", "maximum", "minLength", "maxLength"}
)

func (c *workflowContract) walk(value any, schema map[string]any, at string, faults *[]string) {
	for keyword := range schema {
		if !slices.Contains(workflowContractKeywords, keyword) {
			*faults = append(*faults, fmt.Sprintf("%s: the schema uses keyword %q, which this check does not read", at, keyword))
		}
	}
	if ref, ok := schema["$ref"].(string); ok {
		name, found := strings.CutPrefix(ref, "#/components/schemas/")
		if !found {
			*faults = append(*faults, fmt.Sprintf("%s: unreadable reference %q", at, ref))
			return
		}
		c.walk(value, c.schema(name), at, faults)
	}
	if branches, ok := schema["anyOf"].([]any); ok && !slices.ContainsFunc(branches, func(branch any) bool {
		var tried []string
		named, _ := branch.(map[string]any)
		c.walk(value, named, at, &tried)
		return len(tried) == 0
	}) {
		*faults = append(*faults, fmt.Sprintf("%s: %s matches no branch of anyOf", at, briefJSON(value)))
	}
	if typ, ok := schema["type"]; ok && !workflowContractTyped(value, typ) {
		*faults = append(*faults, fmt.Sprintf("%s: %s is not of type %v", at, briefJSON(value), typ))
		return
	}
	if enum, ok := schema["enum"].([]any); ok && !slices.ContainsFunc(enum, func(allowed any) bool { return reflect.DeepEqual(allowed, value) }) {
		*faults = append(*faults, fmt.Sprintf("%s: %s is none of %v", at, briefJSON(value), enum))
	}
	switch v := value.(type) {
	case map[string]any:
		properties, _ := schema["properties"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(v)) {
			if property, declared := properties[name].(map[string]any); declared {
				c.walk(v[name], property, at+"."+name, faults)
				continue
			}
			switch extra := schema["additionalProperties"].(type) {
			case bool:
				if !extra {
					*faults = append(*faults, fmt.Sprintf("%s: field %q is not in the contract", at, name))
				}
			case map[string]any:
				c.walk(v[name], extra, at+"."+name, faults)
			}
		}
		required, _ := schema["required"].([]any)
		for _, name := range required {
			if field, _ := name.(string); !slices.Contains(slices.Collect(maps.Keys(v)), field) {
				*faults = append(*faults, fmt.Sprintf("%s: required field %q is missing", at, field))
			}
		}
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for i, item := range v {
				c.walk(item, items, fmt.Sprintf("%s[%d]", at, i), faults)
			}
		}
	case string:
		switch format, _ := schema["format"].(string); {
		case format == "date-time":
			if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
				*faults = append(*faults, fmt.Sprintf("%s: %q is no date-time", at, v))
			}
		case format == "uuid" && !workflowContractUUID.MatchString(v):
			*faults = append(*faults, fmt.Sprintf("%s: %q is no UUID", at, v))
		}
		if limit, ok := schema["minLength"].(json.Number); ok {
			if n, _ := limit.Int64(); int64(len([]rune(v))) < n {
				*faults = append(*faults, fmt.Sprintf("%s: %q is shorter than %d", at, v, n))
			}
		}
		if limit, ok := schema["maxLength"].(json.Number); ok {
			if n, _ := limit.Int64(); int64(len([]rune(v))) > n {
				*faults = append(*faults, fmt.Sprintf("%s: %q is longer than %d", at, v, n))
			}
		}
	case json.Number:
		number, _ := v.Float64()
		if limit, ok := schema["minimum"].(json.Number); ok {
			if floor, _ := limit.Float64(); number < floor {
				*faults = append(*faults, fmt.Sprintf("%s: %s is below %s", at, v, limit))
			}
		}
		if limit, ok := schema["maximum"].(json.Number); ok {
			if ceiling, _ := limit.Float64(); number > ceiling {
				*faults = append(*faults, fmt.Sprintf("%s: %s is above %s", at, v, limit))
			}
		}
	}
}

func workflowContractTyped(value any, typ any) bool {
	var types []string
	switch t := typ.(type) {
	case string:
		types = []string{t}
	case []any:
		for _, one := range t {
			name, _ := one.(string)
			types = append(types, name)
		}
	}
	return slices.ContainsFunc(types, func(name string) bool {
		switch v := value.(type) {
		case nil:
			return name == "null"
		case bool:
			return name == "boolean"
		case string:
			return name == "string"
		case []any:
			return name == "array"
		case map[string]any:
			return name == "object"
		case json.Number:
			_, err := v.Int64()
			return name == "number" || name == "integer" && err == nil
		}
		return false
	})
}

func briefJSON(value any) string {
	raw, _ := json.Marshal(value)
	if len(raw) > 120 {
		return string(raw[:120]) + "..."
	}
	return string(raw)
}
