//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/refs/refsindex"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
)

// TestTheStoreHoldsNodesAndAppendedTuples is this half of the check
// c-store-tuples: one write through the real write path, read back out of the node and tuple
// store. The other half, the facts a resolved role holder states - the `held_by` tuple, its
// retraction with the earlier claim still in the history, and the session `part_of` the role it
// claimed - is the test of the same name in internal/dispatch/outbox, which drives the
// publisher's record with an injected claim store: the claim lives in Envoy's role bucket, which
// no request of this package reaches.
//
// What this half reads:
//
//   - the node a comment create stored, its supertag and its attribute values, with the time,
//     the actor and the id of the event that same transaction appended; every tuple that
//     transaction appended, attributes and relations alike, is read with no `to_kind` filter,
//     its cause is that event's own id, and the test fails on any that is not, naming a
//     base-attribute tuple whose cause reads 0;
//   - a deleted block's node kept, its `state` moved to `gone` by the one state tuple it has, and
//     no node row deleted, across two versions the block index wrote;
//   - every node the run wrote carrying `visibility` and carrying `state`, read as the tuples
//     they are and not as the row's columns, after the run's last write, but for a document's
//     block, whose visibility its document's tuple alone carries, and whose state its row alone
//     carries until a version drops it;
//   - a `person`, a `role`, a `session` and a page node resolved through the one reader every
//     kind uses (refs.Node), each by what names it: the canonical login, the topic token, the
//     session id, and the role the page hangs under;
//   - the refusal of a backlink count for a kind the backlink arms map does not declare;
//   - the tuple table read through the column list `graph_edges` declares, mapped by position,
//     one rendered row of the view compared column by column with the tuple under it;
//   - the alias a credential that proved both a session and its person leaves, which is the one
//     row of c-person-graph's identity table no shell driver can present: the broker's token
//     signs a DPoP proof per request, so the driver carries every other row and this test
//     carries this one.
func TestTheStoreHoldsNodesAndAppendedTuples(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	issue := apitest.CreateSpecIssue(t, handler, "CORE", "A paragraph of the spec.\n")
	const writer = "019a1c0b-1111-7000-8000-000000000001"

	response := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{
			"body":  "One write through the real write path.",
			"actor": map[string]string{"kind": "session", "id": writer},
		}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	written := apitest.DecodeBody[model.Comment](t, response)

	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, "comment", written.ID)
	if err != nil || !held {
		t.Fatalf("read the comment's node: held=%t err=%v", held, err)
	}
	event := apitest.CommentCreatedEvent(t, database, written.ID)
	switch {
	case node.Type.Supertag() != "comment":
		t.Fatalf("the node's supertag is %q, want comment", node.Type.Supertag())
	case node.Visibility != graphstore.VisibilityProject || node.State != graphstore.StateLive:
		t.Fatalf("the node is %s/%s, want %s/%s", node.Visibility, node.State,
			graphstore.VisibilityProject, graphstore.StateLive)
	case !node.MadeAt.Equal(written.CreatedAt):
		t.Fatalf("the node was made at %s, and its record at %s", node.MadeAt, written.CreatedAt)
	case !node.MadeBy.SameAs(model.Actor{Kind: "session", ID: writer}):
		t.Fatalf("the node was made by %+v, want the session that wrote it", node.MadeBy)
	case node.SourceEvent != event:
		t.Fatalf("the node's cause is event %d, want %d", node.SourceEvent, event)
	}

	for attribute, want := range map[string]string{
		"visibility": graphstore.VisibilityProject, "state": graphstore.StateLive,
	} {
		value, ok, err := graphstoretest.CurrentValue(ctx, database.Pool, "comment", written.ID, attribute)
		if err != nil || !ok || value != want {
			t.Fatalf("the node's %s reads %q (held %t, err %v), want %q", attribute, value, ok, err, want)
		}
	}
	tuples := apitest.TuplesTheWriteAppended(t, database, "comment", written.ID)
	commentAttributes := map[string]bool{}
	commentRelations := 0
	for _, tuple := range tuples {
		baseAttribute := tuple.ToKind == graphstore.KindValue &&
			(tuple.Name() == "visibility" || tuple.Name() == "state")
		switch {
		case baseAttribute && tuple.SourceEvent == graphstore.NoEvent:
			t.Errorf("the %s base-attribute tuple of %s %s reads cause 0, the sentinel, and not the write's own event %d",
				tuple.Name(), tuple.FromKind, tuple.FromID, event)
		case tuple.SourceEvent != event:
			t.Errorf("the %s tuple of %s %s (%s %q) carries cause %d, want the write's own event %d",
				tuple.Name(), tuple.FromKind, tuple.FromID, tuple.ToKind, tuple.ToID, tuple.SourceEvent, event)
		}
		if !tuple.At.Equal(written.CreatedAt) {
			t.Errorf("the %s tuple of %s %s is stated at %s, and the record at %s",
				tuple.Name(), tuple.FromKind, tuple.FromID, tuple.At, written.CreatedAt)
		}
		if tuple.FromKind != "comment" || tuple.FromID != written.ID {
			continue
		}
		if baseAttribute {
			commentAttributes[tuple.Name()] = true
		} else if tuple.ToKind != graphstore.KindValue {
			commentRelations++
		}
	}
	if !commentAttributes["visibility"] || !commentAttributes["state"] || commentRelations == 0 {
		t.Fatalf("of the %d tuples the write appended, the comment's visibility is among them %t, its state %t, and %d are relations of it: want both base attributes and a relation",
			len(tuples), commentAttributes["visibility"], commentAttributes["state"], commentRelations)
	}
	if authored := tupleTo(tuples, graphstore.TupleAuthoredBy); authored != "session:"+writer {
		t.Fatalf("the comment is authored by %q, want the session that wrote it", authored)
	}

	const (
		person  = "alice@example.com"
		role    = "store-tuples-reader"
		session = "019a1c0b-2222-7000-8000-000000000002"
	)
	apitest.WriteAgentNodes(t, database, person, role, session)
	for _, named := range []struct{ kind, id string }{
		{graphstore.KindPerson, model.CanonicalLogin("  Alice@Example.com  ")},
		{graphstore.KindRole, role},
		{graphstore.KindSession, session},
		{graphstore.KindPage, graphstore.RolePageID(role)},
	} {
		read, found, err := refs.Node(ctx, database.Pool, apitest.RecordedReader(t, database.Pool, model.Actor{Kind: "user", ID: "alice"}),
			named.kind, named.id, false)
		if err != nil || !found {
			t.Fatalf("the one reader answers no %s node for %q: found=%t err=%v",
				named.kind, named.id, found, err)
		}
		if read.Kind != named.kind || read.ID != named.id {
			t.Fatalf("the reader answered %s %s for %s %s", read.Kind, read.ID, named.kind, named.id)
		}
	}

	requireADeletedBlockStaysGone(t, database, issue.Key, issue.PrimaryArtifactID)

	nodes := writtenNodes(t, database)
	for _, kind := range []string{graphstore.KindPerson, graphstore.KindRole, graphstore.KindSession,
		graphstore.KindPage, "comment", "block"} {
		if !slices.ContainsFunc(nodes, func(node graphstore.Node) bool { return node.Type.Kind() == kind }) {
			t.Fatalf("the run wrote no %s node, so the loop below reads none of that kind", kind)
		}
	}
	ofDocument := func(held graphstore.Node) bool {
		document, _, _ := strings.Cut(held.ID, "#")
		return held.Type.Kind() == refs.BlockNodeKind && slices.ContainsFunc(nodes, func(node graphstore.Node) bool {
			return node.Type.Kind() == graphstore.KindArtifact && node.ID == document
		})
	}
	if !slices.ContainsFunc(nodes, ofDocument) {
		t.Fatal("the run wrote no block of a document, so the loop below reads none")
	}
	for _, held := range nodes {
		if held.Visibility == "" || held.State == "" {
			t.Fatalf("%s %s carries visibility %q and state %q", held.Type.Kind(), held.ID,
				held.Visibility, held.State)
		}
		attributes := []string{graphstore.AttributeVisibility, graphstore.AttributeState}
		if ofDocument(held) {
			attributes = append(attributes, graphstore.AttributeProject)
		}
		for _, attribute := range attributes {
			value, ok, err := graphstoretest.CurrentValue(ctx, database.Pool, held.Type.Kind(), held.ID, attribute)
			if err != nil {
				t.Fatalf("read the %s of %s %s: %v", attribute, held.Type.Kind(), held.ID, err)
			}
			want := !ofDocument(held) || attribute == graphstore.AttributeState && held.State != graphstore.StateLive
			if ok != want || want && value == "" {
				t.Fatalf("%s %s states its %s: %t (%q), want %t, since a block leaves out what its document states",
					held.Type.Kind(), held.ID, attribute, ok, value, want)
			}
		}
	}

	if counts, err := refs.BacklinkCounts(ctx, database.Pool, model.Actor{Kind: "user", ID: "alice"},
		"supertag", []string{"block"}, nil); err == nil {
		t.Errorf("a backlink count of the undeclared kind supertag answered %v and no refusal", counts)
	}

	requireViewColumnsOverTuples(t, database, written.ID)

	requireProvedSessionAlias(t, database, written.IssueKey, person)
}

