package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAKeyedReplayUsesCurrentVisibilityWithoutRepeatingTheWrite(t *testing.T) {
	tour := newRouteTour(t)
	steps := tourSteps()
	modes := map[string]int{}
	walked := 0
	for _, route := range tour.served.routes() {
		if !contentSecurityRoute(route) || !keyedMethod(route) {
			continue
		}
		walked++
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			if route.Pattern == "/api/v1/projects/{key}/results" {
				keyedReplaySpecResult(t)
				modes["stored-answer"]++
				return
			}
			step, found := keyedReplayStep(route, steps)
			if !found {
				t.Fatalf("mounted keyed content route has no positive replay fixture: %s %s", route.Method, route.Pattern)
			}
			tour, request := step.setup(t, tour)
			request = keyedReplayLegacyRequest(t, tour, route, request)
			var person string
			tour.served.routeContext(func(_ http.ResponseWriter, r *http.Request) {
				r = tour.served.withResolvedCaller(r)
				_, viewer, resolved, err := tour.served.requestViewerOf(r)
				if err != nil || !resolved {
					t.Fatalf("resolve the replay writer: resolved=%v error=%v", resolved, err)
				}
				person = viewer.Person
			})(httptest.NewRecorder(), tour.request(t, route, request, ""))
			key := "visibility-" + uuid.NewString()
			first := tour.send(t, route, request, key)
			if first.Code != step.Status {
				t.Fatalf("initial keyed write: %d %s, want %d", first.Code, first.Body, step.Status)
			}
			awaitBackgroundWrites(t, tour.served)
			settlePendingDocuments(t, tour.database, tour.served)
			awaitBackgroundWrites(t, tour.served)
			awaitRelayAndOutboxIdle(t, tour.database)
			expected := keyedReplayCurrentAnswer(t, tour, route, request, first)
			before := keyedReplayRowCounts(t, tour.database)
			authorized := tour.send(t, route, request, key)
			keyedReplaySameAnswer(t, expected, authorized, step.ReplayMoves)
			keyedReplaySameCounts(t, tour, before)
			mode := "stored-answer"
			if route.Reread != nil {
				mode = "fresh-reread"
			} else if route.Replay != nil {
				mode = "recovery"
			}
			modes[mode]++
			restore := keyedReplayRevoke(t, tour, person)
			defer restore()
			before = keyedReplayRowCounts(t, tour.database)
			hidden := tour.send(t, route, request, key)
			if hidden.Code >= http.StatusInternalServerError {
				t.Fatalf("retry after revoke: %d %s", hidden.Code, hidden.Body)
			}
			if hidden.Code < http.StatusBadRequest {
				if !replayed(hidden) {
					t.Fatalf("the retry ran instead of replaying: %d %s", hidden.Code, hidden.Body)
				}
				keyedReplayVisibleAnswer(t, tour, route, request, first, hidden)
			} else {
				keyedReplayNoPrivateAnswer(t, first, hidden, keyedReplaySent{tour, route, request})
			}
			keyedReplaySameCounts(t, tour, before)
			if hidden.Code == http.StatusNotFound && route.ProjectOf != projectPathNone {
				freshKey := key + "-hidden-path"
				fresh := tour.send(t, route, request, freshKey)
				if fresh.Code != hidden.Code || !bytes.Equal(fresh.Body.Bytes(), hidden.Body.Bytes()) {
					t.Fatalf("hidden keyed replay differs from a fresh hidden request: replay=%d %s fresh=%d %s", hidden.Code, hidden.Body, fresh.Code, fresh.Body)
				}
				var claims int
				if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = $1`, freshKey).Scan(&claims); err != nil {
					t.Fatal(err)
				}
				if claims != 0 {
					t.Fatalf("the hidden path claimed %d keys", claims)
				}
				keyedReplaySameCounts(t, tour, before)
			}
			restore()
			authorized = tour.send(t, route, request, key)
			keyedReplaySameAnswer(t, expected, authorized, step.ReplayMoves)
			keyedReplaySameCounts(t, tour, before)
			if route.Replay != nil && committedAt(t, tour.database, key) {
				loseAnswer(t, tour.database, key)
				restoreRecovery := keyedReplayRevoke(t, tour, person)
				beforeRecovery := keyedReplayRowCounts(t, tour.database)
				recoveredHidden := tour.send(t, route, request, key)
				if recoveredHidden.Code < http.StatusBadRequest {
					if !replayed(recoveredHidden) {
						t.Fatalf("lost-answer retry ran instead of replaying: %d %s", recoveredHidden.Code, recoveredHidden.Body)
					}
					keyedReplayVisibleAnswer(t, tour, route, request, first, recoveredHidden)
				}
				if hidden.Code == http.StatusNotFound {
					if recoveredHidden.Code != http.StatusNotFound {
						t.Fatalf("lost-answer recovery disclosed a revoked write: %d %s", recoveredHidden.Code, recoveredHidden.Body)
					}
					keyedReplayNoPrivateAnswer(t, first, recoveredHidden, keyedReplaySent{tour, route, request})
				}
				keyedReplaySameCounts(t, tour, beforeRecovery)
				restoreRecovery()
				recovered := tour.send(t, route, request, key)
				if recovered.Code != first.Code || !replayed(recovered) {
					t.Fatalf("authorized lost-answer recovery: %d %s, want replayed %d", recovered.Code, recovered.Body, first.Code)
				}
				keyedReplaySameCounts(t, tour, beforeRecovery)
			}
		})
	}
	if walked == 0 {
		t.Fatal("the mounted table supplied no keyed content route")
	}
	for _, mode := range []string{"stored-answer", "fresh-reread", "recovery"} {
		if modes[mode] == 0 {
			t.Errorf("no mounted content route exercised %s", mode)
		}
	}
	t.Logf("walked %d mounted keyed content routes; replay modes %v", walked, modes)
}

func TestARemovedDocumentReplaysOnlyItsCommittedKey(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.requireMounted(t, http.MethodDelete, "/artifacts/{id}")
	issue := tour.issue(t)
	seedExec(t, tour.database, "make another project private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, tour.project(t))
	document := emptyDocument(t, tour.handler, issue.Key, "Removed keyed notes")
	awaitSettled(t, tour.database, document.ID)
	request := tourRequest{Path: map[string]string{"id": document.ID[:8]}, As: tourPerson("alice")}
	key := "removed-" + uuid.NewString()
	first := tour.send(t, route, request, key)
	if first.Code != http.StatusNoContent || first.Body.Len() != 0 || replayed(first) {
		t.Fatalf("remove the document: %d %s replayed=%v", first.Code, first.Body, replayed(first))
	}
	awaitBackgroundWrites(t, tour.served)
	settlePendingDocuments(t, tour.database, tour.served)
	awaitRelayAndOutboxIdle(t, tour.database)
	before := keyedReplayRowCounts(t, tour.database)
	keyedReplaySameAnswer(t, first, tour.send(t, route, request, key), nil)
	keyedReplaySameCounts(t, tour, before)
	for _, wrong := range []struct {
		name, key string
		change    func(tourRequest) tourRequest
		status    int
	}{
		{"new key", key + "-new", func(r tourRequest) tourRequest { return r }, http.StatusNotFound},
		{"other caller", key, func(r tourRequest) tourRequest { r.As = tourPerson("bob"); return r }, http.StatusNotFound},
		{"other original path", key, func(r tourRequest) tourRequest { r.Path = map[string]string{"id": document.ID}; return r }, http.StatusNotFound},
		{"different body", key, func(r tourRequest) tourRequest { r.Body = map[string]any{}; return r }, http.StatusUnprocessableEntity},
		{"invalid body", key, func(r tourRequest) tourRequest { r.Body = map[string]any{"actor": "not an actor"}; return r }, http.StatusBadRequest},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			response := tour.send(t, route, wrong.change(request), wrong.key)
			if response.Code != wrong.status || replayed(response) {
				t.Fatalf("refused removal replay: %d %s replayed=%v, want %d without replay", response.Code, response.Body, replayed(response), wrong.status)
			}
			keyedReplaySameCounts(t, tour, before)
		})
	}
	restore := keyedReplayRevoke(t, tour, "alice")
	hiddenCounts := keyedReplayRowCounts(t, tour.database)
	hidden := tour.send(t, route, request, key)
	fresh := tour.send(t, route, request, key+"-hidden")
	if hidden.Code != http.StatusNotFound || fresh.Code != hidden.Code || !bytes.Equal(hidden.Body.Bytes(), fresh.Body.Bytes()) {
		t.Fatalf("hidden removal replay differs from a missing request: replay=%d %s fresh=%d %s", hidden.Code, hidden.Body, fresh.Code, fresh.Body)
	}
	keyedReplaySameCounts(t, tour, hiddenCounts)
	restore()
	keyedReplaySameAnswer(t, first, tour.send(t, route, request, key), nil)
}

func TestARemovedDocumentReplayMarkerCannotAuthorizeChangedState(t *testing.T) {
	t.Parallel()
	for _, change := range []struct{ name, sql string }{
		{"removed key", `delete from request_keys where idempotency_key = $1`},
		{"expired key", `update request_keys set created_at = now() - interval '25 hours' where idempotency_key = $1`},
		{"uncommitted key", `update request_keys set committed_at = null where idempotency_key = $1`},
		{"changed digest", `update request_keys set request_digest = 'changed' where idempotency_key = $1`},
		{"reappeared source", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select source_id::uuid, (select key from issues order by key limit 1), subject_project,
			       'reappeared-notes', 'Reappeared notes', 'doc', '{"kind":"user","id":"alice"}'::jsonb
			from request_keys where idempotency_key = $1`},
	} {
		t.Run(change.name, func(t *testing.T) {
			tour := newRouteTour(t)
			route := tour.requireMounted(t, http.MethodDelete, "/artifacts/{id}")
			seedExec(t, tour.database, "make another project private", `update projects set visibility = 'private', owner = 'bob' where key = $1`, tour.project(t))
			document := emptyDocument(t, tour.handler, tour.issue(t).Key, "Removed marker notes")
			awaitSettled(t, tour.database, document.ID)
			request := tourRequest{Path: map[string]string{"id": document.ID}, As: tourPerson("alice")}
			key := "marker-" + uuid.NewString()
			first := tour.send(t, route, request, key)
			if first.Code != http.StatusNoContent {
				t.Fatalf("remove the marker's document: %d %s", first.Code, first.Body)
			}
			awaitBackgroundWrites(t, tour.served)
			awaitRelayAndOutboxIdle(t, tour.database)
			var response *httptest.ResponseRecorder
			tour.served.routeContext(withMountedRoute(route, loneCRWarner{}, func(_ http.ResponseWriter, r *http.Request) {
				var err error
				for name, value := range request.Path {
					r.SetPathValue(name, value)
				}
				r, err = tour.served.prepareRemovedArtifactReplay(r)
				if err != nil {
					t.Fatal(err)
				}
				removed, found := r.Context().Value(removedArtifactReplayKey{}).(removedArtifactReplay)
				if !found {
					t.Fatal("the committed removal did not prepare its replay marker")
				}
				seedExec(t, tour.database, change.name, change.sql, key)
				before := keyedReplayRowCounts(t, tour.database)
				response = httptest.NewRecorder()
				tour.served.answerRemovedArtifactReplay(response, r, removed)
				keyedReplaySameCounts(t, tour, before)
			}))(httptest.NewRecorder(), tour.request(t, route, request, key))
			want := http.StatusNotFound
			if change.name == "changed digest" {
				want = http.StatusUnprocessableEntity
			}
			if response.Code != want || replayed(response) {
				t.Fatalf("changed marker state: %d %s replayed=%v, want %d without mutation", response.Code, response.Body, replayed(response), want)
			}
		})
	}
}

