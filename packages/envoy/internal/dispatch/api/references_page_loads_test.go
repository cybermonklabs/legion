package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAV2ReferencesPageFailsOnlyWhereItHoldsANodeThatFailsToLoad holds an /api/v2 relation of an
// issue's references to its page: the relation decides which nodes it lists, and its total,
// before it loads any node, and then loads the nodes of the page it answers alone. A comment the
// issue links to, and then a comment that cites the issue, each get an author that is no actor, one
// at a time. Each page of the relation that holds the comment answers 500. Every other page of
// every relation, the pages at and past the total included, answers the bytes and ETag it answered
// before, so its total still counts the comment. The /api/v1 whole read and counts, which load
// every node, answer 500.
func TestAV2ReferencesPageFailsOnlyWhereItHoldsANodeThatFailsToLoad(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "PAGELOAD")
	issue := createReferenceAPIIssue(t, handler, "PAGELOAD")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "PAGELOAD", "title": "Its neighbour",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the neighbouring issue: status=%d body=%s", response.Code, response.Body.String())
	}
	other := decodeBody[model.Issue](t, response)
	document := uploadDocument(t, handler, "/api/v1/issues/"+other.Key, "linked.md", "# Linked\n\nA document the issue links to.\n").Artifact
	linked := createReferenceAPIComment(t, handler, other.Key, "A comment the issue links to.")
	second := createReferenceAPIComment(t, handler, other.Key, "Another comment the issue links to.")
	createReferenceAPIComment(t, handler, issue.Key, "It links dispatch://"+other.Key+"/comment/"+linked.ID+
		", dispatch://"+other.Key+"/comment/"+second.ID+" and dispatch://"+other.Key+"/artifact/"+document.Slug+".")
	var citing []string
	for index := range 3 {
		citing = append(citing, createReferenceAPIComment(t, handler, other.Key, "Citation "+strconv.Itoa(index)+" of dispatch://"+issue.Key+".").ID)
	}

	v1, v2 := "/api/v1/issues/"+issue.Key+"/references", "/api/v2/issues/"+issue.Key+"/references"
	send := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	type v2Page struct {
		relation, target string
		offset, limit    int
	}
	var pages []v2Page
	lists := map[string][]string{}
	for _, relation := range []struct {
		name  string
		total int
	}{{"links", 3}, {"members", 1}, {"linked_from", 3}} {
		whole := decodeBody[page[referenceRowV2]](t, send(v2+"?relation="+relation.name+"&limit=200"))
		if whole.Total != relation.total || len(whole.Items) != relation.total {
			t.Fatalf("the v2 %s of %s holds %d rows of a total of %d, want the fixture's %d", relation.name, issue.Key, len(whole.Items), whole.Total, relation.total)
		}
		for _, row := range whole.Items {
			lists[relation.name] = append(lists[relation.name], row.Node.ID)
		}
		window := func(offset, limit int) {
			target := v2 + "?relation=" + relation.name + "&offset=" + strconv.Itoa(offset) + "&limit=" + strconv.Itoa(limit)
			pages = append(pages, v2Page{relation: relation.name, target: target, offset: offset, limit: limit})
		}
		for offset := range relation.total {
			window(offset, 1)
		}
		window(0, 2)
		window(0, 200)
		window(relation.total, 1)
		window(relation.total+5, 50)
	}
	before := make([]*httptest.ResponseRecorder, len(pages))
	for index, paged := range pages {
		before[index] = send(paged.target)
		if before[index].Code != http.StatusOK {
			t.Fatalf("GET %s before any author is broken: status=%d body=%s", paged.target, before[index].Code, before[index].Body.String())
		}
	}

	for _, broken := range []struct {
		name, comment, relation string
	}{
		{"a comment the issue links to", linked.ID, "links"},
		{"a comment that cites the issue", citing[1], "linked_from"},
	} {
		at := slices.Index(lists[broken.relation], broken.comment)
		if at < 0 {
			t.Fatalf("the v2 %s lists no comment %s, so no page holds %s", broken.relation, broken.comment, broken.name)
		}
		restore := breakCommentAuthor(t, database, broken.comment)
		for _, read := range []string{v1, v1 + "?counts=only"} {
			if got := send(read); got.Code != http.StatusInternalServerError {
				t.Errorf("GET %s with the author of %s broken: status=%d body=%s, want 500", read, broken.name, got.Code, got.Body.String())
			}
		}
		held := 0
		for index, paged := range pages {
			got := send(paged.target)
			if paged.relation == broken.relation && paged.offset <= at && at < paged.offset+paged.limit {
				held++
				if got.Code != http.StatusInternalServerError {
					t.Errorf("GET %s holds %s, whose author is broken: status=%d body=%s, want 500", paged.target, broken.name, got.Code, got.Body.String())
				}
				continue
			}
			want := before[index]
			if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) || got.Header().Get("ETag") != want.Header().Get("ETag") {
				t.Errorf("GET %s holds no node whose author is broken, with that of %s broken: status=%d ETag %s body=%s; want 200, ETag %s and the bytes it answered before: %s",
					paged.target, broken.name, got.Code, got.Header().Get("ETag"), got.Body.String(), want.Header().Get("ETag"), want.Body.String())
			}
		}
		if held < 2 {
			t.Errorf("only %d pages hold %s, want at least its own page at limit 1 and the page at limit 200", held, broken.name)
		}
		past := decodeBody[page[referenceRowV2]](t, send(v2+"?relation="+broken.relation+"&offset=50"))
		if past.Total != len(lists[broken.relation]) || len(past.Items) != 0 {
			t.Errorf("the v2 %s past its end with the author of %s broken holds %d rows of a total of %d, want none of %d",
				broken.relation, broken.name, len(past.Items), past.Total, len(lists[broken.relation]))
		}
		restore()
	}
}

