package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/blockwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func referenceRowsEdgeKinds() []string {
	return append(slices.Clone(blockwire.GraphEdgeKinds), pmdoc.LinkKinds()...)
}

var referenceRowsNodeKinds = []string{
	"artifact", "ask", "ask_block", "block", "comment", "comment_block", "component", "constraint", "interaction", "issue", "lens",
	"lens_block", "lens_kind", "message", "message_block", "page", "person", "result", "risk", "role", "session",
}

func referenceRowsQuery(reference, surface string) url.Values {
	return url.Values{
		"to": {reference}, "surface": {surface},
		"kind": {strings.Join(referenceRowsEdgeKinds(), ",")}, "node_kind": {strings.Join(referenceRowsNodeKinds, ",")},
	}
}

type referenceRowsReader struct {
	name         string
	readsPrivate bool
	get          func(t *testing.T, target string) *httptest.ResponseRecorder
}

func referenceRowsPerson(handler http.Handler, login string, readsPrivate bool) referenceRowsReader {
	return referenceRowsReader{name: login, readsPrivate: readsPrivate, get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return listRead(t, handler, target, listReadOptions{login: login, trees: true})
	}}
}

func referenceRowsSession(t *testing.T, rig *brokerTokenRig, name string, projects ...string) referenceRowsReader {
	t.Helper()
	caller := newBrokerCaller(t)
	token := "a-session-token-that-reads-the-list-" + strings.Join(projects, "-")
	rig.broker.Says(token, liveJobPublicToken(caller.jkt, projects...))
	return referenceRowsReader{name: name, readsPrivate: slices.Contains(projects, "PRIV"), get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.presenting(t, http.MethodGet, target, token, nil)
		request.Header.Set(displayTreesHeader, "1")
		return rig.serve(request)
	}}
}

type referenceRowsEdge struct {
	raw  json.RawMessage
	Kind string `json:"kind"`
	Node struct {
		Kind     string  `json:"kind"`
		ID       string  `json:"id"`
		Ref      string  `json:"ref"`
		Document string  `json:"document"`
		IssueKey *string `json:"issue_key"`
		Parent   *struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Ref  string `json:"ref"`
		} `json:"parent"`
	} `json:"node"`
	Excerpt *struct {
		Text     string          `json:"text"`
		TextTree json.RawMessage `json:"text_tree"`
	} `json:"excerpt"`
}

func decodeReferenceRowsEdges(t *testing.T, raws []json.RawMessage) []referenceRowsEdge {
	t.Helper()
	edges := make([]referenceRowsEdge, len(raws))
	for index, raw := range raws {
		if err := json.Unmarshal(raw, &edges[index]); err != nil {
			t.Fatalf("decode edge %d %s: %v", index, raw, err)
		}
		edges[index].raw = raw
	}
	return edges
}

func (edge referenceRowsEdge) name() string {
	return edge.Kind + " " + edge.Node.Kind + "/" + edge.Node.ID
}

func (edge referenceRowsEdge) blockItem() (kind, id, ref string, ok bool) {
	parent := edge.Node.Parent
	if edge.Node.Kind == "block" && edge.Node.Document == "" && parent != nil &&
		(parent.Kind == "ask" || parent.Kind == "comment" || parent.Kind == "message") {
		return parent.Kind, parent.ID, parent.Ref, true
	}
	return "", "", "", false
}

func (edge referenceRowsEdge) source() string {
	if edge.Node.Document != "" {
		return edge.Node.Document
	}
	if _, _, ref, ok := edge.blockItem(); ok && ref != "" {
		return ref
	}
	if edge.Node.Ref != "" {
		return edge.Node.Ref
	}
	return edge.Node.Kind + ":" + edge.Node.ID
}

type referenceRowsSource struct {
	Key   string `json:"key"`
	Nodes int    `json:"nodes"`
}

type referenceRowsList struct {
	edges   []referenceRowsEdge
	sources []referenceRowsSource
}

func referenceRowsOracle(whole []referenceRowsEdge, issue, surface string, withheld func(referenceRowsEdge) bool) referenceRowsList {
	edgeKinds := referenceRowsEdgeKinds()
	var order []string
	groups := map[string][]referenceRowsEdge{}
	nodes := map[string]map[string]bool{}
	for _, edge := range whole {
		if !slices.Contains(edgeKinds, edge.Kind) || !slices.Contains(referenceRowsNodeKinds, edge.Node.Kind) || withheld(edge) {
			continue
		}
		if surface == "details" {
			item := edge.Node.Kind
			if kind, _, _, ok := edge.blockItem(); ok {
				item = kind
			}
			if (item == "ask" || item == "comment" || item == "message") && edge.Node.IssueKey != nil && *edge.Node.IssueKey == issue {
				continue
			}
		}
		key := edge.source()
		if _, held := groups[key]; !held {
			order = append(order, key)
			nodes[key] = map[string]bool{}
		}
		groups[key] = append(groups[key], edge)
		nodes[key][edge.Node.Kind+":"+edge.Node.ID] = true
	}
	var list referenceRowsList
	for _, key := range order {
		for _, edge := range groups[key] {
			list.edges = append(list.edges, edge)
			list.sources = append(list.sources, referenceRowsSource{Key: key, Nodes: len(nodes[key])})
		}
	}
	return list
}

func referenceRowsWhole(t *testing.T, reader referenceRowsReader, reference string) (json.RawMessage, []referenceRowsEdge) {
	t.Helper()
	response := reader.get(t, "/api/v1/references?"+url.Values{"to": {reference}}.Encode())
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/references?to=%s as %s: status=%d body=%s", reference, reader.name, response.Code, response.Body.String())
	}
	whole := decodeBody[struct {
		Node  json.RawMessage   `json:"node"`
		Edges []json.RawMessage `json:"edges"`
	}](t, response)
	return whole.Node, decodeReferenceRowsEdges(t, whole.Edges)
}

type referenceRowsPage struct {
	Node    json.RawMessage       `json:"node"`
	Sources []referenceRowsSource `json:"sources"`
	More    bool                  `json:"more"`
	Items   []json.RawMessage     `json:"items"`
	Total   json.RawMessage       `json:"total"`
	Limit   int                   `json:"limit"`
	Offset  int                   `json:"offset"`
}