func keyedReplayCurrentAnswer(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, first *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	if !(route.Method == http.MethodPost && (path == "/agents/{session_id}/messages" || path == "/issues/{key}/messages") ||
		route.Method == http.MethodPatch && path == "/messages/{id}") {
		return first
	}
	original := decodeBody[map[string]json.RawMessage](t, first)
	var id string
	if err := json.Unmarshal(original["id"], &id); err != nil || id == "" {
		t.Fatalf("read the written message id: %q %v", original["id"], err)
	}
	current := tour.send(t, tour.requireMounted(t, http.MethodGet, "/messages/{id}"), tourRequest{
		Path: map[string]string{"id": id}, As: request.As, Header: request.Header,
	}, "")
	if current.Code != http.StatusOK {
		t.Fatalf("read the message's current deliveries: %d %s", current.Code, current.Body)
	}
	read := decodeBody[map[string]json.RawMessage](t, current)
	deliveries, found := read["deliveries"]
	if !found || !bytes.Equal(read["id"], original["id"]) {
		t.Fatalf("the current message read has no deliveries or names another message: %s", current.Body)
	}
	original["deliveries"] = deliveries
	body, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	expected := httptest.NewRecorder()
	expected.Code = first.Code
	maps.Copy(expected.Header(), first.Header())
	expected.Body.Write(body)
	return expected
}

