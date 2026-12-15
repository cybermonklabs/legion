package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func requireIssueWaits(t *testing.T, what string, fields map[string]json.RawMessage, want []string) {
	t.Helper()
	for _, field := range []string{"needs", "blocked_by"} {
		var got []string
		if err := json.Unmarshal(fields[field], &got); err != nil || got == nil || !slices.Equal(got, want) {
			t.Fatalf("%s %s = %s, want %v, err %v", what, field, fields[field], want, err)
		}
	}
}

func requireIssueSummaryWaits(t *testing.T, what string, issue model.IssueSummary, want []string) {
	t.Helper()
	if issue.Needs == nil || issue.BlockedBy == nil || !slices.Equal(issue.Needs, want) || !slices.Equal(issue.BlockedBy, want) {
		t.Fatalf("%s needs = %v, blocked_by = %v, want both %v", what, issue.Needs, issue.BlockedBy, want)
	}
}

func requireDependencyIssueUnchanged(t *testing.T, handler http.Handler, what string, before model.Issue) {
	t.Helper()
	after := readTestIssue(t, handler, before.Key)
	if after.Title != before.Title || after.LastSeq != before.LastSeq || !slices.Equal(after.BlockedBy, before.BlockedBy) {
		t.Fatalf("%s changed the issue: before %+v, after %+v", what, before, after)
	}
}

func issueStaleNeedsTuples(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	const staleNeedsKind = "needs"
	tuples, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindIssue, issue, []string{staleNeedsKind})
	if err != nil {
		t.Fatal(err)
	}
	ends := make([]string, len(tuples))
	for index, tuple := range tuples {
		ends[index] = tuple.ToKind + ":" + tuple.ToID
	}
	slices.Sort(ends)
	return ends
}

func TestIssueDependencySpellingsShareAnswersAndEvents(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "DUALS", 3)
	for _, version := range []string{"v1", "v2"} {
		for _, spelling := range []string{"blocked_by", "needs", "both", "ignored malformed blocked_by"} {
			body := func(target string) map[string]any {
				fields := map[string]any{}
				switch spelling {
				case "blocked_by":
					fields["blocked_by"] = []string{target}
				case "both":
					fields["needs"] = []string{target}
					fields["blocked_by"] = []string{keys[2]}
				case "ignored malformed blocked_by":
					fields["needs"] = []string{target}
					fields["blocked_by"] = 42
				default:
					fields["needs"] = []string{target}
				}
				return fields
			}
			path := "/api/" + version + "/issues"
			fields := body(keys[0])
			fields["project"], fields["title"], fields["force"] = "DUALS", "A waiting issue", true
			created := dispatchRequest(t, handler, http.MethodPost, path, fields, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("%s %s create: %d %s", version, spelling, created.Code, created.Body.String())
			}
			key := decodeBody[model.Issue](t, created).Key
			check := func(what string, fields map[string]json.RawMessage, target string) {
				t.Helper()
				requireIssueWaits(t, version+" "+spelling+" "+what, fields, []string{target})
				var agrees bool
				if err := database.Pool.QueryRow(t.Context(), `select count(*) = 1 and bool_and(target_key = $2)
					from issue_links where issue_key = $1 and kind = 'blocked_by'`, key, target).Scan(&agrees); err != nil || !agrees {
					t.Fatalf("%s %s %s projection agrees=%t, err=%v", version, spelling, what, agrees, err)
				}
			}
			check("create", decodeBody[map[string]json.RawMessage](t, created), keys[0])
			requireIssueWaits(t, "issue.created", newestEventPayload[map[string]json.RawMessage](t, database, "issue.created", key), []string{keys[0]})
			patched := dispatchRequest(t, handler, http.MethodPatch, path+"/"+key, body(keys[1]), "alice")
			if patched.Code != http.StatusOK {
				t.Fatalf("%s %s patch: %d %s", version, spelling, patched.Code, patched.Body.String())
			}
			check("patch", decodeBody[map[string]json.RawMessage](t, patched), keys[1])
			requireIssueWaits(t, "issue.updated", newestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", key), []string{keys[1]})
			closed := dispatchRequest(t, handler, http.MethodPatch, path+"/"+key, map[string]any{"status": "done"}, "alice")
			if closed.Code != http.StatusOK {
				t.Fatalf("%s %s close: %d %s", version, spelling, closed.Code, closed.Body.String())
			}
			check("close", decodeBody[map[string]json.RawMessage](t, closed), keys[1])
			requireIssueWaits(t, "issue.closed", newestEventPayload[map[string]json.RawMessage](t, database, "issue.closed", key), []string{keys[1]})
		}
	}
}

