//go:build twobuild

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	noStoredRow      = "it answers from the build, its settings or the process, and from no stored row"
	outsideTheServer = "it asks GitHub, the secrets broker, the session stream, a metrics store or a bucket, and this test runs none"
	aModelsRun       = "its rows come from a run of a text model, and this test runs none"
	aServiceAlone    = "a service account alone may read it, and this test signs in as a person"
	ofTheProcesses   = "it lists the processes that serve the database, which this test starts and stops"
	readByTheAsker   = "the test reads it on its own, as the person who asked"
)

// unreadRoutes are the reads that the comparison leaves out, by their path below /api/v1 or /api/v2, each with why.
var unreadRoutes = func() map[string]string {
	reasons := map[string]string{}
	for reason, paths := range map[string][]string{
		noStoredRow: {
			"", "/openapi", "/limits", "/limit-set", "/schema/blocks", "/block-schema", "/lens-kinds", "/source-maps/{file}",
			"/credentials/capabilities", "/going/capability", "/going/catalogue", "/going-actions", "/me/push",
			"/request-keys/{key}/received", "/settings/credential-broker", "/settings/text-model",
		},
		outsideTheServer: {
			"/agents/pods", "/agents/{session_id}/stream/history", "/ci-verification", "/deploys",
			"/credential-grants", "/credential-requests", "/machine-logins", "/me/signins", "/signins",
			"/github/app-installation/{owner}/{repo}", "/repositories/{owner}/{repo}/app-installation",
			"/repositories/{owner}/{repo}/forward-merge", "/repositories/{owner}/{repo}/snippet",
			"/merge-bot/groups", "/merge-bot/journal", "/merge-bot/shadow", "/merge-bot/staging", "/merge-bot/tree-checks",
			"/merge-window/decisions", "/merge-window/labels", "/merge-window/repos/{owner}/{name}/tail",
			"/projects/{key}/architecture", "/projects/{key}/architecture-source",
		},
		aModelsRun: {
			"/asks/{id}/rewrites/stream", "/definitions/{id}", "/definitions/{id}/stream",
			"/going-runs/{id}", "/going-runs/{id}/events", "/going-runs/{id}/plan",
		},
		aServiceAlone: {
			"/access/person", "/access/projects/{key}/repositories", "/projects/{key}/exclusion-roster",
			"/projects/{key}/membership", "/projects/{key}/privacy-state",
		},
		ofTheProcesses: {
			"/dashboard/builds", "/dashboard-builds", "/server-processes",
		},
		readByTheAsker: {
			"/going-requests/{id}/stream",
		},
	} {
		for _, path := range paths {
			reasons[path] = reason
		}
	}
	return reasons
}()

// pastRoutes are the routes that the comparison also reads as of a past time.
var pastRoutes = []string{
	"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/asks", "/api/v1/artifacts/{id}/comments", "/api/v1/artifacts/{id}/events",
	"/api/v1/artifacts/{id}/text", "/api/v1/asks/open", "/api/v1/asks/{id}", "/api/v1/comments/{id}", "/api/v1/comments/{id}/history",
	"/api/v1/events/log", "/api/v1/inbox", "/api/v1/issues", "/api/v1/issues/{key}", "/api/v1/issues/{key}/artifacts",
	"/api/v1/issues/{key}/asks", "/api/v1/issues/{key}/comments", "/api/v1/issues/{key}/events", "/api/v1/issues/{key}/messages",
	"/api/v1/issues/{key}/messages/{id}", "/api/v1/issues/{key}/results", "/api/v1/messages/{id}", "/api/v1/messages/{id}/history",
	"/api/v1/projects/{key}/artifacts", "/api/v1/search/results", "/api/v2/me/inbox",
}

// clockMembers are the members that each read takes from its own clock.
var clockMembers = []string{"as_of", "read_at", "age_seconds", "oldest_lacking_seconds"}

