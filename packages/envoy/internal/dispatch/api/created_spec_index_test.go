package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// createSpecForIndex creates an issue of the project DEBT titled title with spec as alice, blocked
// by blockers (createSpecIn).
func createSpecForIndex(t *testing.T, handler http.Handler, title, spec string, blockers ...string) model.Issue {
	t.Helper()
	return createSpecIn(t, handler, "DEBT", title, spec, blockers...)
}

// With the create's index deferral on (Verification v19, c-index-after-commit part (1)), a create's
// transaction writes no row of its spec's block index, references or block graph, and leaves the
// version's debt set, for an empty spec, a small one and one past the inline bound.
func TestACreatesTransactionWritesNoBlockIndexReferencesOrBlockGraph(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	for _, row := range []struct{ name, markdown string }{
		{"empty", ""}, {"small", "See dispatch://" + target.Key + ".\n"},
		{"large", deferralList(itemsOverTheBlockBound, "dispatch://"+target.Key)},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := createSpecForIndex(t, handler, "A spec "+row.name, row.markdown)
			var blocks, texts, blockRefs, docRefs, nodes, tuples, grammar, forms int
			var owed bool
			err := database.Pool.QueryRow(t.Context(), `
				select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
				       (select count(*) from document_block_texts where artifact_id = $1::text::uuid),
				       (select count(*) from block_refs where artifact_id = $1::text::uuid),
				       (select count(*) from refs where from_kind = 'artifact' and from_id = $1),
				       (select count(*) from graph_nodes where kind = 'block' and starts_with(id, $2 || '/spec#')),
				       (select count(*) from graph_tuples where from_kind = 'block' and starts_with(from_id, $2 || '/spec#')),
				       (select count(*) from refs_grammar_owed where id = $1::text::uuid),
				       (select count(*) from refs_forms_owed where id = $1::text::uuid),
				       exists (select from document_block_versions where artifact_id = $1::text::uuid
				               and version is null and store_owed_at is not null and store_owed_rule = $3
				               and create_owed_at is not null)
			`, issue.PrimaryArtifactID, issue.Key, refs.BlockIndexMarkingRule).Scan(&blocks, &texts, &blockRefs, &docRefs, &nodes, &tuples, &grammar, &forms, &owed)
			if err != nil || blocks+texts+blockRefs+docRefs+nodes+tuples+grammar+forms != 0 || !owed {
				t.Fatalf("committed create: blocks=%d texts=%d block_refs=%d refs=%d nodes=%d tuples=%d grammar=%d forms=%d owed=%t (err=%v); want no index and debt set", blocks, texts, blockRefs, docRefs, nodes, tuples, grammar, forms, owed, err)
			}
		})
	}
}