func TestIssueDependencyReadsKeepNeedsAndDeployedArtifactFields(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "READREL", 2)
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{keys[1]}}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set needs: %d %s", patched.Code, patched.Body.String())
	}
	requireNeeds := func(what string, fields map[string]json.RawMessage) {
		t.Helper()
		requireIssueWaits(t, what, fields, []string{keys[1]})
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0] + "?exclude=artifacts"} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", path, response.Code, response.Body.String())
		}
		fields := decodeBody[map[string]json.RawMessage](t, response)
		requireNeeds(path, fields)
		for _, member := range []string{"verification_artifact_id", "plan_artifact_id"} {
			var value string
			if err := json.Unmarshal(fields[member], &value); err != nil || string(fields[member]) == "null" {
				t.Errorf("%s no longer serves %s as a string: %s, err %v", path, member, fields[member], err)
			}
		}
	}
	requireIssueSummaryWaits(t, "the v1 summary",
		listedIssue(t, handler, "/api/v1/issues?project=READREL", keys[0]), []string{keys[1]})
	listedV2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?project=READREL", nil, "alice")
	if listedV2.Code != http.StatusOK {
		t.Fatalf("v2 list: %d %s", listedV2.Code, listedV2.Body.String())
	}
	v2Page := decodeBody[page[model.IssueSummary]](t, listedV2)
	summary, found := listedRow(v2Page.Items, keys[0])
	if !found {
		t.Fatal("the v2 listing contains no waiting issue")
	}
	requireIssueSummaryWaits(t, "the v2 summary", summary, []string{keys[1]})
	requireNeeds("the event", newestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", keys[0]))
	if !slices.Contains(model.GraphEdgeKinds, "blocked_by") || slices.Contains(model.GraphEdgeKinds, "needs") {
		t.Fatalf("graph edge kinds = %v", model.GraphEdgeKinds)
	}
}