type heldPageLoad struct {
	written, opened, refused, restored error
}

// TestAV2ReferencesPageReadsItsListAndItsPageInOneReadOnlySnapshot holds an /api/v2 relation's
// read to one read-only REPEATABLE READ transaction. The read of a page that holds a comment
// citing the issue is held just before the statement that loads that comment, after the relation
// has admitted it and counted it. While it is held, another connection reserves the comment for
// bob, which a read that starts after it then answers without the comment, and the held
// transaction tries a write of its own, which Postgres refuses as one in a read-only transaction
// (SQLSTATE 25006). The page still answers alice the comment, the total and the bytes and ETag it
// answered before. The control is the same read in a READ COMMITTED transaction, held at the same
// statement while the same reservation is written: its loader no longer finds the comment it
// admitted, and the page fails, naming it.
func TestAV2ReferencesPageReadsItsListAndItsPageInOneReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	gate := storetest.NewStatementGate()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{tracer: gate})
	createReferenceAPIProject(t, handler, "PAGESNAP")
	issue := createReferenceAPIIssue(t, handler, "PAGESNAP")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "PAGESNAP", "title": "Its neighbour",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create the neighbouring issue: status=%d body=%s", response.Code, response.Body.String())
	}
	other := decodeBody[model.Issue](t, response)
	var citing []string
	for index := range 3 {
		citing = append(citing, createReferenceAPIComment(t, handler, other.Key, "Citation "+strconv.Itoa(index)+" of dispatch://"+issue.Key+".").ID)
	}
	held := citing[1]

	v2 := "/api/v2/issues/" + issue.Key + "/references?relation=linked_from"
	send := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	listed := func() []string {
		t.Helper()
		var ids []string
		for _, row := range decodeBody[page[referenceRowV2]](t, send(v2+"&limit=200")).Items {
			ids = append(ids, row.Node.ID)
		}
		return ids
	}
	ids := listed()
	offset := slices.Index(ids, held)
	if len(ids) != 3 || offset < 0 {
		t.Fatalf("the linked_from of %s lists %v, want the three citing comments", issue.Key, ids)
	}
	target := v2 + "&offset=" + strconv.Itoa(offset) + "&limit=1"
	before := send(target)
	if before.Code != http.StatusOK {
		t.Fatalf("GET %s before the comment is reserved: status=%d body=%s", target, before.Code, before.Body.String())
	}

	ctx := context.Background()
	var visibility, madeBy string
	if err := database.Pool.QueryRow(ctx, `select visibility, made_by::text from graph_nodes where kind = 'comment' and id = $1`, held).
		Scan(&visibility, &madeBy); err != nil {
		t.Fatalf("read the stored node of the comment %s: %v", held, err)
	}
	reserve := func() error {
		tag, err := database.Pool.Exec(ctx, `update graph_nodes set visibility = 'author', made_by = $2::jsonb where kind = 'comment' and id = $1`,
			held, `{"kind":"user","id":"bob"}`)
		if err == nil && tag.RowsAffected() != 1 {
			err = fmt.Errorf("reserved %d stored nodes of the comment %s, want its one", tag.RowsAffected(), held)
		}
		return err
	}
	loadsHeld := func(data pgx.TraceQueryStartData) bool {
		if !strings.Contains(data.SQL, "c.reply_to::text, c.replies_to_block, c.ask_id::text") || len(data.Args) == 0 {
			return false
		}
		loaded, isList := data.Args[0].([]string)
		return isList && slices.Contains(loaded, held)
	}
	rolledBack := func(what string) {
		t.Helper()
		select {
		case <-gate.RolledBack():
		default:
			t.Fatalf("%s did not roll back the transaction held at its page's loader", what)
		}
	}

	loads := make(chan heldPageLoad, 1)
	gate.Arm(loadsHeld, func(ctx context.Context, conn *pgx.Conn) {
		var load heldPageLoad
		load.written = reserve()
		if _, load.opened = conn.Exec(ctx, "savepoint read_only_probe"); load.opened == nil {
			_, load.refused = conn.Exec(ctx, "update issues set title = title where false")
			_, load.restored = conn.Exec(ctx, "rollback to savepoint read_only_probe")
		}
		loads <- load
	})
	during := send(target)
	var load heldPageLoad
	select {
	case load = <-loads:
	default:
		t.Fatalf("GET %s never loaded the comment %s, so nothing was written while it read", target, held)
	}
	rolledBack("GET " + target)
	if load.written != nil || load.opened != nil || load.restored != nil {
		t.Fatalf("reserve the comment %s while the page was held: %v; open and restore the probe's savepoint: %v, %v", held, load.written, load.opened, load.restored)
	}
	if !store.ReadSQLState(load.refused).Is(pgerrcode.ReadOnlySQLTransaction) {
		t.Errorf("a write in the page's transaction answered %v, want SQLSTATE %s, read_only_sql_transaction", load.refused, pgerrcode.ReadOnlySQLTransaction)
	}
	if during.Code != http.StatusOK || !bytes.Equal(during.Body.Bytes(), before.Body.Bytes()) || during.Header().Get("ETag") != before.Header().Get("ETag") {
		t.Errorf("GET %s while %s was reserved under it: status=%d ETag %s body=%s; want 200, ETag %s and the bytes of its snapshot: %s",
			target, held, during.Code, during.Header().Get("ETag"), during.Body.String(), before.Header().Get("ETag"), before.Body.String())
	}
	if after := listed(); len(after) != 2 || slices.Contains(after, held) {
		t.Fatalf("a read after the reservation lists %v, want the two comments other than %s, so the reservation changes nothing a read can see", after, held)
	}

	tag, err := database.Pool.Exec(ctx, `update graph_nodes set visibility = $2, made_by = $3::jsonb where kind = 'comment' and id = $1`, held, visibility, madeBy)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("restore the stored node of the comment %s to %s, made by %s: %v (%d rows)", held, visibility, madeBy, err, tag.RowsAffected())
	}
	if restored := listed(); len(restored) != 3 || !slices.Contains(restored, held) {
		t.Fatalf("a read after the reservation is taken back lists %v, want the three citing comments, so the control starts from the original node", restored)
	}
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	refused := httptest.NewRecorder()
	who, admitted := served.actingReader(refused, withAdmittedCaller(t, served, request))
	if !admitted {
		t.Fatalf("resolve alice as the reader of %s: status=%d body=%s", target, refused.Code, refused.Body.String())
	}
	who, err = served.graphReader(request.Context(), who)
	if err != nil {
		t.Fatalf("resolve alice's viewer: %v", err)
	}
	written := make(chan error, 1)
	gate.Arm(loadsHeld, func(context.Context, *pgx.Conn) { written <- reserve() })
	control := served.inClosureReadWith(ctx, pgx.TxOptions{}, func(ctx context.Context, q store.Queryer) error {
		_, _, err := refs.ClosurePage(ctx, q, who, issue.Key, refs.RelationLinkedFrom, offset, 1, deps.Origins)
		return err
	})
	select {
	case err := <-written:
		if err != nil {
			t.Fatalf("reserve the comment %s while the control was held: %v", held, err)
		}
	default:
		t.Fatalf("the READ COMMITTED control never loaded the comment %s, so it checks nothing", held)
	}
	rolledBack("the READ COMMITTED control")
	if control == nil || !strings.Contains(control.Error(), held) || !strings.Contains(control.Error(), "loads as no node") {
		t.Errorf("the page read under READ COMMITTED while %s was reserved answered %v, want the error that its admitted comment loads as no node", held, control)
	}
}