// With the create's index deferral off, the default (Verification v19, c-index-after-commit part
// (0)), a create writes its spec's whole block index, references and block graph in its own
// transaction, as on main: a reader of the create's issue.created, reading the store the moment
// the event is published - settle is an hour and no block-index loop runs, as the deferral tests
// hold the reconciliation - finds a block row and a live node caused by issue.created for every
// block the spec renders, its typed blocks' among them, the spec's mention in refs and in
// block_refs stamped with issue.created's id, and its check's and plan task's serves; and
// issue.created names the spec's cited issue. The create leaves no debt: the spec stands indexed at
// version 1 with no create or store mark, no settlement event is appended, and the create sends
// no dispatch_block_index_owed (a sentinel notified after it is the first notice the listener
// takes).
func TestACreateWithTheDeferralOffIndexesItsSpecInItsOwnTransaction(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := testwait.Context(t)
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	listener, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the listening connection: %v", err)
	}
	defer listener.Release()
	if _, err := listener.Exec(ctx, "listen "+docs.BlockIndexOwedChannel); err != nil {
		t.Fatalf("listen on %s: %v", docs.BlockIndexOwedChannel, err)
	}
	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()
	requirement := "dispatch://DEBT-2/spec#b-r1"
	markdown := "An opening paragraph; see dispatch://" + target.Key + ".\n\n" +
		":::requirement{#r1}\nEvery read answers in a second.\n:::\n\n" +
		checkServing("c1", requirement) + "\n" +
		planTaskServing("t1", requirement) + "\n" +
		"::::decision{#d1}\nUse Postgres.\n\n:::reading{#g1}\nThe agent reads this as one durable transaction.\n:::\n::::\n\n" +
		":::ask{#a1}\nWho owns the read path?\n\n- Primary: The platform team\n- Secondary: The next owner\n:::\n"
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEBT", "title": "Indexed in its own transaction", "spec": markdown, "force": true, "actor": sessionActor(),
	})
	requireAgentWrite(t, "create with the deferral off", response, http.StatusCreated)
	issue := decodeBody[model.Issue](t, response)
	if issue.Key != "DEBT-2" {
		t.Fatalf("created %s, want DEBT-2, whose spec the serves name", issue.Key)
	}
	var created model.Event
	for created.Type != "issue.created" {
		created = testwait.Receive(t, "issue.created published by the create", published)
	}
	// The reader of the event reads now, before anything after the commit could have run.
	blocks := decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) == 0 {
		t.Fatal("the spec renders no block")
	}
	rows, err := database.Pool.Query(ctx, `
		select b.block_id from document_blocks b
		join graph_nodes n on n.kind = 'block' and n.id = b.node_id
		where b.artifact_id = $1::text::uuid and b.changed_version = 1 and n.state <> $2 and n.source_event = $3
	`, issue.PrimaryArtifactID, graphstore.StateGone, created.ID)
	if err != nil {
		t.Fatalf("read the spec's block rows and nodes: %v", err)
	}
	indexed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the spec's block rows and nodes: %v", err)
	}
	var missing []string
	for _, block := range blocks {
		if !slices.Contains(indexed, block.ID) {
			missing = append(missing, block.ID)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("at issue.created the spec's blocks %v have no block row naming a live node caused by issue.created (%d of the %d blocks the spec renders do): its create left them to a settlement",
			missing, len(blocks)-len(missing), len(blocks))
	}
	if n := countRows(t, database, `
		select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = $2 and source_seq = $3
	`, issue.PrimaryArtifactID, target.Key, created.ID); n != 1 {
		t.Fatalf("at issue.created the spec's mention of %s has %d refs rows stamped with issue.created, want one", target.Key, n)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs where artifact_id = $1::text::uuid and kind = 'mentions' and to_kind = 'issue' and to_id = $2 and source_seq = $3
	`, issue.PrimaryArtifactID, target.Key, created.ID); n != 1 {
		t.Fatalf("at issue.created the spec's block mention of %s has %d block_refs rows stamped with issue.created, want one", target.Key, n)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs where artifact_id = $1::text::uuid and kind = $2 and to_id = $3 and block_id in ('c1', 't1')
	`, issue.PrimaryArtifactID, refs.TupleServes, issue.Key+"/spec#r1"); n != 2 {
		t.Fatalf("at issue.created the spec's check and plan task hold %d serves rows, want two", n)
	}
	if references := createdIssueReferences(t, database, issue.Key); !namesReference(references, "issue", target.Key) {
		t.Fatalf("issue.created names %v, want the spec's cited issue %s among them", references, target.Key)
	}
	requireIndexedAt(t, database, issue.PrimaryArtifactID, 1)
	if n := countRows(t, database, `
		select count(*) from document_block_versions where artifact_id = $1::text::uuid
		  and (version is null or create_owed_at is not null or store_owed_at is not null)
	`, issue.PrimaryArtifactID); n != 0 {
		t.Fatalf("the create with the deferral off left its spec owing an index")
	}
	if n := countRows(t, database, `select count(*) from events where type = $1`, docs.ReferencesIndexedEvent); n != 0 {
		t.Fatalf("the create with the deferral off appended %d settlement events, want none", n)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, 'sentinel')`, docs.BlockIndexOwedChannel); err != nil {
		t.Fatalf("notify the sentinel: %v", err)
	}
	notice, err := listener.Conn().WaitForNotification(ctx)
	if err != nil {
		t.Fatalf("wait for the first notice on %s: %v", docs.BlockIndexOwedChannel, err)
	}
	if notice.Payload != "sentinel" {
		t.Fatalf("the first notice on %s is %q, want the sentinel sent after the create: the create woke the block-index reconciliation", docs.BlockIndexOwedChannel, notice.Payload)
	}
}

// specIndexSnapshot compares the contents and provenance of each projection. For generated IDs,
// compare the block's text or its role in this fixture rather than two independent UUIDs. cause is
// the type of the event every block node and tuple must carry as its cause, and stamp the type of
// the event whose id must stamp the spec's refs and block_refs rows: the settlement's
// artifact.references_indexed, naming the spec, for a settled create debt, and issue.created
// itself for a create that indexed its spec in its own transaction, its index deferral off.
func specIndexSnapshot(t *testing.T, database *store.Store, issue model.Issue, cause, stamp string, provenance bool) string {
	t.Helper()
	var state string
	var stamped bool
	err := database.Pool.QueryRow(t.Context(), `
		with d as (select id, ref_key from artifacts where id = $1::uuid), e as (
			select max(id) filter (where type = $3) as id,
			       max(id) filter (where type = $5 and ($5 = $3 or payload->>'artifact_id' = $1::text)) as stamp
			from events where issue_key = $2 and type in ($3, $5)
		), b as (
			select block_id, node_id, type, excerpt, changed_version, parent_block_id
			from document_blocks where artifact_id = $1::uuid
		)
		select jsonb_build_object(
		 'version', (select jsonb_build_array(version, store_version) from document_block_versions where artifact_id = $1::uuid),
		 'indexed_versions', (select jsonb_agg(version order by version) from document_indexed_versions
		                      where artifact_id = $1::uuid and ($4 or version = 2)),
		 'blocks', (select jsonb_agg(jsonb_build_array(b.type, b.excerpt,
		              case when $4 then b.changed_version end, p.excerpt) order by b.excerpt, b.type)
		            from b left join b p on p.block_id = b.parent_block_id),
		 'texts', (select jsonb_agg(jsonb_build_array(bt.version, bt.text) order by bt.version, bt.text)
		           from document_block_texts bt where bt.artifact_id = $1::uuid
		             and ($4 or bt.version = 2)),
		 'references', (select jsonb_agg(jsonb_build_array(r.to_kind, r.to_id, r.kind, x.excerpt,
		                     r.excerpt_text, r.excerpt_version, case when $4 then r.source_seq = e.stamp end)
		                     order by r.to_kind, r.to_id, r.kind)
		                from refs r left join b x on x.block_id = r.excerpt_block_id cross join e
		                where r.from_kind = 'artifact' and r.from_id = $1::text),
		 'block_refs', (select jsonb_agg(jsonb_build_array(b.excerpt, r.to_kind, r.to_id, r.kind,
		                     case when $4 then r.created_version end, case when $4 then r.source_seq = e.stamp end)
		                     order by b.excerpt, r.to_kind, r.to_id, r.kind)
		                from block_refs r join b on b.block_id = r.block_id cross join e
		                where r.artifact_id = $1::text::uuid),
		 'graph', (select jsonb_agg(jsonb_build_array(b.excerpt, g.kind, g.to_kind,
		                case when g.to_id = d.ref_key then '$spec' else coalesce(dst.excerpt, g.to_id) end,
		                g.asserted, g.source_event = e.id) order by b.excerpt, g.kind, g.to_kind,
		                case when g.to_id = d.ref_key then '$spec' else coalesce(dst.excerpt, g.to_id) end)
		           from b join graph_tuples g on g.from_kind = 'block' and g.from_id = b.node_id
		           left join b dst on dst.node_id = g.to_id cross join e cross join d where $4)
		)::text,
		not $4 or (
			(select coalesce(bool_and(r.source_seq is not distinct from e.stamp and e.stamp is not null), true)
			 from refs r cross join e where r.from_kind = 'artifact' and r.from_id = $1::text)
			and (select coalesce(bool_and(r.source_seq is not distinct from e.stamp and e.stamp is not null), true)
			     from block_refs r cross join e where r.artifact_id = $1::uuid)
			and (select coalesce(bool_and(g.source_event is not distinct from e.id and e.id is not null), true)
			     from b join graph_tuples g on g.from_kind = 'block' and g.from_id = b.node_id cross join e)
			and (select coalesce(bool_and(n.source_event is not distinct from e.id and e.id is not null), true)
			     from b join graph_nodes n on n.kind = 'block' and n.id = b.node_id cross join e)
			and (select coalesce(bool_and(g.legacy_source_seq is not distinct from r.source_seq), true)
			     from block_refs r join graph_tuples g on g.from_kind = 'block' and g.from_id = r.from_node
			          and g.kind = r.kind and g.to_kind = r.to_kind and g.to_id = r.to_id
			     where r.artifact_id = $1::uuid and g.asserted)
		)
	`, issue.PrimaryArtifactID, issue.Key, cause, provenance, stamp).Scan(&state, &stamped)
	if err != nil {
		t.Fatalf("read the spec index of %s: %v", issue.Key, err)
	}
	if !stamped {
		t.Fatalf("index missing or wrongly stamped for %s: %s", issue.Key, state)
	}
	return state
}

func runCreatedSpecIndexPass(t testing.TB, service *docs.Service) docs.BlockIndexTick {
	t.Helper()
	tick, err := service.ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("run the block-index reconciliation: %v", err)
	}
	return tick
}

// withSettledSpecIndexes lets tests that read a new spec's index run the production
// reconciliation after the create commits and before the handler hands its answer to the test.
func withSettledSpecIndexes(t testing.TB, handler http.Handler, database *store.Store, service *docs.Service) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues" && r.URL.Path != "/api/v2/issues" {
			handler.ServeHTTP(w, r)
			return
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code == http.StatusCreated {
			issue := decodeBody[model.Issue](t, response)
			settleCreatedSpecIndex(t, database, service, issue.PrimaryArtifactID)
		}
		maps.Copy(w.Header(), response.Header())
		w.WriteHeader(response.Code)
		_, _ = w.Write(response.Body.Bytes())
	})
}

func settleCreatedSpecIndex(t testing.TB, database *store.Store, service *docs.Service, artifactID string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the new spec "+artifactID+" to have a settled index", func() bool {
		runCreatedSpecIndexPass(t, service)
		var indexed bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select from document_block_versions
				where artifact_id = $1 and version is not null and create_owed_at is null)
		`, artifactID).Scan(&indexed); err != nil {
			t.Fatalf("read the new spec's index version: %v", err)
		}
		return indexed
	})
}