func TestIssueDependencySpellingRefusalsAndLegacySemantics(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "SPELL", 3)

	// Malformed inputs store nothing and preserve exact field-specific diagnostics.
	for _, row := range []struct {
		method, path, field, code, wantSubstr string
	}{
		{http.MethodPost, "/api/v1/issues", "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPost, "/api/v2/issues", "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "needs", "NEEDS_INPUT", "needs must be an array of issue keys"},
		{http.MethodPost, "/api/v1/issues", "blocked_by", "INVALID_JSON", "Go struct field createIssueInput.blocked_by of type []string"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "blocked_by", "INVALID_JSON", "Go struct field updateIssueInput.blocked_by of type []string"},
		{http.MethodPost, "/api/v2/issues", "blocked_by", "INVALID_JSON", "Go struct field createIssueInput.blocked_by of type []string"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "blocked_by", "INVALID_JSON", "Go struct field patchIssueV2Input.blocked_by of type []string"},
	} {
		before := readTestIssue(t, handler, keys[0])
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", "force": true, row.field: "not an array"}
		response := dispatchRequest(t, handler, row.method, row.path, body, "alice")
		requireRefusal(t, fmt.Sprintf("%s %s malformed %s", row.method, row.path, row.field), response, row.code, row.wantSubstr)
		requireDependencyIssueUnchanged(t, handler, row.method+" "+row.path, before)
	}

	// A null needs leaves blocked_by to decide, so a malformed blocked_by beside it keeps its
	// legacy refusal and stores nothing.
	for _, row := range []struct{ method, path, owner string }{
		{http.MethodPost, "/api/v1/issues", "createIssueInput"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "updateIssueInput"},
		{http.MethodPost, "/api/v2/issues", "createIssueInput"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "patchIssueV2Input"},
	} {
		before := readTestIssue(t, handler, keys[0])
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", "force": true, "needs": nil, "blocked_by": "not an array"}
		response := dispatchRequest(t, handler, row.method, row.path, body, "alice")
		want := "Go struct field " + row.owner + ".blocked_by of type []string"
		requireRefusal(t, row.method+" "+row.path+" needs:null beside malformed blocked_by", response, "INVALID_JSON", want)
		requireDependencyIssueUnchanged(t, handler, row.method+" "+row.path, before)
	}

	// A body's faults are refused in the order the []string decoder refused blocked_by's: JSON
	// syntax first, then whichever of blocked_by and another member of the wrong type comes first
	// in the body, each with the decoder's text (an element's path included), and only then bytes
	// after the first JSON value. A malformed blocked_by is refused before a U+0000, and a U+0000
	// beside a sound list is refused NUL_CHARACTER.
	for _, route := range []struct{ method, path, owner string }{
		{http.MethodPost, "/api/v1/issues", "createIssueInput"},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "updateIssueInput"},
		{http.MethodPost, "/api/v2/issues", "createIssueInput"},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "patchIssueV2Input"},
	} {
		const head = `{"project":"SPELL","title":"Refused relation write`
		for _, row := range []struct {
			name, raw, code, text string
		}{
			{"trailing bytes", head + `","needs":["SPELL-2"]}{}`, "INVALID_JSON", "request body must contain one JSON value"},
			{"a malformed needs before trailing bytes", head + `","needs":"bad"}{}`, "NEEDS_INPUT", "needs must be an array of issue keys"},
			{"blocked_by before trailing bytes", head + `","blocked_by":"bad"}{}`, "INVALID_JSON", "Go struct field " + route.owner + ".blocked_by of type []string"},
			{"an element of blocked_by before trailing bytes", head + `","blocked_by":[7]}{}`, "INVALID_JSON", "cannot unmarshal number into " + route.owner + ".blocked_by.0 of type string"},
			{"blocked_by before labels", head + `","blocked_by":"bad","labels":42}`, "INVALID_JSON", "Go struct field " + route.owner + ".blocked_by of type []string"},
			{"labels before blocked_by", head + `","labels":42,"blocked_by":"bad"}`, "INVALID_JSON", "Go struct field " + route.owner + ".labels of type []string"},
			{"an element of blocked_by", head + `","blocked_by":["SPELL-2",7]}`, "INVALID_JSON", "cannot unmarshal number into " + route.owner + ".blocked_by.1 of type string"},
			{"blocked_by beside a NUL", head + `\u0000","blocked_by":"bad"}`, "INVALID_JSON", "Go struct field " + route.owner + ".blocked_by of type []string"},
			{"a NUL beside a sound needs", head + `\u0000","needs":["SPELL-2"]}`, "NUL_CHARACTER", "NUL character"},
			{"equal lists with different whitespace", head + `","needs":[ "SPELL-999" ],"blocked_by":["SPELL-999"]}`, "NEEDS_INPUT", "needs issue SPELL-999 not found"},
			{"equal lists with different escapes", head + `","needs":["SPELL-\u0039\u0039\u0039"],"blocked_by":["SPELL-999"]}`, "NEEDS_INPUT", "needs issue SPELL-999 not found"},
			{"malformed duplicate before labels", head + `","blocked_by":"bad","labels":42,"blocked_by":[]}`, "INVALID_JSON", "Go struct field " + route.owner + ".blocked_by of type []string"},
			{"labels before malformed duplicate", head + `","blocked_by":[],"labels":42,"blocked_by":"bad"}`, "INVALID_JSON", "Go struct field " + route.owner + ".labels of type []string"},
		} {
			before := readTestIssue(t, handler, keys[0])
			request := rawJSONRequest(route.method, route.path, row.raw)
			request.Header.Set("X-Dispatch-User", "alice")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, request)
			step := route.method + " " + route.path + " " + row.name
			requireRefusal(t, step, rec, row.code, row.text)
			requireDependencyIssueUnchanged(t, handler, step, before)
		}
	}

	// Postdecode refusal runs before keyed-write persistence: an idempotent create with malformed
	// blocked_by or needs records no keyed attempt.
	for _, row := range []struct {
		field, code, key string
	}{
		{"blocked_by", "INVALID_JSON", "bad-blocked-by-idem"},
		{"needs", "NEEDS_INPUT", "bad-needs-idem"},
	} {
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", row.field: "bad"}
		rec := keyedRequest(t, handler, http.MethodPost, "/api/v2/issues", body, "alice", row.key)
		requireRefusal(t, "keyed malformed "+row.field, rec, row.code, "")
		var stored int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, row.key).Scan(&stored); err != nil || stored != 0 {
			t.Fatalf("keyed malformed %s stored %d request_keys rows, err %v", row.field, stored, err)
		}
	}

	// The decoded dependency list is sorted and deduplicated before the write.
	cached := createIssueInput{Needs: json.RawMessage(`["SPELL-2","SPELL-1","SPELL-2"]`)}
	if err := cached.validateJSONBody(nil); err != nil {
		t.Fatalf("validateJSONBody: %v", err)
	}
	resolved, err := resolveIssueWaits(cached.waits)
	if err != nil || !slices.Equal(resolved.targets, []string{"SPELL-1", "SPELL-2"}) {
		t.Fatalf("resolveIssueWaits = %+v, err %v", resolved, err)
	}

	// A null under either name means that name was not sent. Alone or together, blocked_by:null
	// and needs:null leave the dependencies unchanged on a patch, append no event, and are allowed
	// beside v2 status-change options; a non-null blocked_by is refused beside options.
	set := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[1]}}, "alice")
	if set.Code != http.StatusOK {
		t.Fatalf("seed blocker: %d %s", set.Code, set.Body.String())
	}
	nulls := []struct {
		name string
		body map[string]any
	}{
		{"blocked_by:null", map[string]any{"blocked_by": nil}},
		{"needs:null", map[string]any{"needs": nil}},
		{"needs:null and blocked_by:null", map[string]any{"needs": nil, "blocked_by": nil}},
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0]} {
		for _, row := range nulls {
			before := readTestIssue(t, handler, keys[0])
			keep := dispatchRequest(t, handler, http.MethodPatch, path, row.body, "alice")
			if keep.Code != http.StatusOK {
				t.Fatalf("%s %s: %d %s", path, row.name, keep.Code, keep.Body.String())
			}
			requireIssueWaits(t, path+" "+row.name, decodeBody[map[string]json.RawMessage](t, keep), []string{keys[1]})
			if after := readTestIssue(t, handler, keys[0]); after.LastSeq != before.LastSeq {
				t.Fatalf("%s %s appended an event: last_seq %d, want %d", path, row.name, after.LastSeq, before.LastSeq)
			}
		}
	}
	for _, row := range nulls {
		body := map[string]any{"status": "todo", "dry_run": true}
		for field, value := range row.body {
			body[field] = value
		}
		allowed := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], body, "alice")
		if allowed.Code != http.StatusOK {
			t.Fatalf("v2 status-change with %s = %d %s, want 200", row.name, allowed.Code, allowed.Body.String())
		}
	}
	arrayOpt := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{
		"status": "todo", "blocked_by": []string{}, "dry_run": true,
	}, "alice")
	requireRefusal(t, "v2 status-change with a blocked_by array", arrayOpt, "STATUS_CHANGE_INPUT", "")
	// A null needs leaves blocked_by to decide, so needs:null beside blocked_by [X] sets X. A
	// non-null needs takes precedence, so needs [] beside blocked_by [X] clears the list.
	for _, row := range []struct {
		name, path string
		body       map[string]any
		want       []string
	}{
		{"needs:null beside blocked_by [X]", "/api/v2/issues/" + keys[0], map[string]any{"needs": nil, "blocked_by": []string{keys[2]}}, []string{keys[2]}},
		{"needs [] beside blocked_by [X]", "/api/v1/issues/" + keys[0], map[string]any{"needs": []string{}, "blocked_by": []string{keys[1]}}, []string{}},
	} {
		written := dispatchRequest(t, handler, http.MethodPatch, row.path, row.body, "alice")
		if written.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", row.path, row.name, written.Code, written.Body.String())
		}
		requireIssueWaits(t, row.path+" "+row.name, decodeBody[map[string]json.RawMessage](t, written), row.want)
	}

	// Exact legacy self, unknown-target, count-cap, and cycle refusals.
	selfLegacy := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[0]}}, "alice")
	requireRefusal(t, "legacy self", selfLegacy, "BLOCKED_BY_INPUT", keys[0]+" cannot be blocked by itself")
	selfNeeds := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{keys[0]}}, "alice")
	requireRefusal(t, "needs self", selfNeeds, "NEEDS_INPUT", "needs cannot name "+keys[0]+" itself")
	missingLegacy := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{"SPELL-999"}}, "alice")
	requireRefusal(t, "legacy missing target", missingLegacy, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found")
	missingNeeds := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{"SPELL-999"}}, "alice")
	requireRefusal(t, "needs missing target", missingNeeds, "NEEDS_INPUT", "needs issue SPELL-999 not found")
	tooMany := make([]string, contracts.MaxIssueBlockers+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("SPELL-%d", i+1000)
	}
	for _, row := range []struct{ field, code string }{
		{"blocked_by", "BLOCKED_BY_INPUT"},
		{"needs", "NEEDS_INPUT"},
	} {
		over := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{row.field: tooMany}, "alice")
		requireRefusal(t, row.field+" cap exceeded", over, row.code, "")
	}
	// The CLI sends identical JSON bytes under both names, selecting blocked_by's code and text.
	for _, row := range []struct {
		name, method, path string
		list               any
		code, text         string
	}{
		{"unknown target", http.MethodPost, "/api/v1/issues", []string{"SPELL-999"}, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found"},
		{"unknown target", http.MethodPost, "/api/v2/issues", []string{"SPELL-999"}, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found"},
		{"unknown target", http.MethodPatch, "/api/v1/issues/" + keys[0], []string{"SPELL-999"}, "BLOCKED_BY_INPUT", "blocked_by issue SPELL-999 not found"},
		{"self", http.MethodPatch, "/api/v1/issues/" + keys[0], []string{keys[0]}, "BLOCKED_BY_INPUT", keys[0] + " cannot be blocked by itself"},
		{"self", http.MethodPatch, "/api/v2/issues/" + keys[0], []string{keys[0]}, "BLOCKED_BY_INPUT", keys[0] + " cannot be blocked by itself"},
		{"over the cap", http.MethodPost, "/api/v1/issues", tooMany, "BLOCKED_BY_INPUT", "blocked_by is 1 over the"},
		{"over the cap", http.MethodPatch, "/api/v2/issues/" + keys[0], tooMany, "BLOCKED_BY_INPUT", "blocked_by is 1 over the"},
		{"no array", http.MethodPost, "/api/v2/issues", "bad", "INVALID_JSON", "Go struct field createIssueInput.blocked_by of type []string"},
		{"no array", http.MethodPatch, "/api/v1/issues/" + keys[0], "bad", "INVALID_JSON", "Go struct field updateIssueInput.blocked_by of type []string"},
	} {
		before := readTestIssue(t, handler, keys[0])
		body := map[string]any{"project": "SPELL", "title": "Refused relation write", "force": true, "needs": row.list, "blocked_by": row.list}
		refusal := dispatchRequest(t, handler, row.method, row.path, body, "alice")
		requireRefusal(t, row.method+" "+row.path+" identical JSON bytes, "+row.name, refusal, row.code, row.text)
		requireDependencyIssueUnchanged(t, handler, row.method+" "+row.path, before)
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0]} {
		both := dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"needs": []string{keys[2]}, "blocked_by": []string{keys[2]}}, "alice")
		if both.Code != http.StatusOK {
			t.Fatalf("%s one list under both names: %d %s", path, both.Code, both.Body.String())
		}
		requireIssueWaits(t, path+" one list under both names", decodeBody[map[string]json.RawMessage](t, both), []string{keys[2]})
	}
	if link := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"blocked_by": []string{keys[0]}}, "alice"); link.Code != http.StatusOK {
		t.Fatalf("link for cycle: %d %s", link.Code, link.Body.String())
	}
	cycleV1 := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[1]}}, "alice")
	if cycleV1.Code != http.StatusConflict || !strings.Contains(cycleV1.Body.String(), "DEPENDENCY_CYCLE") ||
		!strings.Contains(cycleV1.Body.String(), keys[0]+" would wait on itself through blocked_by and parent links") {
		t.Fatalf("v1 cycle = %d %s", cycleV1.Code, cycleV1.Body.String())
	}
	cycleV2 := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{"needs": []string{keys[1]}}, "alice")
	if cycleV2.Code != http.StatusConflict || !strings.Contains(cycleV2.Body.String(), "ISSUE_CYCLE") ||
		!strings.Contains(cycleV2.Body.String(), keys[0]+" would wait on itself through blocked_by and parent links") {
		t.Fatalf("v2 cycle = %d %s", cycleV2.Code, cycleV2.Body.String())
	}

	var refused int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from issues where title = 'Refused relation write'`).Scan(&refused); err != nil || refused != 0 {
		t.Fatalf("refused writes stored %d issues, err %v", refused, err)
	}
}

// TestPredecessorShapedDependencySQLStaysConsistentWithStaleTuple replaces issue_links rows
// atomically while a stale needs tuple remains asserted. Reads, lists, blocks, graph edges,
// backlink counts, retitle answers and the next issue.updated event follow issue_links.
func TestPredecessorShapedDependencySQLStaysConsistentWithStaleTuple(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := t.Context()
	keys := createListedIssues(t, handler, "MIXED", 4)
	subject, targets := keys[0], keys[1:]

	readCountAndBlocks := func(key string) (int, []string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read %s: %d %s", key, response.Code, response.Body.String())
		}
		read := decodeBody[struct {
			Count  *int     `json:"referenced_by_count"`
			Blocks []string `json:"blocks"`
		}](t, response)
		if read.Count == nil {
			t.Fatalf("%s answers no backlink count", key)
		}
		return *read.Count, read.Blocks
	}
	baseCounts := make(map[string]int, len(targets))
	for _, target := range targets {
		baseCounts[target], _ = readCountAndBlocks(target)
	}

	// Keep a stale needs tuple asserted while issue_links changes.
	const staleNeedsKind = "needs"
	now := time.Now().UTC()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx,
			[]graphstore.Node{
				graphstore.IssueNode(subject, "MIXED", alice, now),
				graphstore.IssueNode(targets[0], "MIXED", alice, now),
			},
			[]graphstore.Tuple{{
				FromKind: graphstore.KindIssue, FromID: subject,
				Kind:   staleNeedsKind,
				ToKind: graphstore.KindIssue, ToID: targets[0],
				At: now, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			}},
		)
	}); err != nil {
		t.Fatalf("seed stale tuple: %v", err)
	}
	if got := issueStaleNeedsTuples(t, database, subject); !slices.Equal(got, []string{"issue:" + targets[0]}) {
		t.Fatalf("seeded stale tuple = %v, want [issue:%s]", got, targets[0])
	}

	// predecessorWrite atomically replaces issue_links rows shaped like a predecessor writer,
	// leaving graph_tuples untouched.
	predecessorWrite := func(deps []string) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from issue_links where issue_key = $1 and kind = 'blocked_by'`, subject); err != nil {
				return err
			}
			if len(deps) == 0 {
				return nil
			}
			_, err := tx.Exec(ctx, `
				insert into issue_links (issue_key, kind, target_key)
				select $1, 'blocked_by', target_key from unnest($2::text[]) as target_key
			`, subject, deps)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	assertViews := func(phase string, want []string) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + subject, "/api/v2/issues/" + subject + "?exclude=artifacts"} {
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s GET %s: %d %s", phase, path, response.Code, response.Body.String())
			}
			requireIssueWaits(t, phase+" "+path, decodeBody[map[string]json.RawMessage](t, response), want)
		}
		requireIssueSummaryWaits(t, phase+" list",
			listedIssue(t, handler, "/api/v1/issues?project=MIXED", subject), want)
		for _, target := range targets {
			expectedEdge := 0
			expectedBlocks := []string{}
			if slices.Contains(want, target) {
				expectedEdge = 1
				expectedBlocks = []string{subject}
			}
			refsResp := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to=dispatch://"+target+"&kind=blocked_by", nil, "alice")
			if refsResp.Code != http.StatusOK {
				t.Fatalf("%s references %s: %d %s", phase, target, refsResp.Code, refsResp.Body.String())
			}
			edges := decodeBody[struct {
				Edges []json.RawMessage `json:"edges"`
			}](t, refsResp).Edges
			if len(edges) != expectedEdge {
				t.Fatalf("%s %s blocked_by edges = %d, want %d", phase, target, len(edges), expectedEdge)
			}
			gotCount, gotBlocks := readCountAndBlocks(target)
			if gotCount != baseCounts[target]+expectedEdge {
				t.Fatalf("%s %s referenced_by_count = %d, want %d", phase, target, gotCount, baseCounts[target]+expectedEdge)
			}
			if !slices.Equal(gotBlocks, expectedBlocks) {
				t.Fatalf("%s %s blocks = %v, want %v", phase, target, gotBlocks, expectedBlocks)
			}
		}
		retitle := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"title": "After " + phase}, "alice")
		if retitle.Code != http.StatusOK {
			t.Fatalf("%s retitle: %d %s", phase, retitle.Code, retitle.Body.String())
		}
		requireIssueWaits(t, phase+" retitle answer", decodeBody[map[string]json.RawMessage](t, retitle), want)
		requireIssueWaits(t, phase+" issue.updated event", newestEventPayload[map[string]json.RawMessage](t, database, "issue.updated", subject), want)
	}

	predecessorWrite([]string{targets[0], targets[1]})
	assertViews("predecessor-create", []string{targets[0], targets[1]})

	predecessorWrite([]string{targets[2]})
	if got := issueStaleNeedsTuples(t, database, subject); !slices.Equal(got, []string{"issue:" + targets[0]}) {
		t.Fatalf("stale tuple control failed after replace: got %v", got)
	}
	assertViews("predecessor-replace", []string{targets[2]})

	predecessorWrite(nil)
	if got := issueStaleNeedsTuples(t, database, subject); !slices.Equal(got, []string{"issue:" + targets[0]}) {
		t.Fatalf("stale tuple control failed after remove: got %v", got)
	}
	assertViews("predecessor-remove", []string{})

	currentPatch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+subject, map[string]any{"needs": []string{targets[1]}}, "alice")
	if currentPatch.Code != http.StatusOK {
		t.Fatalf("dependency patch: %d %s", currentPatch.Code, currentPatch.Body.String())
	}
	assertViews("current-patch", []string{targets[1]})
}

