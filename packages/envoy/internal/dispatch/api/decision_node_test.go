package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type decisionDocument struct {
	id, refKey string
}

func (d decisionDocument) address(block string) string { return d.refKey + "#" + block }

func readDecisionDocument(t *testing.T, database *store.Store, issueKey, slug string) decisionDocument {
	t.Helper()
	var document decisionDocument
	if err := database.Pool.QueryRow(context.Background(),
		`select id::text, ref_key from artifacts where issue_key = $1 and slug = $2`, issueKey, slug).Scan(&document.id, &document.refKey); err != nil {
		t.Fatalf("read the document %s of %s: %v", slug, issueKey, err)
	}
	return document
}

func uploadAs(t *testing.T, handler http.Handler, issueKey, name, content, login string) {
	t.Helper()
	path := "/api/v1/issues/" + issueKey + "/artifacts"
	response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": name, "content": content, "precondition": uploadBaseNamed(t, handler, path, name),
	}, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s as %s: status=%d body=%s", name, login, response.Code, response.Body.String())
	}
}

func versionEvent(t *testing.T, database *store.Store, artifactID string, number int) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(context.Background(), `
		select id from events
		where (type = 'artifact.created' and $2 = 1 and payload->'artifact'->>'id' = $1)
		   or (type = 'artifact.version' and payload->>'artifact_id' = $1 and (payload->'version'->>'number')::int = $2)
	`, artifactID, number).Scan(&id); err != nil {
		t.Fatalf("read the event of version %d of %s: %v", number, artifactID, err)
	}
	return id
}

func currentTies(t *testing.T, database *store.Store, address, kind string) []graphstore.Tuple {
	t.Helper()
	held, err := graphstore.CurrentOut(context.Background(), database.Pool, refs.BlockNodeKind, address, []string{kind})
	if err != nil {
		t.Fatalf("read the %s of %s: %v", kind, address, err)
	}
	return held
}

func requireDecidedBy(t *testing.T, database *store.Store, what, address, login string) graphstore.Tuple {
	t.Helper()
	return requireDecidedByNode(t, database, what, address, graphstore.KindPerson, login)
}

func requireDecidedByNode(t *testing.T, database *store.Store, what, address, kind, id string) graphstore.Tuple {
	t.Helper()
	held := currentTies(t, database, address, graphstore.TupleDecidedBy)
	if len(held) != 1 || held[0].ToKind != kind || held[0].ToID != id {
		var logins []string
		for _, tuple := range held {
			logins = append(logins, tuple.ToKind+":"+tuple.ToID)
		}
		t.Errorf("%s: the stored decided_by of %s is %+v, holding the login %v; want the writer %s:%s, whose credential the write proved",
			what, address, held, logins, kind, id)
		return graphstore.Tuple{}
	}
	return held[0]
}

const decidingSession = "session-0123456789abcdef"

func requireAgentWrite(t *testing.T, what string, response *httptest.ResponseRecorder, want int) {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), want)
	}
}

func requireSupertag(t *testing.T, database *store.Store, address, want string) {
	t.Helper()
	var supertag string
	if err := database.Pool.QueryRow(context.Background(),
		`select supertag from graph_nodes where kind = $1 and id = $2`, refs.BlockNodeKind, address).Scan(&supertag); err != nil {
		t.Fatalf("read the node of %s: %v", address, err)
	}
	if supertag != want {
		t.Errorf("the node of %s has the supertag %q, want %q", address, supertag, want)
	}
}

func requireValue(t *testing.T, database *store.Store, address, attribute, want string) {
	t.Helper()
	value, held, err := graphstore.CurrentValue(context.Background(), database.Pool, refs.BlockNodeKind, address, attribute)
	if err != nil {
		t.Fatalf("read %s of %s: %v", attribute, address, err)
	}
	if want == "" && held {
		t.Errorf("%s of %s holds %q, want it absent: its author recorded none", attribute, address, value)
	}
	if want != "" && (!held || value != want) {
		t.Errorf("%s of %s holds %q (held %t), want %q", attribute, address, value, held, want)
	}
}

func settleIssue(t *testing.T, documents *docs.Service, issueKey string) {
	t.Helper()
	if err := documents.SettleIssueDocuments(context.Background(), issueKey); err != nil {
		t.Fatalf("settle the documents of %s: %v", issueKey, err)
	}
}

