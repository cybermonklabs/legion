package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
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
)

// lagSnapshot is everything the index of issueKey's spec and the writes against its blocks leave
// in the store, with every id that two issues of one text do not share made the same: the
// issue's key as $K, a block named by the first text the index recorded of it, an interaction as
// $run, and every node outside the spec by its kind alone. It holds each spec block's node, its
// tuples, the tuples of other nodes into it, the block rows, the block_refs rows and the
// document's refs rows, each with the type of the event that caused or stamped it, the versions
// indexed, the texts recorded, and the count of settlement events, so two issues whose
// snapshots are equal hold the same rows, causes and stamps.
func lagSnapshot(t *testing.T, database *store.Store, issueKey string) string {
	t.Helper()
	var snapshot string
	if err := database.Pool.QueryRow(t.Context(), `
		with d as (
			select id, ref_key from artifacts where issue_key = $1 and is_primary
		), label as (
			select n.id, coalesce((
				select x.text from document_block_texts x cross join d
				where x.artifact_id = d.id and x.block_id = split_part(n.id, '#', 2) and x.text is not null
				order by x.version limit 1), n.id) as name
			from graph_nodes n cross join d
			where n.kind = 'block' and starts_with(n.id, d.ref_key || '#')
		)
		select jsonb_build_object(
		 'nodes', (select jsonb_agg(entry order by entry::text) from (
		           select jsonb_build_array(l.name, n.supertag, n.state, n.visibility, e.type) as entry
		           from graph_nodes n join label l on l.id = n.id left join events e on e.id = n.source_event
		           where n.kind = 'block') entries),
		 'out', (select jsonb_agg(entry order by entry::text) from (
		         select jsonb_build_array(l.name, g.kind, g.to_kind,
		                  case when g.to_kind = 'interaction' then '$run'
		                       when g.to_id = d.ref_key then '$spec'
		                       else coalesce(tl.name, g.to_id) end,
		                  g.asserted, e.type, le.type) as entry
		         from graph_tuples g join label l on g.from_kind = 'block' and g.from_id = l.id
		         cross join d left join label tl on g.to_kind = 'block' and tl.id = g.to_id
		         left join events e on e.id = g.source_event left join events le on le.id = g.legacy_source_seq) entries),
		 'in', (select jsonb_agg(entry order by entry::text) from (
		        select jsonb_build_array(g.from_kind, g.kind, l.name, g.asserted, e.type) as entry
		        from graph_tuples g join label l on g.to_kind = 'block' and g.to_id = l.id
		        left join events e on e.id = g.source_event
		        where not (g.from_kind = 'block' and g.from_id in (select id from label))) entries),
		 'blocks', (select jsonb_agg(entry order by entry::text) from (
		            select jsonb_build_array(b.type, b.excerpt, b.changed_version, p.excerpt, coalesce(l.name, b.node_address)) as entry
		            from document_blocks b cross join d
		            left join document_blocks p on p.artifact_id = b.artifact_id and p.block_id = b.parent_block_id
		            left join label l on l.id = b.node_address
		            where b.artifact_id = d.id) entries),
		 'block_refs', (select jsonb_agg(entry order by entry::text) from (
		                select jsonb_build_array(coalesce(l.name, r.block_id), r.kind, r.to_kind, coalesce(tl.name, r.to_id),
		                         r.node_kind, r.created_version, e.type) as entry
		                from block_refs r cross join d
		                left join label l on l.id = d.ref_key || '#' || r.block_id
		                left join label tl on r.to_kind = 'block' and tl.id = r.to_id
		                left join events e on e.id = r.source_seq
		                where r.artifact_id = d.id) entries),
		 'refs', (select jsonb_agg(entry order by entry::text) from (
		          select jsonb_build_array(r.to_kind, r.to_id, r.kind, e.type) as entry
		          from refs r cross join d left join events e on e.id = r.source_seq
		          where r.from_kind = 'artifact' and r.from_id = d.id::text) entries),
		 'indexed', (select jsonb_agg(i.version order by i.version) from document_indexed_versions i cross join d where i.artifact_id = d.id),
		 'texts', (select jsonb_agg(jsonb_build_array(x.version, x.text) order by x.version, x.text)
		           from document_block_texts x cross join d where x.artifact_id = d.id),
		 'owed', (select jsonb_build_array(b.version, b.store_version, b.store_owed_at is not null, b.create_owed_at is not null)
		          from document_block_versions b cross join d where b.artifact_id = d.id),
		 'settlements', (select count(*) from events where issue_key = $1 and type = $2)
		)::text
	`, issueKey, docs.ReferencesIndexedEvent).Scan(&snapshot); err != nil {
		t.Fatalf("read the snapshot of %s's spec: %v", issueKey, err)
	}
	return keywordUUID.ReplaceAllString(strings.ReplaceAll(snapshot, issueKey, "$K"), "$$U")
}