// TestARecoveryPointAnEarlierBuildWroteAnswersNeedsBesideBlockedBy replays a finished keyed status
// change from a recovery point a build before needs wrote, whose issues carry blocked_by alone, as
// the route's replay reads it (replayRecovered): the answer's issue and each changed entry's issue
// carry needs equal to blocked_by.
func TestARecoveryPointAnEarlierBuildWroteAnswersNeedsBesideBlockedBy(t *testing.T) {
	t.Parallel()
	earlier := func(key string, blockedBy []string) map[string]any {
		return map[string]any{"key": key, "project": "OLD", "title": "Written by an earlier build", "status": "done", "blocked_by": blockedBy}
	}
	point, err := json.Marshal(map[string]any{
		"changed": []map[string]any{
			{"key": "OLD-2", "status": "done", "parent": "OLD-1", "previous_last_seq": 3, "issue": earlier("OLD-2", []string{"OLD-9"})},
			{"key": "OLD-1", "status": "done", "parent": nil, "previous_last_seq": 4, "issue": earlier("OLD-1", []string{"OLD-8", "OLD-9"})},
		},
		"events": []int64{}, "withdrawn": []string{}, "moved": []any{}, "finished": true,
		"issue": earlier("OLD-1", []string{"OLD-8", "OLD-9"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := &server{}
	response := httptest.NewRecorder()
	// The sight gate carries the caller's viewer on every mounted request; this one sees every row,
	// so the replay answers the recovery point as it was written.
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/OLD-1/status-change", nil)
	request = request.WithContext(context.WithValue(request.Context(), viewerKey{}, model.Viewer{All: true}))
	replayRecovered(s, s.replayStatusChange)(response, request, heldRequestKey{recovery: point}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("replay = %d %s, want 200", response.Code, response.Body.String())
	}
	var answer struct {
		Issue   map[string]json.RawMessage `json:"issue"`
		Changed []struct {
			Issue map[string]json.RawMessage `json:"issue"`
		} `json:"changed"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	requireIssueWaits(t, "the replayed answer's issue", answer.Issue, []string{"OLD-8", "OLD-9"})
	if len(answer.Changed) != 2 {
		t.Fatalf("the replay answers %d changed entries, want 2: %s", len(answer.Changed), response.Body.String())
	}
	requireIssueWaits(t, "the replayed OLD-2 entry", answer.Changed[0].Issue, []string{"OLD-9"})
	requireIssueWaits(t, "the replayed OLD-1 entry", answer.Changed[1].Issue, []string{"OLD-8", "OLD-9"})
}

// TestIssueBlockedByDecodeKeepsTheStringListDecoderText compares the route's refusal with the
// []string decoder reading the same body through each route's shape without the needs member.
// The local types keep those names and the v2 embedding, so the toolchain supplies the exact field
// path.
func TestIssueBlockedByDecodeKeepsTheStringListDecoderText(t *testing.T) {
	t.Parallel()
	type createIssueInput struct {
		BlockedBy []string `json:"blocked_by"`
	}
	type updateIssueInput struct {
		BlockedBy *[]string `json:"blocked_by"`
	}
	type patchIssueV2Input struct {
		updateIssueInput
	}
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	keys := createListedIssues(t, handler, "DUPDEC", 3)
	first, last := fmt.Sprintf(`[%q]`, keys[1]), fmt.Sprintf(`[%q]`, keys[2])
	for _, route := range []struct {
		method, path, owner string
		input               func() any
	}{
		{http.MethodPost, "/api/v1/issues", "createIssueInput", func() any { return &createIssueInput{} }},
		{http.MethodPatch, "/api/v1/issues/" + keys[0], "updateIssueInput", func() any { return &updateIssueInput{} }},
		{http.MethodPost, "/api/v2/issues", "createIssueInput", func() any { return &createIssueInput{} }},
		{http.MethodPatch, "/api/v2/issues/" + keys[0], "patchIssueV2Input", func() any { return &patchIssueV2Input{} }},
	} {
		for _, raw := range []string{`"bad"`, `42`, `{}`, `true`, `["SPELL-2",7]`, `[["SPELL-2"]]`, `[null,{}]`} {
			body := `{"blocked_by":` + raw + `}`
			stringListErr := json.NewDecoder(strings.NewReader(body)).Decode(route.input())
			if stringListErr == nil {
				t.Fatalf("%s accepted malformed blocked_by %s", route.owner, raw)
			}
			_, got := decodeIssueWaits(issueDependencyMembers{blockedBy: json.RawMessage(raw), owner: route.owner}, []byte(body))
			want := "invalid JSON body: " + stringListErr.Error()
			if got == nil || got.Error() != want {
				t.Fatalf("%s blocked_by %s: the route's refusal %v, the []string decoder's %q", route.owner, raw, got, want)
			}
		}
		for _, row := range []struct {
			name, members   string
			want            []string
			needsPrecedence bool
		}{
			{"malformed first, valid last", `"blocked_by":"bad","blocked_by":` + last, nil, false},
			{"case-folded malformed first", `"Blocked_By":"bad","blocked_by":` + last, nil, false},
			{"malformed element first", `"blocked_by":[7],"blocked_by":` + last, nil, false},
			{"malformed first, null last", `"blocked_by":"bad","blocked_by":null`, nil, false},
			{"malformed first, identical final pair", `"blocked_by":"bad","blocked_by":` + last + `,"needs":` + last, nil, false},
			{"valid repeated arrays", `"blocked_by":` + first + `,"blocked_by":` + last, []string{keys[2]}, false},
			{"case-folded valid repeated arrays", `"Blocked_By":` + first + `,"blocked_by":` + last, []string{keys[2]}, false},
			{"valid repeated identical arrays", `"blocked_by":` + last + `,"blocked_by":` + last, []string{keys[2]}, false},
			{"valid repeated array then empty", `"blocked_by":` + first + `,"blocked_by":[]`, []string{}, false},
			{"different needs after malformed duplicate", `"blocked_by":"bad","blocked_by":` + first + `,"needs":` + last, []string{keys[2]}, true},
			{"different needs before malformed duplicate", `"needs":` + last + `,"blocked_by":"bad","Blocked_By":` + first, []string{keys[2]}, true},
		} {
			t.Run(route.method+" "+route.path+"/"+row.name, func(t *testing.T) {
				body := `{"project":"DUPDEC","title":"Duplicate dependency members","force":true,` + row.members + `}`
				stringListErr := json.NewDecoder(strings.NewReader(body)).Decode(route.input())
				if (row.want == nil || row.needsPrecedence) && stringListErr == nil {
					t.Fatal("the []string decoder accepted the malformed blocked_by control")
				}
				if row.want != nil && !row.needsPrecedence && stringListErr != nil {
					t.Fatalf("the []string decoder refused valid repeated arrays: %v", stringListErr)
				}
				before := readTestIssue(t, handler, keys[0])
				count := countRows(t, database, `select count(*) from issues where project_key = 'DUPDEC'`)
				request := rawJSONRequest(route.method, route.path, body)
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				if row.want == nil {
					want := "invalid JSON body: " + stringListErr.Error()
					requireRefusal(t, row.name, response, "INVALID_JSON", want)
					if got := decodeBody[errorBody](t, response); got.Error != want {
						t.Fatalf("refusal text = %q, want the []string decoder's %q", got.Error, want)
					}
					requireDependencyIssueUnchanged(t, handler, row.name, before)
					if after := countRows(t, database, `select count(*) from issues where project_key = 'DUPDEC'`); after != count {
						t.Fatalf("refused write changed the issue count from %d to %d", count, after)
					}
					return
				}
				status := http.StatusOK
				if route.method == http.MethodPost {
					status = http.StatusCreated
				}
				if response.Code != status {
					t.Fatalf("write = %d %s, want %d", response.Code, response.Body.String(), status)
				}
				requireIssueWaits(t, row.name, decodeBody[map[string]json.RawMessage](t, response), row.want)
			})
		}
	}
}

func TestRecoveryDependencyCopiesFollowStoredBlockedBy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		issue string
		want  []string
	}{
		{`{"blocked_by":null,"needs":["IGNORED-1"]}`, []string{}},
		{`{"blocked_by":[],"needs":["IGNORED-1"]}`, []string{}},
		{`{"blocked_by":["STORED-1"],"needs":["IGNORED-1"]}`, []string{"STORED-1"}},
	} {
		var point statusChangeRecovery
		body := `{"issue":` + row.issue + `,"changed":[{"issue":` + row.issue + `}]}`
		if err := json.Unmarshal([]byte(body), &point); err != nil {
			t.Fatal(err)
		}
		if point.Issue == nil || len(point.Changed) != 1 || point.Changed[0].Issue == nil {
			t.Fatalf("recovery point lost its issues: %+v", point)
		}
		for _, issue := range []*model.Issue{point.Issue, point.Changed[0].Issue} {
			if issue.BlockedBy == nil || issue.Needs == nil || !slices.Equal(issue.BlockedBy, row.want) || !slices.Equal(issue.Needs, row.want) {
				t.Fatalf("recovery of %s: blocked_by %v, needs %v, want both %v", row.issue, issue.BlockedBy, issue.Needs, row.want)
			}
		}
	}
}