func decisionNode(id, text string, attributes pmdoc.BlockValues) *pmdoc.Node {
	values := make(pmdoc.BlockValues, len(attributes))
	for name, value := range attributes {
		values[name] = value
	}
	attrs := pmdoc.Attrs{BlockID: pmdoc.Some(id), Block: values}
	return &pmdoc.Node{Type: "decision", Attrs: attrs, Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}},
	}}
}

func TestATieToAnotherIssueIsRefusedOnEveryWritePath(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	requirement := ":::requirement{#r1}\nA requirement.\n:::\n"
	titled := func(title string) model.Issue {
		response := createIssueRequest(t, handler, map[string]any{"project": "CORE", "title": title, "spec": requirement})
		if response.Code != http.StatusCreated {
			t.Fatalf("create the issue %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response)
	}
	other := titled("Another team's transport")
	issue := titled("Our storage engine")
	const foreignAsk = "33333333-3333-4333-8333-333333333333"
	fromAsk := "dispatch://" + other.Key + "/ask/" + foreignAsk
	shaped := "dispatch://" + other.Key + "/spec#b-r1"
	for _, tie := range []struct {
		attribute, value, markdown string
	}{
		{"from_ask", fromAsk, ":::decision{#d1 from_ask=\"" + fromAsk + "\"}\nWe chose theirs.\n:::\n"},
		{"shaped", shaped, ":::decision{#d1 shaped=\"" + shaped + "\"}\nWe chose theirs.\n:::\n"},
	} {
		t.Run(tie.attribute, func(t *testing.T) {
			names := []string{`"` + tie.attribute + `"`, tie.value, other.Key, issue.Key}
			expectRefusal(t, "an upload", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
				"name": "ties-" + tie.attribute + ".md", "content": tie.markdown,
			}, "alice"), http.StatusBadRequest, "INVALID_MARKDOWN", names...)
			expectRefusal(t, "an editor operation", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/spec/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": tie.markdown}},
			}, "alice"), http.StatusBadRequest, "INVALID_OP", names[:2]...)
			expectRefusal(t, "the issue's first document", createIssueRequest(t, handler, map[string]any{
				"project": "CORE", "title": "Quarterly hiring plan " + tie.attribute, "spec": tie.markdown,
			}), http.StatusBadRequest, "INVALID_MARKDOWN", names[:3]...)
		})
	}

	uploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
	browser := readDecisionDocument(t, database, issue.Key, "browser-md")
	own := "dispatch://" + issue.Key + "/spec#b-r1"
	peer := connectBrowserPeer(t, documents, browser.id)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, decisionNode("b1", "The browser ties elsewhere.", pmdoc.BlockValues{
			"from_ask": fromAsk, "shaped": []string{own, shaped},
		}))
		return nil
	})
	peer.barrier(t)
	settleIssue(t, documents, issue.Key)
	if latestVersion(t, database, browser.id).Number < 2 {
		t.Fatalf("settlement refused the browser's write, want it stored")
	}
	address := browser.address("b1")
	if held := currentTies(t, database, address, refs.TupleShaped); len(held) != 1 || held[0].ToID != issue.Key+"/spec#r1" {
		t.Errorf("the browser's decision states the shaped %+v, want its tie inside %s alone", held, issue.Key)
	}
	if held := currentTies(t, database, address, refs.TupleFromAsk); len(held) != 0 {
		t.Errorf("the browser's decision states the from_ask %+v, want none to an ask of %s", held, other.Key)
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from block_refs where artifact_id = $1 and block_id = 'b1' and (to_id = $2 or to_id like $3)
	`, browser.id, foreignAsk, other.Key+"/%").Scan(&rows); err != nil {
		t.Fatalf("count the browser's rows into %s: %v", other.Key, err)
	}
	if rows != 0 {
		t.Errorf("the browser's decision holds %d block_refs rows into %s, want none", rows, other.Key)
	}
	requireDecidedBy(t, database, "the browser's tied decision", address, "alice")
}

func connectPeerAs(t *testing.T, documentService *docs.Service, artifactID, login string) *syncedPeer {
	t.Helper()
	sockets := &servedSockets{finished: make(map[string]chan struct{})}
	server := httptest.NewServer(sockets.serve(documentService.ServeHTTP))
	testcleanup.Add(t, server.Close)
	peer := &syncedPeer{
		wsURL: "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID, sockets: sockets,
		headers: http.Header{"X-Dispatch-User": []string{login}}, artifactID: artifactID, doc: crdt.New(),
	}
	peer.connect(t)
	return peer
}

func requireTypedNode(t *testing.T, database *store.Store, what, address, want, toKind, toID string) {
	t.Helper()
	requireSupertag(t, database, address, want)
	if parents := currentTies(t, database, address, graphstore.TuplePartOf); len(parents) != 1 || parents[0].ToKind != toKind || parents[0].ToID != toID {
		t.Errorf("%s: %s states the part_of %+v, want one, to %s/%s", what, address, parents, toKind, toID)
	}
}

func TestADecisionInASettlementOfSeveralWritersNamesTheOneWhoWroteIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	uploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
	browser := readDecisionDocument(t, database, issue.Key, "browser-md")

	bob := connectPeerAs(t, documents, browser.id, "bob")
	testcleanup.Add(t, bob.close)
	alice := connectPeerAs(t, documents, browser.id, "alice")
	alice.appendParagraph(t, "Alice adds an unrelated line.")
	alice.barrier(t)
	alice.closeAndWait(t)
	bob.barrier(t)
	decision := decisionNode("b1", "Bob decides.", nil)
	decision.Children = append(decision.Children, &pmdoc.Node{Type: "reading", Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("g1")}, Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Bob reads his own decision."}}},
	}})
	bob.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, decision)
		return nil
	})
	bob.barrier(t)
	settleIssue(t, documents, issue.Key)

	settled := latestVersion(t, database, browser.id)
	var authors []string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(a->>'id' order by a->>'id'), '{}') from artifact_versions v, jsonb_array_elements(v.authors) a
		where v.artifact_id = $1 and v.number = $2
	`, browser.id, settled.Number).Scan(&authors); err != nil {
		t.Fatalf("read the settled version's authors: %v", err)
	}
	if !slices.Equal(authors, []string{"alice", "bob"}) {
		t.Fatalf("the settled version %d lists the authors %v, want alice and bob: the settlement of several writers this case needs", settled.Number, authors)
	}
	requireDecidedBy(t, database, "a settlement alice and bob both wrote", browser.address("b1"), "bob")
	if held := currentTies(t, database, browser.address("g1"), graphstore.TupleAuthoredBy); len(held) != 1 || held[0].ToKind != graphstore.KindPerson || held[0].ToID != "bob" {
		t.Errorf("the reading g1 states the authored_by %+v, want bob, who wrote it; the version lists alice first", held)
	}
}