// A create whose server stops after its commit and before its settlement has, once a process
// starts again, the index of the same create settled normally (part (2)), and both equal the index
// the same create writes in its own transaction with the create's index deferral off, as main's
// create writes it: the same block rows, texts, references, block_refs and block graph, with
// issue.created as every node's and tuple's cause, the settled side's rows stamped with its
// settlement's event and the inline side's with issue.created. Both deferred creates defer their
// index; the process that starts again does not, and pays the debt the stopped one left all the
// same, since the setting gates only the deferral.
func TestCreatedSpecIndexSurvivesAStoppedServer(t *testing.T) {
	t.Parallel()
	normal, normalDB, normalDeps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, normal, "DEBT")
	normalTarget := createReferenceAPIIssue(t, normal, "DEBT")
	startCreatedSpecIndexWorker(t, normalDB, normalDeps.Docs.(*docs.Service))
	markdown := ":::callout{#review kind=\"note\" title=\"\"}\nRead dispatch://" + normalTarget.Key + ".\n:::\n"
	base := createSpecForIndex(t, normal, "Normally settled create", markdown)
	createdSpecEventTargets(t, normalDB, base)
	want := specIndexSnapshot(t, normalDB, base, "issue.created", docs.ReferencesIndexedEvent, true)

	inline, inlineDB, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, inline, "DEBT")
	if target := createReferenceAPIIssue(t, inline, "DEBT"); target.Key != normalTarget.Key {
		t.Fatalf("the inline server's citation target is %s, want %s", target.Key, normalTarget.Key)
	}
	written := createSpecForIndex(t, inline, "Indexed by its create", markdown)
	if got := specIndexSnapshot(t, inlineDB, written, "issue.created", "issue.created", true); got != want {
		t.Fatalf("the settled index differs from the one the same create writes in its own transaction with the deferral off:\nsettled %s\ninline  %s", want, got)
	}

	deferred, database, _ := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, deferred, "DEBT")
	if target := createReferenceAPIIssue(t, deferred, "DEBT"); target.Key != normalTarget.Key {
		t.Fatalf("the stopped server's citation target is %s, want %s", target.Key, normalTarget.Key)
	}
	server := httptest.NewServer(deferred)
	defer server.Close()
	baseURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEBT", "title": "Stopped before indexing", "spec": markdown, "force": true,
	}, "alice")
	request.RequestURI = ""
	request.URL.Scheme, request.URL.Host = baseURL.Scheme, baseURL.Host
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var created model.Issue
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		t.Fatalf("create before stopping: %s: %s", response.Status, body)
	}
	err = json.NewDecoder(response.Body).Decode(&created)
	_ = response.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	server.Close()
	_, restarted, deps := newTestServer(t, testServerOptions{store: storetest.SecondProcess(t, database), settle: time.Hour})
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	if got := specIndexSnapshot(t, restarted, created, "issue.created", docs.ReferencesIndexedEvent, true); got != want {
		t.Fatalf("restarted index or stamps differ from the normally settled create:\ngot  %s\nwant %s", got, want)
	}
}

func createdSpecEventTargets(t *testing.T, database *store.Store, issue model.Issue) []model.ChangedReference {
	t.Helper()
	var payload []byte
	ctx := testwait.Context(t)
	testwait.Eventually(t, "the settlement event of "+issue.Key, func() bool {
		err := database.Pool.QueryRow(ctx, `
			select payload from events where issue_key = $1 and type = $2 and payload->>'artifact_id' = $3
		`, issue.Key, docs.ReferencesIndexedEvent, issue.PrimaryArtifactID).Scan(&payload)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the settlement event: %v", err)
		}
		return err == nil
	})
	var changes model.ReferenceChangesPayload
	if err := json.Unmarshal(payload, &changes); err != nil {
		t.Fatal(err)
	}
	return changes.ReferencesChanged
}

