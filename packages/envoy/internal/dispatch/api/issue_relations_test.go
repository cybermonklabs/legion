package api

import (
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
				if spelling == "blocked_by" {
					fields["blocked_by"] = []string{target}
				} else {
					fields["needs"] = []string{target}
					if spelling == "both" {
						fields["blocked_by"] = []string{keys[2]}
					} else if spelling == "ignored malformed blocked_by" {
						fields["blocked_by"] = 42
					}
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
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=READREL", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list: %d %s", listed.Code, listed.Body.String())
	}
	found := false
	for _, fields := range decodeBody[[]map[string]json.RawMessage](t, listed) {
		var key string
		if err := json.Unmarshal(fields["key"], &key); err != nil {
			t.Fatal(err)
		}
		if key == keys[0] {
			found = true
			requireNeeds("the v1 summary", fields)
		}
	}
	if !found {
		t.Fatal("the v1 listing contains no waiting issue")
	}
	listedV2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?project=READREL", nil, "alice")
	if listedV2.Code != http.StatusOK {
		t.Fatalf("v2 list: %d %s", listedV2.Code, listedV2.Body.String())
	}
	v2Page := decodeBody[struct {
		Items []map[string]json.RawMessage `json:"items"`
	}](t, listedV2)
	foundV2 := false
	for _, fields := range v2Page.Items {
		var key string
		if err := json.Unmarshal(fields["key"], &key); err != nil {
			t.Fatal(err)
		}
		if key == keys[0] {
			foundV2 = true
			requireNeeds("the v2 summary", fields)
		}
	}
	if !foundV2 {
		t.Fatal("the v2 listing contains no waiting issue")
	}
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
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), row.code) || !strings.Contains(response.Body.String(), row.wantSubstr) {
			t.Fatalf("%s %s malformed %s: %d %s", row.method, row.path, row.field, response.Code, response.Body.String())
		}
		after := readTestIssue(t, handler, keys[0])
		if after.Title != before.Title || after.LastSeq != before.LastSeq {
			t.Fatalf("%s %s refused patch changed the issue: before %+v, after %+v", row.method, row.path, before, after)
		}
	}

	// JSON syntax, trailing bytes, and NUL validation run before the opt-in postdecode hook.
	for _, row := range []struct {
		name, raw, wantCode string
	}{
		{"trailing bytes", `{"project":"SPELL","title":"Refused","needs":"bad"}{}`, "INVALID_JSON"},
		{"embedded NUL", `{"project":"SPELL","title":"Refused\u0000","needs":"bad"}`, "NUL_CHARACTER"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/issues", strings.NewReader(row.raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dispatch-User", "alice")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), row.wantCode) {
			t.Fatalf("%s: %d %s, want 400 %s", row.name, rec.Code, rec.Body.String(), row.wantCode)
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
		req := httptest.NewRequest(http.MethodPost, "/api/v2/issues",
			strings.NewReader(fmt.Sprintf(`{"project":"SPELL","title":"Refused relation write","%s":"bad"}`, row.field)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Dispatch-User", "alice")
		req.Header.Set("Idempotency-Key", row.key)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), row.code) {
			t.Fatalf("keyed malformed %s: %d %s", row.field, rec.Code, rec.Body.String())
		}
		var stored int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, row.key).Scan(&stored); err != nil || stored != 0 {
			t.Fatalf("keyed malformed %s stored %d request_keys rows, err %v", row.field, stored, err)
		}
	}

	// Cached decoded waits are reused by resolveIssueWaits without reparsing the raw payload.
	cached := createIssueInput{Needs: json.RawMessage(`["SPELL-2","SPELL-1","SPELL-2"]`)}
	if err := cached.validateJSONBody(); err != nil {
		t.Fatalf("validateJSONBody: %v", err)
	}
	cached.Needs = json.RawMessage(`"corrupted-after-decode"`)
	resolved, err := resolveIssueWaits(cached.Needs, cached.BlockedBy, cached.waits)
	if err != nil || !slices.Equal(resolved.targets, []string{"SPELL-1", "SPELL-2"}) {
		t.Fatalf("resolveIssueWaits reparsed instead of using cached waits: %+v, err %v", resolved, err)
	}

	// Legacy blocked_by:null leaves dependencies unchanged on patch and remains allowed beside v2
	// status-change options; non-null blocked_by and explicit needs:null are refused beside options.
	set := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[1]}}, "alice")
	if set.Code != http.StatusOK {
		t.Fatalf("seed blocker: %d %s", set.Code, set.Body.String())
	}
	for _, path := range []string{"/api/v1/issues/" + keys[0], "/api/v2/issues/" + keys[0]} {
		keep := dispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"blocked_by": nil}, "alice")
		if keep.Code != http.StatusOK {
			t.Fatalf("%s blocked_by:null: %d %s", path, keep.Code, keep.Body.String())
		}
		requireIssueWaits(t, path+" blocked_by:null", decodeBody[map[string]json.RawMessage](t, keep), []string{keys[1]})
	}
	v2NullOpt := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{
		"status": "todo", "blocked_by": nil, "dry_run": true,
	}, "alice")
	if v2NullOpt.Code != http.StatusOK {
		t.Fatalf("v2 status-change with blocked_by:null = %d %s, want 200", v2NullOpt.Code, v2NullOpt.Body.String())
	}
	for _, row := range []struct {
		name string
		body map[string]any
	}{
		{"blocked_by array", map[string]any{"status": "todo", "blocked_by": []string{}, "dry_run": true}},
		{"needs null", map[string]any{"status": "todo", "needs": nil, "dry_run": true}},
	} {
		refused := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], row.body, "alice")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "STATUS_CHANGE_INPUT") {
			t.Fatalf("v2 status-change with %s = %d %s, want 400 STATUS_CHANGE_INPUT", row.name, refused.Code, refused.Body.String())
		}
	}
	clearViaNeedsNull := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/issues/"+keys[0], map[string]any{
		"needs": nil, "blocked_by": []string{keys[1]},
	}, "alice")
	if clearViaNeedsNull.Code != http.StatusOK {
		t.Fatalf("needs:null clear: %d %s", clearViaNeedsNull.Code, clearViaNeedsNull.Body.String())
	}
	requireIssueWaits(t, "needs:null clear", decodeBody[map[string]json.RawMessage](t, clearViaNeedsNull), []string{})

	// Exact legacy self, unknown-target, count-cap, and cycle refusals.
	selfLegacy := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{keys[0]}}, "alice")
	if selfLegacy.Code != http.StatusBadRequest || !strings.Contains(selfLegacy.Body.String(), "BLOCKED_BY_INPUT") ||
		!strings.Contains(selfLegacy.Body.String(), keys[0]+" cannot be blocked by itself") {
		t.Fatalf("legacy self refusal = %d %s", selfLegacy.Code, selfLegacy.Body.String())
	}
	selfNeeds := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{keys[0]}}, "alice")
	if selfNeeds.Code != http.StatusBadRequest || !strings.Contains(selfNeeds.Body.String(), "NEEDS_INPUT") ||
		!strings.Contains(selfNeeds.Body.String(), "needs cannot name "+keys[0]+" itself") {
		t.Fatalf("needs self refusal = %d %s", selfNeeds.Code, selfNeeds.Body.String())
	}
	missingLegacy := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"blocked_by": []string{"SPELL-999"}}, "alice")
	if missingLegacy.Code != http.StatusBadRequest || !strings.Contains(missingLegacy.Body.String(), "BLOCKED_BY_INPUT") ||
		!strings.Contains(missingLegacy.Body.String(), "blocked_by issue SPELL-999 not found") {
		t.Fatalf("legacy missing target = %d %s", missingLegacy.Code, missingLegacy.Body.String())
	}
	missingNeeds := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{"needs": []string{"SPELL-999"}}, "alice")
	if missingNeeds.Code != http.StatusBadRequest || !strings.Contains(missingNeeds.Body.String(), "NEEDS_INPUT") ||
		!strings.Contains(missingNeeds.Body.String(), "needs issue SPELL-999 not found") {
		t.Fatalf("needs missing target = %d %s", missingNeeds.Code, missingNeeds.Body.String())
	}
	tooMany := make([]string, contracts.MaxIssueBlockers+1)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("SPELL-%d", i+1000)
	}
	for _, row := range []struct{ field, code string }{
		{"blocked_by", "BLOCKED_BY_INPUT"},
		{"needs", "NEEDS_INPUT"},
	} {
		over := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[0], map[string]any{row.field: tooMany}, "alice")
		if over.Code != http.StatusBadRequest || !strings.Contains(over.Body.String(), row.code) {
			t.Fatalf("%s cap exceeded = %d %s", row.field, over.Code, over.Body.String())
		}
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

// TestPredecessorShapedDependencySQLStaysConsistentWithStaleTuple runs SQL shaped like a
// predecessor's atomic delete/insert against current issue_links storage while a stale "needs"
// tuple remains asserted in graph_tuples. It immediately checks v1/v2 reads, lists, blocks,
// graph edges, backlink counts, retitle answers, and the next issue.updated event. It boots no
// predecessor server.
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

	// Seed a stale "needs" tuple in graph_tuples for subject -> targets[0] using current graph
	// storage, without any bridge DDL or backfill.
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
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=MIXED", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("%s list: %d %s", phase, listed.Code, listed.Body.String())
		}
		found := false
		for _, row := range decodeBody[[]map[string]json.RawMessage](t, listed) {
			var key string
			if err := json.Unmarshal(row["key"], &key); err != nil {
				t.Fatal(err)
			}
			if key == subject {
				found = true
				requireIssueWaits(t, phase+" list", row, want)
			}
		}
		if !found {
			t.Fatalf("%s list omitted %s", phase, subject)
		}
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