func keyedReplaySameAnswer(t *testing.T, first, replay *httptest.ResponseRecorder, volatile []string) {
	t.Helper()
	if replay.Code != first.Code || !replayed(replay) {
		t.Fatalf("authorized replay: %d %s, want replayed %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	if bytes.Equal(first.Body.Bytes(), replay.Body.Bytes()) {
		return
	}
	if !jsonEqual(t, withoutMembers(t, replay.Body.Bytes(), volatile), string(withoutMembers(t, first.Body.Bytes(), volatile))) {
		t.Fatalf("authorized replay changed its answer: first=%s replay=%s", first.Body, replay.Body)
	}
}

type keyedReplaySent struct {
	tour    *routeTour
	route   apiRoute
	request tourRequest
}

func keyedReplayNoPrivateAnswer(t *testing.T, first, refused *httptest.ResponseRecorder, sent ...keyedReplaySent) {
	t.Helper()
	var root map[string]json.RawMessage
	_ = json.Unmarshal(first.Body.Bytes(), &root)
	var request *http.Request
	canonicalLink := false
	if len(sent) == 1 && sent[0].route.Version == apiV1 {
		input := sent[0]
		request = input.tour.request(t, input.route, input.request, "")
		for name, value := range input.request.Path {
			request.SetPathValue(name, value)
		}
		link := newSuccessorLink(input.route)
		canonicalLink = slices.Equal(refused.Header().Values("Link"), link.values(request, nil, refused.Code))
	}
	for _, name := range []string{"id", "key", "body", "question", "title", "words", "artifact_id", "issue_key"} {
		var marker string
		if json.Unmarshal(root[name], &marker) != nil || marker == "" {
			continue
		}
		headers := refused.Header()
		if canonicalLink && strings.Contains(request.URL.RequestURI(), marker) {
			headers = headers.Clone()
			headers.Del("Link")
		}
		sentByCaller := len(sent) == 1 && slices.Contains(slices.Collect(maps.Values(sent[0].request.Path)), marker)
		if strings.Contains(refused.Body.String(), marker) && !sentByCaller || strings.Contains(fmt.Sprint(headers), marker) {
			t.Errorf("withheld answer disclosed %s %q: headers=%v body=%s", name, marker, refused.Header(), refused.Body)
		}
	}
	for _, header := range []string{"Location", "ETag"} {
		if first.Header().Get(header) != "" && refused.Header().Get(header) == first.Header().Get(header) {
			t.Errorf("withheld answer retained its %s header", header)
		}
	}
	for _, name := range []string{"recovery", "changed", "pointChanged", "pointMoved", "write_recipients"} {
		var answer map[string]json.RawMessage
		_ = json.Unmarshal(refused.Body.Bytes(), &answer)
		if _, found := answer[name]; found {
			t.Errorf("withheld answer returned stored %s: %s", name, refused.Body)
		}
	}
}

func keyedReplayRowCounts(t *testing.T, database *store.Store) map[string]int {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select tablename from pg_tables
		where schemaname = 'public'
		  and tablename not in ('duty_holds', 'dpop_proofs', 'session_owners')
	`)
	if err != nil {
		t.Fatalf("list tables for row counts: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read table names for row counts: %v", err)
	}
	if len(tables) == 0 {
		t.Fatal("the schema has no counted tables: row counts prove nothing")
	}
	queries := make([]string, len(tables))
	for index, table := range tables {
		queries[index] = `(select count(*) from ` + pgx.Identifier{table}.Sanitize() + `)`
	}
	var values []int
	if err := database.Pool.QueryRow(t.Context(), "select array["+strings.Join(queries, ", ")+"]").Scan(&values); err != nil {
		t.Fatalf("count the tables: %v", err)
	}
	counts := make(map[string]int, len(tables))
	for index, table := range tables {
		counts[table] = values[index]
	}
	return counts
}

func keyedReplaySameCounts(t *testing.T, tour *routeTour, before map[string]int) {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	awaitRelayAndOutboxIdle(t, tour.database)
	for table, count := range keyedReplayRowCounts(t, tour.database) {
		if count != before[table] {
			t.Errorf("keyed retry changed %s from %d rows to %d", table, before[table], count)
		}
	}
}

func keyedReplayRevoke(t *testing.T, tour *routeTour, person string) func() {
	t.Helper()
	if person == "" {
		person = "alice"
	}
	var projects []byte
	if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(jsonb_build_object('key', key, 'owner', owner, 'visibility', visibility)), '[]') from projects`).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	seedExec(t, tour.database, "revoke the writer's project access", `update projects set owner = 'bob', visibility = 'private'`)
	seedMember(t, tour.database, tour.served.deps, person, "restricted", "")
	restored := false
	return func() {
		if restored {
			return
		}
		restored = true
		seedExec(t, tour.database, "restore the writer's project access", `update projects p set owner = original.owner, visibility = original.visibility
			from jsonb_to_recordset($1::jsonb) original(key text, owner text, visibility text) where p.key = original.key`, projects)
		seedMember(t, tour.database, tour.served.deps, person, "full", "")
	}
}