// The settlement's one event names the spec's new edges, and issue.created only the blockers'
// (part (3)), with the deferral on.
func TestCreatedSpecSettlementEventSeparatesBlockersAndSpecReferences(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	cited := createReferenceAPIIssue(t, handler, "DEBT")
	blocker := createSpecForIndex(t, handler, "The independent blocker", "")
	issue := createSpecForIndex(t, handler, "The referencing spec", "See dispatch://"+cited.Key, blocker.Key)
	if got, want := createdIssueReferences(t, database, issue.Key), []model.ChangedReference{{Kind: "issue", ID: blocker.Key}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("issue.created names %v, want only %v", got, want)
	}
	service := deps.Docs.(*docs.Service)
	runCreatedSpecIndexPass(t, service)
	runCreatedSpecIndexPass(t, service)
	if got, want := createdSpecEventTargets(t, database, issue), []model.ChangedReference{{Kind: "issue", ID: cited.Key}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("settlement names %v, want %v", got, want)
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent); n != 1 {
		t.Fatalf("settlement appended %d events, want one", n)
	}
}

// TestACreatedSpecsSettlementClearsEveryFormsQueueAndIndexesItsStoreForms: a created spec that
// mentions a lens by its store address, dispatch://lens/<uuid>, owes no forms queue while its
// index is deferred (migration 20261203230957), and its settlement indexes that address and
// settles every queue. A row of refs_forms_owed for the spec, which a block-index delete or an
// older build's write owes, is seeded before the settlement: the settlement's delete of it is
// relayed into refs_store_forms_owed and refs_decisions_forms_owed (migrations 20261206140100 and
// 20261126040100) at the end of its statement, and the statement after it clears both, so no row
// of the grammar queue or of any forms queue is left for the spec. Its edges at the lens are then
// those of a document holding the same text that an upload indexed in its own write, as a create
// indexed its spec before its index was deferred: the document's mention and its block's.
func TestACreatedSpecsSettlementClearsEveryFormsQueueAndIndexesItsStoreForms(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	invoked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/lenses",
		map[string]any{"on": "dispatch://" + target.Key + "/spec", "kind": "trade-off"}, "alice")
	if invoked.Code != http.StatusCreated {
		t.Fatalf("invoke a lens on the spec of %s: status=%d body=%s", target.Key, invoked.Code, invoked.Body.String())
	}
	lens := decodeBody[lensInvoked](t, invoked)
	text := "The trade-off is read in " + lens.Address + ".\n"
	issue := createSpecForIndex(t, handler, "Cites a lens", text)

	requireNothingOwed := func(stage string) {
		t.Helper()
		for _, queue := range []string{
			"refs_grammar_owed", "refs_forms_owed", "refs_store_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
		} {
			if n := countRows(t, database, `select count(*) from `+queue+` where id = $1::text::uuid`, issue.PrimaryArtifactID); n != 0 {
				t.Errorf("%s: %s holds %d rows of the spec %s, want none", stage, queue, n, issue.PrimaryArtifactID)
			}
		}
	}
	requireNothingOwed("after the create")
	if _, err := database.Pool.Exec(t.Context(), `insert into refs_forms_owed (kind, id) values ('artifact', $1::text::uuid)`, issue.PrimaryArtifactID); err != nil {
		t.Fatalf("owe the forms queue the spec: %v", err)
	}
	settleCreatedSpecIndex(t, database, deps.Docs.(*docs.Service), issue.PrimaryArtifactID)
	requireNothingOwed("after the settlement")

	uploaded := uploadDocument(t, handler, "/api/v1/issues/"+target.Key, "cites.md", text)
	indexed := graphEdgesAtLens(t, database, uploaded.Artifact.ID, lens.ID)
	if want := []string{"artifact mentions", refs.BlockNodeKind + " mentions"}; !reflect.DeepEqual(indexed, want) {
		t.Fatalf("the uploaded document's edges at the lens %s are %v, want %v", lens.Address, indexed, want)
	}
	if settled := graphEdgesAtLens(t, database, issue.PrimaryArtifactID, lens.ID); !reflect.DeepEqual(settled, indexed) {
		t.Fatalf("the settled spec's edges at the lens %s are %v, want the uploaded document's %v", lens.Address, settled, indexed)
	}
}