// answerTime matches each time a route's answer holds, an RFC 3339 time with its offset.
var answerTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}T[0-9:.]+(Z|[+-]\d{2}:\d{2})`)

// normalAnswer is a route's answer with what two issues of one text do not share made the same:
// the issue's key, every uuid and every time.
func normalAnswer(response *httptest.ResponseRecorder, issueKey string) string {
	body := strings.ReplaceAll(response.Body.String(), issueKey, "$K")
	body = keywordUUID.ReplaceAllString(body, "$$U")
	return answerTime.ReplaceAllString(body, "$$T")
}

// settledSpec settles the created spec of issue as the block-index reconciliation does, before any
// other spec of the server is created: the reconciliation's pass pays every debt it finds.
func settledSpec(t *testing.T, database *store.Store, deps Deps, issue model.Issue) {
	t.Helper()
	settleCreatedSpecIndex(t, database, deps.Docs.(*docs.Service), issue.PrimaryArtifactID)
}

// requirePaidOnce fails unless issue's spec owes no index, holds one settlement event, and the
// reconciliation, run once more, appends none: the write paid the debt as the settlement pays it,
// and the settlement then finds nothing owed.
func requirePaidOnce(t *testing.T, database *store.Store, deps Deps, issue model.Issue) {
	t.Helper()
	settlements := func() int64 {
		return countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent)
	}
	if n := countRows(t, database, `select count(*) from document_block_versions where artifact_id = $1 and (version is null or create_owed_at is not null)`, issue.PrimaryArtifactID); n != 0 {
		t.Fatalf("%s's spec still owes its index after the write", issue.Key)
	}
	if n := settlements(); n != 1 {
		t.Fatalf("%s holds %d settlement events after the write, want the one its payment appended", issue.Key, n)
	}
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	if n := settlements(); n != 1 {
		t.Fatalf("the reconciliation after the write appended a second settlement event to %s: %d", issue.Key, n)
	}
}

// A create writes, in its own transaction, the node of each requirement, check and plan task of
// its spec, with its part_of and serves and each serves' block_refs row, all caused by
// issue.created (Verification v17, c-index-after-commit part (1a)): read right after the commit,
// before any settlement can run (settle is an hour, and no block-index loop runs), while the rest of
// the spec's index stays owed with the create's index deferral on - no block row, no in_document
// tuple. The settlement then leaves every one of those rows as it was, written once, and adds the
// block index's own rows beside them.
func TestACreatedSpecWritesItsRequirementCheckAndPlanTaskNodesBeforeSettlement(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "DEBT")
	issue := createSpecForIndex(t, handler, "Requirement, check and plan task nodes",
		"An opening paragraph.\n\n"+
			":::requirement{#r1}\nEvery read answers in a second.\n:::\n\n"+
			":::requirement{#r2}\nEvery write is idempotent.\n:::\n\n"+
			checkServing("c1", "dispatch://DEBT-1/spec#b-r1")+"\n"+
			":::plan_task{#t1 serves=\"dispatch://DEBT-1/spec#b-r2\" steps=\"implementer\"}\nMake the write idempotent.\n:::\n")
	if issue.Key != "DEBT-1" {
		t.Fatalf("created %s, want DEBT-1, whose spec the serves name", issue.Key)
	}
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	created := versionWrittenBy(t, database, spec.id, 1).event
	nodes := []string{spec.address("r1"), spec.address("r2"), spec.address("c1"), spec.address("t1")}
	for _, address := range nodes {
		node, held, err := graphstore.ReadNode(t.Context(), database.Pool, refs.BlockNodeKind, address)
		if err != nil || !held {
			t.Fatalf("the create wrote no node of %s (%v): its requirements', checks' and plan tasks' nodes wait for the settlement", address, err)
		}
		if node.Supertag != refs.BlockSupertag || node.State != graphstore.StateLive || node.SourceEvent != created {
			t.Fatalf("the node of %s is %+v, want a live block caused by issue.created %d", address, node, created)
		}
		placed := currentTies(t, database, address, graphstore.TuplePartOf)
		if len(placed) != 1 || placed[0].ToKind != graphstore.KindArtifact || placed[0].ToID != spec.refKey || placed[0].SourceEvent != created {
			t.Fatalf("%s part_of = %+v, want one to the spec %s caused by issue.created %d", address, placed, spec.refKey, created)
		}
	}
	for _, serves := range []struct{ from, to string }{{"c1", "r1"}, {"t1", "r2"}} {
		held := currentTies(t, database, spec.address(serves.from), refs.TupleServes)
		if len(held) != 1 || held[0].ToKind != refs.BlockNodeKind || held[0].ToID != spec.address(serves.to) || held[0].SourceEvent != created {
			t.Fatalf("%s serves = %+v, want one to %s caused by issue.created %d", serves.from, held, spec.address(serves.to), created)
		}
		if n := countRows(t, database, `
			select count(*) from block_refs where artifact_id = $1::text::uuid and block_id = $2 and kind = $3
			  and to_kind = $4 and to_id = $5 and node_kind = $4 and node_address = $6 and created_version = 1
		`, spec.id, serves.from, refs.TupleServes, refs.BlockNodeKind, spec.address(serves.to), spec.address(serves.from)); n != 1 {
			t.Fatalf("%s's serves has %d block_refs projections, want one", serves.from, n)
		}
	}
	if n := countRows(t, database, `select count(*) from document_blocks where artifact_id = $1::text::uuid`, spec.id); n != 0 {
		t.Fatalf("the create wrote %d block rows, want the block index owed", n)
	}
	if n := countRows(t, database, `select count(*) from graph_tuples where from_kind = 'block' and from_id = any($1::text[]) and kind = $2`, nodes, refs.TupleInDocument); n != 0 {
		t.Fatalf("the create wrote %d in_document tuples, want them owed with the block graph", n)
	}
	if n := countRows(t, database, `select count(*) from graph_nodes where kind = 'block' and starts_with(id, $1 || '#')`, spec.refKey); n != int64(len(nodes)) {
		t.Fatalf("the create wrote %d block nodes, want the %d of its requirements, check and plan task alone", n, len(nodes))
	}
	snapshot := func() string {
		t.Helper()
		var result string
		if err := database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
			 'nodes', (select jsonb_agg(jsonb_build_array(to_jsonb(n), n.xmin::text) order by n.id)
			           from graph_nodes n where n.kind = 'block' and n.id = any($1::text[])),
			 'tuples', (select jsonb_agg(to_jsonb(g) order by g.seq) from graph_tuples g
			            where g.from_kind = 'block' and g.from_id = any($1::text[]) and g.kind <> $2),
			 'serves', (select jsonb_agg(jsonb_build_array(r.block_id, r.kind, r.to_kind, r.to_id, r.node_kind, r.node_address,
			                  r.created_version, r.created_at) order by r.block_id)
			            from block_refs r where r.artifact_id = $3::text::uuid and r.kind = $4)
			)::text
		`, nodes, refs.TupleInDocument, spec.id, refs.TupleServes).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := snapshot()
	settleCreatedSpecIndex(t, database, deps.Docs.(*docs.Service), spec.id)
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	requireIndexedAt(t, database, spec.id, 1)
	if after := snapshot(); after != before {
		t.Fatalf("the settlement changed the create's nodes, tuples or serves rows:\nbefore %s\nafter  %s", before, after)
	}
	if n := countRows(t, database, `
		select count(*) from (
			select from_id, kind, to_kind, to_id from graph_tuples
			where from_kind = 'block' and from_id = any($1::text[]) and kind in ($2, $3)
			group by from_id, kind, to_kind, to_id having count(*) <> 1 or not bool_and(asserted)
		) repeated
	`, nodes, graphstore.TuplePartOf, refs.TupleServes); n != 0 {
		t.Fatalf("the settlement stated %d part_of or serves a second time", n)
	}
	if n := countRows(t, database, `select count(*) from graph_tuples where from_kind = 'block' and from_id = any($1::text[]) and kind = $2 and source_event = $3`, nodes, refs.TupleInDocument, created); n != int64(len(nodes)) {
		t.Fatalf("the settlement wrote %d in_document tuples caused by issue.created, want one a block", n)
	}
	if n := countRows(t, database, `
		select count(*) from block_refs r join events e on e.id = r.source_seq
		where r.artifact_id = $1::text::uuid and r.kind = $2 and e.type = $3
	`, spec.id, refs.TupleServes, docs.ReferencesIndexedEvent); n != 2 {
		t.Fatalf("%d serves rows carry the settlement's stamp, want both", n)
	}
	if n := countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, issue.Key, docs.ReferencesIndexedEvent); n != 1 {
		t.Fatalf("the settlement appended %d index events, want one", n)
	}
}