func tupleTo(tuples []graphstore.Tuple, kind string) string {
	for _, tuple := range tuples {
		if tuple.Name() == kind {
			return tuple.ToKind + ":" + tuple.ToID
		}
	}
	return ""
}

func writtenNodes(t *testing.T, database *store.Store) []graphstore.Node {
	t.Helper()
	var nodes []graphstore.Node
	rows, err := database.Pool.Query(context.Background(), `select distinct kind from graph_nodes`)
	if err != nil {
		t.Fatalf("read the kinds the store holds: %v", err)
	}
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			rows.Close()
			t.Fatalf("scan a kind: %v", err)
		}
		kinds = append(kinds, kind)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the kinds the store holds: %v", err)
	}
	for _, kind := range kinds {
		ctx := context.Background()
		var held []graphstore.Node
		var err error
		switch kind {
		case schemanodes.KindSupertag:
			held, err = graphstore.NodesOfKind[schemanodes.SupertagAttributes](ctx, database.Pool, kind)
		case schemanodes.KindAttribute:
			held, err = graphstore.NodesOfKind[schemanodes.AttributeAttributes](ctx, database.Pool, kind)
		default:
			var rows pgx.Rows
			rows, err = database.Pool.Query(ctx, `select `+graphstore.NodeColumnsOf(`n`)+` from graph_nodes n where n.kind = $1`, kind)
			if err == nil {
				held, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (graphstore.Node, error) { return graphstore.ScanAnyNode(row) })
			}
		}
		if err != nil {
			t.Fatalf("read the %s nodes: %v", kind, err)
		}
		nodes = append(nodes, held...)
	}
	return nodes
}

