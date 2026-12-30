//go:build testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it installs pmdoc's process-wide block schema.
func TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	pool := database.Pool
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))

	file := blockSchemaFileAsTheStoreHoldsIt(t)
	drift := &schemaDrift{}

	requireClosedSupertagList(t, ctx, pool)
	requireAttributeNodesMatchTheFile(t, ctx, pool, file, drift)
	requireTheStoreBuildsTheFilesSchema(t, ctx, pool, file, drift)
	drift.report(t)
	requireTypeNodeValuesAreTheirTuples(t, ctx, pool)
	requireEveryBlockTypeCarriesTheFilesVersion(t, ctx, pool, file)
	requireNoRouteOrCommandWritesAType(t)
	requireThisBuildHoldsBackWhatTheStoreKeeps(t, ctx, pool)
	requireTheServedSchemaFollowsTheNodes(t, ctx, pool)
	requireAPointerReadsItsTargetsTypeAtEachRead(t, ctx, pool)
	requireAnUnknownKindIsSkipped(t, ctx, pool, file)
}

func requireNoRouteOrCommandWritesAType(t *testing.T) {
	t.Helper()
	var index bytes.Buffer
	if err := app.WriteRouteIndex(&index, 1); err != nil {
		t.Fatalf("read the route table: %v", err)
	}
	type indexedRoute struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Auth   string `json:"auth"`
	}
	var table struct {
		Routes []indexedRoute `json:"routes"`
	}
	if err := json.Unmarshal(index.Bytes(), &table); err != nil {
		t.Fatalf("read the route index: %v", err)
	}
	var indexV2 bytes.Buffer
	if err := app.WriteRouteIndex(&indexV2, 2); err != nil {
		t.Fatalf("read the /api/v2 route table: %v", err)
	}
	var tableV2 struct {
		Items []indexedRoute `json:"items"`
	}
	if err := json.Unmarshal(indexV2.Bytes(), &tableV2); err != nil {
		t.Fatalf("read the /api/v2 route index: %v", err)
	}
	if len(tableV2.Items) == 0 {
		t.Fatal("the /api/v2 route index lists no route, so its check below reads nothing")
	}
	for _, route := range tableV2.Items {
		if namesAType(route.Path) && route.Method != "GET" {
			t.Errorf("%s %s addresses a type node and writes; no route creates, retitles or deletes one", route.Method, route.Path)
		}
	}
	schemaRoutes := 0
	for _, route := range table.Routes {
		names := namesAType(route.Path)
		if names && route.Method != "GET" {
			t.Errorf("%s %s addresses a type node and writes; no route creates, retitles or deletes one", route.Method, route.Path)
		}
		if route.Path == "/api/v1/schema/blocks" {
			schemaRoutes++
			if route.Method != "GET" || route.Auth != "public" {
				t.Errorf("the block schema route is %s %s (%s), want a public GET", route.Method, route.Path, route.Auth)
			}
		}
	}
	if schemaRoutes != 1 {
		t.Errorf("the route table holds %d rows for /api/v1/schema/blocks, want exactly the one that serves it", schemaRoutes)
	}
	for _, command := range subcommands {
		if namesAType(command.name) {
			t.Errorf("subcommand %q addresses a type node; a type changes by a migration alone", command.name)
		}
	}
}

func namesAType(name string) bool {
	for _, word := range []string{"supertag", "schema/blocks", "block-schema", "blockschema", "/types", "attribute-of"} {
		if strings.Contains(name, word) {
			return true
		}
	}
	return false
}

func requireThisBuildHoldsBackWhatTheStoreKeeps(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if err := schemanodes.InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the store's schema: %v", err)
	}
	file, served := readBlockSchemaFile(t), decodeSchema(t, pmdoc.SchemaJSON())
	for _, name := range createdByTheReleaseBefore {
		want, got := planTaskSchemaAttribute(t, file, name).CreatableSince, planTaskSchemaAttribute(t, served, name).CreatableSince
		if want <= file.Version || got != want {
			t.Errorf("over a store that keeps plan_task's %s at 25 this build of %d serves creatable_since %d, want its file's %d, above its version", name, file.Version, got, want)
		}
	}
}

