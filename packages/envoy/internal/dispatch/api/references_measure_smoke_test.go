package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	refsMeasureLinkingDocuments = 8
	refsMeasureSession          = "refs-measure-session"
	refsMeasureBlockAsk         = "ship"
	refsMeasureBlockAskQuestion = "Ship on Monday?"
)

var refsMeasureReplayTokenScopes = []string{
	model.ScopePerson, model.ScopeApprove, model.ScopeP0, model.ScopeSettings, model.ScopeIssueCreate,
}

type refsMeasureFixture struct {
	handler  http.Handler
	database *store.Store
	served   *server
	issue    string
	token    agentTokenResponse
	asking   model.Issue
	anchor   string
	anchored string
	decision model.Artifact
	blockAsk string
	root     model.Message
	reply    model.Message
	direct   model.Message
}

func seedRefsMeasureFixture(t *testing.T) refsMeasureFixture {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createTestProject(t, handler, "OPEN", "PRIV")
	issue := createReferenceAPIIssue(t, handler, "OPEN")
	design := createProjectDocument(t, handler, "OPEN", "Design notes", "# Design\n")
	createReferenceAPIComment(t, handler, issue.Key, "dispatch://OPEN/artifact/design-notes")
	for index := range refsMeasureLinkingDocuments {
		createProjectDocument(t, handler, "OPEN", fmt.Sprintf("Linking notes %d", index),
			"# Linking notes\n\nThe plan lives in dispatch://"+issue.Key+".\n")
	}
	asking := requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": "OPEN", "title": "The issue whose asks and messages link to another",
		"spec": "Its own spec, which follows dispatch://OPEN/artifact/design-notes.\n", "force": true,
	}))
	createReferenceAPIAsk(t, handler, asking.Key, "Does dispatch://"+issue.Key+" hold?")
	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+design.ID+"/asks", map[string]any{
		"question": "Does the design hold for dispatch://" + issue.Key + "?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("open an ask on the design document: status=%d body=%s", asked.Code, asked.Body.String())
	}
	anchor, anchorSlug := secondDocument(t, handler, asking.Key)
	anchored := openAnchoredAsk(t, handler, asking.Key, anchorSlug, "Block document.", "Does the anchored passage hold for dispatch://"+issue.Key+"?")
	decision := uploadFormDocument(t, handler, asking.Key, "decision.md", "Context\n\n:::ask{#"+refsMeasureBlockAsk+` urgency="med" multiple="false"}`+"\n"+
		refsMeasureBlockAskQuestion+"\n\n- Yes: Monday.\n- No: Later.\n:::\n")
	awaitIndexedAskBlock(t, handler, decision.ID, refsMeasureBlockAsk, refsMeasureBlockAskQuestion)
	blockAsk := blockAskID(t, handler, asking.Key, refsMeasureBlockAsk)
	createReferenceAPIComment(t, handler, issue.Key, "The decision waits on dispatch://"+asking.Key+"/ask/"+blockAsk+".")
	root := createIssueMessage(t, handler, asking.Key, map[string]any{"body": "Does dispatch://" + issue.Key + " still hold?"}, "alice")
	reply := createIssueMessage(t, handler, asking.Key, map[string]any{"body": "It holds: dispatch://" + issue.Key + ".", "in_reply_to": root.ID}, "alice")
	sent := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+refsMeasureSession+"/messages", map[string]any{
		"body": "Does the plan hold outside any issue?", "delivery": "btw",
	}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send the message on no issue: status=%d body=%s", sent.Code, sent.Body.String())
	}
	direct := decodeBody[model.Message](t, sent)
	createReferenceAPIComment(t, handler, issue.Key, "The conversation asked dispatch://"+issue.Key+"/message/"+direct.ID+".")
	createProjectDocument(t, handler, "PRIV", "Private notes", "# Private notes\n\nThe plan lives in dispatch://"+issue.Key+".\n")
	token := mintPersonalToken(t, handler, "alice", "measured reader", nil)
	return refsMeasureFixture{
		handler: handler, database: database, served: served, issue: issue.Key, token: token, asking: asking,
		anchor: anchor, anchored: anchored, decision: decision, blockAsk: blockAsk, root: root, reply: reply,
		direct: direct,
	}
}