// lagEditSpec is a spec of paragraphs beside two decisions, each holding a reading, and two
// requirements: the edit below drops one decision with its reading and one requirement, and keeps
// one of each type.
const lagEditSpec = "An opening paragraph.\n\n" +
	"::::decision{#d1}\nKeep one region.\n\n:::reading{#g1}\nThe team reads one region as cheaper.\n:::\n::::\n\n" +
	"::::decision{#d2}\nShard by tenant.\n\n:::reading{#g2}\nThe team reads sharding as later work.\n:::\n::::\n\n" +
	":::requirement{#r1}\nEvery read answers in a second.\n:::\n\n" +
	":::requirement{#r2}\nEvery write is idempotent.\n:::\n\n" +
	"A closing paragraph.\n"

// An edit made inside the lag, for a run, pays the first version's create debt first and then
// indexes its own version against those rows (Verification v18, c-index-after-commit part (2b);
// spec v24, "A version that an edit supersedes first"): each block it dropped - a decision, its
// reading and a requirement, whose nodes the create wrote - is gone and named changed by the run,
// each block it kept - a decision, a reading and a requirement - stays live and is named changed
// by no run, and the spec's rows, gone marks, typed nodes, references, causes and stamps equal
// those of the same edit made after the settlement, on a second spec of the same text settled
// first. The edit's payment is the settlement's one event, and the reconciliation that runs after
// it appends none.
func TestAnEditInsideTheLagGivesTheRowsOfTheSameEditAfterTheSettlement(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	server := directServer(deps)
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "DEBT")
	settled := createSpecForIndex(t, handler, "Edited after the settlement", lagEditSpec)
	settledSpec(t, database, deps, settled)
	lagging := createSpecForIndex(t, handler, "Edited inside the lag", lagEditSpec)
	edit := func(issue model.Issue) string {
		t.Helper()
		run, err := server.recordGoingRequest(ctx, model.Actor{Kind: "user", ID: "alice"}, "", "Edit the spec for me.")
		if err != nil {
			t.Fatalf("record alice's run: %v", err)
		}
		runWindowAhead(t, database, run.ID)
		edited := requestForRun(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts/spec/edits", map[string]any{
			"ops": []map[string]any{{"op": "delete", "block": "d2"}, {"op": "delete", "block": "r2"}},
		}, "alice", run.ID)
		if edited.Code != http.StatusOK && edited.Code != http.StatusCreated {
			t.Fatalf("edit %s's spec under the run's header: status=%d body=%s", issue.Key, edited.Code, edited.Body.String())
		}
		return run.ID
	}
	for _, issue := range []model.Issue{lagging, settled} {
		run := edit(issue)
		spec := issue.Key + "/spec"
		for _, block := range []struct {
			id, state string
			changed   int
		}{
			{"d1", graphstore.StateLive, 0}, {"g1", graphstore.StateLive, 0}, {"r1", graphstore.StateLive, 0},
			{"d2", graphstore.StateGone, 1}, {"g2", graphstore.StateGone, 1}, {"r2", graphstore.StateGone, 1},
		} {
			node, held, err := graphstore.ReadNode(ctx, database.Pool, refs.BlockNodeKind, spec+"#"+block.id)
			if err != nil || !held || node.State != block.state {
				t.Errorf("%s: the node of %s is %+v (held %t, %v), want %s", issue.Key, block.id, node, held, err, block.state)
			}
			if got := changedByRunCount(t, database, refs.BlockNodeKind, spec+"#"+block.id, run); got != block.changed {
				t.Errorf("%s: block %s holds %d changed_by_run tuples to the run, want %d", issue.Key, block.id, got, block.changed)
			}
		}
	}
	if got, want := lagSnapshot(t, database, lagging.Key), lagSnapshot(t, database, settled.Key); got != want {
		t.Fatalf("the edit inside the lag left rows other than the same edit after the settlement:\ninside the lag %s\nafter          %s", got, want)
	}
	requirePaidOnce(t, database, deps, lagging)
}