// keylessWorld is what the previous build stored: the documents of the read-back, and rows of every other kind.
type keylessWorld struct {
	*previousWorld
	elsewhere    string
	priority     string
	ask          string
	handoff      string
	quoted       string
	run          string
	answer       string
	searchRecord string
	later        asof.Cut
	places       *strings.Replacer
}

func versionedPath(route string) string {
	return strings.TrimPrefix(strings.TrimPrefix(route, "/api/v1"), "/api/v2")
}

func indexedReads(t *testing.T, index []byte) []string {
	t.Helper()
	type entry struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	}
	var listed struct {
		Routes []entry `json:"routes"`
		Items  []entry `json:"items"`
	}
	if err := json.Unmarshal(index, &listed); err != nil {
		t.Fatalf("decode a route index: %v: %s", err, abbreviatedBody(index))
	}
	var reads []string
	for _, route := range append(listed.Routes, listed.Items...) {
		if route.Method == http.MethodGet && !strings.Contains(route.Path, "/_test/") {
			reads = append(reads, route.Path)
		}
	}
	return reads
}

// readsOfBothBuilds are the GET routes of this source that the previous build serves as well.
func readsOfBothBuilds(t *testing.T, previous *dispatchProcess) []string {
	t.Helper()
	served := map[string]bool{}
	for _, route := range indexedReads(t, getJSON(t, previous, "/api/v1", nil)) {
		served[route] = true
	}
	for offset := 0; ; {
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		answer := getJSON(t, previous, "/api/v2?offset="+strconv.Itoa(offset), &page)
		if len(page.Items) == 0 {
			break
		}
		for _, route := range indexedReads(t, answer) {
			served[route] = true
		}
		offset += len(page.Items)
	}
	var both []string
	for version := 1; version <= 2; version++ {
		var index bytes.Buffer
		if err := api.WriteRouteIndex(&index, version); err != nil {
			t.Fatal(err)
		}
		for _, route := range indexedReads(t, index.Bytes()) {
			if served[route] {
				both = append(both, route)
			} else {
				t.Logf("the previous build does not serve GET %s, so the comparison leaves it out", route)
			}
		}
	}
	return both
}

func awaitStoredID(t *testing.T, builds *twoBuilds, what, query string, args ...any) string {
	t.Helper()
	return testwait.Until(t, what, func() (string, bool) {
		found := queryRows(t, builds, what, query, args...)
		if len(found) == 0 {
			return "", false
		}
		return found[0], true
	})
}