func refsMeasureMakePrivate(t *testing.T, fixture refsMeasureFixture) {
	t.Helper()
	seedExec(t, fixture.database, "the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
}

type refsMeasureCaller struct {
	reader refsMeasureReader
	bearer string
}

type refsMeasureTaken struct {
	read   refsMeasureRead
	answer refsMeasureAnswer
}

type refsMeasureScope struct {
	what     string
	kind, id string
	parent   bool
	want     model.TextScope
}

func TestReferencesMeasureReadsWhatTheRouteAnswers(t *testing.T) {
	t.Parallel()
	fixture := seedRefsMeasureFixture(t)
	ctx := t.Context()
	options := refsMeasureOptions{origins: fixture.served.deps.Origins, buildCommit: fixture.served.deps.BuildCommit}
	harness := openRefsMeasureHarness(t, fixture.database.Pool.Config(), options)
	readers := harness.readers(t, []refsMeasureReaderInput{
		{Name: "shared-token", Caller: "shared-token"},
		{Name: "token", Caller: "token", Owner: "alice", Scopes: &fixture.token.Scopes, Projects: &[]string{}},
		{Name: "all-seeing", Caller: "all-seeing"},
	})
	listForm := options
	listForm.listForm = true
	formed := openRefsMeasureHarness(t, fixture.database.Pool.Config(), listForm)
	callers := []refsMeasureCaller{{readers[0], "agent-token"}, {readers[1], fixture.token.Token}}

	open := requireRefsMeasureRoute(t, "while no project is private", true, fixture, harness, formed, callers)
	requireRefsMeasureScopes(t, "the shared token's answer while no project is private", open["shared-token"].answer.plain,
		refsMeasureScope{what: "the ask anchored to a document of its issue", kind: "ask", id: fixture.anchored, want: model.ScopeNamed(&fixture.anchor)},
		refsMeasureScope{what: "the block ask a comment of the read issue links to", kind: "ask", id: fixture.blockAsk, want: model.ScopeNamed(&fixture.decision.ID)},
		refsMeasureScope{what: "the message on no issue", kind: "message", id: fixture.direct.ID, want: model.ScopeNamed(nil)},
	)

	texts := refsMeasureListForm()
	respelt := listForm
	respelt.rewrite = strings.NewReplacer(
		texts.askRow, refs.ScopeColumn("ask", "(k.id)", "$2"),
		texts.messageRow, refs.ScopeColumn("message", "(m.id)", "$2"),
	).Replace
	respelling := openRefsMeasureHarness(t, fixture.database.Pool.Config(), respelt)
	out := openRefsMeasureOut(t, filepath.Join(t.TempDir(), "respelt"))
	requireRefsMeasureRespelt(t, fixture, respelling, out, callers[0], fixture.issue,
		map[string]int{refsMeasureListFormAsks: 1, refsMeasureListFormMessages: 1}, false)
	requireRefsMeasureRespelt(t, fixture, respelling, out, callers[0], fixture.asking.Key, map[string]int{}, true)

	refsMeasureMakePrivate(t, fixture)
	limited := requireRefsMeasureRoute(t, "while PRIV is private", false, fixture, harness, formed, callers)
	shared, sharedAnswer := limited["shared-token"].read, limited["shared-token"].answer

	everything, _ := harness.read(ctx, fixture.issue, readers[2], refsMeasureBound{name: "today"})
	if everything.Status != http.StatusOK || everything.LinkedFrom <= shared.LinkedFrom {
		t.Errorf("the all-seeing read answered %d with %d rows linked from; want 200 with more than the shared token's %d, since it alone sees the private document",
			everything.Status, everything.LinkedFrom, shared.LinkedFrom)
	}

	seedPeople(t, fixture.database, "refs-measure-replay@example.com")
	var firstPerson string
	if err := fixture.database.Pool.QueryRow(ctx, refsMeasureFirstPersonSQL).Scan(&firstPerson); err != nil {
		t.Fatalf("read the first person's email: %v", err)
	}
	replay := harness.readers(t, []refsMeasureReaderInput{{
		Name: "replay token", Caller: "token", OwnerFrom: refsMeasureFirstPerson, Scopes: &refsMeasureReplayTokenScopes, Projects: &[]string{},
	}})[0]
	if record := replay.record(); record.Owner != firstPerson || !slices.Equal(record.Scopes, refsMeasureReplayTokenScopes) ||
		record.Projects == nil || len(record.Projects) != 0 || replay.actor.Kind != "session" {
		t.Errorf("the replay token reader resolved as %+v (kind %q); want a session owned by %q with scopes %v and an empty, non-null project list",
			record, replay.actor.Kind, firstPerson, refsMeasureReplayTokenScopes)
	}
	if read, _ := harness.read(ctx, fixture.issue, replay, refsMeasureBound{name: "today"}); read.Status != http.StatusOK {
		t.Errorf("the replay token reader's read answered %d (%s), want 200", read.Status, read.Error)
	}

	var linksOut string
	for _, statement := range shared.Statements {
		if statement.Part == refsMeasureLinksOut {
			linksOut = statement.sql
		}
	}
	if linksOut == "" {
		t.Fatal("the shared token's read recorded no links-out statement to vary")
	}
	options.variants = []refsMeasureVariant{{Name: "probe", From: linksOut, To: linksOut + "\n/* refs measure probe */"}}
	varied := openRefsMeasureHarness(t, fixture.database.Pool.Config(), options)
	probed, probedAnswer := varied.read(ctx, fixture.issue, readers[0], refsMeasureBound{name: "today"})
	if probed.Status != http.StatusOK || probed.Variants["probe"] != 1 || !bytes.Equal(probedAnswer.plain, sharedAnswer.plain) {
		t.Errorf("the read under the probe variant answered %d, sent it %d times and answered %d bytes; want 200, once, and the %d bytes of today's text",
			probed.Status, probed.Variants["probe"], len(probedAnswer.plain), len(sharedAnswer.plain))
	}
	if !slices.ContainsFunc(probed.Statements, func(statement refsMeasureStatement) bool {
		return statement.Part == refsMeasureLinksOut && statement.Variant == "probe"
	}) {
		t.Errorf("the read under the probe variant recorded no links-out statement that names it: %+v", probed.Statements)
	}
	if unfired := varied.variants.unfired(); len(unfired) != 0 {
		t.Errorf("variants %v never matched", unfired)
	}

	requireRefsMeasureScopes(t, "the shared token's answer while PRIV is private", sharedAnswer.plain,
		refsMeasureScope{what: "the ask anchored to a document of its issue", kind: "ask", id: fixture.anchored, want: model.ScopeNamed(&fixture.anchor)},
		refsMeasureScope{what: "the reply's root message", kind: "message", id: fixture.reply.ID, parent: true, want: model.ScopeNamed(&fixture.asking.PrimaryArtifactID)},
	)
	setScopedNodeVisibility(t, fixture.database, graphstore.KindArtifact, qmArtifactRefKey(t, fixture.database, fixture.anchor),
		privateNodeAuthor(), graphstore.VisibilityAuthor)
	setScopedNodeVisibility(t, fixture.database, graphstore.KindMessage, fixture.root.ID, privateNodeAuthor(), graphstore.VisibilityAuthor)
	reserved := requireRefsMeasureRoute(t, "while the anchored document and the root message are reserved for alice", false, fixture, harness, formed, callers)
	requireRefsMeasureScopes(t, "the shared token's answer while the anchored document and the root message are reserved for alice", reserved["shared-token"].answer.plain,
		refsMeasureScope{what: "the ask anchored to a document of its issue", kind: "ask", id: fixture.anchored, want: model.ScopeNamed(nil)},
		refsMeasureScope{what: "the reply's root message", kind: "message", id: fixture.reply.ID, parent: true, want: model.ScopeNamed(nil)},
	)
}

func requireRefsMeasureRoute(t *testing.T, state string, seesEveryRow bool, fixture refsMeasureFixture, harness, formed *refsMeasureHarness,
	callers []refsMeasureCaller,
) map[string]refsMeasureTaken {
	t.Helper()
	ctx := t.Context()
	taken := map[string]refsMeasureTaken{}
	for _, caller := range callers {
		for _, bound := range []refsMeasureBound{{name: "raised", value: time.Minute}, {name: "today"}} {
			what := fmt.Sprintf("the harness's read of %s as %s under the %s bound %s", fixture.issue, caller.reader.name, bound.name, state)
			read, answer := harness.read(ctx, fixture.issue, caller.reader, bound)
			plain := refsMeasureRouteRead(t, fixture.handler, fixture.issue, caller.bearer, "")
			gzipped := refsMeasureRouteRead(t, fixture.handler, fixture.issue, caller.bearer, compressedEncoding)
			if read.Status != http.StatusOK || plain.Code != http.StatusOK || gzipped.Code != http.StatusOK {
				t.Fatalf("%s answered %d (%s); the route answered %d, and %d under gzip", what, read.Status, read.Error, plain.Code, gzipped.Code)
			}
			requireRefsMeasureAnswer(t, what, read, answer, plain, gzipped)
			requireRefsMeasureParts(t, what, read, seesEveryRow)

			what = fmt.Sprintf("the list-form read of %s as %s under the %s bound %s", fixture.issue, caller.reader.name, bound.name, state)
			formedRead, formedAnswer := formed.read(ctx, fixture.issue, caller.reader, bound)
			requireRefsMeasureAnswer(t, what, formedRead, formedAnswer, plain, gzipped)
			requireRefsMeasureParts(t, what, formedRead, seesEveryRow)
			for _, name := range []string{refsMeasureListFormAsks, refsMeasureListFormMessages} {
				if formedRead.Variants[name] != 1 || !slices.ContainsFunc(formedRead.Statements, func(statement refsMeasureStatement) bool {
					return statement.Part == refsMeasureLoader && statement.Variant == name
				}) {
					t.Errorf("%s sent %s %d times and named it on no loader statement; want once, on the loader of that kind: %v",
						what, name, formedRead.Variants[name], formedRead.Variants)
				}
			}
			if err := formedRead.unemulated(); err != nil {
				t.Errorf("%s: %v", what, err)
			}
			if bound.name == "today" {
				taken[caller.reader.name] = refsMeasureTaken{read: read, answer: answer}
			}
		}
	}
	return taken
}

func requireRefsMeasureRespelt(t *testing.T, fixture refsMeasureFixture, respelling *refsMeasureHarness, out *refsMeasureOut, caller refsMeasureCaller,
	key string, unrewritten map[string]int, decoy bool,
) {
	t.Helper()
	what := fmt.Sprintf("the list-form read of %s as %s, whose loaders spell their scope columns otherwise than the emulation reads them", key, caller.reader.name)
	read, answer := respelling.read(t.Context(), key, caller.reader, refsMeasureBound{name: "today"})
	plain := refsMeasureRouteRead(t, fixture.handler, key, caller.bearer, "")
	gzipped := refsMeasureRouteRead(t, fixture.handler, key, caller.bearer, compressedEncoding)
	requireRefsMeasureAnswer(t, what, read, answer, plain, gzipped)
	requireRefsMeasureParts(t, what, read, true)
	if len(read.Variants) != 0 || !maps.Equal(read.unrewritten, unrewritten) {
		t.Errorf("%s rewrote %v and left %v unrewritten; want nothing rewritten and %v left unrewritten", what, read.Variants, read.unrewritten, unrewritten)
	}
	kept := len(out.kept)
	refused := out.keep("respelt", read)
	if wantRefused := len(unrewritten) != 0; (refused != nil) != wantRefused || (len(out.kept) == kept) != wantRefused {
		t.Errorf("%s was refused by the run's output with %v and kept %d times; want it refused, and kept nowhere, exactly when a loader is left unrewritten",
			what, refused, len(out.kept)-kept)
	}
	if decoy && !slices.ContainsFunc(read.Statements, func(statement refsMeasureStatement) bool {
		return statement.Part == refsMeasureLoader && strings.Contains(statement.sql, "from asks k") && strings.Contains(statement.sql, "scope_source")
	}) {
		t.Errorf("%s sent no loader that reads asks k beside a per-row scope, so it no longer shows that a loader reading another row's ask is not taken for the ask loader", what)
	}
}

func requireRefsMeasureScopes(t *testing.T, answered string, plain []byte, scopes ...refsMeasureScope) {
	t.Helper()
	var references model.IssueReferences
	if err := json.Unmarshal(plain, &references); err != nil {
		t.Fatalf("decode %s: %v", answered, err)
	}
	nodes := map[[2]string]model.GraphNode{}
	for _, row := range slices.Concat(references.Links, references.LinkedFrom) {
		nodes[[2]string{row.Node.Kind, row.Node.ID}] = row.Node
	}
	for _, scope := range scopes {
		node, held := nodes[[2]string{scope.kind, scope.id}]
		named := node.QuestionDocument
		if scope.parent && node.Parent != nil {
			named = node.Parent.QuestionDocument
		}
		if !held || scope.parent && node.Parent == nil || named != scope.want {
			t.Errorf("%s holds %s (%s %s): %t, naming %+v; want it held, naming %+v, so the comparison reads that arm of its scope",
				answered, scope.what, scope.kind, scope.id, held, named, scope.want)
		}
	}
}

//nolint:paralleltest // it serves this process's item excerpts from one cache, the m0-emulation overlay of refs/heads.go, which a test beside it would read.
func TestReferencesMeasureNamesFromAFilledCacheAnswerAsTheRoute(t *testing.T) {
	if refsMeasureNameCache == nil {
		t.Skip("the name cache is the m0-emulation overlay's (go test -overlay), and this test binary was built without it")
	}
	fixture := seedRefsMeasureFixture(t)
	ctx := t.Context()
	plain := refsMeasureRouteRead(t, fixture.handler, fixture.issue, "agent-token", "")
	gzipped := refsMeasureRouteRead(t, fixture.handler, fixture.issue, "agent-token", compressedEncoding)
	if plain.Code != http.StatusOK || gzipped.Code != http.StatusOK {
		t.Fatalf("the route answered %d, and %d under gzip; want 200", plain.Code, gzipped.Code)
	}
	harness := openRefsMeasureHarness(t, fixture.database.Pool.Config(), refsMeasureOptions{
		origins: fixture.served.deps.Origins, buildCommit: fixture.served.deps.BuildCommit, nameCache: true,
	})
	reader := harness.readers(t, []refsMeasureReaderInput{{Name: "shared-token", Caller: "shared-token"}})[0]
	filling, fillingAnswer := harness.read(ctx, fixture.issue, reader, refsMeasureBound{name: "today"})
	filled, filledAnswer := harness.read(ctx, fixture.issue, reader, refsMeasureBound{name: "today"})
	requireRefsMeasureAnswer(t, "the read that fills the name cache", filling, fillingAnswer, plain, gzipped)
	requireRefsMeasureAnswer(t, "the read served from the filled name cache", filled, filledAnswer, plain, gzipped)
	if filling.NameMisses == 0 || filled.NameMisses != 0 || filled.NameHits < filling.NameMisses {
		t.Errorf("the first read counted %d hits and %d misses and the second %d hits and %d misses; want the first to fill the cache and the second to take every name from it",
			filling.NameHits, filling.NameMisses, filled.NameHits, filled.NameMisses)
	}

	refsMeasureMakePrivate(t, fixture)
	plain = refsMeasureRouteRead(t, fixture.handler, fixture.issue, "agent-token", "")
	gzipped = refsMeasureRouteRead(t, fixture.handler, fixture.issue, "agent-token", compressedEncoding)
	if plain.Code != http.StatusOK || gzipped.Code != http.StatusOK {
		t.Fatalf("the route answered %d, and %d under gzip, once PRIV is private; want 200", plain.Code, gzipped.Code)
	}
	limited, limitedAnswer := harness.read(ctx, fixture.issue, reader, refsMeasureBound{name: "today"})
	requireRefsMeasureAnswer(t, "the read served from the filled name cache once PRIV is private", limited, limitedAnswer, plain, gzipped)
	if limited.NameMisses != 0 || limited.NameHits == 0 {
		t.Errorf("the read once PRIV is private counted %d hits and %d misses; want every name from the cache, since it names fewer rows than the reads that filled it",
			limited.NameHits, limited.NameMisses)
	}
}

func requireRefsMeasureAnswer(t *testing.T, what string, read refsMeasureRead, answer refsMeasureAnswer, plain, gzipped *httptest.ResponseRecorder) {
	t.Helper()
	if read.Status != http.StatusOK {
		t.Errorf("%s answered %d (%s), want 200", what, read.Status, read.Error)
		return
	}
	if !bytes.Equal(answer.plain, plain.Body.Bytes()) {
		t.Errorf("%s encodes %d bytes that are not the %d the route answers:\n\tharness: %.600s\n\troute:   %.600s",
			what, len(answer.plain), plain.Body.Len(), answer.plain, plain.Body.Bytes())
	}
	if encoding := gzipped.Header().Get("Content-Encoding"); encoding != compressedEncoding || read.Encoding != encoding {
		t.Errorf("%s is sent with Content-Encoding %q and the route's with %q; want %q for both, as an answer of %d bytes or more is",
			what, read.Encoding, encoding, compressedEncoding, compressibleMinimum)
	}
	if !bytes.Equal(answer.sent, gzipped.Body.Bytes()) {
		t.Errorf("%s sends %d bytes that are not the %d the route sends under gzip", what, len(answer.sent), gzipped.Body.Len())
	}
	if read.Encoding == compressedEncoding && !bytes.Equal(gunzip(t, answer.sent), answer.plain) {
		t.Errorf("%s sends gzip that does not decode to the answer it encoded", what)
	}
	if read.ETag == "" || read.ETag != plain.Header().Get("ETag") || read.ETag != gzipped.Header().Get("ETag") {
		t.Errorf("%s is tagged %q; the route tags it %q, and %q under gzip", what, read.ETag, plain.Header().Get("ETag"), gzipped.Header().Get("ETag"))
	}
}

func requireRefsMeasureParts(t *testing.T, what string, read refsMeasureRead, seesEveryRow bool) {
	t.Helper()
	counted := map[string]int{}
	for _, statement := range read.Statements {
		counted[statement.Part]++
	}
	parts := []string{
		refsMeasureViewer, refsMeasureStatus, refsMeasureBegin, refsMeasureSettings, refsMeasureBudget,
		refsMeasureLinksOut, refsMeasureLinksIn, refsMeasureLoader, refsMeasureRollback, refsMeasureMemberLoad,
	}
	if !seesEveryRow {
		parts = append(parts, refsMeasureSight)
	}
	for _, part := range parts {
		if counted[part] == 0 {
			t.Errorf("%s recorded no %s statement: %v", what, part, counted)
		}
	}
	if seesEveryRow && counted[refsMeasureSight] != 0 {
		t.Errorf("%s recorded %v; want no sight statement, since the gate passes a reader that sees every row without one", what, counted)
	}
	if counted[refsMeasureOther] != 0 || counted[refsMeasureLinksOut] != 1 || counted[refsMeasureLinksIn] != 1 {
		t.Errorf("%s recorded %v; want one statement of each link direction and none the harness cannot name", what, counted)
	}
	if read.Parts.Closure <= 0 || read.Parts.ClosureGo < 0 || read.Parts.ClosureTail < 0 || read.Stages.Members > read.TotalMS {
		t.Errorf("%s timed %+v and %+v within %.3f ms; want a closure that took time and no part longer than its whole",
			what, read.Parts, read.Stages, read.TotalMS)
	}
}

func refsMeasureRouteRead(t *testing.T, handler http.Handler, key, bearer, encoding string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/"+key+"/references", nil)
	request.Header.Set("Authorization", "Bearer "+bearer)
	if encoding != "" {
		request.Header.Set("Accept-Encoding", encoding)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestReferencesMeasurePoolRefusesEveryWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	harness := openRefsMeasureHarness(t, database.Pool.Config(), refsMeasureOptions{})
	if _, err := harness.database.Pool.Exec(ctx, refsMeasureWriteProbe); !store.ReadSQLState(err).Is(pgerrcode.ReadOnlySQLTransaction) {
		t.Errorf("%q on the harness's pool answered %v; want the read-only refusal, SQLSTATE %s", refsMeasureWriteProbe, err, pgerrcode.ReadOnlySQLTransaction)
	}
	if err := refuseRefsMeasureWrite(ctx, database.Pool); err == nil {
		t.Error("the write probe passed the test database's own pool, which writes; it must refuse a pool that writes")
	}
	writable, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	testcleanup.Add(t, func() { _ = writable.Close(context.Background()) })
	if err := refsMeasureReadOnlyConnect(nil)(ctx, writable); err == nil {
		t.Error("the connection check passed a connection whose default_transaction_read_only is off")
	}
}