func requireADeletedBlockStaysGone(t *testing.T, database *store.Store, issueKey, artifactID string) {
	t.Helper()
	ctx := context.Background()
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`,
		artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the document's address: %v", err)
	}
	const keptText, droppedText = "A block both versions hold.", "A block the second version drops."
	both := "# Kept\n\n" + keptText + "\n\n" + droppedText + "\n"
	block := func(markdown, id, text string) pmdoc.BlockOffset {
		from := strings.Index(markdown, text)
		return pmdoc.BlockOffset{ID: id, Type: "paragraph", From: from, To: from + len(text)}
	}
	index := func(version int, markdown string, blocks ...pmdoc.BlockOffset) {
		t.Helper()
		apitest.InsertEventAt(t, database, issueKey, "test.version", model.Actor{Kind: "user", ID: "alice"}, map[string]int{"version": version}, time.Now().UTC())
		event := apitest.LastEventID(t, database)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the index of version %d: %v", version, err)
		}
		defer tx.Rollback(ctx)
		_, won, written, err := refsindex.IndexBlocks(ctx, tx, versions.HeadForm, artifactID, version, time.Now().UTC(), markdown, blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
		if err != nil {
			t.Fatalf("index version %d: %v", version, err)
		}
		if !won {
			t.Fatalf("the index of version %d lost the fence, so it wrote nothing", version)
		}
		if err := graphstore.Caused(ctx, tx, written, event); err != nil {
			t.Fatalf("append what version %d stated: %v", version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the index of version %d: %v", version, err)
		}
	}
	countNodes := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes`).Scan(&count); err != nil {
			t.Fatalf("count the store's nodes: %v", err)
		}
		return count
	}
	index(900, both, block(both, "kept", keptText), block(both, "dropped", droppedText))
	before := countNodes()
	kept := "# Kept\n\n" + keptText + "\n"
	index(901, kept, block(kept, "kept", keptText))
	if after := countNodes(); after != before {
		t.Errorf("the store held %d nodes before the version that dropped a block and %d after it, want the same: a drop deletes no node row",
			before, after)
	}

	dropped := refKey + "#dropped"
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, "block", dropped)
	if err != nil {
		t.Fatalf("read the dropped block's node: %v", err)
	}
	if !held {
		t.Fatalf("the dropped block %s has no node row: the drop deleted it rather than stating it gone", dropped)
	}
	if node.State != graphstore.StateGone {
		t.Errorf("the dropped block's node row reads state %q, want %q", node.State, graphstore.StateGone)
	}
	if state, ok, err := graphstoretest.CurrentValue(ctx, database.Pool, "block", dropped, "state"); err != nil {
		t.Fatalf("read the dropped block's state: %v", err)
	} else if !ok || state != graphstore.StateGone {
		t.Errorf("the dropped block's state tuple reads %q (held %t), want %q", state, ok, graphstore.StateGone)
	}
	history, err := graphstore.History(ctx, database.Pool, "block", dropped, "state")
	if err != nil {
		t.Fatalf("read the dropped block's state history: %v", err)
	}
	var states []string
	for _, tuple := range history {
		states = append(states, tuple.ToID)
	}
	if want := []string{graphstore.StateGone}; !slices.Equal(states, want) {
		t.Errorf("the dropped block's state history reads %v, want %v: the first write of a block states no state", states, want)
	}
	if kept, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, "block", refKey+"#kept"); err != nil || !held || kept.State != graphstore.StateLive {
		t.Errorf("the kept block's row reads the state %q (held %t, %v), want %q", kept.State, held, err, graphstore.StateLive)
	}
}