func writeRowsOfEveryKind(t *testing.T, builds *twoBuilds, documents *previousWorld) *keylessWorld {
	t.Helper()
	p := builds.previous()
	w := &keylessWorld{previousWorld: documents, elsewhere: uniqueProjectKey(t, "ELS"), priority: "keyless-reads"}
	post := func(path string, body map[string]any) string {
		t.Helper()
		return seededID(t, "the answer of POST "+path, p.call(t, http.MethodPost, path, jsonBody(t, body), http.StatusCreated))
	}
	asSession := func(session, path string, body map[string]any) string {
		t.Helper()
		body["actor"] = map[string]any{"kind": "session", "id": session, "origin": map[string]any{"session_title": "The title of " + session}}
		return seededID(t, "the answer of POST "+path, seedAgentCall(t, p, http.MethodPost, path, body, http.StatusCreated))
	}
	put := func(path string, body map[string]any) {
		t.Helper()
		p.call(t, http.MethodPut, path, jsonBody(t, body), http.StatusOK)
	}
	choices := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	issue, document := "/api/v1/issues/"+w.issue, "/api/v1/artifacts/"+w.handbook.id

	w.quoted = post(issue+"/comments", map[string]any{"body": "A thread about the " + readBackEarlierWord + ".\n\nIts second block."})
	post(issue+"/comments", map[string]any{"body": "An answer to the second block.", "reply_to": w.quoted, "reply_to_block": "b2"})
	corrected := post(issue+"/comments", map[string]any{"body": "A comment before its correction."})
	p.call(t, http.MethodPatch, "/api/v1/comments/"+corrected, `{"body":"A comment after its correction."}`, http.StatusOK)
	deleted := asSession(intentSessionOne, issue+"/comments", map[string]any{"body": "A comment that its writer deletes."})
	seedAgentCall(t, p, http.MethodDelete, "/api/v1/comments/"+deleted, map[string]any{"actor": seedSession(intentSessionOne)}, http.StatusOK)
	post(issue+"/comments", map[string]any{"body": "A comment that names a session.", "mentions": []map[string]string{{"target": "session:" + intentSessionOne}}})
	post(document+"/comments", map[string]any{"body": "A comment on the project's own document."})

	message := asSession(intentSessionOne, issue+"/messages", map[string]any{"body": "A message of a session."})
	post(issue+"/messages", map[string]any{"body": "A message to a session.", "delivery": "aside", "target": "session:" + intentSessionTwo})
	post("/api/v1/agents/"+w.session+"/messages", map[string]any{"body": "A direct message.", "delivery": "aside"})
	p.call(t, http.MethodPost, "/api/v1/broadcasts", jsonBody(t, map[string]any{
		"body": "A broadcast.", "delivery": "aside", "session_ids": []string{intentSessionOne, intentSessionTwo},
	}), http.StatusCreated)
	broadcast := awaitStoredID(t, builds, "the broadcast's row", `select id::text from broadcasts order by created_at desc limit 1`)

	w.ask = asSession(intentSessionOne, issue+"/asks", map[string]any{"question": "Which " + readBackEarlierWord + " stays lit?", "options": choices})
	seedAgentCall(t, p, http.MethodPut, "/api/v1/asks/"+w.ask+"/followers/"+seedFollower, map[string]any{"actor": seedSession(seedFollower)}, http.StatusNoContent)
	answered := asSession(intentSessionOne, issue+"/asks", map[string]any{"question": "Is this one answered?", "options": choices})
	p.call(t, http.MethodPost, "/api/v1/asks/"+answered+"/answer", `{"selected":["Yes"],"expected_edited_at":null}`, http.StatusOK)
	post(document+"/asks", map[string]any{"question": "Does the project's own document hold a question?", "options": choices})
	w.handoff = asSession(intentSessionOne, issue+"/handoffs/planning", map[string]any{"body": `{"plan":"Read every row back."}`})

	p.createProject(t, w.elsewhere, "Another project of the read-back")
	elsewhere, _ := createDocument(t, p, w.elsewhere, "An issue of the other project", "# Elsewhere\n\nIts own passage.\n")
	asSession(intentSessionTwo, "/api/v1/issues/"+elsewhere+"/asks", map[string]any{"question": "Does the other project ask as well?", "options": choices})
	p.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": w.project, "title": "A child whose create was checked for a near copy", "spec": "# Child\n\nWords that no other issue holds.\n", "parent": w.issue,
	}), http.StatusCreated)
	nearCopy := awaitStoredID(t, builds, "the near-copy check of a create", `select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1`, w.project)
	post("/api/v1/priorities", map[string]any{"id": w.priority, "title": "Read every row back"})
	p.call(t, http.MethodPatch, issue, jsonBody(t, map[string]any{
		"advances": []string{w.priority}, "blocked_by": []string{elsewhere}, "labels": []string{"keyless"},
		"external_links": []map[string]string{{"url": "https://example.com/the-design"}},
	}), http.StatusOK)

	put("/api/v1/me/issues/"+w.issue+"/state", map[string]any{"pinned": true})
	put("/api/v1/me/documents/"+w.spec.id+"/read", map[string]any{"version": 1})
	put("/api/v1/me/agents/"+intentSessionOne+"/state", map[string]any{"pinned": true})

	w.run = storeShortAnswer(t, builds, w.project, w.quoted, true)
	if w.answer = shortAnswer(t, p, w.run); !strings.Contains(w.answer, w.quoted) {
		t.Fatalf("the previous build streams the answer %q, which does not name its source %s", w.answer, w.quoted)
	}

	w.places = strings.NewReplacer(
		"/issues/{key}/artifacts/{slug}", "/issues/"+w.issue+"/artifacts/"+w.chain.slug,
		"/projects/{key}/artifacts/{slug}", "/projects/"+w.project+"/artifacts/"+w.handbook.slug,
		"/agents/{session_id}/artifacts/{slug}", "/agents/"+w.session+"/artifacts/"+w.brief.slug,
		"/issues/{key}/messages/{id}", "/issues/"+w.issue+"/messages/"+message,
		"/issues/{key}/handoffs/{phase}", "/issues/"+w.issue+"/handoffs/planning",
		"/me/documents/{id}", "/me/documents/"+w.spec.id,
		"/me/marks/{kind}/{id}", "/me/marks/issue/"+w.issue,
		"/issues/{key}", "/issues/"+w.issue,
		"/projects/{key}", "/projects/"+w.project,
		"/agents/{session_id}", "/agents/"+w.session,
		"/artifacts/{id}", "/artifacts/"+w.handbook.id,
		"/blocks/{block_id}", "/blocks/"+blockIDOf(t, p, w.handbook.id, "The handbook of the read-back, after the cut."),
		"/versions/{number}", "/versions/1",
		"/asks/{id}", "/asks/"+w.ask,
		"/comments/{id}", "/comments/"+corrected,
		"/messages/{id}", "/messages/"+message,
		"/broadcasts/{id}", "/broadcasts/"+broadcast,
		"/handoffs/{id}", "/handoffs/"+w.handoff,
		"/near-copy-checks/{id}", "/near-copy-checks/"+nearCopy,
		"/priorities/{id}", "/priorities/"+w.priority,
		"/people/{login}", "/people/"+dispatchTestLogin,
	)
	awaitNothingOwed(t, builds.database)

	var searched struct {
		SearchID string `json:"search_id"`
	}
	getJSON(t, p, "/api/v1/search?q="+readBackEarlierWord, &searched)
	w.searchRecord = awaitStoredID(t, builds, "the record of the search",
		`select id::text from search_records where id = $1::uuid and cardinality(result_ids) > 0`, searched.SearchID)
	w.later = databaseCutNow(t, builds.database)
	awaitDatabaseClockPast(t, builds.database, w.later.Time())
	p.call(t, http.MethodPatch, "/api/v1/comments/"+corrected, `{"body":"A comment corrected after the cut."}`, http.StatusOK)
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, w.later, 0)
	return w
}