// lagWriteSpec is the spec of an issue each write of newSpecBlockWrites names a block of: a
// paragraph and one requirement.
const lagWriteSpec = "An opening paragraph.\n\n:::requirement{#r1}\nEvery read answers in a second.\n:::\n\n"

// lagWriteChecked is lagWriteSpec with a check serving its requirement, for the issue key will be:
// the check a risk names.
func lagWriteChecked(key string) string {
	return lagWriteSpec + checkServing("c1", "dispatch://"+key+"/spec#b-r1")
}

// newSpecBlockWrite is one write that names a block of a new spec.
type newSpecBlockWrite struct {
	name string
	// text is the spec of the issue key will be, which a check of its own may name.
	text func(key string) string
	// write makes the write against issue's spec as alice, on handler; other is an issue the
	// server created first, whose own spec owes nothing.
	write func(t *testing.T, handler http.Handler, other, issue string) *httptest.ResponseRecorder
	want  int
}

// newSpecBlockWrites is one write of each route that names a block of a new spec, and so pays its
// owed index first (payOwedSpecIndexes). A test that makes them all on one issue makes them in this
// order: the settle of the live requirement comes before the state that makes it proposed, and so
// is refused with 409 there too.
var newSpecBlockWrites = []newSpecBlockWrite{
	{"a lens invoked on a requirement", func(string) string { return lagWriteSpec },
		func(t *testing.T, handler http.Handler, _, issue string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/lenses", map[string]any{
				"on": "dispatch://" + issue + "/spec#b-r1", "kind": "trade-off",
			}, "alice")
		}, http.StatusCreated},
	{"the settle of a live requirement", func(string) string { return lagWriteSpec },
		func(t *testing.T, handler http.Handler, _, issue string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, statePath(issue, "dispatch://"+issue+"/spec#b-r1", "settle"), nil, "alice")
		}, http.StatusConflict},
	{"a requirement's state", func(string) string { return lagWriteSpec },
		func(t *testing.T, handler http.Handler, _, issue string) *httptest.ResponseRecorder {
			return writeStateAs(t, handler, issue, "dispatch://"+issue+"/spec#b-r1", graphstore.StateProposed, "alice")
		}, http.StatusOK},
	{"a requirement's constrained_by", func(string) string { return lagWriteSpec },
		func(t *testing.T, handler http.Handler, _, issue string) *httptest.ResponseRecorder {
			written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/constraints", map[string]any{
				"standard": "Every read answers in a second", "reference": "the service's own target",
			}, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("write the constraint: status=%d body=%s", written.Code, written.Body.String())
			}
			constraint := decodeBody[constraintRead](t, written)
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+nodePath(issue+"/spec#r1", "pointers"), map[string]any{
				"kind": graphstore.TupleConstrainedBy, "action": pointerAppend, "to": constraint.Address,
			}, "alice")
		}, http.StatusOK},
	{"a risk of another issue prevented by the spec's check", lagWriteChecked,
		func(t *testing.T, handler http.Handler, other, issue string) *httptest.ResponseRecorder {
			lens := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+other+"/lenses", map[string]any{
				"on": "dispatch://" + other + "/spec", "kind": graphstore.LensKindPreMortem,
			}, "alice")
			if lens.Code != http.StatusCreated {
				t.Fatalf("invoke the pre-mortem: status=%d body=%s", lens.Code, lens.Body.String())
			}
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+other+"/risks", map[string]any{
				"lens": decodeBody[lensInvoked](t, lens).Address, "heading": "The read slows down",
				"early_warning": "The p99 climbs", "prevention": "The read's check",
				"prevented_by": "dispatch://" + issue + "/spec#b-c1",
			}, "alice")
		}, http.StatusCreated},
	{"a finding under a requirement", func(string) string { return lagWriteSpec },
		func(t *testing.T, handler http.Handler, _, issue string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+nodePath(issue+"/spec#r1", "findings"),
				map[string]any{"text": "Misplaced."}, "alice")
		}, http.StatusBadRequest},
}