func readReferenceRowsPages(t *testing.T, reader referenceRowsReader, prefix string, query url.Values, limit int) []referenceRowsPage {
	t.Helper()
	size := limit
	if size == 0 {
		size = 20
	}
	var pages []referenceRowsPage
	for offset := 0; ; offset += size {
		paged := maps.Clone(query)
		paged.Set("offset", fmt.Sprint(offset))
		if limit != 0 {
			paged.Set("limit", fmt.Sprint(limit))
		}
		target := prefix + "/reference-rows?" + paged.Encode()
		response := reader.get(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, reader.name, response.Code, response.Body.String())
		}
		page := decodeBody[referenceRowsPage](t, response)
		if page.Limit != size || page.Offset != offset || string(page.Total) != "null" {
			t.Fatalf("GET %s answers limit %d, offset %d and total %s, want %d, %d and null", target, page.Limit, page.Offset, page.Total, size, offset)
		}
		pages = append(pages, page)
		if !page.More {
			return pages
		}
		if len(page.Items) != size {
			t.Fatalf("GET %s holds %d rows of %d and says more follow", target, len(page.Items), size)
		}
		if offset > 1000 {
			t.Fatalf("the pages of %s ran past %d rows", target, offset)
		}
	}
}

func requireReferenceRowsPages(t *testing.T, pages []referenceRowsPage, node json.RawMessage, want referenceRowsList, size int) []referenceRowsEdge {
	t.Helper()
	var joined []referenceRowsEdge
	for index, page := range pages {
		if !bytes.Equal(page.Node, node) {
			t.Errorf("page %d answers the node %s, the whole read %s", index, page.Node, node)
		}
		rows := decodeReferenceRowsEdges(t, page.Items)
		var sources []referenceRowsSource
		for at := range rows {
			place := len(joined) + at
			if place < len(want.sources) && !slices.Contains(sources, want.sources[place]) {
				sources = append(sources, want.sources[place])
			}
		}
		if !slices.Equal(page.Sources, sources) {
			t.Errorf("page %d names the sources %v; its rows are of %v", index, page.Sources, sources)
		}
		joined = append(joined, rows...)
	}
	if len(joined) != len(want.edges) {
		t.Fatalf("the pages joined hold %d rows\n  %s\nthe whole read's list holds %d\n  %s",
			len(joined), referenceRowsNames(joined), len(want.edges), referenceRowsNames(want.edges))
	}
	for index := range joined {
		if !bytes.Equal(joined[index].raw, want.edges[index].raw) {
			t.Errorf("row %d of the pages joined is\n  %s\nthe whole read's row %d is\n  %s", index, joined[index].raw, index, want.edges[index].raw)
		}
	}
	if len(want.edges) > 0 && len(pages) != (len(want.edges)+size-1)/size {
		t.Errorf("the list of %d rows took %d pages of %d", len(want.edges), len(pages), size)
	}
	return joined
}

func referenceRowsNames(edges []referenceRowsEdge) string {
	named := make([]string, len(edges))
	for index, edge := range edges {
		named[index] = edge.name()
	}
	return strings.Join(named, ", ")
}

func requireReferenceRowsRefused(t *testing.T, reader referenceRowsReader, target string, status int, code string) {
	t.Helper()
	for _, route := range []string{"/api/v2/reference-rows", "/api/v1/reference-rows", "/api/v2/reference-row-count", "/api/v1/reference-row-count"} {
		response := reader.get(t, route+"?"+referenceRowsQuery(target, "header").Encode())
		if got, _ := refusalOf(t, response); response.Code != status || got != code {
			t.Errorf("GET %s naming %q as %s: status=%d body=%s, want %d %s", route, target, reader.name, response.Code, response.Body.String(), status, code)
		}
	}
}

