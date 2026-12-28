package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A POST row needs a request the route takes. postCalls holds one for every row. A route that can
// create an issue, a document, an ask or a message gets a body that makes one, which the test
// holds to a 2xx: a create gets the body that makes its object, and a write of a document's text -
// a document edit, a suggestion's accept, the rebuild of a document whose stored history does not
// load - writes a new ask block, whose ask the document's settlement opens (docs'
// createAskBlock). The rig's own document service never settles a document of itself inside the
// test, so the test settles every document the calls left owing a settlement at once, and
// requires each new block's ask before it reads the census. A named version writes no text and
// opens no ask, but it gets the body the route takes too, and is held to a 2xx. Every other row
// gets the empty body, whose answer the test does not read, since it can create nothing of these
// kinds.
//
// The controls are the ask create's node write skipped (api/asks.go) and the settled ask block's
// node write skipped (docs/ask_blocks.go createAskBlock): either way the test fails, naming the
// ask the create left without a node.
func everyCreateStoresItsNode(t *testing.T, routes []apiRoute) {
	writes := func(route apiRoute) bool { return route.Method == http.MethodPost && route.Scope != "" }
	visits := visitsOf(t, true, writes)
	// Each version has fixtures of its own, since a document takes a rebuild and a suggestion an
	// accept only once.
	for _, version := range []apiVersion{apiV1, apiV2} {
		var names []string
		for _, route := range routes {
			if writes(route) && route.Version == version {
				names = append(names, composedName(route))
			}
		}
		slices.Sort(names)
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) { createsStoreTheirNodes(t, names, visits) })
	}
}

// createCallOf is the request of the route name. A test hook takes the same request at both paths.
func createCallOf(name string) (v2CreateCall, bool) {
	if call, listed := v2CreateCalls[name]; listed {
		return call, true
	}
	if call, listed := postCalls[name]; listed {
		return v2CreateCall{postCall: call}, true
	}
	for v1, call := range postCalls {
		if pattern := strings.TrimPrefix(v1, http.MethodPost+" "); strings.Contains(pattern, "/_test") && http.MethodPost+" "+routing.TestHookV2Path(pattern) == name {
			return v2CreateCall{postCall: call}, true
		}
	}
	return v2CreateCall{}, false
}

// createsStoreTheirNodes calls each route of names on a server that holds one row of every kind,
// adding those it called to visits, and then asks graphcensus for a row with no node in its project.
func createsStoreTheirNodes(t *testing.T, names []string, visits *visits) {
	t.Helper()
	rig := newStoreWriterRig(t)
	fixture := seedEveryKind(t, rig)
	var blocks []string
	for _, name := range names {
		call, listed := createCallOf(name)
		if !listed {
			continue
		}
		method, pattern, _ := strings.Cut(name, " ")
		if call.id != nil {
			pattern = strings.Replace(pattern, "{id}", call.id(fixture), 1)
		}
		response := call.sendAs(t, rig, fixture, method, pattern)
		visits.addNamed(name)
		if call.succeeds && (response.Code < 200 || response.Code > 299) {
			t.Errorf("%s answered %d %s, want a 2xx", name, response.Code, response.Body.String())
			continue
		}
		if call.askBlock != "" {
			blocks = append(blocks, call.askBlock)
		}
	}
	asks := settledAskBlocks(t, rig, blocks)

	incomplete, err := graphcensus.ProjectComplete(context.Background(), rig.database.Pool)
	if err != nil {
		t.Fatalf("read the rows whose node names no project: %v", err)
	}
	if len(incomplete) != 0 {
		t.Errorf("after these creates, these rows have no node in their project: %v", incomplete)
	}
	t.Logf("called %d routes; the settlements opened the asks %v", len(names), asks)
}

type everyKindFixture struct {
	issue, project, document, documentSlug string
	ask, comment, suggestion, message      string
	unloadable                             string
}

const acceptedAskBlock = "every-create-accepted"

const rebuiltAskBlock = "every-create-rebuilt"