func requireTheServedSchemaFollowsTheNodes(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	const danger = ":::callout{#c1 kind=\"danger\" title=\"T\"}\nOnly.\n:::\n"
	if _, err := pmdoc.ParseForWrite(danger, nil); err == nil {
		t.Fatalf("a callout of kind danger is accepted before the store declares that choice")
	}
	if _, err := pool.Exec(ctx, `
		update graph_nodes
		set attributes = jsonb_set(attributes, '{choices}', '["note", "warning", "danger"]'::jsonb)
		where kind = $1 and id = 'callout/kind'
	`, schemanodes.KindAttribute); err != nil {
		t.Fatalf("add a choice to the callout kind attribute node: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the schema the changed node builds: %v", err)
	}
	served := decodeSchema(t, pmdoc.SchemaJSON())
	choices := attributeChoices(t, served, "callout", "kind")
	if !slices.Contains(choices, "danger") {
		t.Errorf("the schema the server serves offers callout kinds %v, want the node's own, holding danger", choices)
	}
	if _, err := pmdoc.ParseForWrite(danger, nil); err != nil {
		t.Errorf("a callout of kind danger is refused after the store declares that choice: %v", err)
	}

	const listed = ":::callout{#c2 kind=\"note\" title=\"T\"}\n- one\n- two\n:::\n"
	if _, err := pmdoc.ParseForWrite(listed, nil); err != nil {
		t.Fatalf("a callout holding a list is refused before the store changes the callout's content rule: %v", err)
	}
	if content := typeContent(t, decodeSchema(t, pmdoc.SchemaJSON()), "callout"); content != pmdoc.BlockContentBlocks {
		t.Fatalf("the served schema gives callout the content %q before the store changes it, want the file's %q", content, pmdoc.BlockContentBlocks)
	}
	changed, err := pool.Exec(ctx, `
		update graph_nodes
		set attributes = jsonb_set(attributes, '{content}', to_jsonb($2::text))
		where kind = $1 and id = 'callout'
	`, schemanodes.KindSupertag, string(pmdoc.BlockContentParagraphs))
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("change the content rule of the supertag node callout: %d row(s), %v", changed.RowsAffected(), err)
	}
	if err := schemanodes.InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the schema the changed supertag node builds: %v", err)
	}
	if content := typeContent(t, decodeSchema(t, pmdoc.SchemaJSON()), "callout"); content != pmdoc.BlockContentParagraphs {
		t.Errorf("the schema the server serves gives callout the content %q, want the supertag node's own %q", content, pmdoc.BlockContentParagraphs)
	}
	if _, err := pmdoc.ParseForWrite(listed, nil); err == nil {
		t.Errorf("a callout holding a list is accepted after the supertag node's content rule became %q", pmdoc.BlockContentParagraphs)
	}
}