var tupleUnderTheView = []string{"from_kind", "from_id", "kind", "to_kind", "to_id", "at", "legacy_source_seq"}

var viewColumnsOverNoTuple = []string{"dependency_kind"}

func requireViewColumnsOverTuples(t *testing.T, database *store.Store, comment string) {
	t.Helper()
	ctx := context.Background()
	view := relationColumns(t, database, "graph_edges")
	tuple := relationColumns(t, database, "graph_tuples")
	if len(view) != len(tupleUnderTheView)+len(viewColumnsOverNoTuple) || !slices.Equal(view[len(tupleUnderTheView):], viewColumnsOverNoTuple) {
		t.Fatalf("graph_edges declares %v, and %v are the tuple columns under it, then %v, which the tuple arm renders null: a column of the view has no column of the tuple under it",
			view, tupleUnderTheView, viewColumnsOverNoTuple)
	}
	for position, column := range tupleUnderTheView {
		if !slices.Contains(tuple, column) {
			t.Fatalf("graph_edges declares %s and graph_tuples holds no %s under it", view[position], column)
		}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the tuple arm: %v", err)
	}
	defer tx.Rollback(ctx)
	const target = "POSITION-1/spec"
	var seq int64
	if err := tx.QueryRow(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('comment', $1, 'anchored_to', 'artifact', $2, '2001-02-03 04:05:06.789+00', '{}'::jsonb, 0, 424242, true)
		returning seq
	`, comment, target).Scan(&seq); err != nil {
		t.Fatalf("append the tuple the arm renders: %v", err)
	}
	rendered, names := oneRow(t, tx, `
		select * from graph_edges where $1 in (from_kind, from_id, kind, to_kind, to_id)
	`, target)
	if !slices.Equal(names, view) {
		t.Fatalf("a row of graph_edges names its columns %v, and the view declares %v", names, view)
	}
	stated, _ := oneRow(t, tx, `select `+strings.Join(tupleUnderTheView, ", ")+` from graph_tuples where seq = $1`, seq)
	for position, column := range tupleUnderTheView {
		if !sameColumnValue(rendered[position], stated[position]) {
			t.Errorf("graph_edges' %s (column %d) renders %v, and the tuple's %s under it holds %v",
				view[position], position+1, rendered[position], column, stated[position])
		}
	}
	for offset, column := range viewColumnsOverNoTuple {
		if position := len(tupleUnderTheView) + offset; rendered[position] != nil {
			t.Errorf("graph_edges' %s (column %d) renders %v on the tuple arm, want null: no column of the tuple is under it",
				column, position+1, rendered[position])
		}
	}
}

func oneRow(t *testing.T, tx pgx.Tx, sql string, args ...any) ([]any, []string) {
	t.Helper()
	rows, err := tx.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("read %s: %v", strings.Join(strings.Fields(sql), " "), err)
	}
	defer rows.Close()
	var values [][]any
	for rows.Next() {
		row, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of %s: %v", strings.Join(strings.Fields(sql), " "), err)
		}
		values = append(values, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", strings.Join(strings.Fields(sql), " "), err)
	}
	if len(values) != 1 {
		t.Fatalf("%s answered %d rows, want one", strings.Join(strings.Fields(sql), " "), len(values))
	}
	names := make([]string, 0, len(rows.FieldDescriptions()))
	for _, field := range rows.FieldDescriptions() {
		names = append(names, field.Name)
	}
	return values[0], names
}

func sameColumnValue(a, b any) bool {
	if at, isTime := a.(time.Time); isTime {
		bt, also := b.(time.Time)
		return also && at.Equal(bt)
	}
	return reflect.DeepEqual(a, b)
}

func relationColumns(t *testing.T, database *store.Store, relation string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select attname from pg_attribute
		where attrelid = $1::regclass and attnum > 0 and not attisdropped
		order by attnum
	`, relation)
	if err != nil {
		t.Fatalf("read the columns of %s: %v", relation, err)
	}
	defer rows.Close()
	var columns []string
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			t.Fatalf("scan a column of %s: %v", relation, err)
		}
		columns = append(columns, column)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the columns of %s: %v", relation, err)
	}
	return columns
}