// storeShortAnswer stores what a server stores of a short answer whose model was given the comment: the run, its source,
// the post whose words it used, and its frames. The asker is not the person of the other reads, whose lists would name
// the run.
func storeShortAnswer(t *testing.T, builds *twoBuilds, project, comment string, ended bool) string {
	t.Helper()
	ctx := testwait.Context(t)
	author := jsonBody(t, model.BrowserActor(readBackReviewer).Recorded())
	keepsSources := hasTable(t, builds.database, "going_request_sources")
	frames := []struct{ name, data string }{
		{"text", `{"text":"The thread says so."}`},
		{"item", jsonBody(t, map[string]string{"kind": "comment", "id": comment, "title": "A thread"})},
	}
	if ended {
		frames = append(frames, struct{ name, data string }{"end", `{}`})
	}
	var run string
	if err := pgx.BeginFunc(ctx, builds.database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
			values ($1::jsonb, $2, 'What does the thread say?', now() + interval '10 minutes') returning id::text`, author, project).Scan(&run); err != nil {
			return err
		}
		if keepsSources {
			if _, err := tx.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1::uuid, 'comment', $2)`, run, comment); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into going_request_posts (request_id, comment_id) values ($1::uuid, $2::uuid)`, run, comment); err != nil {
			return err
		}
		for index, frame := range frames {
			if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values ($1::uuid, $2, $3, $4::jsonb)`,
				run, index+1, frame.name, frame.data); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store a short answer: %v", err)
	}
	return run
}