// The two routes, read over HTTP as two persons and two sessions the broker proved, with the
// page's kinds, at offsets 0, 20, 40 and on to the end of each surface's list, join to the
// surface's rows of the reader's own GET /api/v1/references answer with Dispatch-Trees: 1, less
// the rows whose source is in the private project PRIV for a reader who may not read it and, for
// every reader but alice, the rows of the comment reserved for her, its block's included, every
// byte of each row, its excerpt and its trees included; each page names the sources its rows are
// of, says that a row follows it on every page but the last, and answers the whole read's node;
// the pages of 40 at /api/v1 read the same; and the count is the rows the pages hold. A reply to
// the reserved comment is a row of every reader's pages, which names the reserved comment as its
// parent to alice alone: every other reader's row of it is the whole read's with no parent. A
// session whose list names PRIV reads the rows alice, who owns PRIV, reads but her own reserved
// comment, and a session whose list names no private project the rows bob, who may not read PRIV,
// reads.
// An issue of PRIV is 404 NOT_FOUND to a reader who may not read PRIV, as an issue that does not
// exist is to every reader, and the page answers it so having sent none of its statements over
// the links into the issue (pageStatement); each route answers it 200 to a reader of PRIV. A target
// that is no issue is 400 INVALID_REFERENCE.
//
// The seed is one issue cited, oldest first, by a document of 25 blocks, ten comments of another
// issue, five blocks of a second document and a third document between them, the third's blocks
// left unindexed so that the document itself is listed with the excerpt its index stored, which
// calls a footnote, a comment of an issue of PRIV among the ten, an issue of PRIV that is a child
// of it, three children of ACME, an issue it blocks, the issue's own two comments, ask and
// message, which the new page leaves out, two messages and an ask of the other issue, a comment
// reserved for its author, alice, whose block the whole read answers every reader, and a reply of
// alice's to it, its blocks left unindexed so that the reply itself is listed, which the whole read
// answers every reader with the reserved comment as its parent; the issue's spec is attached to it.
// PRIV is made private, owned by alice, once its issue and comment are written.
func TestReferencedByRouteAnswersEachSurfacesPages(t *testing.T) {
	t.Parallel()
	counter := &roundTrips{}
	rig := newBrokerTokenRigOn(t, testServerOptions{settle: time.Hour, tracer: counter})
	handler := rig.handler
	createReferenceAPIProject(t, handler, "ACME")
	createReferenceAPIProject(t, handler, "PRIV")
	issue := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue every link points at", "spec": "# Spec\n\nThe work.\n"}, "alice").Key
	reference := "dispatch://" + issue
	other := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Work beside it"}, "alice").Key
	privateIssue := createAdvancingIssue(t, handler, map[string]any{"project": "PRIV", "title": "Private work"}, "alice").Key

	paragraphs := func(name string, count int) string {
		var markdown strings.Builder
		markdown.WriteString("# " + name + "\n")
		for index := range count {
			fmt.Fprintf(&markdown, "\nPart %d of %s rests on %s.\n", index+1, name, reference)
		}
		return markdown.String()
	}
	design := createProjectDocument(t, handler, "ACME", "Design notes", paragraphs("Design notes", 25))
	var privateComment model.Comment
	for index := range 10 {
		createReferenceAPIComment(t, handler, other, fmt.Sprintf("Comment %d waits on %s.", index+1, reference))
		switch index {
		case 3:
			old := createProjectDocument(t, handler, "ACME", "Old notes",
				"# Old notes\n\nThe first draft named "+reference+" alone.[^draft]\n\n[^draft]: The draft predates the block index.\n")
			seedExec(t, rig.database, "leave the old notes' blocks unindexed", `delete from block_refs where artifact_id = $1`, old.ID)
		case 5:
			privateComment = createReferenceAPIComment(t, handler, privateIssue, "The private work rests on "+reference+".")
		case 6:
			createProjectDocument(t, handler, "ACME", "Second notes", paragraphs("Second notes", 5))
		}
	}
	privateChild := createAdvancingIssue(t, handler, map[string]any{"project": "PRIV", "title": "Private child", "parent": issue}, "alice").Key
	for index := range 3 {
		createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": fmt.Sprintf("Child %d", index+1), "parent": issue}, "alice")
	}
	createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Waits on it", "blocked_by": []string{issue}}, "alice")
	createReferenceAPIComment(t, handler, issue, "This issue, "+reference+", holds the plan.")
	createReferenceAPIComment(t, handler, issue, "And "+reference+" holds the risk.")
	createReferenceAPIAsk(t, handler, issue, "Should "+reference+" land first?")
	createSessionIssueMessage(t, handler, issue, "Decided in "+reference+".")
	createSessionIssueMessage(t, handler, other, "Blocked on "+reference+".")
	createSessionIssueMessage(t, handler, other, "Still blocked on "+reference+".")
	createReferenceAPIAsk(t, handler, other, "Does "+reference+" need a review?")
	reserved := createReferenceAPIComment(t, handler, other, "Alice keeps "+reference+" to herself.")
	reply := createThreadComment(t, handler, other, map[string]any{"body": "Bob reads " + reference + " all the same.", "reply_to": reserved.ID}, "alice")
	seedExec(t, rig.database, "leave the reply's blocks unindexed", `delete from comment_block_refs where comment_id = $1`, reply.ID)
	reserveForItsAuthor(t, rig.database, graphstore.KindComment, reserved.ID)
	statusComment := uuid.NewString()
	seedExec(t, rig.database, "a generated status comment that names "+privateIssue,
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, jsonb_build_object('kind', 'system', 'id', $3::text), $4)`,
		statusComment, other, contracts.DispatchStatusCommentActor,
		"Dispatch moved this issue because of its children.\n- "+privateIssue+" moved from `todo` to `done`\n\nIt rests on "+reference+".")
	seedExec(t, rig.database, "the status comment's mention of "+issue,
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`, statusComment, issue)
	seedExec(t, rig.database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)

	ofPrivateChild := func(edge referenceRowsEdge) bool { return edge.Node.Kind == "issue" && edge.Node.ID == privateChild }
	ofPrivateComment := func(edge referenceRowsEdge) bool {
		_, id, _, ok := edge.blockItem()
		return ok && id == privateComment.ID
	}
	ofReserved := func(edge referenceRowsEdge) bool {
		_, id, _, ok := edge.blockItem()
		return ok && id == reserved.ID
	}
	ofReply := func(edge referenceRowsEdge) bool { return edge.Node.Kind == "comment" && edge.Node.ID == reply.ID }
	withoutParent := func(t *testing.T, edge referenceRowsEdge) referenceRowsEdge {
		t.Helper()
		parent, err := json.Marshal(model.NodeParent{Kind: edge.Node.Parent.Kind, ID: edge.Node.Parent.ID, Ref: edge.Node.Parent.Ref})
		if err != nil {
			t.Fatalf("encode the parent of %s: %v", edge.name(), err)
		}
		named := append([]byte(`"parent":`), parent...)
		if held := bytes.Count(edge.raw, named); held != 1 {
			t.Fatalf("the row of %s holds %s %d times, want once: %s", edge.name(), named, held, edge.raw)
		}
		edge.raw = bytes.Replace(edge.raw, named, []byte(`"parent":null`), 1)
		edge.Node.Parent = nil
		return edge
	}
	alice, bob := referenceRowsPerson(handler, "alice", true), referenceRowsPerson(handler, "bob", false)
	listsPrivate := referenceRowsSession(t, rig, "a session whose list names PRIV", "PRIV")
	listsNone := referenceRowsSession(t, rig, "a session whose list names no private project")
	joined := map[string][]referenceRowsEdge{}
	for _, reader := range []referenceRowsReader{alice, bob, listsPrivate, listsNone} {
		node, whole := referenceRowsWhole(t, reader, reference)
		if !slices.ContainsFunc(whole, ofReserved) {
			t.Fatalf("the whole read as %s lists no block of the comment reserved for alice", reader.name)
		}
		if !slices.ContainsFunc(whole, func(edge referenceRowsEdge) bool {
			return edge.Kind == "mentions" && edge.Node.Kind == "artifact" && edge.Excerpt != nil && strings.Contains(edge.Excerpt.Text, "[^draft]")
		}) {
			t.Fatalf("the whole read as %s lists no document's own mention with the excerpt its index stored", reader.name)
		}
		if at := slices.IndexFunc(whole, ofReply); at < 0 || whole[at].Node.Parent == nil || whole[at].Node.Parent.ID != reserved.ID {
			t.Fatalf("the whole read as %s lists no row of the reply that names the comment reserved for alice as its parent", reader.name)
		}
		if at := slices.IndexFunc(whole, func(edge referenceRowsEdge) bool { return edge.Node.Kind == "comment" && edge.Node.ID == statusComment }); at < 0 ||
			bytes.Contains(whole[at].raw, []byte(privateIssue)) != reader.readsPrivate {
			t.Fatalf("the whole read as %s lists no row of the status comment that names %s only to a reader of PRIV", reader.name, privateIssue)
		}
		withheld := func(edge referenceRowsEdge) bool {
			return !reader.readsPrivate && (ofPrivateChild(edge) || ofPrivateComment(edge)) || reader.name != "alice" && ofReserved(edge)
		}
		for _, surface := range []string{"header", "details"} {
			t.Run(reader.name+"/"+surface, func(t *testing.T) {
				want := referenceRowsOracle(whole, issue, surface, withheld)
				if reader.name != "alice" {
					for index, edge := range want.edges {
						if ofReply(edge) {
							want.edges[index] = withoutParent(t, edge)
						}
					}
				}
				if len(want.edges) <= 40 {
					t.Fatalf("the seed lists %d rows on %s, want more than 40, so a page at 40 holds some", len(want.edges), surface)
				}
				if reader.readsPrivate {
					for _, private := range []func(referenceRowsEdge) bool{ofPrivateChild, ofPrivateComment} {
						if !slices.ContainsFunc(want.edges, private) {
							t.Fatalf("%s reads PRIV, and the list holds no row of one of its two sources: %s", reader.name, referenceRowsNames(want.edges))
						}
					}
				}
				query := referenceRowsQuery(reference, surface)
				pages := readReferenceRowsPages(t, reader, "/api/v2", query, 0)
				var rows []referenceRowsEdge
				for _, page := range pages {
					rows = append(rows, decodeReferenceRowsEdges(t, page.Items)...)
				}
				if at := slices.IndexFunc(rows, ofReply); at < 0 {
					t.Errorf("the %s pages as %s hold no row of the reply to the comment reserved for alice", surface, reader.name)
				} else if parent := rows[at].Node.Parent; reader.name == "alice" && (parent == nil || parent.Kind != "comment" || parent.ID != reserved.ID) ||
					reader.name != "alice" && parent != nil {
					t.Errorf("the %s row of the reply as %s names the parent %+v; want the comment reserved for alice, %s, to alice alone and no parent to any other reader",
						surface, reader.name, parent, reserved.ID)
				}
				joined[reader.name+"/"+surface] = requireReferenceRowsPages(t, pages, node, want, 20)

				byForty := readReferenceRowsPages(t, reader, "/api/v1", query, 40)
				requireReferenceRowsPages(t, byForty, node, want, 40)

				for _, prefix := range []string{"/api/v1", "/api/v2"} {
					target := prefix + "/reference-row-count?" + query.Encode()
					response := reader.get(t, target)
					if response.Code != http.StatusOK {
						t.Fatalf("GET %s as %s: status=%d body=%s", target, reader.name, response.Code, response.Body.String())
					}
					if count := decodeBody[struct {
						Count *int `json:"count"`
					}](t, response).Count; count == nil || *count != len(want.edges) {
						t.Errorf("GET %s as %s answers %s; the pages hold %d rows", target, reader.name, response.Body.String(), len(want.edges))
					}
				}
			})
		}
	}
	for _, surface := range []string{"header", "details"} {
		for _, pair := range []struct {
			session, person referenceRowsReader
		}{{listsPrivate, alice}, {listsNone, bob}} {
			person := slices.DeleteFunc(slices.Clone(joined[pair.person.name+"/"+surface]), ofReserved)
			if got, want := referenceRowsNames(joined[pair.session.name+"/"+surface]), referenceRowsNames(person); got != want {
				t.Errorf("%s reads the %s rows\n  %s\nand %s, but her reserved comment, reads\n  %s", pair.session.name, surface, got, pair.person.name, want)
			}
		}
	}

	t.Run("an issue the reader may not read", func(t *testing.T) {
		for _, reader := range []referenceRowsReader{bob, listsNone} {
			requireReferenceRowsRefused(t, reader, "dispatch://"+privateIssue, http.StatusNotFound, "NOT_FOUND")
		}
		counter.take()
		refused := "/api/v2/reference-rows?" + referenceRowsQuery("dispatch://"+privateIssue, "header").Encode()
		response := listRead(t, handler, refused, listReadOptions{login: "bob", trees: true, counted: true})
		statements := counter.take()
		if response.Code != http.StatusNotFound {
			t.Errorf("GET %s as bob, who may not read PRIV: status=%d body=%s, want 404", refused, response.Code, response.Body.String())
		}
		pageStatement := func(sql string) bool {
			return strings.HasPrefix(sql, "select kind, from_kind, from_id, ref_key from (") || strings.HasPrefix(sql, "select "+refs.EdgesTag)
		}
		if walked := slices.IndexFunc(statements, pageStatement); walked >= 0 {
			t.Errorf("GET %s as bob, who may not read PRIV, sent %.120q, a statement of the page over the links into the issue, before its 404",
				refused, statements[walked])
		}
		for _, reader := range []referenceRowsReader{alice, listsPrivate} {
			for _, route := range []string{"/api/v2/reference-rows", "/api/v2/reference-row-count"} {
				if response := reader.get(t, route+"?"+referenceRowsQuery("dispatch://"+privateIssue, "header").Encode()); response.Code != http.StatusOK {
					t.Errorf("GET %s of %s as %s, who reads PRIV: status=%d body=%s, want 200", route, privateIssue, reader.name, response.Code, response.Body.String())
				}
			}
		}
		for _, reader := range []referenceRowsReader{alice, bob, listsPrivate, listsNone} {
			requireReferenceRowsRefused(t, reader, "dispatch://ACME-404", http.StatusNotFound, "NOT_FOUND")
		}
	})

	t.Run("a target that is no issue", func(t *testing.T) {
		for _, target := range []string{"dispatch://ACME/artifact/" + design.Slug, "dispatch://" + issue + "/comment/" + reserved.ID, "no reference"} {
			requireReferenceRowsRefused(t, alice, target, http.StatusBadRequest, "INVALID_REFERENCE")
		}
	})
}