func seedEveryKind(t *testing.T, rig *storeWriterRig) everyKindFixture {
	t.Helper()
	fixture := everyKindFixture{issue: rig.issue, project: "LOCK", document: rig.document}
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select slug from artifacts where id = $1::uuid`, rig.document).Scan(&fixture.documentSlug); err != nil {
		t.Fatalf("read the slug of the project document: %v", err)
	}
	fixture.ask = createIssueAsk(t, rig.handler, rig.issue, "Which region goes first?")
	mentioned := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
		"body": "Does this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	rig.settleIntents(t, mentioned.ID)
	settledCommentDeliveries(t, rig.database, mentioned.ID)
	fixture.comment = mentioned.ID
	suggested := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
		"body": "Ask it instead.", "anchor": map[string]any{"artifact": "spec", "quote": "What the writers write."},
		"suggestion": map[string]string{"replace_with": askBlockMarkdown(acceptedAskBlock, "Does an accepted ask name its project?")},
	}, "alice")
	if suggested.Code != http.StatusCreated {
		t.Fatalf("suggest an ask block: status=%d body=%s", suggested.Code, suggested.Body.String())
	}
	fixture.suggestion = decodeBody[model.Comment](t, suggested).ID
	direct := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": "Status, please.", "delivery": "btw",
	}, "alice")
	if direct.Code != http.StatusCreated {
		t.Fatalf("send the direct message: status=%d body=%s", direct.Code, direct.Body.String())
	}
	fixture.message = decodeBody[model.Message](t, direct).ID
	rig.settleIntents(t, fixture.message)
	documents, ok := documentServiceOf(rig.direct.deps.Docs)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want *docs.Service", rig.direct.deps.Docs)
	}
	fixture.unloadable = uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "unloadable.md",
		"# Unloadable\n\nWhat the rebuild replaces.\n").Artifact.ID
	corrupted := makeDocumentUnloadable(t, repairFixture{handler: rig.handler, database: rig.database, documents: documents}, fixture.unloadable)
	if corrupted == 0 {
		t.Fatal("the unloadable document holds no stored update to corrupt")
	}
	child := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LOCK", "title": "The child a status change moves", "parent": rig.issue,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("file the issue's child: status=%d body=%s", child.Code, child.Body.String())
	}
	return fixture
}

var pathParameter = regexp.MustCompile(`\{([a-z_]+)\}`)

func (f everyKindFixture) path(pattern string) string {
	return pathParameter.ReplaceAllStringFunc(pattern, func(match string) string {
		at := strings.Index(pattern, match)
		before := pattern[:at]
		switch match {
		case "{key}":
			if strings.HasSuffix(before, "/projects/") {
				return f.project
			}
			return f.issue
		case "{slug}":
			if strings.HasPrefix(pattern, "/api/v1/projects/") {
				return f.documentSlug
			}
			return "spec"
		case "{session_id}":
			return "s1"
		case "{attempt}":
			return "1"
		case "{phase}":
			return "spec"
		case "{block_id}":
			return "b1"
		case "{owner}", "{repo}":
			return "nobody"
		case "{id}":
			switch {
			case strings.HasSuffix(before, "/artifacts/") && strings.HasSuffix(pattern, "/rebuild"):
				return f.unloadable
			case strings.HasSuffix(before, "/artifacts/"):
				return f.document
			case strings.HasSuffix(before, "/asks/"):
				return f.ask
			case strings.HasSuffix(before, "/comments/") && strings.HasSuffix(pattern, "/accept"):
				return f.suggestion
			case strings.HasSuffix(before, "/comments/"):
				return f.comment
			case strings.HasSuffix(before, "/messages/"):
				return f.message
			}
		}
		return "00000000-0000-4000-8000-000000000000"
	})
}

type postCall struct {
	body     any
	session  bool
	upload   bool
	succeeds bool
	askBlock string
}

func (c postCall) send(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	if c.upload {
		return multipartRequest(t, handler, path, map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("every create"), "alice")
	}
	body := c.body
	if body == nil {
		body = map[string]any{}
	}
	if c.session {
		return bearerRequest(t, handler, http.MethodPost, path, body)
	}
	return dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
}

var noObject = postCall{}

func askBlockMarkdown(block, question string) string {
	return ":::ask{#" + block + ` urgency="high" multiple="false"}` + "\n" + question + "\n:::\n"
}

func askBlockEdit(block, question string) postCall {
	return postCall{succeeds: true, askBlock: block, body: map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": askBlockMarkdown(block, question)}},
	}}
}

func settledAskBlocks(t *testing.T, rig *storeWriterRig, blocks []string) map[string]string {
	t.Helper()
	ctx := context.Background()
	documents, ok := documentServiceOf(rig.direct.deps.Docs)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want *docs.Service", rig.direct.deps.Docs)
	}
	rows, err := rig.database.Pool.Query(ctx, `select artifact_id::text from doc_settlements_pending`)
	if err != nil {
		t.Fatalf("read the documents owing a settlement: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the documents owing a settlement: %v", err)
	}
	for _, document := range owed {
		documents.SettleNow(document)
	}
	opened := make(map[string]string, len(blocks))
	testwait.Until(t, fmt.Sprintf("the settlements of the %d documents owing one %v to open an ask for each of the blocks %v (the blocks still missing an ask)", len(owed), owed, blocks), func() ([]string, bool) {
		rows, err := rig.database.Pool.Query(ctx, `select block_id, id::text from asks where block_id = any($1)`, blocks)
		if err != nil {
			t.Fatalf("read the asks of the new ask blocks: %v", err)
		}
		var block, id string
		if _, err := pgx.ForEachRow(rows, []any{&block, &id}, func() error {
			opened[block] = id
			return nil
		}); err != nil {
			t.Fatalf("read the asks of the new ask blocks: %v", err)
		}
		var missing []string
		for _, block := range blocks {
			if _, open := opened[block]; !open {
				missing = append(missing, block)
			}
		}
		return missing, len(missing) == 0
	})
	return opened
}

var postCalls = map[string]postCall{
	"POST /api/v1/issues":                       {succeeds: true, body: map[string]any{"project": "LOCK", "title": "Every create stores its node", "spec": "A spec.\n"}},
	"POST /api/v1/issues/{key}/artifacts":       {succeeds: true, body: map[string]any{"name": "notes.md", "content": "# Notes\n"}},
	"POST /api/v1/projects/{key}/artifacts":     {succeeds: true, body: map[string]any{"name": "Playbook.md", "content": "# Playbook\n"}},
	"POST /api/v1/issues/{key}/asks":            {succeeds: true, body: map[string]any{"question": "Does the issue's ask name its project?"}},
	"POST /api/v1/artifacts/{id}/asks":          {succeeds: true, body: map[string]any{"question": "Does the document's ask name its project?"}},
	"POST /api/v1/issues/{key}/comments":        {succeeds: true, body: map[string]any{"body": "A remark on the issue."}},
	"POST /api/v1/issues/{key}/status-change":   {succeeds: true, body: map[string]any{"status": "in_progress", "include_children": true}},
	"POST /api/v1/artifacts/{id}/comments":      {succeeds: true, body: map[string]any{"body": "A remark on the document."}},
	"POST /api/v1/issues/{key}/messages":        {succeeds: true, body: map[string]any{"body": "A message on the issue."}},
	"POST /api/v1/agents/{session_id}/messages": {succeeds: true, body: map[string]any{"body": "Another direct message.", "delivery": "btw"}},
	"POST /api/v1/broadcasts":                   {succeeds: true, body: map[string]any{"body": "To everyone.", "delivery": "btw", "session_ids": []string{"s1"}}},
	"POST /api/v1/comments/{id}/reply": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it ships."}},
	"POST /api/v1/messages/{id}/reply": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "All green."}},
	"POST /api/v1/artifacts/{id}/approval-requests": {succeeds: true, session: true, body: map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}},
	"POST /api/v1/agents/{session_id}/artifacts":    {succeeds: true, upload: true},

	"POST /api/v1/artifacts/{id}/edits":                  askBlockEdit("every-create-document-edit", "Does an edited document's ask name its project?"),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":   askBlockEdit("every-create-spec-edit", "Does an edited spec's ask name its project?"),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits": askBlockEdit("every-create-slug-edit", "Does an ask edited in by slug name its project?"),
	"POST /api/v1/comments/{id}/accept":                  {succeeds: true, askBlock: acceptedAskBlock},
	"POST /api/v1/artifacts/{id}/rebuild": {succeeds: true, askBlock: rebuiltAskBlock, body: map[string]any{
		"markdown": "# Unloadable\n\n" + askBlockMarkdown(rebuiltAskBlock, "Does a rebuilt document's ask name its project?")}},
	"POST /api/v1/artifacts/{id}/versions":                  {succeeds: true, body: map[string]any{"summary": "The project document, named."}},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   {succeeds: true, body: map[string]any{"summary": "The spec, named."}},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": {succeeds: true, body: map[string]any{"summary": "The project document, named by its slug."}},

	"POST /api/v1/issues/{key}/claim":                                      noObject,
	"POST /api/v1/issues/{key}/results":                                    noObject,
	"POST /api/v1/issues/{key}/result-carries":                             noObject,
	"POST /api/v1/issues/{key}/result-carries/dry-run":                     noObject,
	"POST /api/v1/issues/{key}/results/dry-run":                            noObject,
	"POST /api/v1/issues/{key}/handoffs/{phase}":                           noObject,
	"POST /api/v1/results/{id}/retract":                                    noObject,
	"POST /api/v1/issues/{key}/lenses":                                     noObject,
	"POST /api/v1/issues/{key}/risks":                                      noObject,
	"POST /api/v1/issues/{key}/constraints":                                noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/findings":                        noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers":                        noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/state":                           noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":                          noObject,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":         noObject,
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync": noObject,
	"POST /api/v1/projects/{key}/architecture-sources/sync":                noObject,
	"POST /api/v1/projects/{key}/architecture-source/sync":                 noObject,
	"POST /api/v1/projects/{key}/related":                                  noObject,
	"POST /api/v1/projects/{key}/delivery-rank":                            noObject,
	"POST /api/v1/projects/{key}/results":                                  noObject,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":                   noObject,
	"POST /api/v1/artifacts/{id}/reviews":                                  noObject,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":                noObject,
	"POST /api/v1/artifacts/{id}/plan-reviews":                             noObject,
	"POST /api/v1/artifacts/{id}/_test/outside-schema":                     noObject,
	"POST /api/v1/artifacts/{id}/_test/newer-content":                      noObject,
	"POST /api/v1/artifacts/{id}/_test/emptied-task":                       noObject,
	"POST /api/v1/artifacts/{id}/_test/stored-version":                     noObject,
	"POST /api/v1/artifacts/{id}/_test/block-cut":                          noObject,
	"POST /api/v1/artifacts/{id}/_test/hold-persistence":                   noObject,
	"POST /api/v1/artifacts/{id}/_test/delete-mark":                        noObject,
	"POST /api/v1/asks/{id}/answer":                                        noObject,
	"POST /api/v1/asks/{id}/resolve":                                       noObject,
	"POST /api/v1/asks/{id}/decline":                                       noObject,
	"POST /api/v1/asks/{id}/rewrites":                                      noObject,
	"POST /api/v1/asks/{id}/instructed-rewrites":                           noObject,
	"POST /api/v1/definitions":                                             noObject,
	"POST /api/v1/comments/{id}/resolve":                                   noObject,
	"POST /api/v1/comments/{id}/reopen":                                    noObject,
	"POST /api/v1/comments/{id}/deliveries":                                noObject,
	"POST /api/v1/comments/{id}/reject":                                    noObject,
	"POST /api/v1/messages/{id}/deliveries":                                noObject,
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":               noObject,
	"POST /api/v1/agents/{session_id}/stream/_test/publish":                noObject,
	"POST /api/v1/me/agent-tokens":                                         noObject,
	"POST /api/v1/me/inbox/read":                                           noObject,
	"POST /api/v1/me/inbox/read-by-type":                                   noObject,
	"POST /api/v1/me/inbox/dismiss":                                        noObject,
	"POST /api/v1/me/inbox/dismiss-by-type":                                noObject,
	"POST /api/v1/projects":                                                noObject,
	"POST /api/v1/priorities":                                              noObject,
	"POST /api/v1/deploys":                                                 noObject,
	"POST /api/v1/delivery-rank":                                           noObject,
	"POST /api/v1/credential-requests/{id}/approve":                        noObject,
	"POST /api/v1/credential-requests/{id}/deny":                           noObject,
	"POST /api/v1/credential-requests/{id}/dismiss":                        noObject,
	"POST /api/v1/credential-requests/machine-lookup":                      noObject,
	"POST /api/v1/credential-grants/{id}/revoke":                           noObject,
	"POST /api/v1/machine-logins/{id}/revoke":                              noObject,
	"POST /api/v1/signins/{id}/revoke":                                     noObject,
	"POST /api/v1/live/_test/disconnect":                                   noObject,
	"POST /api/v1/live/_test/rotate":                                       noObject,
	"POST /api/v1/artifacts/_test/quiesce":                                 noObject,
	"POST /api/v1/issues/{key}/_test/ask-repair":                           noObject,
	"POST /api/v1/issues/{key}/_test/events":                               noObject,
	"POST /api/v1/settings/new-issue/_test":                                noObject,
	"POST /api/v1/writes/_test/slow":                                       noObject,
	"POST /api/v1/github/_test/age":                                        noObject,
	"POST /api/v1/agents/{session_id}/interrupts":                          noObject,
	"POST /api/v1/artifacts/{id}/restores":                                 noObject,
	"POST /api/v1/issues/{key}/status-writes":                              noObject,
	"POST /api/v1/me/push-subscriptions":                                   noObject,
	"POST /api/v1/search-records/{id}/opened-hits":                         noObject,
	"POST /api/v1/markdown/round-trip":                                     noObject,
	"POST /api/v1/markdown/file-round-trip":                                noObject,
}