func shortAnswerPath(run string) string { return "/api/v2/going-requests/" + run + "/stream" }

func shortAnswer(t *testing.T, p *dispatchProcess, run string) string {
	t.Helper()
	answer := p.send(t, http.MethodGet, shortAnswerPath(run), "", asUser(readBackReviewer))
	if answer.status != http.StatusOK {
		t.Fatalf("read the short answer %s: %s, want 200", run, answer)
	}
	return string(answer.body)
}

// firstFrame is the first frame of a short answer that may still be running, whose stream does not end.
func firstFrame(t *testing.T, p *dispatchProcess, run string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url(shortAnswerPath(run)), nil)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(request.Header, asUser(readBackReviewer))
	response, err := readBackClient.Do(request)
	if err != nil {
		t.Fatalf("read the short answer %s: %v", run, err)
	}
	defer func() { _ = response.Body.Close() }()
	var frame []string
	for lines := bufio.NewScanner(response.Body); lines.Scan() && lines.Text() != ""; {
		frame = append(frame, lines.Text())
	}
	return strings.Join(frame, "\n")
}

// queries are the queries that each route is read with. A route without an entry is read with none.
func (w *keylessWorld) queries() map[string][]url.Values {
	queries := map[string][]url.Values{}
	v1 := func(path string, asked ...url.Values) { queries["/api/v1"+path] = asked }
	v2 := func(path string, asked ...url.Values) { queries["/api/v2"+path] = asked }
	both := func(path string, asked ...url.Values) {
		v1(path, asked...)
		v2(path, asked...)
	}
	address := "dispatch://" + w.issue
	ofProject, ofOther := url.Values{"project": {w.project}}, url.Values{"project": {w.elsewhere}}
	word := url.Values{"q": {readBackEarlierWord}, "project": {w.project}}
	day := url.Values{"day": {w.later.Time().UTC().Format(time.DateOnly)}}
	window := url.Values{"from": {asof.CutAt(w.later.Time().Add(-24 * time.Hour)).String()}, "to": {w.later.String()}}
	sessions := url.Values{"id": {intentSessionOne, seedFollower, "a-session-nobody-saw"}}
	targets := url.Values{"ref": {address, address + "/ask/" + w.ask}}

	v1("/agents/known", sessions)
	v2("/known-sessions", sessions)
	v1("/artifacts/{id}/changes", url.Values{"from": {"1"}, "to": {"2"}})
	v2("/artifacts/{id}/changes", url.Values{"version_from": {"1"}, "version_to": {"2"}})
	v1("/asks/open", nil, ofProject, ofOther, url.Values{"author_session": {intentSessionOne}})
	v2("/asks", nil, ofProject, ofOther, url.Values{"project": {w.project}, "state": {"open"}})
	both("/block-links", url.Values{"from": {address + "/spec"}, "to": {address + "/spec"}})
	v2("/design-gate-changes", day)
	v2("/workflow-changes", day)
	v2("/events/pages", url.Values{"issue": {w.issue}})
	v1("/inbox", nil, ofProject)
	v2("/me/inbox", nil, url.Values{"shape": {"counts"}})
	v1("/issues", nil, ofProject, url.Values{"advances": {w.priority}})
	v2("/issues", nil, ofProject, url.Values{"ref": {w.issue}})
	v1("/issues/resolve", url.Values{"ref": {w.issue}})
	v1("/issues/{key}/asks", nil, url.Values{"thread": {"1"}})
	v1("/issues/{key}/handoffs/bodies", url.Values{"ids": {w.handoff}})
	both("/lenses", url.Values{"on": {address + "/spec"}})
	v1("/near-copy-checks", ofProject)
	v2("/nodes", url.Values{"person": {dispatchTestLogin}})
	v1("/priorities", nil, ofProject)
	both("/projects/{key}/legion/observations", window)
	v1("/projects/{key}/related", url.Values{"title": {"Keep the " + readBackEarlierWord}})
	v1("/projects/{key}/results", url.Values{"commit": {strings.Repeat("0123456789", 4)}})
	both("/reference-reads", url.Values{"read": {"/api/v1/issues/" + w.issue + "/references"}})
	both("/reference-targets", targets)
	both("/references", url.Values{"to": {address}})
	v1("/references/questions", url.Values{"kind": {"issue"}, "id": {w.issue}})
	v1("/related-checks", ofProject)
	v2("/related-check-stats", ofProject)
	v1("/search", word)
	v1("/search/results", word, url.Values{"q": {readBackEarlierWord}, "keywords_only": {"true"}, "kind": {"comment"}})
	v2("/search-results", word, url.Values{"q": {readBackEarlierWord}, "kind": {"ask"}})
	both("/search-records", url.Values{"to": {w.later.String()}})
	both("/words", url.Values{"reader": {dispatchTestLogin}})
	return queries
}