// The pages joined give each excerpt the footnote tree the whole read gives it: footnotes to the
// excerpts of the first 16 documents, in the whole read's order, among the excerpts cut from a
// document's block that call one (readGraphFootnotes, footnoteDocumentsMax), so each page reads the
// definitions of those of the 16 documents its rows cut from and no other. The seed is 20 documents
// whose block cites the issue in a sentence that calls a footnote the document defines outside the
// block, written one after the other, a comment of another issue that cites the issue after each,
// and a child issue after every third. The whole read lists them newest first, so the 16 are the
// last 16 documents written, whose excerpts' trees hold the call as a footnote_reference, and the
// first 4 written keep the tree of their stored text alone, which reads the call as text. A page
// read while a version of the newest document that drops its note's definition is written, once
// the route has read its reader's viewer and before it reads a row, answers that document's row
// byte for byte as the page before that version does, the call drawn as a footnote, since the
// version its rows are read at defines the note; the page read after that version draws the call
// as text, the control that the version changes the row.
func TestReferencedByPagesGiveFootnotesToTheExcerptsTheWholeReadGivesThem(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	var act func()
	hooks := &referenceReadHooks{afterViewer: func() {
		if armed.CompareAndSwap(true, false) {
			act()
		}
	}}
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, referenceReadHooks: hooks})
	createReferenceAPIProject(t, handler, "ACME")
	issue := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue the notes cite"}, "alice").Key
	reference := "dispatch://" + issue
	other := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Work beside it"}, "alice").Key
	const documents = 20
	var refs []string
	var newest model.Artifact
	for index := range documents {
		name := fmt.Sprintf("Footnoted %d", index)
		markdown := fmt.Sprintf("# %s\n\nThe plan of %s rests on a note.[^n%d]\n\n[^n%d]: The note of document %d.\n", name, reference, index, index, index)
		newest = createProjectDocument(t, handler, "ACME", name, markdown)
		refs = append(refs, "dispatch://ACME/artifact/"+newest.Slug)
		createReferenceAPIComment(t, handler, other, fmt.Sprintf("Comment %d waits on %s.", index, reference))
		if index%3 == 2 {
			createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": fmt.Sprintf("Child %d", index), "parent": issue}, "alice")
		}
	}
	reader := referenceRowsPerson(handler, "alice", true)
	node, whole := referenceRowsWhole(t, reader, reference)
	for _, surface := range []string{"header", "details"} {
		want := referenceRowsOracle(whole, issue, surface, func(referenceRowsEdge) bool { return false })
		for _, size := range []int{7, 20} {
			t.Run(fmt.Sprintf("%s/%d", surface, size), func(t *testing.T) {
				pages := readReferenceRowsPages(t, reader, "/api/v2", referenceRowsQuery(reference, surface), size)
				joined := requireReferenceRowsPages(t, pages, node, want, size)
				for index, document := range refs {
					at := slices.IndexFunc(joined, func(edge referenceRowsEdge) bool { return edge.Node.Document == document })
					if at < 0 {
						t.Fatalf("the pages hold no row of %s", document)
					}
					excerpt := joined[at].Excerpt
					if excerpt == nil || !strings.Contains(excerpt.Text, fmt.Sprintf("[^n%d]", index)) {
						t.Fatalf("the row of %s carries the excerpt %+v, want its sentence that calls its note", document, excerpt)
					}
					noted := bytes.Contains(excerpt.TextTree, []byte(`"footnote_reference"`))
					if want := index >= documents-footnoteDocumentsMax; noted != want {
						t.Errorf("the excerpt of %s, written %d of %d, draws its call as a footnote: %v, want %v: %s",
							document, index+1, documents, noted, want, excerpt.TextTree)
					}
				}
			})
		}
	}

	t.Run("a version written between the page's rows and its footnotes", func(t *testing.T) {
		document := refs[documents-1]
		query := referenceRowsQuery(reference, "header")
		query.Set("limit", "200")
		target := "/api/v2/reference-rows?" + query.Encode()
		rowOf := func(when string) referenceRowsEdge {
			t.Helper()
			response := reader.get(t, target)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s %s: status=%d body=%s", target, when, response.Code, response.Body.String())
			}
			rows := decodeReferenceRowsEdges(t, decodeBody[referenceRowsPage](t, response).Items)
			at := slices.IndexFunc(rows, func(edge referenceRowsEdge) bool { return edge.Node.Document == document })
			if at < 0 || rows[at].Excerpt == nil {
				t.Fatalf("GET %s %s holds no row of %s with an excerpt: %s", target, when, document, response.Body.String())
			}
			return rows[at]
		}
		noted := func(edge referenceRowsEdge) bool {
			return bytes.Contains(edge.Excerpt.TextTree, []byte(`"footnote_reference"`))
		}
		before := rowOf("before the version that drops the note's definition")
		if !noted(before) {
			t.Fatalf("control: the row of %s draws its call as text before the version that drops the note's definition: %s", document, before.raw)
		}
		act = func() {
			dropped := fmt.Sprintf("# Footnoted %d\n\nThe plan of %s rests on a note.[^n%d]\n", documents-1, reference, documents-1)
			if _, err := replaceDocumentText(database, deps.Docs, newest.ID, dropped, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("drop the note's definition from %s: %v", document, err)
			}
			if named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+newest.ID+"/versions",
				map[string]string{"summary": "The note dropped"}, "alice"); named.Code != http.StatusCreated {
				t.Fatalf("store the version that drops the note's definition: status=%d body=%s", named.Code, named.Body.String())
			}
		}
		armed.Store(true)
		during := rowOf("as a version that drops the note's definition is written once the route has read its viewer")
		if armed.Load() {
			t.Fatalf("GET %s ran nothing once it had read its viewer, so no version was written", target)
		}
		if after := rowOf("after the version that drops the note's definition"); noted(after) {
			t.Fatalf("control: the row of %s draws its call as a footnote after the version that drops the note's definition: %s", document, after.raw)
		}
		if !bytes.Equal(during.raw, before.raw) {
			t.Errorf("the row of %s read as a version that drops its note's definition is written is\n  %s\nthe row before that version, the version its rows are read at, is\n  %s",
				document, during.raw, before.raw)
		}
	})
}