// Each write that names a block of a new spec (newSpecBlockWrites), made right after the create
// and before any settlement can run, answers what the same write answers after the settlement and
// leaves the same rows, causes and stamps: the write pays the spec's owed index first, in its own
// transaction, as the settlement pays it (payOwedSpecIndexes), and the reconciliation then finds
// nothing owed. Each write runs on a server of its own against a spec created after a second one
// of the same text was settled, so the comparison's spec owes its index until its write.
func TestEachWriteOnANewSpecsBlockAnswersRightAfterTheCreateAsAfterTheSettlement(t *testing.T) {
	t.Parallel()
	for _, write := range newSpecBlockWrites {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
			createReferenceAPIProject(t, handler, "LAG")
			other := createSpecIn(t, handler, "LAG", "The issue a risk stands under", lagWriteSpec)
			settled := createSpecIn(t, handler, "LAG", "Written after the settlement", write.text("LAG-2"))
			settledSpec(t, database, deps, settled)
			lagging := createSpecIn(t, handler, "LAG", "Written right after the create", write.text("LAG-3"))
			if other.Key != "LAG-1" || settled.Key != "LAG-2" || lagging.Key != "LAG-3" {
				t.Fatalf("created %s, %s and %s, want LAG-1, LAG-2 and LAG-3, whose specs the checks name", other.Key, settled.Key, lagging.Key)
			}
			inLag := write.write(t, handler, other.Key, lagging.Key)
			after := write.write(t, handler, other.Key, settled.Key)
			if inLag.Code != write.want || after.Code != write.want {
				t.Fatalf("%s: right after the create status=%d body=%s; after the settlement status=%d body=%s; want %d both",
					write.name, inLag.Code, inLag.Body.String(), after.Code, after.Body.String(), write.want)
			}
			if got, want := normalAnswer(inLag, lagging.Key), normalAnswer(after, settled.Key); got != want {
				t.Fatalf("%s answers right after the create %s, want what it answers after the settlement %s", write.name, got, want)
			}
			if write.want >= http.StatusBadRequest {
				// A refused write rolls its payment back with the rest of it, and so stores nothing:
				// the spec owes its index as the create left it.
				if n := countRows(t, database, `select count(*) from document_block_versions where artifact_id = $1 and create_owed_at is not null`, lagging.PrimaryArtifactID); n != 1 {
					t.Fatalf("%s's refusal left the spec's create debt paid, want it rolled back with the write", write.name)
				}
				return
			}
			if got, want := lagSnapshot(t, database, lagging.Key), lagSnapshot(t, database, settled.Key); got != want {
				t.Fatalf("%s right after the create left other rows than after the settlement:\nright after %s\nafter       %s", write.name, got, want)
			}
			requirePaidOnce(t, database, deps, lagging)
		})
	}
}