func (w *keylessWorld) everyRead(t *testing.T, routes []string) []versionRead {
	t.Helper()
	reads := w.reads(t)
	queries := w.queries()
	for _, route := range routes {
		if _, unread := unreadRoutes[versionedPath(route)]; unread {
			continue
		}
		target := w.places.Replace(route)
		if strings.Contains(target, "{") {
			t.Errorf("GET %s: the test has no value for a part of the path: give it a row of the world, or name it in unreadRoutes with why not", route)
			continue
		}
		asked := queries[route]
		if len(asked) == 0 {
			asked = []url.Values{nil}
		}
		for index, query := range asked {
			read := versionRead{subject: "the rows of every kind", route: "GET " + route, target: target}
			if len(query) > 0 {
				read.target += "?" + query.Encode()
			}
			reads = append(reads, read)
			if index == 0 && slices.Contains(pastRoutes, route) {
				read.subject += " at the cut"
				read.target = atTheCut(t, read.target, w.later)
				reads = append(reads, read)
			}
		}
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(reads, func(read versionRead) bool {
		repeated := seen[read.key()]
		seen[read.key()] = true
		return repeated
	})
}

func dropMembers(value any, names []string) {
	switch value := value.(type) {
	case map[string]any:
		for _, name := range names {
			delete(value, name)
		}
		for _, member := range value {
			dropMembers(member, names)
		}
	case []any:
		for _, member := range value {
			dropMembers(member, names)
		}
	}
}

func readWithoutClocks(t *testing.T, p *dispatchProcess) func(versionRead) versionAnswer {
	through := readThrough(t, p)
	return func(read versionRead) versionAnswer {
		t.Helper()
		answer := through(read)
		if !strings.HasPrefix(answer.header.Get("Content-Type"), "application/json") {
			return answer
		}
		decoded, err := decodeVersionJSON(answer.body)
		if err != nil {
			t.Fatalf("GET %s answers no JSON: %v: %s", read.target, err, abbreviatedBody(answer.body))
		}
		dropMembers(decoded, clockMembers)
		if answer.body, err = json.Marshal(decoded); err != nil {
			t.Fatal(err)
		}
		return answer
	}
}

func requireEveryRouteAnswered(t *testing.T, routes []string, reads []versionRead, manifest versionManifest) {
	t.Helper()
	answers := map[string][]string{}
	answered := map[string]bool{}
	for _, read := range reads {
		answer := manifest.answers[read.key()]
		answers[read.route] = append(answers[read.route], fmt.Sprintf("%s: %d %s", read.target, answer.status, abbreviatedBody(answer.body)))
		answered[read.route] = answered[read.route] || answer.status/100 == 2
	}
	for _, route := range routes {
		if _, unread := unreadRoutes[versionedPath(route)]; !unread && !answered["GET "+route] {
			t.Errorf("GET %s answers no read with success, so the comparison would hold little of it:\n\t%s", route, strings.Join(answers["GET "+route], "\n\t"))
		}
	}
}

func requireRowsWithoutKeys(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if paused := queryRows(t, builds, "read whether the key fill is paused", `select paused::text from key_fill_control`); !slices.Equal(paused, []string{"true"}) {
		t.Fatalf("after the migration of a stored database key_fill_control holds %v, want the fill paused", paused)
	}
	for _, filled := range []struct{ table, column string }{
		{"artifact_versions", "project_key"}, {"artifacts", "subject_project"}, {"ask_followers", "project_key"}, {"asks", "project_key"},
		{"broadcasts", "project_key"}, {"comments", "project_key"}, {"events", "subject_project"}, {"going_events", "project_key"},
		{"going_request_posts", "project_key"}, {"going_requests", "project_key"}, {"handoffs", "project_key"}, {"messages", "project_key"},
		{"search_records", "maker_key"}, {"user_issue_state", "project_key"},
	} {
		if rows := queryRows(t, builds, "count the rows without keys", `select count(*)::text from `+filled.table+` where `+filled.column+` is null`); rows[0] == "0" {
			t.Errorf("%s holds no row without %s, so the reads below would not meet one", filled.table, filled.column)
		}
	}
}

func finishKeyFill(t *testing.T, builds *twoBuilds) {
	t.Helper()
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `update key_fill_control set paused = false`); err != nil {
		t.Fatalf("start the key fill: %v", err)
	}
	if err := builds.database.FillKeys(testwait.Context(t), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("fill the keys: %v", err)
	}
}