// A person, a session and a role that each mention the issue in their own text are rows of the
// pages and of the count only for a reader whom access's own rule of that kind lets read the
// source, though the whole read lists each of them for every reader: dave, a restricted member on
// no project, for alice and bob, who are open members, and not for carol, a restricted member whom
// ACME's access list names (access.PersonClause); a session that acted in the private project PRIV
// for alice, who reads PRIV, and for neither bob nor carol (access.SessionClause); and a role of
// PRIV that no session holds for alice alone, since bob does not read PRIV and carol, who is not
// open, reads a role only through a session that holds it (access.RoleClause). A command-bar run
// of alice's, an interaction of going_runs that mentions the issue, is a row of her pages and her
// count, as the whole read lists it to her alone: it is read by its author's credential when that
// credential holds the person scope (refs' comparesCredential), and by no other reader. The whole
// read answers no restricted member, and it lists each of these sources but the run for every
// reader it answers, so carol's rows are the rows it answers alice, less those carol may not read.
func TestReferencedByRouteHoldsAPersonASessionAndARoleToAccessRuleOfEach(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "ACME")
	createReferenceAPIProject(t, handler, "PRIV")
	issue := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue a person, a session and a role cite"}, "alice").Key
	reference := "dispatch://" + issue
	const carol, dave = "carol@example.com", "dave@example.com"
	seedExec(t, database, "carol and dave, restricted members",
		`insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')`, carol, dave)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "ACME", access.PrincipalPerson, carol, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("name carol on ACME's access list: %v", err)
	}
	seedExec(t, database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedExec(t, database, "the sessions' projects filled", `insert into session_projects_filled default values`)
	seedExec(t, database, "a session that acted in PRIV", `insert into session_projects (session_id, project_key) values ('session-in-priv', 'PRIV')`)

	run := startCommandBarRun(t, handler, "alice")
	sources := []struct {
		kind, id, author string
		readers          map[string]bool
	}{
		{graphstore.KindPerson, dave, "", map[string]bool{"alice": true, "bob": true}},
		{graphstore.KindSession, "session-in-priv", "", map[string]bool{"alice": true}},
		{graphstore.KindRole, "legion-priv-planner", "", map[string]bool{"alice": true}},
		{graphstore.KindInteraction, run, "alice", map[string]bool{"alice": true}},
	}
	for index, source := range sources {
		if source.kind != graphstore.KindInteraction {
			seedExec(t, database, "the "+source.kind+" "+source.id, `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ($1, $2, $1, 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, source.kind, source.id)
		}
		seedExec(t, database, "the "+source.kind+" "+source.id+"'s mention of the issue", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at)
			values ($1, $2, 'issue', $3, 'mentions', now() + make_interval(secs => $4))`, source.kind, source.id, issue, index)
	}
	alice := referenceRowsPerson(handler, "alice", true)
	aliceNode, aliceWhole := referenceRowsWhole(t, alice, reference)
	for _, reader := range []referenceRowsReader{alice, referenceRowsPerson(handler, "bob", false), referenceRowsPerson(handler, carol, false)} {
		t.Run(reader.name, func(t *testing.T) {
			node, whole, wholeAs := aliceNode, aliceWhole, "alice"
			if reader.name != carol {
				node, whole = referenceRowsWhole(t, reader, reference)
				wholeAs = reader.name
			}
			cites := func(kind, id string) func(referenceRowsEdge) bool {
				return func(edge referenceRowsEdge) bool { return edge.Node.Kind == kind && edge.Node.ID == id }
			}
			withheld := func(edge referenceRowsEdge) bool {
				for _, source := range sources {
					if cites(source.kind, source.id)(edge) {
						return !source.readers[reader.name]
					}
				}
				return false
			}
			for _, source := range sources {
				if listed, want := slices.ContainsFunc(whole, cites(source.kind, source.id)), source.author == "" || source.author == wholeAs; listed != want {
					t.Fatalf("the whole read as %s lists a row of the %s %s: %v, want %v", wholeAs, source.kind, source.id, listed, want)
				}
			}
			for _, surface := range []string{"header", "details"} {
				query := referenceRowsQuery(reference, surface)
				pages := readReferenceRowsPages(t, reader, "/api/v2", query, 0)
				var rows []referenceRowsEdge
				for _, page := range pages {
					rows = append(rows, decodeReferenceRowsEdges(t, page.Items)...)
				}
				for _, source := range sources {
					if listed, want := slices.ContainsFunc(rows, cites(source.kind, source.id)), source.readers[reader.name]; listed != want {
						t.Errorf("the %s pages as %s hold a row of the %s %s: %v, want %v", surface, reader.name, source.kind, source.id, listed, want)
					}
				}
				want := referenceRowsOracle(whole, issue, surface, withheld)
				requireReferenceRowsPages(t, pages, node, want, 20)
				target := "/api/v2/reference-row-count?" + query.Encode()
				response := reader.get(t, target)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s", target, reader.name, response.Code, response.Body.String())
				}
				if count := decodeBody[struct {
					Count *int `json:"count"`
				}](t, response).Count; count == nil || *count != len(want.edges) {
					t.Errorf("GET %s as %s answers %s; the pages hold %d rows", target, reader.name, response.Body.String(), len(want.edges))
				}
			}
		})
	}
}