func requireAPointerReadsItsTargetsTypeAtEachRead(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	var targets []string
	if err := pool.QueryRow(ctx, `
		select coalesce(array(select jsonb_array_elements_text(attributes->'targets')), '{}')
		from graph_nodes where kind = $1 and id = 'plan_task/serves'
	`, schemanodes.KindAttribute).Scan(&targets); err != nil {
		t.Fatalf("read the targets of the attribute node plan_task/serves: %v", err)
	}
	if !slices.Contains(targets, "requirement") || slices.Contains(targets, "callout") {
		t.Fatalf("plan_task/serves points at %v, want requirement and not callout, so that the retype below moves the link", targets)
	}
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('STP', 'Supertag pointers', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('STP-1', 'STP', 1, 'Pointers', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the pointers' project and issue: %v", err)
	}
	indexed := seedPointerDocument(t, ctx, pool, "pointers")
	older := seedPointerDocument(t, ctx, pool, "older-pointers")
	requirement := indexed.refKey + "#r1"
	stamped := blockPointer{document: indexed.id, task: indexed.refKey + "#t1"}
	unstamped := blockPointer{document: older.id, task: older.refKey + "#t2"}
	writeStampedPointer(t, ctx, pool, indexed, targets)
	if _, err := pool.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 't2', $2, 'plan_task', md5('t2'), 'The task an older build indexed.', 1, now());
	`, older.id, unstamped.task); err != nil {
		t.Fatalf("seed the older pointer's block: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, to_types)
		values ($1::uuid, 't2', $2, 'block', $3, 'serves', 1, $4::text[])
	`, older.id, unstamped.task, requirement, targets); err != nil {
		t.Fatalf("seed the older pointer's row: %v", err)
	}
	rows := append(pointerRows(t, ctx, pool, stamped), pointerRows(t, ctx, pool, unstamped)...)

	both := func(listed bool) map[blockPointer]bool {
		return map[blockPointer]bool{stamped: listed, unstamped: listed}
	}
	requirePointersListed(t, ctx, pool, "the target a requirement", requirement, both(true))
	retypeBlock(t, ctx, pool, requirement, "callout")
	requirePointersListed(t, ctx, pool, "the target retyped to a callout", requirement, both(false))
	retypeBlock(t, ctx, pool, requirement, "requirement")
	requirePointersListed(t, ctx, pool, "the target a requirement again", requirement, both(true))

	setPointerTargets(t, ctx, pool, []string{"callout"})
	requirePointersListed(t, ctx, pool, "plan_task/serves pointing at callouts alone", requirement,
		map[blockPointer]bool{stamped: false, unstamped: true})
	setPointerTargets(t, ctx, pool, targets)
	requirePointersListed(t, ctx, pool, "plan_task/serves pointing at its own targets again", requirement, both(true))

	if after := append(pointerRows(t, ctx, pool, stamped), pointerRows(t, ctx, pool, unstamped)...); !slices.Equal(after, rows) {
		t.Errorf("the retype or the change of targets rewrote the pointers' rows, which neither may touch:\nbefore %v\nafter  %v", rows, after)
	}
}

type pointerDocument struct{ id, refKey string }

type blockPointer struct{ document, task string }