// createSpecIn creates an issue of project titled title with spec as alice, blocked by blockers;
// createSpecForIndex is the same create in the project DEBT.
func createSpecIn(t *testing.T, handler http.Handler, project, title, spec string, blockers ...string) model.Issue {
	t.Helper()
	return requireCreatedIssue(t, createIssueRequest(t, handler, map[string]any{
		"project": project, "title": title, "spec": spec, "blocked_by": blockers, "force": true,
	}))
}

// paymentTables reads, in one statement, what a payment of a created spec's first index writes
// (docs' payOwedIndex): each of document_block_versions, document_blocks, block_refs, graph_nodes
// and graph_tuples as its row count and a digest of its rows with each row's xmin, so a row a
// transaction inserts, updates or deletes changes it, and the count of settlement events.
const paymentTables = `select concat_ws(' | ',
	(select count(*) || ' ' || coalesce(md5(string_agg(t.xmin::text || ':' || t::text, ',' order by t::text)), '') from document_block_versions t),
	(select count(*) || ' ' || coalesce(md5(string_agg(t.xmin::text || ':' || t::text, ',' order by t::text)), '') from document_blocks t),
	(select count(*) || ' ' || coalesce(md5(string_agg(t.xmin::text || ':' || t::text, ',' order by t::text)), '') from block_refs t),
	(select count(*) || ' ' || coalesce(md5(string_agg(t.xmin::text || ':' || t::text, ',' order by t::text)), '') from graph_nodes t),
	(select count(*) || ' ' || coalesce(md5(string_agg(t.xmin::text || ':' || t::text, ',' order by t::text)), '') from graph_tuples t),
	(select count(*) from events where type = 'artifact.references_indexed'))`

// observedPayment is one payment of a created spec's first index a test observed in its own
// transaction (docs.Service.ObserveCreateDebtPaymentsForTest): whether it indexed the spec, and
// what paymentTables read before it and after it, or why the read failed.
type observedPayment struct {
	indexed       bool
	before, after string
	err           error
}

// With the create's index deferral off, every spec a create writes is indexed by its create and
// owes nothing, so the payments that stay on whatever the setting - the edit's of a spec's second
// version (payCreatedSpecDebt) and each write route's (payOwedSpecIndexes) - find nothing owed and
// write nothing: each acts only where a debt row exists. A create, then an edit of its spec and
// each write of newSpecBlockWrites, in its order, on that one issue: each pays at least once, read
// in the payment's own transaction before it reads the debt and once it has returned, and every
// payment indexed nothing and left document_block_versions, document_blocks, block_refs,
// graph_nodes, graph_tuples and the settlement events as it found them. The reconciliation then
// finds nothing to settle either.
func TestTheIndexPaymentsFindNothingOwedWithTheDeferralOff(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	var mu sync.Mutex
	var observed []observedPayment
	deps.Docs.(*docs.Service).ObserveCreateDebtPaymentsForTest(func(ctx context.Context, tx pgx.Tx) func(bool) {
		var payment observedPayment
		payment.err = tx.QueryRow(ctx, paymentTables).Scan(&payment.before)
		return func(indexed bool) {
			payment.indexed = indexed
			payment.err = errors.Join(payment.err, tx.QueryRow(ctx, paymentTables).Scan(&payment.after))
			mu.Lock()
			defer mu.Unlock()
			observed = append(observed, payment)
		}
	})
	payments := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(observed)
	}
	createReferenceAPIProject(t, handler, "LAG")
	other := createSpecIn(t, handler, "LAG", "The issue a risk stands under", lagWriteSpec)
	issue := createSpecIn(t, handler, "LAG", "Written with the deferral off", lagWriteChecked("LAG-2"))
	if other.Key != "LAG-1" || issue.Key != "LAG-2" {
		t.Fatalf("created %s and %s, want LAG-1 and LAG-2, whose spec the check names", other.Key, issue.Key)
	}
	edit := newSpecBlockWrite{name: "an edit writing the spec's second version", want: http.StatusOK,
		write: func(t *testing.T, handler http.Handler, _, issue string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts/spec/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A paragraph the edit adds."}}, "summary": "edit",
			}, "alice")
		}}
	for _, write := range append([]newSpecBlockWrite{edit}, newSpecBlockWrites...) {
		before := payments()
		if response := write.write(t, handler, other.Key, issue.Key); response.Code != write.want {
			t.Fatalf("%s: status=%d body=%s, want %d", write.name, response.Code, response.Body.String(), write.want)
		}
		if payments() == before {
			t.Fatalf("%s made no payment of a created spec's index, so this test no longer reads its payment", write.name)
		}
	}
	mu.Lock()
	for index, payment := range observed {
		if payment.err != nil || payment.indexed || payment.before != payment.after {
			t.Errorf("payment %d of %d: indexed=%t err=%v, tables before %s, after %s; want nothing owed, nothing indexed and nothing written",
				index+1, len(observed), payment.indexed, payment.err, payment.before, payment.after)
		}
	}
	mu.Unlock()
	runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
	if n := countRows(t, database, `select count(*) from events where type = $1`, docs.ReferencesIndexedEvent); n != 0 {
		t.Fatalf("the writes and the reconciliation after them appended %d settlement events, want none", n)
	}
}