func TestAReadingInAnAskBlockStandsUnderTheAskTheBlockShows(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	documents := deps.Docs.(*docs.Service)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createSpecIssue(t, handler, "CORE", "A spec.\n")
	t.Run("a browser's new ask block", func(t *testing.T) {
		uploadAs(t, handler, issue.Key, "browser.md", "Before.\n", "alice")
		browser := readDecisionDocument(t, database, issue.Key, "browser-md")
		writeBrowserDocument(t, documents, browser.id, "Before.\n\n::::ask{#a9 urgency=\"med\" multiple=\"false\"}\nShould we ship?\n\n- Ship: Release it\n- Hold: Wait\n\n"+
			":::reading{#g9}\nThe agent reads it as shipping.\n:::\n::::\n")
		settleIssue(t, documents, issue.Key)
		if latestVersion(t, database, browser.id).Number < 2 {
			t.Fatalf("settlement wrote no version of the browser's ask block")
		}
		var rows int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1`, browser.id).Scan(&rows); err != nil {
			t.Fatalf("count the browser document's asks: %v", err)
		}
		if rows != 0 {
			t.Fatalf("the browser's ask block holding a reading opened %d asks, want none: settlement flags it", rows)
		}
		requireTypedNode(t, database, "a reading in a new ask block that shows no ask", browser.address("g9"), refs.BlockSupertag, refs.BlockNodeKind, browser.address("a9"))
	})
}