func requireProvedSessionAlias(t *testing.T, database *store.Store, issue *string, person string) {
	t.Helper()
	ctx := context.Background()
	const proved = "019a1c0b-3333-7000-8000-000000000003"
	const claimed = "019a1c0b-4444-7000-8000-000000000004"
	owner := person
	brokered := model.Actor{
		Kind: "session", ID: proved, Owner: &owner,
		Credential: &model.Credential{Scopes: model.Scopes, Session: proved},
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/X/comments", nil)
	served := &api.ServerForTest{Server: &core.Server{Deps: core.Deps{Store: database}}}
	actor, err := api.ServerBearerSessionActorForTest(served, request, brokered, nil)
	if err != nil {
		t.Fatalf("resolve the broker-issued credential: %v", err)
	}
	if actor.Act == nil || actor.Act.Session != proved {
		t.Fatalf("the actor records %+v, want an act naming the session the credential proved", actor.Act)
	}
	personal := model.Actor{Owner: &owner, Credential: &model.Credential{Scopes: model.Scopes, TokenID: "t-1"}}
	claimedActor, err := api.ServerBearerSessionActorForTest(served, request,
		model.Actor{Kind: "session", Owner: personal.Owner, Credential: personal.Credential},
		&model.Actor{Kind: "session", ID: claimed})
	if err != nil {
		t.Fatalf("resolve the personal token: %v", err)
	}
	if claimedActor.Act != nil {
		t.Fatalf("a session the body named carries %+v, want no act at all", claimedActor.Act)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	at := time.Now().UTC()
	for _, write := range []struct {
		comment string
		actor   model.Actor
	}{{"4c6e7b00-0000-4000-8000-000000000001", actor}, {"4c6e7b00-0000-4000-8000-000000000002", claimedActor}} {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			return graphstore.QueueAuthored(b, "comment", write.comment, write.actor, at, graphstore.NoEvent)
		}); err != nil {
			t.Fatalf("record who wrote %s: %v", write.comment, err)
		}
	}
	aliases, err := graphstore.CurrentOut(ctx, tx, graphstore.KindSession, proved, []string{graphstore.TupleAliasOf})
	if err != nil {
		t.Fatalf("read the aliases of the proved session: %v", err)
	}
	if len(aliases) != 1 || aliases[0].ToKind != graphstore.KindPerson ||
		aliases[0].ToID != model.CanonicalLogin(owner) {
		t.Fatalf("the session the credential proved reads %+v, want one alias_of to %s", aliases, owner)
	}
	merely, err := graphstore.CurrentOut(ctx, tx, graphstore.KindSession, claimed, []string{graphstore.TupleAliasOf})
	if err != nil {
		t.Fatalf("read the aliases of the claimed session: %v", err)
	}
	if len(merely) != 0 {
		t.Fatalf("a session an actor merely claims reads %+v, want no alias at all", merely)
	}
	_ = issue
}