// graphEdgesAtLens is each edge graph_edges answers at the lens lensID from the document
// artifactID or from one of its blocks, as its from_kind and kind, sorted.
func graphEdgesAtLens(t *testing.T, database *store.Store, artifactID, lensID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select e.from_kind || ' ' || e.kind from graph_edges e join artifacts a on a.id = $1::text::uuid
		where e.to_kind = $2 and e.to_id = $3
		  and (e.from_kind = 'artifact' and e.from_id = $1::text
		       or e.from_kind = $4 and starts_with(e.from_id, a.ref_key || '#'))
		order by 1
	`, artifactID, graphstore.KindLens, lensID, refs.BlockNodeKind)
	if err != nil {
		t.Fatalf("read the edges of %s at the lens %s: %v", artifactID, lensID, err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the edges of %s at the lens %s: %v", artifactID, lensID, err)
	}
	return edges
}

// An edit that commits a spec's second version before the settlement pays the first version's
// create debt pays it first, in its own transaction, as the settlement pays it (spec v24, "A
// version that an edit supersedes first"): the first version is indexed and keeps its rows, the
// edit appends the settlement's one artifact.references_indexed and clears the debt, and the second
// version is indexed against the first's rows, so its index equals that of the same edit made
// after the settlement, and the reconciliation that runs after it finds nothing owed. A first
// version of more than the inline bound keeps the deferred rule: no payment, and its first version
// keeps no index of its own.
func TestAnEditBeforeTheSettlementPaysTheCreatedSpecsFirstIndex(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	base := createSpecForIndex(t, handler, "Normally settled comparison", "Before the edit.\n")
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	requireIndexedAt(t, database, base.PrimaryArtifactID, 1)
	pending := createSpecForIndex(t, handler, "Before the first pass", "Before the edit.\n")
	for _, issue := range []model.Issue{base, pending} {
		editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Before the edit.", "with": "Now see dispatch://" + target.Key + "."}})
	}
	// The edit paid the debt: version 1 is indexed, version 2 stands, and the debt is gone, before
	// any pass of the reconciliation runs for the pending spec.
	requireIndexedAt(t, database, pending.PrimaryArtifactID, 2)
	if n := countRows(t, database, `select count(*) from document_indexed_versions where artifact_id = $1 and version = 1`, pending.PrimaryArtifactID); n != 1 {
		t.Fatalf("the edit left version 1 unindexed (%d rows), want its index paid first", n)
	}
	if n := countRows(t, database, `select count(*) from document_block_versions where artifact_id = $1 and (version is null or store_owed_at is not null or create_owed_at is not null)`, pending.PrimaryArtifactID); n != 0 {
		t.Fatalf("the edited create still owes an index")
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, pending.Key, docs.ReferencesIndexedEvent); n != 1 {
		t.Fatalf("the edit appended %d settlement events, want one", n)
	}
	// Version 1's block graph carries issue.created as its cause, as the settlement's does.
	firstCaused := func(issue model.Issue) int64 {
		t.Helper()
		return countRows(t, database, `
			select count(*) from graph_tuples g join events e on e.id = g.source_event
			where e.issue_key = $1 and e.type = 'issue.created' and g.from_kind = 'block'
			  and starts_with(g.from_id, $1 || '/spec#')
		`, issue.Key)
	}
	if got, want := firstCaused(pending), firstCaused(base); got == 0 || got != want {
		t.Fatalf("version 1 of the edited create states %d block tuples caused by issue.created, want the settled create's %d", got, want)
	}
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, pending.Key, docs.ReferencesIndexedEvent); n != 1 {
		t.Fatalf("the reconciliation after the edit appended a second settlement event: %d", n)
	}
	if got, want := specIndexSnapshot(t, database, pending, "artifact.version", docs.ReferencesIndexedEvent, false), specIndexSnapshot(t, database, base, "artifact.version", docs.ReferencesIndexedEvent, false); got != want {
		t.Fatalf("version 2 after the edit paid the first index = %s; want %s", got, want)
	}
	if n := countRows(t, database, `select count(*) from block_refs r join events e on e.id = r.source_seq where r.artifact_id = $1 and e.type = 'artifact.version' and r.created_version = 2`, pending.PrimaryArtifactID); n != 1 {
		t.Fatalf("the surviving link has %d stamps from version 2, want one", n)
	}

	t.Run("a first version past the inline bound keeps the deferred rule", func(t *testing.T) {
		t.Parallel()
		handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, deferBlockIndexBlocks: 1, createIndexDeferral: true})
		createReferenceAPIProject(t, handler, "DEBT")
		large := createSpecForIndex(t, handler, "Past the bound", "Before the edit.\n\nA second paragraph.\n")
		editSpec(t, handler, large.Key, []map[string]any{{"op": "replace", "find": "Before the edit.", "with": "After the edit."}})
		runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
		requireIndexedAt(t, database, large.PrimaryArtifactID, 2)
		if n := countRows(t, database, `select count(*) from document_indexed_versions where artifact_id = $1 and version = 1`, large.PrimaryArtifactID); n != 0 {
			t.Fatalf("version 1 past the bound was indexed, want the deferred rule")
		}
		if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, large.Key, docs.ReferencesIndexedEvent); n != 0 {
			t.Fatalf("a create past the bound appended %d settlement events", n)
		}
	})
}

func startCreatedSpecIndexWorker(t *testing.T, database *store.Store, service *docs.Service) {
	t.Helper()
	hub := &pglisten.Hub{Owner: "created spec index test", Dial: database.Pool.Listener}
	wake := hub.Wake(docs.BlockIndexOwedChannel)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, cancel := context.WithCancel(t.Context())
	hubDone, loopDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-hubDone })
	testwait.Receive(t, "LISTEN connection", connected)
	testwait.Receive(t, "initial LISTEN wake", wake)
	// The first pass runs at startup, whether or not the first create sends a wake.
	leases := storetest.Leases(t, database.Pool)
	go func() {
		defer close(loopDone)
		service.RunBlockIndexReconciliation(ctx, leases, wake)
	}()
	t.Cleanup(func() { cancel(); <-loopDone })
}

func TestCreateNotifyPaysSpecIndexWithinTwoSeconds(t *testing.T) {
	// Not parallel: it measures a two-second notification and reconciliation bound.
	registry := metrics.New()
	var lines logtest.Buffer
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, metrics: registry,
		documentLogger: slog.New(slog.NewTextHandler(&lines, nil)), createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	startCreatedSpecIndexWorker(t, database, deps.Docs.(*docs.Service))
	testwait.Eventually(t, "the initial block-index pass", func() bool {
		return strings.Contains(lines.String(), "dispatch duty: leased pass ran") && strings.Contains(lines.String(), "lease=block-index")
	})
	before := countRows(t, database, `select count(*) from events where type = $1`, docs.ReferencesIndexedEvent)
	started := time.Now()
	issue := createSpecForIndex(t, handler, "Wake the index after I commit", "See dispatch://"+target.Key)
	settled := func() bool {
		return countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent) == 1
	}
	if !testwait.Holds(2*time.Second, 20*time.Millisecond, settled) {
		// Distinguish a lost wake from a pass that never settles the debt.
		if testwait.Holds(docs.BlockIndexReconcileInterval, 20*time.Millisecond, settled) {
			t.Fatalf("missed the 2-second wake bound; the backstop settled the spec after %s", time.Since(started))
		}
		t.Fatal("the committed create's settlement event did not arrive within 2 seconds")
	}
	testwait.Eventually(t, "the lag observation from the committed index", func() bool {
		body := scrape(t, registry)
		return strings.Contains(body, "envoy_dispatch_created_spec_index_lag_seconds_bucket{le=\"2\"} "+strconv.FormatInt(int64(before+1), 10)+"\n")
	})
}

// A create's typed nodes are durable before either settlement runs: its decision and reading
// with their tuples and typed-tie projections, and its ask opened as settlement opens one - node,
// row, author's follow, references, parts, shaped tie and its projection, each caused by the ask's
// own ask.opened - with the ask's block reading that ask. The ordinary spec index stays owed. No
// settlement runs before those reads (settle is an hour, and no block-index loop runs), so a create
// that left the ask's opening to the settlement fails them. The document settlement and the full
// index then leave every one of those rows as it was, open no second ask, and add to the typed
// blocks only the block index's in_document tuple of each, caused by issue.created.
func TestACreatedSpecWritesItsTypedNodesBeforeSettlement(t *testing.T) {
	t.Parallel()
	var lines logtest.Buffer
	handler, database, deps := newTestServer(t, testServerOptions{
		settle: time.Hour, documentLogger: slog.New(slog.NewTextHandler(&lines, nil)), createIndexDeferral: true,
	})
	createReferenceAPIProject(t, handler, "DEBT")
	target := createReferenceAPIIssue(t, handler, "DEBT")
	published, unsubscribe := deps.Events.Subscribe()
	defer unsubscribe()
	markdown := ":::requirement{#r1}\nKeep the accepted write durable.\n:::\n\n" +
		"::::decision{#d1 shaped=\"dispatch://DEBT-2/spec#b-r1\" uncertainty=\"low\"}\nUse Postgres; see dispatch://" + target.Key + ".\n\n" +
		":::reading{#g1}\nThe agent reads this as one durable transaction.\n:::\n::::\n\n" +
		":::ask{#a1 shaped=\"dispatch://DEBT-2/spec#b-r1\"}\nWho owns dispatch://" + target.Key + "?\n\n" +
		"- Primary: dispatch://" + target.Key + "\n- Secondary: The next owner\n:::\n"
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEBT", "title": "Typed nodes before settlement", "spec": markdown,
		"force": true, "actor": sessionActor(),
	})
	requireAgentWrite(t, "create with typed spec", response, http.StatusCreated)
	issue := decodeBody[model.Issue](t, response)
	if issue.Key != "DEBT-2" {
		t.Fatalf("created %s, want DEBT-2, whose spec the shaped ties name", issue.Key)
	}
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	var askID string
	var opened int64
	if err := database.Pool.QueryRow(t.Context(), `
		select q.id::text, e.id from asks q join events e
		  on e.issue_key = q.issue_key and e.type = 'ask.opened' and e.payload->>'id' = q.id::text
		where q.block_artifact_id = $1 and q.block_id = 'a1'
	`, spec.id).Scan(&askID, &opened); err != nil {
		t.Fatalf("read the ask opened by the create: %v", err)
	}
	created := versionWrittenBy(t, database, spec.id, 1).event
	for index, want := range []string{"issue.created", "ask.opened"} {
		event := testwait.Receive(t, want+" published by the create", published)
		if event.Type != want || event.IssueKey == nil || *event.IssueKey != issue.Key || event.Seq != index+1 {
			t.Fatalf("publication %d = %+v, want %s on %s at seq %d", index, event, want, issue.Key, index+1)
		}
	}
	if issue.LastSeq != 2 {
		t.Fatalf("create answers last_seq %d, want both committed events", issue.LastSeq)
	}
	if changed := createdIssueReferences(t, database, issue.Key); len(changed) != 0 {
		t.Fatalf("issue.created names spec edges %v, want none", changed)
	}
	entries := readEntries(t, handler, issue.Key)
	requireEntry(t, entries, "the new decision before settlement", refs.BlockNodeKind+":"+spec.address("d1"))
	requireEntry(t, entries, "the new ask before settlement", graphstore.KindAsk+":"+askID)
	requireSupertag(t, database, spec.address("d1"), refs.DecisionSupertag)
	requireSupertag(t, database, spec.address("g1"), refs.ReadingSupertag)
	decider := requireDecidedByNode(t, database, "the create's decision", spec.address("d1"), graphstore.KindSession, decidingSession)
	if decider.SourceEvent != created {
		t.Fatalf("decision's author is caused by %d, want issue.created %d", decider.SourceEvent, created)
	}
	requireValue(t, database, spec.address("d1"), refs.ValueUncertainty, "low")
	for _, relation := range []struct{ address, kind, toKind, toID string }{
		{spec.address("d1"), graphstore.TuplePartOf, graphstore.KindArtifact, spec.refKey},
		{spec.address("g1"), graphstore.TuplePartOf, refs.BlockNodeKind, spec.address("d1")},
		{spec.address("g1"), graphstore.TupleAuthoredBy, graphstore.KindSession, decidingSession},
	} {
		held := currentTies(t, database, relation.address, relation.kind)
		if len(held) != 1 || held[0].ToKind != relation.toKind || held[0].ToID != relation.toID || held[0].SourceEvent != created {
			t.Fatalf("%s %s = %+v, want one to %s:%s caused by issue.created %d",
				relation.address, relation.kind, held, relation.toKind, relation.toID, created)
		}
	}
	var blocks, texts, indexed, mentions, references, grammar, forms, typedRows int
	var owed bool
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from document_blocks where artifact_id = $1::text::uuid),
		       (select count(*) from document_block_texts where artifact_id = $1::text::uuid),
		       (select count(*) from document_indexed_versions where artifact_id = $1::text::uuid),
		       (select count(*) from block_refs where artifact_id = $1::text::uuid
		         and kind not in ('decided_by', 'shaped', 'from_ask')),
		       (select count(*) from refs where from_kind = 'artifact' and from_id = $1::text),
		       (select count(*) from refs_grammar_owed where id = $1::text::uuid),
		       (select count(*) from refs_forms_owed where id = $1::text::uuid),
		       (select count(*) from block_refs where artifact_id = $1::text::uuid
		         and kind in ('decided_by', 'shaped', 'from_ask')),
		       exists (select from document_block_versions where artifact_id = $1::text::uuid
		         and version is null and store_owed_at is not null and store_owed_rule = $2 and create_owed_at is not null)
	`, spec.id, refs.BlockIndexMarkingRule).Scan(&blocks, &texts, &indexed, &mentions, &references, &grammar, &forms, &typedRows, &owed); err != nil {
		t.Fatal(err)
	}
	if blocks+texts+indexed+mentions+references+grammar+forms != 0 || typedRows != 3 || !owed {
		t.Fatalf("before settlement: blocks=%d texts=%d indexed=%d ordinary block_refs=%d refs=%d grammar=%d forms=%d typed ties=%d owed=%t; want only three typed ties and debt",
			blocks, texts, indexed, mentions, references, grammar, forms, typedRows, owed)
	}
	// Every block node the create writes is the decision's, the reading's or the requirement's
	// (refs.PlanCreatedBlocks); even the ask block's ordinary node and child paragraphs wait for
	// the block index.
	if n := countRows(t, database, `select count(*) from graph_nodes where kind = 'block' and starts_with(id, $1 || '#')`, spec.refKey); n != 3 {
		t.Fatalf("create wrote %d spec block nodes, want only the decision, the reading and the requirement", n)
	}
	places, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindAsk, askID,
		[]string{graphstore.TupleAnchoredTo, graphstore.TuplePartOf})
	if err != nil || len(places) != 2 {
		t.Fatalf("ask places = %+v, %v; want its anchor and document", places, err)
	}
	for _, place := range places {
		if place.ToKind != graphstore.KindArtifact || place.ToID != spec.refKey || place.SourceEvent != opened {
			t.Fatalf("ask place = %+v, want the stored spec address %s and ask.opened %d", place, spec.refKey, opened)
		}
	}
	var initialized bool
	if err := database.Pool.QueryRow(t.Context(), `
		select q.node_kind = 'ask' and q.node_address = q.id::text and q.state = 'open'
		       and exists (select from graph_nodes n where n.kind = 'ask' and n.id = q.id::text and n.source_event = $2)
		       and (select count(*) from ask_followers f where f.ask_id = q.id and f.session_id = $3) = 1
		       and (select count(*) from graph_tuples t where t.from_kind = 'ask' and t.from_id = q.id::text
		              and t.kind = 'followed_by' and t.to_kind = 'session' and t.to_id = $3
		              and t.source_event = $2 and t.asserted) = 1
		       and (select count(*) from ask_blocks b where b.ask_id = q.id and b.position is not null) = 3
		       and exists (select from ask_block_state s where s.ask_id = q.id and s.revision = 1 and s.owed_at is null)
		       and exists (select from ask_block_refs r where r.ask_id = q.id and r.source_seq = $2)
		       and exists (select from refs r where r.from_kind = 'ask' and r.from_id = q.id::text and r.source_seq = $2)
		       and not exists (select from graph_tuples t where t.from_kind = 'ask' and t.from_id = q.id::text
		                       and t.source_event <> $2)
		from asks q where q.id = $1::uuid
	`, askID, opened, decidingSession).Scan(&initialized); err != nil || !initialized {
		t.Fatalf("native ask node, follow, parts, references or cause missing before settlement: initialized=%t err=%v", initialized, err)
	}
	// The opened ask's own tie: its shaped tuple to r1, caused by its ask.opened, and that tie's
	// projection, a block_refs row of a1 naming the ask's node.
	if held, err := graphstore.CurrentOut(t.Context(), database.Pool, graphstore.KindAsk, askID, []string{refs.TupleShaped}); err != nil ||
		len(held) != 1 || held[0].ToKind != refs.BlockNodeKind || held[0].ToID != spec.address("r1") || held[0].SourceEvent != opened {
		t.Fatalf("the opened ask's shaped = %+v (%v), want one to %s caused by ask.opened %d", held, err, spec.address("r1"), opened)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs where artifact_id = $1::text::uuid and block_id = 'a1' and kind = $2
		  and node_kind = $3 and node_address = $4 and to_kind = $5 and to_id = $6
	`, spec.id, refs.TupleShaped, graphstore.KindAsk, askID, refs.BlockNodeKind, spec.address("r1")); n != 1 {
		t.Fatalf("the opened ask's shaped tie has %d block_refs projections on its node, want one", n)
	}
	// Read the live block before any settlement: its state must already come from the ask
	// opened by the create, not from a later repair or from caller-supplied attributes.
	text := textRead(t, handler, "/api/v1/artifacts/"+spec.id+"/text", true)
	if text.Code != http.StatusOK {
		t.Fatalf("read the created spec's ask block: status=%d body=%s", text.Code, text.Body.String())
	}
	live := decodeBody[struct {
		Markdown string          `json:"markdown"`
		Asks     []model.TextAsk `json:"asks"`
	}](t, text)
	if len(live.Asks) != 1 || live.Asks[0].BlockID != "a1" || live.Asks[0].State != "open" ||
		strings.Contains(live.Markdown, ` invalid="`) {
		t.Fatalf("the live spec's ask blocks = %+v, text:\n%s\nwant the opened ask at a1 with no invalid marker", live.Asks, live.Markdown)
	}
	// Capture row identity as well as the entire immutable tuple history: a second assertion
	// or any retraction during either settlement changes this snapshot. The block index's
	// settlement writes each typed block's in_document tuple after the commit (R1a leaves the
	// spec's block graph to it), so the snapshot leaves those out; the create writes none of
	// them, and the settlement's are read whole below. Any other tuple a settlement adds,
	// restates or retracts still changes the snapshot.
	typedBlocks := []string{spec.address("d1"), spec.address("g1")}
	snapshot := func() string {
		t.Helper()
		var result string
		if err := database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
			 'nodes', (select jsonb_agg(jsonb_build_array(to_jsonb(n), n.xmin::text) order by n.kind, n.id)
			           from graph_nodes n where n.kind = 'block' and n.id = any($1::text[]) or n.kind = 'ask' and n.id = $2),
			 'tuples', (select jsonb_agg(to_jsonb(t) order by t.seq) from graph_tuples t
			            where t.from_kind = 'block' and t.from_id = any($1::text[]) and t.kind <> $4
			               or t.from_kind = 'ask' and t.from_id = $2),
			 'ask', (select to_jsonb(q) from asks q where q.id = $2::uuid),
			 'followers', (select jsonb_agg(to_jsonb(f) order by f.session_id) from ask_followers f where f.ask_id = $2::uuid),
			 'parts', (select jsonb_agg(to_jsonb(b) order by b.block_id) from ask_blocks b where b.ask_id = $2::uuid),
			 'texts', (select jsonb_agg(to_jsonb(x) order by x.block_id, x.revision) from ask_block_texts x where x.ask_id = $2::uuid),
			 'ties', (select jsonb_agg(jsonb_build_array(r.block_id, r.kind, r.to_kind, r.to_id, r.node_kind, r.node_address,
			                  r.created_version, r.created_at) order by r.block_id, r.kind, r.to_id)
			          from block_refs r where r.artifact_id = $3::text::uuid and r.kind in ('decided_by', 'shaped', 'from_ask'))
			)::text
		`, typedBlocks, askID, spec.id, refs.TupleInDocument).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	type documentTie struct {
		From, ToKind, ToID string
		Cause              int64
		Asserted           bool
	}
	// blockDocumentTies is every in_document tuple of the typed blocks, assertions and
	// retractions alike, in the order they were written.
	blockDocumentTies := func() []documentTie {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `
			select from_id, to_kind, to_id, source_event, asserted from graph_tuples
			where from_kind = 'block' and from_id = any($1::text[]) and kind = $2
			order by from_id, seq
		`, typedBlocks, refs.TupleInDocument)
		if err != nil {
			t.Fatal(err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowToStructByPos[documentTie])
		if err != nil {
			t.Fatal(err)
		}
		return held
	}
	if held := blockDocumentTies(); len(held) != 0 {
		t.Fatalf("create wrote the typed blocks' in_document tuples %+v, want none: they are the block index's", held)
	}
	before := snapshot()
	if n := countRows(t, database, `
		select count(*) from (
			select from_kind, from_id, kind, to_kind, to_id from graph_tuples
			where from_kind = 'block' and from_id = any($1::text[]) or from_kind = 'ask' and from_id = $2
			group by from_kind, from_id, kind, to_kind, to_id
			having count(*) <> 1 or not bool_and(asserted)
		) repeated_or_retracted
	`, []string{spec.address("d1"), spec.address("g1")}, askID); n != 0 {
		t.Fatalf("create left %d repeated or retracted typed relations, want none", n)
	}
	documents := deps.Docs.(*docs.Service)
	settleIssue(t, documents, issue.Key)
	settleCreatedSpecIndex(t, database, documents, spec.id)
	runCreatedSpecIndexPass(t, documents)
	requireIndexedAt(t, database, spec.id, 1)
	if after := snapshot(); after != before {
		t.Fatalf("settlement changed typed nodes, tuples or native ask initialization:\nbefore %s\nafter  %s", before, after)
	}
	// The only rows the settlement adds to the typed blocks are the block index's own: one
	// asserted in_document tuple per typed block, to the spec, caused by issue.created.
	wantTies := []documentTie{
		{From: spec.address("d1"), ToKind: graphstore.KindArtifact, ToID: spec.refKey, Cause: created, Asserted: true},
		{From: spec.address("g1"), ToKind: graphstore.KindArtifact, ToID: spec.refKey, Cause: created, Asserted: true},
	}
	if held := blockDocumentTies(); !reflect.DeepEqual(held, wantTies) {
		t.Fatalf("the typed blocks' in_document tuples after settlement = %+v, want %+v", held, wantTies)
	}
	if n := countRows(t, database, `select count(*) from asks where block_artifact_id = $1 and block_id = 'a1'`, spec.id); n != 1 {
		t.Fatalf("settlement left %d asks of a1, want the original one", n)
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'ask.opened'`, issue.Key); n != 1 {
		t.Fatalf("settlement appended %d ask.opened events, want the create's one", n)
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent); n != 1 {
		t.Fatalf("settlement appended %d index events, want one", n)
	}
	for {
		select {
		case event := <-published:
			if event.Type == "issue.created" || event.Type == "ask.opened" {
				t.Fatalf("create or settlement published %s twice: %+v", event.Type, event)
			}
		default:
			goto drained
		}
	}