// On the day of a release the database holds the rows that the release before wrote, without the keys that row security
// reads, and the key fill waits for an operator. While nothing is private, each read then answers as the previous build
// answers it at its own schema, and it answers the same once the fill has ended.
//
// A short answer is held in three states: one that the previous build stored, one that is stored now of an old comment,
// from which it takes its empty keys, and one of that comment that still runs, whose withdrawal would be stored for good.
func TestEachReadAnswersAsThePreviousBuildWhileTheKeyFillIsPausedAndOnceItHasEnded(t *testing.T) {
	t.Parallel()
	if _, commit := twoBuildCurrentSource(t); openPreviousBuild(t).commit == commit {
		t.Skipf("%s holds this source's own build, whose rows have keys from their first write", previousBuildVariable)
	}
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 2)
	env := startIntentListener(t).env()
	env[blockIndexWakeSetting] = "1"
	previous := builds.startPrevious(t, env)
	routes := readsOfBothBuilds(t, previous)
	world := writeRowsOfEveryKind(t, builds, writePreviousWorld(t, builds))
	reads := world.everyRead(t, routes)
	manifest := recordManifest(t, readWithoutClocks(t, previous), reads)
	requireEveryRouteAnswered(t, routes, reads, manifest)
	openAsks := versionRead{target: "/api/v1/asks/open?" + url.Values{"project": {world.project}}.Encode()}
	if answer := manifest.answers[openAsks.key()]; !strings.Contains(string(answer.body), world.ask) {
		t.Fatalf("the previous build does not list the project's open question: %d %s", answer.status, abbreviatedBody(answer.body))
	}
	stopProcess(t, previous)

	builds.migrateLane(t, builds.executable)
	current := builds.startCurrent(t, env)
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, world.later, store.TextVersionsRules)
	requireRowsWithoutKeys(t, builds)
	paused := readEvery(reads, readWithoutClocks(t, current))
	lines, additions := manifest.differences(manifest.withCompatibleResultsAbsentMarker(builds.build.commit, paused), acrossBuilds)
	if len(lines) > 0 {
		t.Errorf("while the key fill is paused %d of %d reads differ from the %s:\n%s", len(lines), len(reads), builds.previousName(), strings.Join(lines, "\n"))
	}
	for _, addition := range additions {
		t.Logf("%s: the previous build does not send this member, and the comparison does not compare it", addition)
	}

	if answer := shortAnswer(t, current, world.run); answer != world.answer {
		t.Errorf("a short answer from before the release reads %q, want %q", answer, world.answer)
	}
	stored, running := storeShortAnswer(t, builds, world.project, world.quoted, true), storeShortAnswer(t, builds, world.project, world.quoted, false)
	if keyed := queryRows(t, builds, "read which new answers have keys", `select request_id::text from going_events
		where request_id = any($1::uuid[]) and name = 'item' and target_project_keys is not null`, []string{stored, running}); len(keyed) != 0 {
		t.Errorf("the new answers %v took keys from an old comment that has none, so the reads below meet no answer without keys", keyed)
	}
	if answer := shortAnswer(t, current, stored); answer != world.answer {
		t.Errorf("a new short answer from an old comment reads %q, want %q", answer, world.answer)
	}
	opening, _, _ := strings.Cut(world.answer, "\n\n")
	if frame := firstFrame(t, current, running); frame != opening {
		t.Errorf("a running short answer from an old comment opens with %q, want %q", frame, opening)
	}
	if ended := queryRows(t, builds, "read the ending of the running answer", `select data::text from going_events where request_id = $1::uuid and name = 'error'`, running); len(ended) != 0 {
		t.Errorf("a read of the running short answer stored the ending %v, want none", ended)
	}

	hit := queryRows(t, builds, "read the first result of the old search", `select jsonb_build_object('kind', result_kinds[1], 'id', result_ids[1], 'rank', page_offset + 1)::text
		from search_records where id = $1::uuid`, world.searchRecord)
	if answer := current.send(t, http.MethodPost, "/api/v2/search-records/"+world.searchRecord+"/opened-hits", hit[0],
		asKeyed(dispatchTestLogin, "a-hit-of-an-old-search")); answer.status != http.StatusCreated {
		t.Errorf("a hit opened on a search from before the release: %s, want 201", answer)
	}
	stopProcess(t, current)
	if _, err := builds.database.Pool.Exec(testwait.Context(t), `delete from search_opened_hits`); err != nil {
		t.Fatalf("take back the opened hit, which the search record's answer lists: %v", err)
	}

	finishKeyFill(t, builds)
	current = builds.startCurrent(t, env)
	testwait.Until(t, "every key fill to have ended", func() (string, bool) {
		done, err := builds.database.KeyFillsDone(testwait.Context(t))
		return fmt.Sprintf("done=%t, error=%v", done, err), err == nil && done
	})
	awaitNothingOwed(t, builds.database)
	finished := readEvery(reads, readWithoutClocks(t, current))
	if lines, _ := paused.differences(finished, oneBuild); len(lines) > 0 {
		t.Errorf("%d of %d reads answer otherwise once the key fill has ended:\n%s", len(lines), len(reads), strings.Join(lines, "\n"))
	}

	t.Run("control: one byte of the open questions, changed in the manifest, fails the comparison", func(t *testing.T) {
		index := slices.IndexFunc(reads, func(read versionRead) bool { return read.key() == openAsks.key() })
		if index < 0 {
			t.Fatalf("no read asks for the project's open questions at %s", openAsks.target)
		}
		read := reads[index]
		if line, _ := manifest.withOneByteChanged(t, read).difference(read, paused, acrossBuilds); !strings.Contains(line, read.target) {
			t.Errorf("the changed manifest fails with %q, want a line naming %s", line, read.target)
		}
	})
}
