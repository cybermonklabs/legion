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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	noStoredRow      = "it answers from the build, its settings or the process, and from no stored row"
	outsideTheServer = "it asks GitHub, the secrets broker, the listener's interests, the session stream, a Legion daemon, a metrics store or a bucket, and this test runs none"
	aModelsRun       = "its rows come from a run of a text model, and this test runs none"
	aServiceAlone    = "a service account alone may read it, and this test signs in as a person"
	aBrowserAlone    = "a person's verified browser sign-in alone may read it, and this test has none"
	anAdministrators = "an administrator alone may read it, and this test's person is none"
	ofTheProcesses   = "it lists the processes that serve the database, which this test starts and stops"
	readByTheAsker   = "the test of the short answers reads it, as the person who asked"
	readWithGitHub   = "the test of the reads that ask GitHub reads it, beside a stand-in"
	readByAService   = "the test of a service account's reads reads it"
	readByTheWorker  = "the test of a run's report reads it, as the worker who sent the report"
)

var unreadRoutes = func() map[string]string {
	reasons := map[string]string{}
	for reason, paths := range map[string][]string{
		noStoredRow: {
			"", "/openapi", "/limits", "/limit-set", "/schema/blocks", "/block-schema", "/lens-kinds", "/source-maps/{file}",
			"/credentials/capabilities", "/going/capability", "/going/catalogue", "/going-actions", "/me/push",
			"/request-keys/{key}/received", "/settings/credential-broker", "/settings/text-model",
		},
		outsideTheServer: {
			"/agents/pods", "/agents/{session_id}/stream/history",
			"/credential-grants", "/credential-requests", "/machine-logins", "/me/signins", "/signins",
			"/artifacts/{id}/subscribers", "/issues/{key}/subscribers", "/projects/{key}/legion/board",
		},
		readWithGitHub: {
			"/ci-verification", "/github/app-installation/{owner}/{repo}", "/repositories/{owner}/{repo}/app-installation",
			"/repositories/{owner}/{repo}/forward-merge", "/repositories/{owner}/{repo}/snippet",
			"/merge-bot/shadow", "/merge-window/repos/{owner}/{name}/tail",
		},
		readByTheWorker: {
			"/issues/{key}/runs/{run}/report", "/issues/{key}/runs/{run}/reports/{receipt}",
		},
		readByAService: {
			"/access/projects/{key}/repositories", "/covered-repositories",
		},
		aModelsRun: {
			"/asks/{id}/rewrites/stream", "/definitions/{id}", "/definitions/{id}/stream",
			"/going-runs/{id}", "/going-runs/{id}/events", "/going-runs/{id}/plan",
		},
		aServiceAlone: {
			"/access/person", "/projects/{key}/exclusion-roster",
			"/projects/{key}/membership", "/projects/{key}/privacy-state",
		},
		aBrowserAlone: {
			"/me/github-account",
		},
		anAdministrators: {
			"/members",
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

var pastRoutes = []string{
	"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/asks", "/api/v1/artifacts/{id}/comments", "/api/v1/artifacts/{id}/events",
	"/api/v1/artifacts/{id}/text", "/api/v1/asks/open", "/api/v1/asks/{id}", "/api/v1/comments/{id}", "/api/v1/comments/{id}/history",
	"/api/v1/events/log", "/api/v1/inbox", "/api/v1/issues", "/api/v1/issues/{key}", "/api/v1/issues/{key}/artifacts",
	"/api/v1/issues/{key}/asks", "/api/v1/issues/{key}/comments", "/api/v1/issues/{key}/events", "/api/v1/issues/{key}/messages",
	"/api/v1/issues/{key}/messages/{id}", "/api/v1/issues/{key}/results", "/api/v1/messages/{id}", "/api/v1/messages/{id}/history",
	"/api/v1/projects/{key}/artifacts", "/api/v1/search/results", "/api/v2/me/inbox",
}

// clockMembers are the members that each read takes from its own clock.
var clockMembers = []string{"as_of", "read_at", "computed_at", "age_seconds", "oldest_lacking_seconds"}

// clockWords are the words in which the merge bot's report tells the moment of the read, while its day lasts.
var clockWords = regexp.MustCompile(`was read at \S+: its runs are read through [^\s"]+`)

// readCaller is who sends the reads. The routes that answers holds have to give this caller rows, and the others may refuse it.
type readCaller struct {
	header  readHeader
	answers func(path string) bool
}

func signedInPerson() readCaller {
	return readCaller{sameHeader(asUser(dispatchTestLogin)), func(string) bool { return true }}
}

func sessionWithTheSharedToken() readCaller {
	return readCaller{sameHeader(agentBearer()), func(path string) bool {
		return slices.Contains([]string{
			"/artifacts/{id}/text", "/asks/{id}", "/comments/{id}", "/issues/{key}", "/issues/{key}/references", "/issues/{key}/steps", "/priorities", "/references",
		}, path)
	}}
}

type mountedRoute struct {
	Method string `json:"method"`
	Path   string `json:"path"`
}

func versionedPath(route string) string {
	return strings.TrimPrefix(strings.TrimPrefix(route, "/api/v1"), "/api/v2")
}

func indexedRoutes(t *testing.T, index []byte) []mountedRoute {
	t.Helper()
	var listed struct {
		Routes []mountedRoute `json:"routes"`
		Items  []mountedRoute `json:"items"`
	}
	if err := json.Unmarshal(index, &listed); err != nil {
		t.Fatalf("decode a route index: %v: %s", err, abbreviatedBody(index))
	}
	return slices.DeleteFunc(append(listed.Routes, listed.Items...), func(route mountedRoute) bool {
		return strings.Contains(route.Path, "/_test/")
	})
}

func servedRoutes(t *testing.T, p *dispatchProcess) map[mountedRoute]bool {
	t.Helper()
	served := map[mountedRoute]bool{}
	for _, route := range indexedRoutes(t, getJSON(t, p, "/api/v1", nil)) {
		served[route] = true
	}
	for offset := 0; ; {
		var page struct {
			Items []json.RawMessage `json:"items"`
		}
		answer := getJSON(t, p, "/api/v2?offset="+strconv.Itoa(offset), &page)
		if len(page.Items) == 0 {
			return served
		}
		for _, route := range indexedRoutes(t, answer) {
			served[route] = true
		}
		offset += len(page.Items)
	}
}

func readsOfBothBuilds(t *testing.T, previous *dispatchProcess) []string {
	t.Helper()
	served := servedRoutes(t, previous)
	var both []string
	for version := 1; version <= 2; version++ {
		var index bytes.Buffer
		if err := api.WriteRouteIndex(&index, version); err != nil {
			t.Fatal(err)
		}
		for _, route := range indexedRoutes(t, index.Bytes()) {
			switch {
			case route.Method != http.MethodGet:
			case served[route]:
				both = append(both, route.Path)
			default:
				t.Logf("the previous build does not serve GET %s, so the comparison leaves it out", route.Path)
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

func awaitSearch(t *testing.T, builds *twoBuilds, p *dispatchProcess, project string) string {
	t.Helper()
	var searched struct {
		SearchID string `json:"search_id"`
	}
	getJSON(t, p, "/api/v1/search?"+url.Values{"q": {readBackEarlierWord}, "project": {project}}.Encode(), &searched)
	return awaitStoredID(t, builds, "the record of the search, with its results",
		`select id::text from search_records where id = $1::uuid and cardinality(result_ids) > 0`, searched.SearchID)
}

type keylessWorld struct {
	project, elsewhere, priority string
	issue, spec, questions       string
	handoff, ask                 string
	later, searched              asof.Cut
	places                       *strings.Replacer
}

func writeRowsOfEveryKind(t *testing.T, builds *twoBuilds) *keylessWorld {
	t.Helper()
	p := builds.previous()
	w := &keylessWorld{project: uniqueProjectKey(t, "KEY"), elsewhere: uniqueProjectKey(t, "ELS"), priority: "keyless-reads"}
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

	const passage = "The handbook, written twice."
	p.createProject(t, w.project, "Rows that the previous build wrote")
	w.issue, w.spec = createDocument(t, p, w.project, "Each row reads back the same",
		"# Rows\n\nThe "+readBackEarlierWord+" stands.\n\n:::requirement{#r1}\nEach row reads back the same.\n:::\n\n- [ ] A task of the spec\n")
	issue, project, agent := "/api/v1/issues/"+w.issue, "/api/v1/projects/"+w.project, "/api/v1/agents/"+readBackSession
	uploadText(t, p, issue+"/artifacts", "notes.md", "# Notes\n\nA note on the issue.\n", nil)
	handbook, _ := uploadText(t, p, project+"/artifacts", "handbook.md", "# Handbook\n\nThe handbook, written once.\n", nil)
	uploadText(t, p, project+"/artifacts", "handbook.md", "# Handbook\n\n"+passage+"\n\nIt follows dispatch://"+w.issue+".\n", p.uploadBase(t, project+"/artifacts", "handbook.md"))
	w.questions, _ = uploadText(t, p, issue+"/artifacts", "questions.md",
		"# Questions\n\n:::ask{#read-back urgency=\"med\" multiple=\"false\"}\nDoes each row read back?\n\n- Yes: It does.\n- No: One is lost.\n:::\n", nil)
	approveVersion(t, p, dispatchTestLogin, handbook, 2)
	uploadFile(t, p, agent+"/artifacts", "brief.txt", "text/plain", []byte("A brief for the session."))
	document := "/api/v1/artifacts/" + handbook

	quoted := post(issue+"/comments", map[string]any{"body": "A thread about the " + readBackEarlierWord + ".\n\nIts second block."})
	post(issue+"/comments", map[string]any{"body": "An answer to the second block.", "reply_to": quoted, "reply_to_block": "b2"})
	corrected := post(issue+"/comments", map[string]any{"body": "A comment before its correction."})
	p.call(t, http.MethodPatch, "/api/v1/comments/"+corrected, `{"body":"A comment after its correction."}`, http.StatusOK)
	seedAgentCall(t, p, http.MethodPut, "/api/v1/comments/"+corrected+"/followers/"+seedFollower, map[string]any{"actor": seedSession(seedFollower)}, http.StatusNoContent)
	deleted := asSession(intentSessionOne, issue+"/comments", map[string]any{"body": "A comment that its writer deletes."})
	seedAgentCall(t, p, http.MethodDelete, "/api/v1/comments/"+deleted, map[string]any{"actor": seedSession(intentSessionOne)}, http.StatusOK)
	post(issue+"/comments", map[string]any{"body": "A comment that names a session.", "mentions": []map[string]string{{"target": "session:" + intentSessionOne}}})
	post(document+"/comments", map[string]any{"body": "A comment on the project's own document, which names dispatch://" + w.issue + "."})

	message := asSession(intentSessionOne, issue+"/messages", map[string]any{"body": "A message before its correction."})
	seedAgentCall(t, p, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"actor": seedSession(intentSessionOne), "body": "A message of a session."}, http.StatusOK)
	post(issue+"/messages", map[string]any{"body": "A message to a session.", "delivery": "aside", "target": "session:" + intentSessionTwo})
	post(agent+"/messages", map[string]any{"body": "A direct message.", "delivery": "aside"})
	p.call(t, http.MethodPost, "/api/v1/broadcasts", jsonBody(t, map[string]any{
		"body": "A broadcast.", "delivery": "aside", "session_ids": []string{intentSessionOne, intentSessionTwo},
	}), http.StatusCreated)
	broadcast := awaitStoredID(t, builds, "the broadcast's row", `select id::text from broadcasts order by created_at desc limit 1`)

	choices := []map[string]string{{"label": "Yes"}, {"label": "No"}}
	w.ask = asSession(intentSessionOne, issue+"/asks", map[string]any{"question": "Which " + readBackEarlierWord + " stays lit?", "options": choices})
	seedAgentCall(t, p, http.MethodPut, "/api/v1/asks/"+w.ask+"/followers/"+seedFollower, map[string]any{"actor": seedSession(seedFollower)}, http.StatusNoContent)
	answered := asSession(intentSessionOne, issue+"/asks", map[string]any{"question": "Is this one answered?", "options": choices})
	p.call(t, http.MethodPost, "/api/v1/asks/"+answered+"/answer", `{"selected":["Yes"],"expected_edited_at":null}`, http.StatusOK)
	post(document+"/asks", map[string]any{"question": "Does the project's own document hold a question?", "options": choices})
	w.handoff = asSession(intentSessionOne, issue+"/handoffs/planning", map[string]any{"body": `{"plan":"Read every row back."}`})

	p.createProject(t, w.elsewhere, "Another project of the read-back")
	elsewhere, _ := createDocument(t, p, w.elsewhere, "An issue of the other project", "# Elsewhere\n\nIts own passage.\n")
	asSession(intentSessionTwo, "/api/v1/issues/"+elsewhere+"/asks", map[string]any{"question": "Does the other project ask as well?", "options": choices})
	var child struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodPost, "/api/v1/issues", jsonBody(t, map[string]any{
		"project": w.project, "title": "A child whose create was checked for a near copy", "spec": "# Child\n\nWords that no other issue holds.\n", "parent": w.issue,
	}), http.StatusCreated), &child); err != nil {
		t.Fatal(err)
	}
	nearCopy := awaitStoredID(t, builds, "the near-copy check of a create", `select id::text from near_copy_checks where project_key = $1 order by created_at, id limit 1`, w.project)
	post("/api/v1/priorities", map[string]any{"id": w.priority, "title": "Read every row back"})
	p.call(t, http.MethodPatch, issue, jsonBody(t, map[string]any{
		"advances": []string{w.priority}, "blocked_by": []string{elsewhere}, "labels": []string{"keyless", "legion"},
		"external_links": []map[string]string{{"url": "https://example.com/the-design"}},
	}), http.StatusOK)

	put("/api/v1/me/issues/"+w.issue+"/state", map[string]any{"pinned": true})
	put("/api/v1/me/documents/"+w.spec+"/read", map[string]any{"version": 1})
	put("/api/v1/me/agents/"+intentSessionOne+"/state", map[string]any{"pinned": true})

	w.writeRelationshipRows(t, builds, child.Key, quoted)

	w.places = strings.NewReplacer(
		"/issues/{key}/artifacts/{slug}", "/issues/"+w.issue+"/artifacts/"+model.ArtifactSlug("notes.md"),
		"/projects/{key}/artifacts/{slug}", "/projects/"+w.project+"/artifacts/"+model.ArtifactSlug("handbook.md"),
		"/agents/{session_id}/artifacts/{slug}", "/agents/"+readBackSession+"/artifacts/"+model.ArtifactSlug("brief.txt"),
		"/artifacts/{id}/spec-form", "/artifacts/"+w.spec+"/spec-form",
		"/issues/{key}/messages/{id}", "/issues/"+w.issue+"/messages/"+message,
		"/issues/{key}/handoffs/{phase}", "/issues/"+w.issue+"/handoffs/planning",
		"/me/documents/{id}", "/me/documents/"+w.spec,
		"/me/marks/{kind}/{id}", "/me/marks/issue/"+w.issue,
		"/issues/{key}", "/issues/"+w.issue,
		"/projects/{key}", "/projects/"+w.project,
		"/agents/{session_id}", "/agents/"+readBackSession,
		"/artifacts/{id}", "/artifacts/"+handbook,
		"/blocks/{block_id}", "/blocks/"+blockIDOf(t, p, handbook, passage),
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

	w.later = databaseCutNow(t, builds.database)
	// The keyword fill stores the time of its last pass less one second, and it makes no pass without a new event.
	awaitDatabaseClockPast(t, builds.database, w.later.Time().Add(time.Second))
	p.call(t, http.MethodPatch, "/api/v1/comments/"+corrected, `{"body":"A comment corrected after the cut."}`, http.StatusOK)
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, w.later, 0)
	awaitSearch(t, builds, p, w.project)
	w.searched = databaseCutNow(t, builds.database)
	awaitDatabaseClockPast(t, builds.database, w.searched.Time())
	return w
}

// keylessColumns are the keys that the world's rows wait for, each as its table and its column.
func keylessColumns() []string {
	var keys []string
	for column, tables := range map[string]string{
		"project_key": `artifact_versions ask_followers asks broadcasts comments handoffs messages user_issue_state
			ask_block_refs comment_block_refs graph_tuples issue_resolved priority_nodes priority_tuples refs workflow_nodes
			workflow_run_launches workflow_run_reports workflow_tuples`,
		"subject_project": `artifacts events graph_nodes`,
		"maker_key":       `search_records`,
		"target_project_keys": `branch_commits ci_check_map_heads ci_check_maps commit_holds commit_pull_reads delivery_pull_requests
			delivery_run_jobs delivery_run_warnings delivery_runs deploys merge_bot_merges merge_bot_outcomes merge_bot_pull_request_claims
			merge_bot_run_causes merge_bot_staging_cancels merge_bot_staging_left merge_bot_staging_pushes merge_bot_stagings merge_bot_tells
			merge_bot_tree_checks merge_window_events merge_window_label_writes merge_window_stack_lending pull_request_former_heads
			pull_request_heads pull_request_link_reads`,
	} {
		for _, table := range strings.Fields(tables) {
			keys = append(keys, table+"."+column)
		}
	}
	slices.Sort(keys)
	return keys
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
	// A build before the issues' passages shows the title of an issue whose documents match, and ranks it elsewhere, so
	// one word stands in the title alone and the other is asked of the documents.
	titled := url.Values{"q": {"back"}, "project": {w.project}}
	inDocuments := url.Values{"q": {readBackEarlierWord}, "project": {w.project}, "kind": {"document"}}
	day := url.Values{"day": {w.later.Time().UTC().Format(time.DateOnly)}}
	dayBefore := asof.CutAt(w.later.Time().Add(-24 * time.Hour)).String()
	window := url.Values{"from": {dayBefore}, "to": {w.later.String()}}
	sessions := url.Values{"id": {intentSessionOne, seedFollower, "a-session-nobody-saw"}}
	targets := url.Values{"ref": {address, address + "/ask/" + w.ask}}
	ofRepository := url.Values{"repo": {rolloutRepo}}
	repositoryDay := url.Values{"repo": {rolloutRepo}, "day": day["day"]}

	both("/agents/states", url.Values{"id": {intentSessionOne}})
	v1("/agents/known", sessions)
	v2("/known-sessions", sessions)
	v1("/agents/{session_id}/answers", url.Values{"since": {dayBefore}})
	v2("/agents/{session_id}/answers", url.Values{"from": {dayBefore}})
	v1("/artifacts/{id}/changes", url.Values{"from": {"1"}, "to": {"2"}})
	v2("/artifacts/{id}/changes", url.Values{"version_from": {"1"}, "version_to": {"2"}})
	v2("/artifacts/{id}/references", nil, url.Values{"direction": {"out"}})
	v2("/issues/{key}/references", nil, url.Values{"relation": {"links"}}, url.Values{"relation": {"linked_from"}})
	v1("/artifacts/{id}/spec-form", url.Values{"version": {"1"}})
	v1("/asks/open", nil, ofProject, ofOther, url.Values{"author_session": {intentSessionOne}})
	v2("/asks", nil, ofProject, ofOther, url.Values{"project": {w.project}, "state": {"open"}}, url.Values{"source": {"artifact:" + w.spec}})
	both("/block-links", url.Values{"from": {address + "/artifact/" + model.ArtifactSlug("reasons.md")}, "to": {address + "/spec"}})
	both("/deploys", ofRepository)
	for _, path := range []string{"/merge-bot/groups", "/merge-bot/journal", "/merge-bot/staging", "/merge-bot/tree-checks", "/merge-window/decisions", "/merge-window/labels"} {
		v2(path, repositoryDay)
	}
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
	v1("/projects/{key}/results", url.Values{"commit": {strings.Repeat("c", 40)}})
	both("/reference-reads", url.Values{"read": {"/api/v1/issues/" + w.issue + "/references"}})
	both("/reference-targets", targets)
	both("/references", url.Values{"to": {address}})
	v1("/references/questions", url.Values{"kind": {"artifact"}, "id": {w.questions}})
	v1("/related-checks", ofProject)
	v2("/related-check-stats", ofProject)
	v1("/search", titled, inDocuments)
	v1("/search/results", titled, inDocuments, url.Values{"q": {readBackEarlierWord}, "keywords_only": {"true"}, "kind": {"comment"}})
	v2("/search-results", titled, inDocuments, url.Values{"q": {readBackEarlierWord}, "kind": {"ask"}})
	both("/search-records", url.Values{"from": {w.later.String()}, "to": {w.searched.String()}})
	both("/words", url.Values{"reader": {dispatchTestLogin}})
	return queries
}

func (w *keylessWorld) everyRead(t *testing.T, routes []string) []versionRead {
	t.Helper()
	var reads []versionRead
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
	return reads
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

func readWithoutClocks(t *testing.T, p *dispatchProcess, caller readHeader) func(versionRead) versionAnswer {
	through := readAs(t, p, caller)
	return func(read versionRead) versionAnswer {
		t.Helper()
		answer := through(read)
		answer.header.Del(contracts.DispatchAsOfHeader)
		// Its size decides whether an answer is compressed, and a member that only one build sends adds to the size.
		answer.header.Del("Content-Encoding")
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
		answer.body = clockWords.ReplaceAll(answer.body, nil)
		return answer
	}
}

// holdsRows says whether an answer shows a row. A list or a report shows one in some list of its top level, and an item is
// one by itself, also where it stands beside its lists in a member of its own. An answer without a list shows one where it
// says something that the request did not send.
func holdsRows(answer versionAnswer, target string) bool {
	if !strings.HasPrefix(answer.header.Get("Content-Type"), "application/json") {
		return len(answer.body) > 0
	}
	decoded, err := decodeVersionJSON(answer.body)
	if err != nil {
		return false
	}
	if members, object := decoded.(map[string]any); object {
		for _, name := range []string{"id", "key", "name"} {
			if named, _ := members[name].(string); named != "" {
				return true
			}
		}
		path, _, _ := strings.Cut(target, "?")
		asked := path[strings.LastIndex(path, "/")+1:]
		lists := 0
		for _, member := range members {
			switch member := member.(type) {
			case []any:
				if len(member) > 0 {
					return true
				}
				lists++
			case map[string]any:
				if id, _ := member["id"].(string); id != "" && id == asked {
					return true
				}
			}
		}
		if lists > 0 {
			return false
		}
	}
	sent, err := url.QueryUnescape(target)
	if err != nil {
		return false
	}
	return saysMoreThan(sent, decoded)
}

func saysMoreThan(sent string, value any) bool {
	switch value := value.(type) {
	case nil:
		return false
	case string:
		return !strings.Contains(sent, value)
	case bool:
		return value
	case []any:
		return len(value) > 0
	case map[string]any:
		for _, member := range value {
			if saysMoreThan(sent, member) {
				return true
			}
		}
		return false
	default:
		return fmt.Sprint(value) != "0"
	}
}

func requireEveryRouteAnswered(t *testing.T, caller readCaller, routes []string, reads []versionRead, manifest versionManifest) {
	t.Helper()
	answers := map[string][]string{}
	answered := map[string]bool{}
	for _, read := range reads {
		answer := manifest.answers[read.key()]
		answers[read.route] = append(answers[read.route], fmt.Sprintf("%s: %d %s", read.target, answer.status, abbreviatedBody(answer.body)))
		answered[read.route] = answered[read.route] || answer.status/100 == 2 && holdsRows(answer, read.target)
	}
	for _, route := range routes {
		path := versionedPath(route)
		if _, unread := unreadRoutes[path]; !unread && caller.answers(path) && !answered["GET "+route] {
			t.Errorf("GET %s answers no read with a row, so the comparison would hold little of it:\n\t%s", route, strings.Join(answers["GET "+route], "\n\t"))
		}
	}
}

func skipBesideThisSourcesOwnBuild(t *testing.T) {
	t.Helper()
	if _, commit := twoBuildCurrentSource(t); openPreviousBuild(t).commit == commit {
		t.Skipf("%s holds this source's own build, whose rows have keys from their first write", previousBuildVariable)
	}
}

// keysToCome gives the keys, each written as table.column, that the previous build's schema does not have yet. That build
// gives the others to each row it writes.
func keysToCome(t *testing.T, builds *twoBuilds, keys ...string) []string {
	t.Helper()
	held := queryRows(t, builds, "read the previous schema's keys", `select table_name || '.' || column_name from information_schema.columns
		where table_schema = 'public' and table_name || '.' || column_name = any($1::text[])`, keys)
	return slices.DeleteFunc(keys, func(key string) bool { return slices.Contains(held, key) })
}

// migrateWithoutFill runs the migrations and leaves the key fill paused, as an operator finds it who has not started it.
func migrateWithoutFill(t *testing.T, builds *twoBuilds) {
	t.Helper()
	paused := hasTable(t, builds.database, "key_fill_control")
	builds.migrateLane(t, builds.executable)
	if paused {
		migrateSQL(t, builds.database, `update key_fill_control set paused = true`)
	} else if read := queryRows(t, builds, "read whether the key fill is paused", `select paused::text from key_fill_control`); !slices.Equal(read, []string{"true"}) {
		t.Fatalf("after the migration of a stored database key_fill_control holds %v, want the fill paused", read)
	}
}

func requireRowsWithoutKeys(t *testing.T, builds *twoBuilds, keys []string) {
	t.Helper()
	if len(keys) == 0 {
		t.Logf("the %s has every key already, so no read below meets a row without one", builds.previousName())
	}
	for _, key := range keys {
		table, column, _ := strings.Cut(key, ".")
		if rows := queryRows(t, builds, "count the rows without keys", `select count(*)::text from `+table+` where `+column+` is null`); rows[0] == "0" {
			t.Errorf("%s holds no row without %s, so the reads below would not meet one", table, column)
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

// requirePreviousBuildKeepsItsAnswers compares what the previous build answers on this release's schema with what it answered
// on its own. Its servers go on after the migrations have run, until the new ones have taken their place.
func requirePreviousBuildKeepsItsAnswers(t *testing.T, builds *twoBuilds, manifest, reading versionManifest) {
	t.Helper()
	if lines, _ := manifest.differences(reading, oneBuild); len(lines) > 0 {
		t.Errorf("on this release's schema the %s answers %d of its %d reads otherwise than on its own:\n%s",
			builds.previousName(), len(lines), len(manifest.reads), strings.Join(lines, "\n"))
	}
}

// requireEachReadAnswersAsThePreviousBuild has the previous build write rows of every kind and answer each read, at its
// own schema. Then it migrates the database, fills the keys if filled says so, and compares the answers of both builds
// there. The caller sends the reads of both.
// The previous build's versions of a document have a test of their own.
func requireEachReadAnswersAsThePreviousBuild(t *testing.T, caller readCaller, filled bool) {
	t.Helper()
	skipBesideThisSourcesOwnBuild(t)
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 1)
	env := startIntentListener(t).env()
	env[blockIndexWakeSetting] = "1"
	previous := builds.startPrevious(t, env)
	routes := readsOfBothBuilds(t, previous)
	world := writeRowsOfEveryKind(t, builds)
	reads := world.everyRead(t, routes)
	manifest := recordManifest(t, readWithoutClocks(t, previous, caller.header), reads)
	requireEveryRouteAnswered(t, caller, routes, reads, manifest)
	openAsks := versionRead{target: "/api/v1/asks/open?" + url.Values{"project": {world.project}}.Encode()}
	if answer := manifest.answers[openAsks.key()]; !strings.Contains(string(answer.body), world.ask) {
		t.Fatalf("the previous build does not list the project's open question: %d %s", answer.status, abbreviatedBody(answer.body))
	}

	keys := keysToCome(t, builds, keylessColumns()...)
	migrateWithoutFill(t, builds)
	if filled {
		finishKeyFill(t, builds)
	}
	requirePreviousBuildKeepsItsAnswers(t, builds, manifest, readEvery(reads, readWithoutClocks(t, previous, caller.header)))
	stop(t, previous)
	if filled {
		storetest.TurnRowSecurityOn(t, builds.database)
	}
	current := builds.startCurrent(t, env)
	if filled {
		testwait.Until(t, "every key fill to have ended", func() (string, bool) {
			done, err := builds.database.KeyFillsDone(testwait.Context(t))
			return fmt.Sprintf("done=%t, error=%v", done, err), err == nil && done
		})
	}
	awaitNothingOwed(t, builds.database)
	awaitKeywordFillPast(t, builds.database, world.later, store.TextVersionsRules)
	if !filled {
		requireRowsWithoutKeys(t, builds, keys)
	}
	reading := manifest.withCompatibleResultsAbsentMarker(builds.build.commit, readEvery(reads, readWithoutClocks(t, current, caller.header)))
	lines, additions := manifest.differences(reading, acrossBuilds)
	if len(lines) > 0 {
		t.Errorf("%d of %d reads differ from the %s:\n%s", len(lines), len(reads), builds.previousName(), strings.Join(lines, "\n"))
	}
	for _, addition := range additions {
		t.Logf("%s: the previous build does not send this member, and the comparison does not compare it", addition)
	}

	t.Run("control: one byte of the open questions, changed in the manifest, fails the comparison", func(t *testing.T) {
		index := slices.IndexFunc(reads, func(read versionRead) bool { return read.key() == openAsks.key() })
		if index < 0 {
			t.Fatalf("no read asks for the project's open questions at %s", openAsks.target)
		}
		read := reads[index]
		if line, _ := manifest.withOneByteChanged(t, read).difference(read, reading, acrossBuilds); !strings.Contains(line, read.target) {
			t.Errorf("the changed manifest fails with %q, want a line naming %s", line, read.target)
		}
	})
}

// On the day of a release the database holds the rows that the release before wrote, without the keys that row security
// reads, the key fill waits for an operator and row security is off. Each read then answers as before.
func TestEachReadAnswersAsThePreviousBuildWhileTheKeyFillIsPaused(t *testing.T) {
	t.Parallel()
	requireEachReadAnswersAsThePreviousBuild(t, signedInPerson(), false)
}

// The database takes a session's rights from other settings than a person's, so a session sends the same reads.
func TestEachReadOfASessionAnswersAsThePreviousBuildWhileTheKeyFillIsPaused(t *testing.T) {
	t.Parallel()
	requireEachReadAnswersAsThePreviousBuild(t, sessionWithTheSharedToken(), false)
}

// Once the key fill has given the previous build's rows their keys, row security can be turned on. While nothing is
// private, each read that the policies judge still answers as that build did.
func TestEachReadAnswersAsThePreviousBuildOnceTheKeyFillHasEnded(t *testing.T) {
	t.Parallel()
	requireEachReadAnswersAsThePreviousBuild(t, signedInPerson(), true)
}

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

// A short answer is held in three states: one that the previous build stored, one that is stored now of an old comment,
// from which it takes its empty keys, and one of that comment that still runs, whose withdrawal would be stored for good.
// A search that the previous build stored still takes the hit that its person opens.
func TestAShortAnswerAndAnOpenedHitFromBeforeTheReleaseStandWhileTheKeyFillIsPaused(t *testing.T) {
	t.Parallel()
	skipBesideThisSourcesOwnBuild(t)
	builds := newTwoBuildsOnThePreviousSchema(t)
	dispatchSlots.reserve(t, 1)
	env := map[string]string{blockIndexWakeSetting: "1"}
	previous := builds.startPrevious(t, env)
	project := uniqueProjectKey(t, "OLD")
	previous.createProject(t, project, "Answers from before the release")
	issue, _ := createDocument(t, previous, project, "The "+readBackEarlierWord+" of the answer", "# Old\n\nAn old passage.\n")
	comment := seededID(t, "the comment that the answer reads", previous.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		jsonBody(t, map[string]string{"body": "A thread about the " + readBackEarlierWord + "."}), http.StatusCreated))
	old := storeShortAnswer(t, builds, project, comment, true)
	want := shortAnswer(t, previous, old)
	if !strings.Contains(want, comment) {
		t.Fatalf("the previous build streams the answer %q, which does not name its source %s", want, comment)
	}
	awaitNothingOwed(t, builds.database)
	search := awaitSearch(t, builds, previous, project)
	stop(t, previous)

	keys := keysToCome(t, builds, "comments.project_key", "going_events.project_key", "going_request_posts.project_key",
		"going_requests.project_key", "search_records.maker_key")
	migrateWithoutFill(t, builds)
	current := builds.startCurrent(t, env)
	requireRowsWithoutKeys(t, builds, keys)

	if answer := shortAnswer(t, current, old); answer != want {
		t.Errorf("a short answer from before the release reads %q, want %q", answer, want)
	}
	stored, running := storeShortAnswer(t, builds, project, comment, true), storeShortAnswer(t, builds, project, comment, false)
	keyed := queryRows(t, builds, "read which new answers have keys", `select request_id::text from going_events
		where request_id = any($1::uuid[]) and name = 'item' and target_project_keys is not null`, []string{stored, running})
	if commentHasKeys := !slices.Contains(keys, "comments.project_key"); commentHasKeys && len(keyed) != 2 {
		t.Errorf("of the new answers %v only %v took keys from an old comment that has them", []string{stored, running}, keyed)
	} else if !commentHasKeys && len(keyed) != 0 {
		t.Errorf("the new answers %v took keys from an old comment that has none, so the reads below meet no answer without keys", keyed)
	}
	if answer := shortAnswer(t, current, stored); answer != want {
		t.Errorf("a new short answer from an old comment reads %q, want %q", answer, want)
	}
	opening, _, _ := strings.Cut(want, "\n\n")
	if frame := firstFrame(t, current, running); frame != opening {
		t.Errorf("a running short answer from an old comment opens with %q, want %q", frame, opening)
	}
	if ended := queryRows(t, builds, "read the ending of the running answer", `select data::text from going_events where request_id = $1::uuid and name = 'error'`, running); len(ended) != 0 {
		t.Errorf("a read of the running short answer stored the ending %v, want none", ended)
	}

	hit := queryRows(t, builds, "read the first result of the old search", `select jsonb_build_object('kind', result_kinds[1], 'id', result_ids[1], 'rank', page_offset + 1)::text
		from search_records where id = $1::uuid`, search)
	if answer := current.send(t, http.MethodPost, "/api/v2/search-records/"+search+"/opened-hits", hit[0],
		asKeyed(dispatchTestLogin, "a-hit-of-an-old-search")); answer.status != http.StatusCreated {
		t.Errorf("a hit opened on a search from before the release: %s, want 201", answer)
	}
}