func referenceRowsParentFixture(t *testing.T, options testServerOptions) (http.Handler, *store.Store, Deps, string) {
	t.Helper()
	options.settle = time.Hour
	handler, database, deps := newTestServer(t, options)
	createReferenceAPIProject(t, handler, "ACME")
	createReferenceAPIProject(t, handler, "PRIV")
	for _, project := range []string{"ACME", "PRIV"} {
		for index := range 2 {
			createAdvancingIssue(t, handler, map[string]any{"project": project, "title": fmt.Sprintf("Issue %d of %s", index+1, project)}, "alice")
		}
	}
	seedExec(t, database, "each ACME issue's parent in PRIV", `update issues set parent_key = 'PRIV-' || number where project_key = 'ACME'`)
	for index := 3; index <= 4; index++ {
		createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": fmt.Sprintf("Issue %d of ACME", index)}, "alice")
	}
	seedExec(t, database, "ACME-3's parent ACME-4", `update issues set parent_key = 'ACME-4' where key = 'ACME-3'`)
	reserveForItsAuthor(t, database, graphstore.KindIssue, "ACME-4")
	seedExec(t, database, "ACME-2's and ACME-3's mentions of ACME-1",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values
			('issue', 'ACME-2', 'issue', 'ACME-1', 'mentions', now()), ('issue', 'ACME-3', 'issue', 'ACME-1', 'mentions', now())`)
	seedExec(t, database, "PRIV made private to alice", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedExec(t, database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, "carol@example.com")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, deps.Events, "ACME", access.PrincipalPerson, "carol@example.com", model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("name carol on ACME's access list: %v", err)
	}
	return handler, database, deps, "dispatch://ACME-1"
}

// A page names no issue its reader may not read: the listed issue's parent and a citing issue's
// parent, both in PRIV, are answered to alice, who reads PRIV, and to neither bob, an open member
// who does not, nor carol, a restricted member on ACME alone; nor is ACME-4, the parent reserved for
// alice, answered to either; and no node of the page names one of those issues as a parent or as
// the issue it belongs to.
func TestReferencedByRouteNamesNoIssueItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	handler, _, _, reference := referenceRowsParentFixture(t, testServerOptions{})
	unread := []string{"PRIV-1", "PRIV-2", "ACME-4"}
	for _, reader := range []struct {
		login   string
		parents map[string]string
	}{
		{"alice", map[string]string{"ACME-1": "PRIV-1", "ACME-2": "PRIV-2", "ACME-3": "ACME-4"}},
		{"bob", map[string]string{}},
		{"carol@example.com", map[string]string{}},
	} {
		read := referenceRowsPerson(handler, reader.login, false)
		for _, surface := range []string{"header", "details"} {
			pages := readReferenceRowsPages(t, read, "/api/v2", referenceRowsQuery(reference, surface), 0)
			if len(pages) != 1 {
				t.Fatalf("%s's %s list took %d pages, want 1", reader.login, surface, len(pages))
			}
			parents := map[string]string{}
			node := decodeAnswer[struct {
				ID       string  `json:"id"`
				IssueKey *string `json:"issue_key"`
				Parent   *struct {
					ID string `json:"id"`
				} `json:"parent"`
			}](t, pages[0].Node)
			named := []string{node.ID}
			if node.IssueKey != nil {
				named = append(named, *node.IssueKey)
			}
			if node.Parent != nil {
				parents[node.ID] = node.Parent.ID
			}
			for _, edge := range decodeReferenceRowsEdges(t, pages[0].Items) {
				if edge.Node.IssueKey != nil {
					named = append(named, *edge.Node.IssueKey)
				}
				if edge.Node.Parent == nil || edge.Node.Parent.Kind != "issue" {
					continue
				}
				named = append(named, edge.Node.Parent.ID)
				if edge.Node.Kind == "issue" {
					parents[edge.Node.ID] = edge.Node.Parent.ID
				}
			}
			for parent := range maps.Values(parents) {
				named = slices.DeleteFunc(named, func(key string) bool { return key == parent })
			}
			if !maps.Equal(parents, reader.parents) {
				t.Errorf("%s's %s page names the issues' parents %v, want %v", reader.login, surface, parents, reader.parents)
			}
			if reader.login == "alice" {
				continue
			}
			if named := slices.DeleteFunc(named, func(key string) bool { return !slices.Contains(unread, key) }); len(named) > 0 {
				t.Errorf("%s's %s page names %v, which it may not read", reader.login, surface, named)
			}
		}
	}
}

// A source in PRIV that cites ACME-1 adds one to the count of alice, who reads PRIV, on each surface
// at /api/v1 and /api/v2, and nothing to the count of bob, an open member who does not, nor of
// carol, a restricted member on ACME alone; and an issue of PRIV is 404 NOT_FOUND to carol on both
// routes, as an issue that does not exist is, and 200 to alice. A person that cites ACME-1 next,
// dana, a restricted member on PRIV alone, is a row of alice's and bob's pages, who are open, and
// adds one to their counts, and is neither on carol's pages nor in her count, as access's person
// clause holds a person to a reader that is not open by a project both see.
func TestReferencedByCountLeavesOutASourceItsReaderMayNotRead(t *testing.T) {
	t.Parallel()
	handler, database, deps, reference := referenceRowsParentFixture(t, testServerOptions{})
	const carol = "carol@example.com"
	var targets []string
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, surface := range []string{"header", "details"} {
			targets = append(targets, prefix+"/reference-row-count?"+referenceRowsQuery(reference, surface).Encode())
		}
	}
	count := func(login, target string) int {
		t.Helper()
		response := referenceRowsPerson(handler, login, false).get(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
		}
		answer := decodeBody[struct {
			Count *int `json:"count"`
		}](t, response)
		if answer.Count == nil {
			t.Fatalf("GET %s as %s answers no count: %s", target, login, response.Body.String())
		}
		return *answer.Count
	}
	readers := []struct {
		login string
		grows int
	}{{"alice", 1}, {"bob", 0}, {carol, 0}}
	before := map[string]int{}
	for _, reader := range readers {
		for _, target := range targets {
			read := count(reader.login, target)
			if read < 2 {
				t.Fatalf("GET %s as %s counts %d before the source in PRIV, want ACME-2 and ACME-3 among them", target, reader.login, read)
			}
			before[reader.login+" "+target] = read
		}
	}
	source := createAdvancingIssue(t, handler, map[string]any{"project": "PRIV", "title": "A source of ACME-1 in PRIV"}, "alice").Key
	seedExec(t, database, source+"'s mention of ACME-1",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ('issue', $1, 'issue', 'ACME-1', 'mentions', now())`, source)
	for _, reader := range readers {
		for _, target := range targets {
			counted := before[reader.login+" "+target]
			if got, want := count(reader.login, target), counted+reader.grows; got != want {
				t.Errorf("GET %s as %s counts %d once %s, an issue of PRIV, cites ACME-1, and %d before, want %d", target, reader.login, got, source, counted, want)
			}
			before[reader.login+" "+target] = counted + reader.grows
		}
	}
	const dana = "dana@example.com"
	seedMember(t, database, deps, dana, "restricted", "PRIV")
	seedExec(t, database, "dana's node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('person', $1, 'person', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`, dana)
	seedExec(t, database, "dana's mention of ACME-1",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ('person', $1, 'issue', 'ACME-1', 'mentions', now())`, dana)
	reads := map[string]bool{"alice": true, "bob": true, carol: false}
	for _, reader := range readers {
		grows := 0
		if reads[reader.login] {
			grows = 1
		}
		for _, target := range targets {
			counted := before[reader.login+" "+target]
			if got, want := count(reader.login, target), counted+grows; got != want {
				t.Errorf("GET %s as %s counts %d once dana, a person on PRIV alone, cites ACME-1, and %d before, want %d", target, reader.login, got, counted, want)
			}
		}
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			for _, surface := range []string{"header", "details"} {
				held := false
				for _, page := range readReferenceRowsPages(t, referenceRowsPerson(handler, reader.login, false), prefix, referenceRowsQuery(reference, surface), 0) {
					held = held || slices.ContainsFunc(decodeReferenceRowsEdges(t, page.Items), func(edge referenceRowsEdge) bool {
						return edge.Node.Kind == "person" && edge.Node.ID == dana
					})
				}
				if held != reads[reader.login] {
					t.Errorf("%s's %s pages at %s hold dana, a person on PRIV alone, %t; want %t", reader.login, surface, prefix, held, reads[reader.login])
				}
			}
		}
	}
	requireReferenceRowsRefused(t, referenceRowsPerson(handler, carol, false), "dispatch://PRIV-1", http.StatusNotFound, "NOT_FOUND")
	for _, route := range []string{"/api/v1/reference-rows", "/api/v2/reference-rows", "/api/v1/reference-row-count", "/api/v2/reference-row-count"} {
		target := route + "?" + referenceRowsQuery("dispatch://PRIV-1", "header").Encode()
		if response := referenceRowsPerson(handler, "alice", true).get(t, target); response.Code != http.StatusOK {
			t.Errorf("control: GET %s as alice, who owns PRIV: status=%d body=%s, want 200", target, response.Code, response.Body.String())
		}
	}
}

// The page and the count hold their rows to the grants of the snapshot they read their reader's
// viewer in: erin, whom PRIV's access list names, is taken off it once the route has read her viewer
// and before it reads any row, and an issue of PRIV that cites ACME-1 is written then, both
// committed on another connection. Each route answers her as it answers her before that change or
// as it answers her after it, never the new issue under the grant she lost; the answer alice, who
// owns PRIV, reads on the same route changes with it, the control that the issue is a row there.
func TestReferencedByRoutesHoldTheirRowsToTheGrantsOfTheirOwnSnapshot(t *testing.T) {
	t.Parallel()
	const erin = "erin@example.com"
	for _, route := range []string{"/api/v2/reference-rows", "/api/v1/reference-rows", "/api/v2/reference-row-count", "/api/v1/reference-row-count"} {
		t.Run(strings.TrimPrefix(route, "/api/"), func(t *testing.T) {
			t.Parallel()
			var armed, ran atomic.Bool
			var act func()
			hooks := &referenceReadHooks{afterViewer: func() {
				if armed.CompareAndSwap(true, false) {
					act()
					ran.Store(true)
				}
			}}
			handler, database, deps, reference := referenceRowsParentFixture(t, testServerOptions{referenceReadHooks: hooks})
			seedMember(t, database, deps, erin, "full", "PRIV")
			target := route + "?" + referenceRowsQuery(reference, "header").Encode()
			read := func(login string) string {
				t.Helper()
				response := referenceRowsPerson(handler, login, false).get(t, target)
				if response.Code != http.StatusOK {
					t.Fatalf("GET %s as %s: status=%d body=%s", target, login, response.Code, response.Body.String())
				}
				return response.Body.String()
			}
			before, ownerBefore := read(erin), read("alice")
			var source string
			act = func() {
				accessWrite(t, database, "take erin off PRIV's access list", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, "PRIV", access.PrincipalPerson, erin, model.Actor{Kind: "user", ID: "alice"})
					return err
				})
				source = createAdvancingIssue(t, handler, map[string]any{"project": "PRIV", "title": "Written once the viewer was read"}, "alice").Key
				seedExec(t, database, source+"'s mention of ACME-1",
					`insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at) values ('issue', $1, 'issue', 'ACME-1', 'mentions', now())`, source)
			}
			armed.Store(true)
			during := read(erin)
			if !ran.Load() {
				t.Fatalf("GET %s as %s ran nothing once it had read her viewer, so nothing was taken from her: %s", target, erin, during)
			}
			after := read(erin)
			if during != before && during != after {
				t.Errorf("GET %s as %s, who lost PRIV and gained %s once the route had read her viewer, answers\n  %s\nher answer before that is\n  %s\nand after it\n  %s",
					target, erin, source, during, before, after)
			}
			if owner := read("alice"); owner == ownerBefore {
				t.Fatalf("control: GET %s as alice, who owns PRIV, answers %s both before and after %s cites ACME-1", target, owner, source)
			}
		})
	}
}