// A spec past the inline bound keeps main's rule - no write pays its first version's index - but
// the nodes its create wrote of its requirements, checks and plan tasks are no less the store's: a
// write that drops one before the spec's first index states its node gone, and the reconciliation
// that then indexes the latest version leaves it gone. An edit indexes its own version whatever
// its size (docs' writeVersionTx calls indexDocument), so its block index's first indexing of a
// document no pass has indexed states the node gone (refs.PlanBlocks), whether that version is
// past the bound or within it. A whole-text upload past the bound leaves its version's blocks to
// the reconciliation, and its typed-node pass over the empty index states the node gone at the
// upload's commit (refs.PlanDecisionNodes). The reconciliation's first indexing would state it
// gone as well, only later, so the upload is the one case that tells that branch of
// PlanDecisionNodes from its absence, and the reason it is here: with the branch's condition made
// false, r2 is still live after the upload, and the check there fails, while the check after the
// reconciliation passes. The bound is lowered to one block (deferBlockIndexBlocks), the test hook
// the deferral tests take, so the spec passes it with three paragraphs' worth of blocks. It holds
// with the create's index deferral on, whose create writes those nodes beside its debt, and off,
// whose create's own index leaves a spec past the bound to the reconciliation, as main's does, and
// writes those nodes beside it (docs' indexBeside).
func TestAnEditOfASpecPastTheBoundStatesGoneTheCreatedNodesItDrops(t *testing.T) {
	t.Parallel()
	// edit deletes drops from the spec in one edit.
	edit := func(drops ...string) func(*testing.T, http.Handler, *store.Store, model.Issue) {
		return func(t *testing.T, handler http.Handler, _ *store.Store, issue model.Issue) {
			t.Helper()
			ops := make([]map[string]any, 0, len(drops))
			for _, block := range drops {
				ops = append(ops, map[string]any{"op": "delete", "block": block})
			}
			editSpec(t, handler, issue.Key, ops)
		}
	}
	// upload replaces the spec with a text past the bound that holds r1 and not r2, and requires
	// the write to be version 2 of the spec's own document with its block index deferred, no
	// version of it indexed yet.
	upload := func(t *testing.T, handler http.Handler, database *store.Store, issue model.Issue) {
		t.Helper()
		uploaded := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "spec.md",
			"An opening paragraph.\n\n:::requirement{#r1}\nEvery read answers in a second.\n:::\n")
		if uploaded.Artifact.ID != issue.PrimaryArtifactID || uploaded.Version.Number != 2 {
			t.Fatalf("the upload wrote %s version %d, want the spec %s's version 2", uploaded.Artifact.ID, uploaded.Version.Number, issue.PrimaryArtifactID)
		}
		if indexed := blockIndexVersion(t, database, issue.PrimaryArtifactID); indexed != nil {
			t.Fatalf("the upload left the spec's blocks indexed at version %d, want its block index deferred, no version indexed", *indexed)
		}
	}
	for _, write := range []struct {
		name, wrote   string
		write         func(t *testing.T, handler http.Handler, database *store.Store, issue model.Issue)
		kept, dropped []string
	}{
		{"an edit keeping r1, its version past the bound, which the edit indexes all the same", "the edit", edit("r2"), []string{"r1"}, []string{"r2"}},
		{"an edit dropping both, within the bound, which the edit indexes", "the edit", edit("r1", "r2"), nil, []string{"r1", "r2"}},
		{"an upload past the bound dropping r2, which the reconciliation indexes", "the upload", upload, []string{"r1"}, []string{"r2"}},
	} {
		for _, deferral := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the deferral %s", write.name, map[bool]string{true: "on", false: "off"}[deferral]), func(t *testing.T) {
				t.Parallel()
				handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, deferBlockIndexBlocks: 1, createIndexDeferral: deferral})
				createReferenceAPIProject(t, handler, "DEBT")
				issue := createSpecForIndex(t, handler, "Past the bound",
					"An opening paragraph.\n\n:::requirement{#r1}\nEvery read answers in a second.\n:::\n\n:::requirement{#r2}\nEvery write is idempotent.\n:::\n")
				write.write(t, handler, database, issue)
				requireStates := func(when string) {
					t.Helper()
					for _, want := range []struct {
						blocks []string
						state  string
					}{{write.kept, graphstore.StateLive}, {write.dropped, graphstore.StateGone}} {
						for _, block := range want.blocks {
							node, held, err := graphstore.ReadNode(t.Context(), database.Pool, refs.BlockNodeKind, issue.Key+"/spec#"+block)
							if err != nil || !held || node.State != want.state {
								t.Fatalf("%s: the node of %s is %+v (held %t, %v), want %s", when, block, node, held, err, want.state)
							}
						}
					}
				}
				requireStates("after " + write.wrote)
				if n := countRows(t, database, `select count(*) from document_indexed_versions where artifact_id = $1 and version = 1`, issue.PrimaryArtifactID); n != 0 {
					t.Fatalf("%s indexed version 1 past the bound, want main's deferred rule", write.wrote)
				}
				runCreatedSpecIndexPass(t, deps.Docs.(*docs.Service))
				requireIndexedAt(t, database, issue.PrimaryArtifactID, 2)
				requireStates("after the reconciliation")
			})
		}
	}
}