drained:
	if logged := lines.String(); strings.Count(logged, `msg="dispatch: created spec typed-node pass"`) != 1 ||
		!strings.Contains(logged, "status=committed") || !strings.Contains(logged, "timing_complete=true") ||
		!strings.Contains(logged, "planning_ms=") || !strings.Contains(logged, "typed_write_ms=") ||
		!strings.Contains(logged, "queued_write_envelope_ms=") || !strings.Contains(logged, "duration_ms=") {
		t.Fatalf("missing the typed create's committed timing record: %s", logged)
	}
	// A deferred constraint fails COMMIT after the event callbacks have run. Neither
	// issue.created nor the new ask's own event may escape that rolled-back transaction.
	if _, err := database.Pool.Exec(t.Context(), `
		create function refuse_typed_create_commit() returns trigger language plpgsql as $$
		begin raise exception 'refuse this create at commit'; end; $$;
		create constraint trigger refuse_typed_create_commit after insert on asks
		deferrable initially deferred for each row execute function refuse_typed_create_commit()
	`); err != nil {
		t.Fatal(err)
	}
	refused := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEBT", "title": "Roll back the typed create", "force": true, "actor": sessionActor(),
		"spec": ":::ask{#rolledback}\nDoes this transaction commit?\n:::\n",
	})
	if refused.Code != http.StatusInternalServerError {
		t.Fatalf("deferred commit refusal: status=%d body=%s", refused.Code, refused.Body.String())
	}
	if n := countRows(t, database, `select count(*) from issues where title = 'Roll back the typed create'`); n != 0 {
		t.Fatalf("failed commit kept %d issues", n)
	}
	select {
	case event := <-published:
		t.Fatalf("failed create published %+v", event)
	default:
	}
	for _, line := range strings.Split(lines.String(), "\n") {
		if strings.Contains(line, `msg="dispatch: created spec typed-node pass"`) && strings.Contains(line, "status=failed") {
			if strings.Contains(line, "duration_ms=") || strings.Contains(line, "typed_write_ms=") {
				t.Fatalf("failed create reported a usable duration: %s", line)
			}
			return
		}
	}
	t.Fatal("failed create logged no failed timing record")
}