func keyedReplayStep(route apiRoute, steps []tourStep) (tourStep, bool) {
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	method, target, name := route.Method, path, ""
	if route.Version == apiV1 && route.Successor.Pattern != "" {
		method, target = route.Successor.Method, route.Successor.Pattern
	}
	switch {
	case path == "/artifacts/{id}/blocks/{block_id}/keep" || strings.HasSuffix(path, "/premortem-convert") || strings.HasPrefix(path, "/me/inbox/") ||
		path == "/projects/{key}/architecture-sources/{owner}/{repo}/sync":
		return keyedReplayExtraStep(route)
	case path == "/projects/{key}/artifacts/{slug}/edits" || path == "/projects/{key}/artifacts/{slug}/versions":
		step, found := keyedReplayStep(apiRoute{routeRow: routeRow{Method: route.Method, Pattern: "/api/v2" + target}, Version: apiV2}, steps)
		if found {
			step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.document(t)}, Body: map[string]any{"summary": "A keyed project document version."}, As: tourPerson("alice")}
			}
			if strings.HasSuffix(path, "/edits") {
				step.Setup = func(t *testing.T, tour *routeTour) tourRequest {
					return tourRequest{Path: map[string]string{"id": tour.document(t)}, Body: map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A keyed project document edit."}}}, As: tourPerson("alice")}
				}
			}
		}
		return step, found
	case route.Version == apiV1 && path == "/asks/{id}" && method == http.MethodPatch:
		name = "a reword"
	case strings.HasSuffix(path, "/comments/{id}/resolve"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "resolved"
	case strings.HasSuffix(path, "/comments/{id}/reopen"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "open"
	case strings.HasSuffix(path, "/comments/{id}/accept"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "accepted"
	case strings.HasSuffix(path, "/comments/{id}/reject"):
		method, target, name = http.MethodPut, "/comments/{id}/state", "rejected"
	case strings.HasSuffix(path, "/asks/{id}/answer"):
		method, target, name = http.MethodPut, "/asks/{id}/state", "answered"
	case strings.HasSuffix(path, "/asks/{id}/resolve"):
		method, target, name = http.MethodPut, "/asks/{id}/state", "resolved"
	case strings.HasSuffix(path, "/asks/{id}/decline"):
		method, target, name = http.MethodPut, "/asks/{id}/state", "declined"
	case path == "/me/marks/{kind}/{id}":
		name = "issue"
	}
	for _, step := range steps {
		if step.Method == method && step.Pattern == target && (name == "" || step.Name == name) && step.Status >= 200 && step.Status < 300 {
			if route.Version == apiV1 && path == "/results/{id}/retract" {
				step.Status = http.StatusCreated
			}
			return step, true
		}
	}
	if method == http.MethodPost && target == "/artifacts/{id}/restores" {
		for _, step := range steps {
			if step.Method == method && step.Pattern == target {
				return step, true
			}
		}
	}
	return keyedReplayExtraStep(route)
}

func keyedReplayLegacyRequest(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) tourRequest {
	t.Helper()
	if route.Version != apiV1 {
		return request
	}
	request.Path = maps.Clone(request.Path)
	switch route.Pattern {
	case "/api/v1/asks/{id}/answer", "/api/v1/asks/{id}/resolve", "/api/v1/asks/{id}/decline",
		"/api/v1/comments/{id}/resolve", "/api/v1/comments/{id}/reopen",
		"/api/v1/comments/{id}/accept", "/api/v1/comments/{id}/reject":
		if body, ok := request.Body.(map[string]any); ok {
			body = maps.Clone(body)
			if route.Pattern == "/api/v1/asks/{id}/resolve" {
				body["kind"] = body["state"]
			}
			delete(body, "state")
			request.Body = body
		}
	}
	if strings.Contains(route.Pattern, "/handoffs/{phase}") {
		request.Path["phase"] = "plan"
	}
	if strings.Contains(route.Pattern, "/versions/{number}/reviews") {
		request.Path["number"] = strconv.Itoa(tour.latestVersion(t, request.Path["id"]))
	}
	if strings.Contains(route.Pattern, "/artifacts/{slug}/") && !strings.HasSuffix(route.Pattern, "/premortem-convert") {
		id := request.Path["id"]
		var slug, issue, project string
		if err := tour.database.Pool.QueryRow(t.Context(), `select slug, coalesce(issue_key, ''), coalesce(project_key, '') from artifacts where id = $1`, id).Scan(&slug, &issue, &project); err != nil {
			t.Fatal(err)
		}
		request.Path["slug"] = slug
		if strings.Contains(route.Pattern, "/issues/{key}/") {
			request.Path["key"] = issue
		} else {
			request.Path["key"] = project
		}
	}
	return request
}

func keyedReplayExtraStep(route apiRoute) (tourStep, bool) {
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	if path == "/projects/{key}/architecture-sources/{owner}/{repo}/sync" {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			project, repo := tour.architectureSource(t)
			owner, name, _ := strings.Cut(repo, "/")
			files := archFiles()
			github := (&fakeGitHubApp{
				repos: map[string]*fakeArchitectureRepo{repo: {commit: shaOne, files: files}},
			}).handler(t)
			for _, path := range []string{
				"/commits/main", "/git/trees/" + shaOne + ":.dispatch", "/git/trees/" + shaOne + ":.dispatch/architecture",
			} {
				tour.github.answer(http.MethodGet, "/repos/"+repo+path, github.ServeHTTP)
			}
			for file := range files {
				tour.github.answer(http.MethodGet, "/repos/"+repo+"/git/blobs/blob-"+file, github.ServeHTTP)
			}
			return tourRequest{Path: map[string]string{"key": project, "owner": owner, "repo": name}, As: tourPerson("alice")}
		}}, true
	}
	if strings.HasPrefix(path, "/me/inbox/") {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			tour.comment(t, issue)
			body := map[string]any{"issue": issue.Key}
			if strings.Contains(path, "dismiss") {
				body["dismiss_through"] = time.Now().UTC().Format(time.RFC3339Nano)
			} else {
				body["read_through"] = time.Now().UTC().Format(time.RFC3339Nano)
			}
			if strings.Contains(path, "by-type") {
				body["type"] = []string{"comment"}
			}
			return tourRequest{Body: body, As: tourPerson("alice")}
		}}, true
	}
	if strings.Contains(path, "/artifacts/{slug}/premortem-convert") {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			document := tour.issueDocument(t, issue.Key, "replay-premortem.md", readPremortemCapture(t).Document.Markdown)
			entries := make([]PremortemEntry, 11)
			for i := range entries {
				entries[i] = PremortemEntry{Risk: i, Checks: []string{}, Reason: "No check is claimed for this risk."}
			}
			return tourRequest{Path: map[string]string{"key": issue.Key, "slug": document.Slug}, Body: map[string]any{"prevented_by": entries}, As: tourPerson("alice")}
		}}, true
	}
	if strings.HasSuffix(path, "/artifacts/{id}/blocks/{block_id}/keep") {
		return tourStep{Status: http.StatusOK, Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			block, sum := tour.decision(t, issue)
			var id string
			if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'choices.md'`, issue.Key).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return tourRequest{Path: map[string]string{"id": id, "block_id": block}, Body: map[string]any{"text_sha256": sum}, As: tourPerson("alice")}
		}}, true
	}
	return tourStep{}, false
}

func keyedReplaySpecResult(t *testing.T) {
	t.Helper()
	rig := newSpecResultsRig(t)
	token := rig.token(nil)
	key := "spec-result-replay"
	send := func(token string) *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodPost, "/api/v1/projects/"+specResultsProject+"/results", token, passOf(probeCheck))
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return rig.serve(request)
	}
	first := send(token)
	requireTaken(t, "record the keyed CI result", first, http.StatusCreated)
	if stored := rig.stored(t); stored != 1 {
		t.Fatalf("the first write stored %d results, want one", stored)
	}
	keyedReplaySameAnswer(t, first, send(token), nil)
	other := rig.token(func(answer *ciphertoken.Introspection) { answer.Projects = []string{"OTHER"} })
	refused := send(other)
	requireTaken(t, "a CI credential that lost the project cannot replay its result", refused, http.StatusForbidden)
	keyedReplayNoPrivateAnswer(t, first, refused)
	keyedReplaySameAnswer(t, first, send(token), nil)
	if stored := rig.stored(t); stored != 1 {
		t.Fatalf("the retries stored %d results, want one", stored)
	}
}

var keyedReplayIdentity = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_.:@-]*`)

func keyedReplayVisibleAnswer(t *testing.T, tour *routeTour, route apiRoute, request tourRequest, first, replay *httptest.ResponseRecorder) {
	t.Helper()
	var original, current any
	if len(first.Body.Bytes()) != 0 {
		if err := json.Unmarshal(first.Body.Bytes(), &original); err != nil {
			t.Fatalf("decode the original answer for authorization: %v", err)
		}
	}
	if len(replay.Body.Bytes()) != 0 {
		if err := json.Unmarshal(replay.Body.Bytes(), &current); err != nil {
			t.Fatalf("decode the replay for authorization: %v", err)
		}
	}
	stringsOf := func(value any) []string {
		var values []string
		var visit func(any)
		visit = func(value any) {
			switch value := value.(type) {
			case string:
				values = append(values, value)
			case []any:
				for _, item := range value {
					visit(item)
				}
			case map[string]any:
				for _, item := range value {
					visit(item)
				}
			case map[string]string:
				for _, item := range value {
					values = append(values, item)
				}
			}
		}
		visit(value)
		return values
	}
	sending := tour.request(t, route, request, "")
	exposed := stringsOf(current)
	for _, values := range replay.Header() {
		exposed = append(exposed, values...)
	}
	input := append(stringsOf(request.Body), sending.URL.Path)
	input = append(input, stringsOf(request.Path)...)
	candidates := map[string]bool{}
	for _, value := range append(append(stringsOf(original), exposed...), input...) {
		candidates[value] = true
		for _, identity := range keyedReplayIdentity.FindAllString(value, -1) {
			candidates[identity] = true
		}
	}
	identities := make([]string, 0, len(candidates))
	for identity := range candidates {
		identities = append(identities, identity)
	}
	denied := map[string]bool{}
	checked := 0
	tour.served.routeContext(func(_ http.ResponseWriter, r *http.Request) {
		r = tour.served.withResolvedCaller(r)
		r, viewer, resolved, err := tour.served.requestViewerOf(r)
		if err != nil || !resolved {
			t.Fatalf("resolve the revoked caller for the authorization oracle: resolved=%v error=%v", resolved, err)
		}
		sees := viewer.Sees
		// A credential that lists a project writes there by its list, whatever its person sees (holdToSight).
		if listed, scoped := tour.served.callerProject(r); scoped {
			sees = append(slices.Clone(sees), listed)
		}
		ctx := store.WithViewer(r.Context(), store.Viewer{
			Sees: sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
		})
		for _, source := range []struct{ table, column string }{
			{"projects", "key"}, {"issues", "key"}, {"artifacts", "id"}, {"artifact_reviews", "id"},
			{"asks", "id"}, {"comments", "id"}, {"messages", "id"}, {"broadcasts", "id"},
			{"definitions", "id"}, {"check_results", "id"}, {"spec_check_results", "id"},
			{"handoffs", "id"}, {"going_requests", "id"}, {"going_runs", "id"}, {"search_records", "id"},
		} {
			statement := `select ` + pgx.Identifier{source.column}.Sanitize() + `::text from ` +
				pgx.Identifier{source.table}.Sanitize() + ` where ` + pgx.Identifier{source.column}.Sanitize() + `::text = any($1::text[])`
			rows, err := tour.database.Pool.Query(t.Context(), statement, identities)
			if err != nil {
				t.Fatalf("read %s identities for the authorization oracle: %v", source.table, err)
			}
			stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			if len(stored) == 0 {
				continue
			}
			rows, err = tour.served.deps.Store.Pool.Query(ctx, statement, stored)
			if err != nil {
				t.Fatalf("authorize %s under the revoked request role: %v", source.table, err)
			}
			visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			allowed := map[string]bool{}
			for _, identity := range visible {
				allowed[identity] = true
			}
			for _, identity := range stored {
				checked++
				if !allowed[identity] {
					denied[identity] = true
				}
			}
		}
		var eventIDs []int64
		var receipts func(any)
		receipts = func(value any) {
			switch value := value.(type) {
			case []any:
				for _, item := range value {
					receipts(item)
				}
			case map[string]any:
				for name, item := range value {
					if name == "event_ids" {
						if ids, ok := item.([]any); ok {
							for _, id := range ids {
								if number, ok := id.(float64); ok {
									eventIDs = append(eventIDs, int64(number))
								}
							}
						}
					}
					receipts(item)
				}
			}
		}
		receipts(current)
		for _, id := range eventIDs {
			var visible bool
			if err := tour.served.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from events where id = $1)`, id).Scan(&visible); err != nil {
				t.Fatal(err)
			}
			checked++
			if !visible {
				t.Errorf("successful replay exposed event receipt %d denied by current request RLS", id)
			}
		}
	})(httptest.NewRecorder(), sending)
	for _, value := range exposed {
		for _, identity := range keyedReplayIdentity.FindAllString(value, -1) {
			if denied[identity] {
				t.Errorf("successful replay exposed identity %q denied by current request RLS: %s", identity, value)
			}
		}
	}
	var privateText func(any)
	privateText = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, item := range value {
				privateText(item)
			}
		case map[string]any:
			hidden := false
			for _, name := range []string{"id", "key", "issue_key", "artifact_id", "ask_id", "comment_id", "message_id", "project", "session_id"} {
				identity, _ := value[name].(string)
				hidden = hidden || denied[identity]
			}
			if hidden {
				for _, name := range []string{"body", "title", "name", "question", "words", "snippet", "quote", "href", "ref_key"} {
					if marker, ok := value[name].(string); ok && marker != "" {
						for _, text := range exposed {
							if strings.Contains(text, marker) {
								t.Errorf("successful replay retained hidden %s %q", name, marker)
							}
						}
					}
				}
			}
			for _, item := range value {
				privateText(item)
			}
		}
	}
	privateText(original)
	if counts, object := current.(map[string]any); object {
		for _, name := range []string{"updated", "marked", "dismissed"} {
			if count, ok := counts[name].(float64); ok && count > 0 && len(denied) != 0 {
				t.Errorf("successful replay retained %s=%v for targets hidden from the revoked viewer", name, count)
			}
		}
	}
	if len(denied) != 0 {
		for _, name := range []string{"ETag", "Location"} {
			if value := first.Header().Get(name); value != "" && replay.Header().Get(name) == value {
				t.Errorf("successful replay retained the unprojected %s header %q", name, value)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("%s %s has no current row or receipt authorization proof for its successful replay", route.Method, route.Pattern)
	}
}