// The pre-mortem conversion the route and `envoy-dispatch premortem-convert` both run
// (ConvertPremortemPaying) pays the index of a new spec whose check its map names, under the
// conversion's own locks, so the check is read as it is after the settlement: the conversion
// without the payment (ConvertPremortem alone) reads that check as none and refuses the map, and
// the paying one converts it, prevented by that check, and leaves the spec's debt paid once.
func TestThePremortemConversionPaysTheIndexOfANewSpecsCheck(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, createIndexDeferral: true})
	createReferenceAPIProject(t, handler, "LAG")
	holder := createSpecIn(t, handler, "LAG", "The issue the pre-mortem stands under", "An opening paragraph.\n")
	premortem := uploadDocument(t, handler, "/api/v1/issues/"+holder.Key, "graph-premortem.md", readPremortemCapture(t).Document.Markdown)
	settledSpec(t, database, deps, holder)
	checked := createSpecIn(t, handler, "LAG", "A spec created a moment before",
		":::requirement{#r1}\nEvery read answers in a second.\n:::\n\n"+checkServing("c1", "dispatch://LAG-2/spec#b-r1"))
	if checked.Key != "LAG-2" {
		t.Fatalf("created %s, want LAG-2, whose spec its check names", checked.Key)
	}
	const check = "dispatch://LAG-2/spec#b-c1"
	entries := make([]PremortemEntry, 0, 11)
	for risk := range 11 {
		entry := PremortemEntry{Risk: risk, Checks: []string{}, Reason: fmt.Sprintf("No check of this tree covers risk %d.", risk)}
		if risk == 0 {
			entry.Checks, entry.Reason = []string{check}, "The new spec's check covers it."
		}
		entries = append(entries, entry)
	}
	convert := func(paying, dryRun bool) error {
		t.Helper()
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the conversion: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		published := func() {}
		if paying {
			_, _, published, err = ConvertPremortemPaying(ctx, tx, deps.Docs, PremortemConverter, PremortemConverter, holder.Key, premortem.Artifact.Slug, entries, dryRun)
		} else {
			_, _, err = ConvertPremortem(ctx, tx, PremortemConverter, PremortemConverter, holder.Key, premortem.Artifact.Slug, entries, dryRun)
		}
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the conversion: %v", err)
		}
		published()
		return nil
	}
	if err := convert(false, false); err == nil {
		t.Fatalf("the conversion without the payment converted a map naming %s while its spec owes its index, want it refused: this test no longer tells the payment from its absence", check)
	}
	// A dry run reads the check as the real conversion does, and writes nothing: the debt stays.
	if err := convert(true, true); err != nil {
		t.Fatalf("the paying dry run refused a map naming %s, the check of a spec created a moment before: %v", check, err)
	}
	if n := countRows(t, database, `select count(*) from document_block_versions where artifact_id = $1 and create_owed_at is not null`, checked.PrimaryArtifactID); n != 1 {
		t.Fatalf("the dry run left %d create debts on %s's spec, want its one debt, since a dry run writes nothing", n, checked.Key)
	}
	if err := convert(true, false); err != nil {
		t.Fatalf("the paying conversion refused a map naming %s, the check of a spec created a moment before: %v", check, err)
	}
	if n := countRows(t, database, `select count(*) from graph_tuples where kind = $1 and to_kind = $2 and to_id = $3 and asserted`,
		graphstore.TuplePreventedBy, refs.BlockNodeKind, "LAG-2/spec#c1"); n != 1 {
		t.Fatalf("the conversion states %d prevented_by at %s, want risk 0's", n, check)
	}
	requirePaidOnce(t, database, deps, checked)
}