func seedPointerDocument(t *testing.T, ctx context.Context, pool *store.Pool, slug string) pointerDocument {
	t.Helper()
	var document pointerDocument
	if err := pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('STP-1', 'STP', $1, $1 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`, slug).Scan(&document.id, &document.refKey); err != nil {
		t.Fatalf("seed the pointer document %s: %v", slug, err)
	}
	return document
}

func writeStampedPointer(t *testing.T, ctx context.Context, pool *store.Pool, document pointerDocument, targets []string) {
	t.Helper()
	writer := model.Actor{Kind: "system", ID: "supertag-test"}
	at := time.Now().UTC()
	requirement, task := document.refKey+"#r1", document.refKey+"#t1"
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the indexed pointer's write: %v", err)
	}
	defer tx.Rollback(ctx)
	var nodes []graphstore.Node
	tuples := []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: task, Kind: "serves", ToKind: refs.BlockNodeKind, ToID: requirement,
		At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}
	for _, block := range []string{requirement, task} {
		nodes = append(nodes, graphstore.Node{
			Kind: refs.BlockNodeKind, ID: block, Supertag: refs.BlockNodeKind,
			Visibility: graphstore.VisibilityProject, State: graphstore.StateLive,
			MadeAt: at, MadeBy: writer, SourceEvent: graphstore.NoEvent,
		})
		tuples = append(tuples, graphstore.Tuple{
			FromKind: refs.BlockNodeKind, FromID: block, Kind: refs.TupleInDocument, ToKind: "artifact", ToID: document.refKey,
			At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
		t.Fatalf("write the indexed pointer's nodes and tuples: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into document_blocks (artifact_id, block_id, node_id, node_kind, node_address, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'r1', $2, $4, $2, 'requirement', md5('r1'), 'The requirement the tasks serve.', 1, now()),
		       ($1::uuid, 't1', $3, $4, $3, 'plan_task', md5('t1'), 'The task that serves it.', 1, now())
	`, document.id, requirement, task, refs.BlockNodeKind); err != nil {
		t.Fatalf("seed the indexed pointer's two blocks: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		insert into block_refs (artifact_id, block_id, from_node, node_kind, node_address, to_kind, to_id, kind, created_version, to_types)
		values ($1::uuid, 't1', $2, $4, $2, 'block', $3, 'serves', 1, $5::text[])
	`, document.id, task, requirement, refs.BlockNodeKind, targets); err != nil {
		t.Fatalf("seed the indexed pointer's row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the indexed pointer: %v", err)
	}
}

func setPointerTargets(t *testing.T, ctx context.Context, pool *store.Pool, targets []string) {
	t.Helper()
	changed, err := pool.Exec(ctx, `
		update graph_nodes
		set attributes = jsonb_set(attributes, '{targets}', to_jsonb($2::text[]))
		where kind = $1 and id = 'plan_task/serves'
	`, schemanodes.KindAttribute, targets)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("point plan_task/serves at %v: %d row(s), %v", targets, changed.RowsAffected(), err)
	}
}

func requirePointersListed(t *testing.T, ctx context.Context, pool *store.Pool, stage, requirement string, listed map[blockPointer]bool) {
	t.Helper()
	in, err := refs.Edges(ctx, pool, model.ServerReader, refs.Query{Direction: "in", Kind: "block", ID: requirement})
	if err != nil {
		t.Fatalf("%s: read the edges in at %s: %v", stage, requirement, err)
	}
	counts, err := refs.BacklinkCounts(ctx, pool, model.Actor{}, "block", []string{requirement}, nil)
	if err != nil {
		t.Fatalf("%s: count the backlinks of %s: %v", stage, requirement, err)
	}
	shown := 0
	for pointer, isListed := range listed {
		want := 0
		if isListed {
			want = 1
			shown++
		}
		out, err := refs.Edges(ctx, pool, model.ServerReader, refs.Query{Direction: "out", Kind: "artifact", ID: pointer.document})
		if err != nil {
			t.Fatalf("%s: read the edges out of %s: %v", stage, pointer.document, err)
		}
		if got := servesEdges(in, pointer.task); got != want {
			t.Errorf("%s: the edges in at %s list %d serves edge(s) from %s, want %d (%+v)", stage, requirement, got, pointer.task, want, in)
		}
		if got := servesEdges(out, requirement); got != want {
			t.Errorf("%s: the edges out of the document of %s list %d serves edge(s) at %s, want %d (%+v)", stage, pointer.task, got, requirement, want, out)
		}
	}
	if got := counts[requirement]; got != shown {
		t.Errorf("%s: %s counts %d backlink(s), want %d", stage, requirement, got, shown)
	}
}

func servesEdges(edges []refs.Edge, node string) int {
	count := 0
	for _, edge := range edges {
		if edge.Kind == "serves" && edge.Node.ID == node {
			count++
		}
	}
	return count
}

func retypeBlock(t *testing.T, ctx context.Context, pool *store.Pool, node, typ string) {
	t.Helper()
	changed, err := pool.Exec(ctx, `update document_blocks set type = $2 where node_id = $1`, node, typ)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("retype %s to %s: %d row(s), %v", node, typ, changed.RowsAffected(), err)
	}
}

func pointerRows(t *testing.T, ctx context.Context, pool *store.Pool, pointer blockPointer) []string {
	t.Helper()
	read, err := pool.Query(ctx, `
		select r::text from block_refs r where r.artifact_id = $1::uuid and r.from_node = $2
		union all
		select d::text from document_blocks d where d.artifact_id = $1::uuid and d.node_id = $2
		order by 1
	`, pointer.document, pointer.task)
	if err != nil {
		t.Fatalf("read the pointer's rows: %v", err)
	}
	defer read.Close()
	var rows []string
	for read.Next() {
		var row string
		if err := read.Scan(&row); err != nil {
			t.Fatalf("read a pointer row: %v", err)
		}
		rows = append(rows, row)
	}
	if err := read.Err(); err != nil {
		t.Fatalf("read the pointer's rows: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("%s holds %d pointer and citing row(s), want its one pointer and its one plan_task", pointer.task, len(rows))
	}
	return rows
}

func requireAnUnknownKindIsSkipped(t *testing.T, ctx context.Context, pool *store.Pool, file pmdoc.BlockSchema) {
	t.Helper()
	writer := `{"kind": "system", "id": "supertag-test"}`
	if _, err := pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
			('supertag', 'lantern', 'supertag', 'project', 'live', '{}'::jsonb, now(), $1::jsonb, 0),
			('lantern', 'one', 'lantern', 'project', 'live', '{}'::jsonb, now(), $1::jsonb, 0)
	`, writer); err != nil {
		t.Fatalf("add a supertag and a node of a kind this build cannot address: %v", err)
	}
	built, err := schemanodes.Read(ctx, pool)
	if err != nil {
		t.Fatalf("read the schema beside a kind this build cannot address: %v", err)
	}
	for _, typ := range built.Types {
		if typ.Name == "lantern" {
			t.Errorf("the reader took the supertag %q, which declares no block type", typ.Name)
		}
	}
	if len(built.Types) != len(file.Types) {
		t.Errorf("the schema beside the unknown kinds holds %d types, want the %d the file declares", len(built.Types), len(file.Types))
	}

	if _, err := pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
			('supertag', 'claim', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host', 'version', $2::int, 'position', 99),
				now(), $1::jsonb, 0),
			('attribute', 'claim/supports', 'attribute', 'project', 'live',
				jsonb_build_object('name', 'supports', 'store_name', 'supports', 'position', 0, 'kind', 'block[]', 'targets', jsonb_build_array('requirement')),
				now(), $1::jsonb, 0)
	`, writer, file.Version); err != nil {
		t.Fatalf("add a block type as a row: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
		values ('attribute', 'claim/supports', 'attribute_of', 'supertag', 'claim', now(), $1::jsonb, 0, null, true)
	`, writer); err != nil {
		t.Fatalf("tie the new type's attribute to it: %v", err)
	}
	if err := schemanodes.InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the schema the new block type builds: %v", err)
	}
	if !pmdoc.IsTypedBlock("claim") {
		t.Errorf("the type the store gained is no typed block of the installed schema")
	}
	if !slices.Contains(pmdoc.LinkKinds(), "supports") {
		t.Errorf("the link kinds are %v, want the new type's supports among them", pmdoc.LinkKinds())
	}
}

func attributeChoices(t *testing.T, value pmdoc.BlockSchema, typeName, attribute string) []string {
	t.Helper()
	for _, typ := range value.Types {
		if typ.Name != typeName {
			continue
		}
		declared, held := typ.Attributes.Lookup(attribute)
		if !held {
			t.Fatalf("type %q declares no attribute %q", typeName, attribute)
		}
		return declared.Choices
	}
	t.Fatalf("the schema declares no type %q", typeName)
	return nil
}

func typeContent(t *testing.T, value pmdoc.BlockSchema, typeName string) pmdoc.BlockContentRule {
	t.Helper()
	for _, typ := range value.Types {
		if typ.Name == typeName {
			return typ.Content
		}
	}
	t.Fatalf("the schema declares no type %q", typeName)
	return ""
}
