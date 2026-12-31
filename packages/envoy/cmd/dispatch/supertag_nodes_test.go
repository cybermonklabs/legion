package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

var typeMigrations = []string{
	"../../internal/dispatch/store/migrations/20261109051232_graph_supertags.up.sql",
	"../../internal/dispatch/store/migrations/20261113230000_graph_supertags_check_ci_check.up.sql",
	"../../internal/dispatch/store/migrations/20261115130000_graph_supertags_element_versions.up.sql",
}

const backfillVersion = 20261121060636

const commentsNamingNoNodeMigration = 20261230170058

func openThroughMigration(t *testing.T, version int) *store.Store {
	t.Helper()
	return storetest.OpenFrom(t, fmt.Sprintf("this tree's runner through %d (openThroughMigration)", version), func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		return database.MigrateThrough(ctx, version)
	})
}

const storeMigrationsDir = "../../internal/dispatch/store"

var storeMigrations = sync.OnceValues(func() ([]pgmigrate.Migration, error) {
	return pgmigrate.Load(os.DirFS(storeMigrationsDir), "migrations")
})

func loadStoreMigrations(t *testing.T) []pgmigrate.Migration {
	t.Helper()
	migrations, err := storeMigrations()
	if err != nil {
		t.Fatalf("load the store's migrations: %v", err)
	}
	return migrations
}

const blockSchemaFile = "../../internal/dispatch/pmdoc/schema/blocks.json"

var closedSupertags = []string{
	"issue", "document", "document version", "block", "callout", "ask", "requirement",
	"plan_task", "plan_role", "check", "result", "decision", "reading", "criterion",
	"constraint", "lens", "lens_kind", "risk", "comment", "message", "person", "session", "role",
	"page", "interaction", "delivery_attempt", "component", "conclusion", "supertag", "attribute",
}

func TestATypeMigrationAfterTheBackfillIsAdmittedAndLeavesTheFilesSchema(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations over the backfilled store: %v", err)
	}

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

func requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t *testing.T, ctx context.Context, pool *store.Pool, backfilled map[string][]string) {
	t.Helper()
	file := readBlockSchemaFile(t)
	drift := &schemaDrift{}
	requireClosedSupertagList(t, ctx, pool)
	requireAttributeNodesMatchTheFile(t, ctx, pool, file, drift)
	requireTheStoreBuildsTheFilesSchema(t, ctx, pool, file, drift)
	drift.report(t)
	requireTypeNodeValuesAreTheirTuples(t, ctx, pool)
	requireEveryBlockTypeCarriesTheFilesVersion(t, ctx, pool, file)
	requireTheBackfilledRowsStand(t, backfilled, backfilledRows(t, ctx, pool))
}

const (
	planRoleTypeMigration       = 20261201075933
	ciRepoTypeMigration         = 20261201081635
	versionFifteenTypeMigration = 20261201193844
	releaseBeforePlanRole       = 20261130131134
)

func TestThePlanRoleTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.MigrateThrough(ctx, releaseBeforePlanRole); err != nil {
		t.Fatalf("apply the migrations through %d over the backfilled store: %v", releaseBeforePlanRole, err)
	}
	over := fmt.Sprintf("the store of the release before, migrated through %d", releaseBeforePlanRole)
	if err := database.MigrateThrough(ctx, planRoleTypeMigration); err != nil {
		t.Fatalf("apply the migrations through %d over %s: %v", planRoleTypeMigration, over, err)
	}
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, 13)
	if err := database.MigrateThrough(ctx, versionFifteenTypeMigration); err != nil {
		t.Fatalf("apply %d, %d and the migrations through %d over %s: %v", planRoleTypeMigration, ciRepoTypeMigration, versionFifteenTypeMigration, over, err)
	}
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, 15)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations after %d over %s: %v", versionFifteenTypeMigration, over, err)
	}

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

const (
	askWaitsOnPersonMigration     = 20261203111020
	releaseBeforeAskWaitsOnPerson = 20261203101734
)

func TestTheAskWaitsOnPersonMigrationOverTheReleaseBeforeLeavesTheFilesSchema(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.MigrateThrough(ctx, releaseBeforeAskWaitsOnPerson); err != nil {
		t.Fatalf("apply the migrations through %d over the backfilled store: %v", releaseBeforeAskWaitsOnPerson, err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply %d and the migrations after it over the release before: %v", askWaitsOnPersonMigration, err)
	}

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

const (
	planTaskMetadataMigration     = 20261210181500
	releaseBeforePlanTaskMetadata = 20261210003352
)

func TestThePlanTaskBumpInstallsFromTheStore(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.MigrateThrough(ctx, releaseBeforePlanTaskMetadata); err != nil {
		t.Fatalf("apply the migrations through %d over the backfilled store: %v", releaseBeforePlanTaskMetadata, err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply %d and the migrations after it over the release before: %v", planTaskMetadataMigration, err)
	}

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

const (
	planTaskSizeCreatableMigration     = 20261212000635
	releaseBeforePlanTaskSizeCreatable = 20261211035406
)

func TestThePlanTaskSizeCreatableMoveInstallsFromTheStore(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.MigrateThrough(ctx, releaseBeforePlanTaskSizeCreatable); err != nil {
		t.Fatalf("apply the migrations through %d over the backfilled store: %v", releaseBeforePlanTaskSizeCreatable, err)
	}
	before, err := schemanodes.Read(ctx, pool)
	if err != nil {
		t.Fatalf("build the schema of the release before from its nodes: %v", err)
	}
	var size pmdoc.BlockAttributeSchema
	for _, typ := range before.Types {
		if typ.Name == "plan_task" {
			size, _ = typ.Attributes.Lookup("size")
		}
	}
	if size.Since != 16 || size.CreatableSince != 16 {
		t.Fatalf("the store of the release before holds plan_task's size at since %d and creatable_since %d, want both 16", size.Since, size.CreatableSince)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply %d and the migrations after it over the release before: %v", planTaskSizeCreatableMigration, err)
	}

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

const (
	linkedImagesTypeMigration = 20261229064000
	releaseBeforeLinkedImages = 20261228105606
	linkedImagesMigrationFile = "20261229064000_graph_supertags_linked_images"
)

func TestTheLinkedImagesTypeMigrationOverTheReleaseBeforeLeavesTheFilesSchema(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.MigrateThrough(ctx, releaseBeforeLinkedImages); err != nil {
		t.Fatalf("apply the migrations through %d over the backfilled store: %v", releaseBeforeLinkedImages, err)
	}
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, 25)
	before, err := schemanodes.Read(ctx, pool)
	if err != nil {
		t.Fatalf("build the schema of the release before from its nodes: %v", err)
	}
	if before.Version != 25 {
		t.Fatalf("the store of the release before builds schema version %d, want 25", before.Version)
	}
	if err := database.MigrateThrough(ctx, linkedImagesTypeMigration); err != nil {
		t.Fatalf("apply %d over the release before: %v", linkedImagesTypeMigration, err)
	}
	raised := before
	raised.Version = 26
	if migrated := encodedStoreSchema(t, ctx, pool); migrated != string(mustMarshal(t, raised)) {
		t.Errorf("%s.up.sql leaves the schema\n%s\nwant the release before's, which its servers still serve, with the version alone raised\n%s", linkedImagesMigrationFile, migrated, mustMarshal(t, raised))
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply the migrations after %d: %v", linkedImagesTypeMigration, err)
	}
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, 26)

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

func TestTheLinkedImagesMigrationsWayBackLeavesTheSchemaTheMigrationsBeforeLeft(t *testing.T) {
	t.Parallel()
	database := openThroughMigration(t, backfillVersion)
	ctx := context.Background()
	pool := database.Pool

	writeRowsBeforeTheStore(t, ctx, pool)
	runTheBackfill(t, ctx, database)
	backfilled := backfilledRows(t, ctx, pool)
	if err := database.MigrateThrough(ctx, releaseBeforeLinkedImages); err != nil {
		t.Fatalf("apply the migrations through %d over the backfilled store: %v", releaseBeforeLinkedImages, err)
	}
	before := encodedStoreSchema(t, ctx, pool)
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply %d over the release before: %v", linkedImagesTypeMigration, err)
	}
	if migrated := encodedStoreSchema(t, ctx, pool); migrated == before {
		t.Fatalf("%s.up.sql left the schema the nodes build as it was, so a comparison with its way back cannot fail:\n%s", linkedImagesMigrationFile, migrated)
	}
	down, err := os.ReadFile(filepath.Join(storeMigrationsDir, "migrations", linkedImagesMigrationFile+".down.sql"))
	if err != nil {
		t.Fatalf("read %s.down.sql: %v", linkedImagesMigrationFile, err)
	}
	if _, err := pool.Exec(ctx, string(down)); err != nil {
		t.Fatalf("run %s.down.sql: %v", linkedImagesMigrationFile, err)
	}
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, 25)
	if back := encodedStoreSchema(t, ctx, pool); back != before {
		t.Fatalf("after %s.down.sql the nodes build\n%s\nwant the schema %d left\n%s", linkedImagesMigrationFile, back, releaseBeforeLinkedImages, before)
	}
	requireTypeNodeValuesAreTheirTuples(t, ctx, pool)
	if _, err := pool.Exec(ctx, "delete from schema_migrations where version = $1", linkedImagesTypeMigration); err != nil {
		t.Fatalf("delete the version row of %s after its down file: %v", linkedImagesMigrationFile, err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply %d again after its down file: %v", linkedImagesTypeMigration, err)
	}
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, 26)

	requireTheStoreHoldsTheFilesSchemaAndTheBackfill(t, ctx, pool, backfilled)
}

func encodedStoreSchema(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	built, err := schemanodes.Read(ctx, pool)
	if err != nil {
		t.Fatalf("build the schema from the store's nodes: %v", err)
	}
	encoded, err := json.Marshal(built)
	if err != nil {
		t.Fatalf("encode the schema the store's nodes build: %v", err)
	}
	return string(encoded)
}

const backfillComments = 20

func writeRowsBeforeTheStore(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("write the project and the issue: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		insert into comments (issue_key, author, body)
		select 'CORE-1', '{"kind":"user","id":"alice"}', 'A remark written before the store, number ' || n
		from generate_series(1, $1::int) n
	`, backfillComments); err != nil {
		t.Fatalf("write the comments: %v", err)
	}
}

func runTheBackfill(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	build, err := store.MigrationText(commentsNamingNoNodeMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, build); err != nil {
		t.Fatalf("build the index the backfill walks comments by, by its migration %d: %v", commentsNamingNoNodeMigration, err)
	}
	if _, err := database.Pool.Exec(ctx, lendBackfillColumns); err != nil {
		t.Fatalf("lend the backfill the columns of comments it reads: %v", err)
	}
	var out strings.Builder
	report, err := graphcensus.Backfill(ctx, database, &out)
	t.Logf("backfill-graph-store:\n%s", out.String())
	if err != nil {
		t.Fatalf("backfill-graph-store: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, dropBackfillColumns); err != nil {
		t.Fatalf("drop the columns of comments lent to the backfill: %v", err)
	}
	for _, kind := range report.Kinds {
		if kind.Kind != "comment" {
			continue
		}
		if kind.Rows != backfillComments || kind.Nodes == 0 || kind.Tuples == 0 || !kind.Complete {
			t.Fatalf("the backfill gave %d comment rows a node (%d nodes, %d tuples), complete %t; want the %d comments written before the store, complete", kind.Rows, kind.Nodes, kind.Tuples, kind.Complete, backfillComments)
		}
		return
	}
	t.Fatalf("the backfill reported no comment kind: %+v", report.Kinds)
}

const (
	lendBackfillColumns = `alter table comments add column direct_session_id text, add column moved boolean not null default false`
	dropBackfillColumns = `alter table comments drop column direct_session_id, drop column moved`
)

func backfilledRows(t *testing.T, ctx context.Context, pool *store.Pool) map[string][]string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select kind || ' ' || id, 'node ' || kind || ' ' || id || ' ' || supertag || ' ' || visibility || ' ' || state || ' ' ||
			attributes::text || ' ' || made_at::text || ' ' || made_by::text || ' ' || source_event::text
		from graph_nodes where kind not in ('supertag', 'attribute')
		union all
		select from_kind || ' ' || from_id, 'tuple ' || seq::text || ' ' || from_kind || ' ' || from_id || ' ' || kind || ' ' || to_kind || ' ' ||
			to_id || ' ' || at::text || ' ' || who::text || ' ' || source_event::text || ' ' || asserted::text
		from graph_tuples where from_kind not in ('supertag', 'attribute')
		order by 1, 2
	`)
	if err != nil {
		t.Fatalf("read what the backfill wrote: %v", err)
	}
	defer rows.Close()
	written := map[string][]string{}
	for rows.Next() {
		var node, row string
		if err := rows.Scan(&node, &row); err != nil {
			t.Fatalf("read a row the backfill wrote: %v", err)
		}
		written[node] = append(written[node], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read what the backfill wrote: %v", err)
	}
	if len(written) == 0 {
		t.Fatal("graph_nodes and graph_tuples hold no row but the type nodes', so the backfill wrote nothing to compare")
	}
	return written
}

func requireTheBackfilledRowsStand(t *testing.T, before, after map[string][]string) {
	t.Helper()
	for _, node := range slices.Sorted(maps.Keys(before)) {
		if !slices.Equal(before[node], after[node]) {
			t.Errorf("the migrations after %d moved node %s, which the backfill left\nbefore: %v\nafter:  %v", backfillVersion, node, before[node], after[node])
		}
	}
}

func requireClosedSupertagList(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	nodes, err := graphstore.NodesOfKind[schemanodes.SupertagAttributes](ctx, pool, schemanodes.KindSupertag)
	if err != nil {
		t.Fatalf("read the supertag nodes: %v", err)
	}
	var names []string
	for _, node := range nodes {
		names = append(names, node.ID)
		if node.Supertag != schemanodes.KindSupertag {
			t.Errorf("supertag node %q carries supertag %q, want %q", node.ID, node.Supertag, schemanodes.KindSupertag)
		}
		requireBaseAttributes(t, ctx, pool, node)
	}
	want := slices.Clone(closedSupertags)
	slices.Sort(want)
	got := slices.Clone(names)
	slices.Sort(got)
	for _, name := range missing(got, want) {
		t.Errorf("the store holds supertag node %q, which the closed list does not name", name)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the store holds supertag nodes %v, want the closed list %v\nonly in the store: %v\nonly in the list: %v",
			got, want, missing(got, want), missing(want, got))
	}
}

func requireBaseAttributes(t *testing.T, ctx context.Context, pool *store.Pool, node graphstore.Node) {
	t.Helper()
	if node.Visibility != graphstore.VisibilityProject || node.State != graphstore.StateLive {
		t.Errorf("node %s/%s is %s/%s, want %s/%s",
			node.Kind, node.ID, node.Visibility, node.State, graphstore.VisibilityProject, graphstore.StateLive)
	}
	if node.SourceEvent != graphstore.NoEvent {
		t.Errorf("node %s/%s records event %d, want the sentinel %d: the seed records no event",
			node.Kind, node.ID, node.SourceEvent, graphstore.NoEvent)
	}
	for attribute, want := range map[string]string{"visibility": node.Visibility, "state": node.State} {
		value, held, err := graphstoretest.CurrentValue(ctx, pool, node.Kind, node.ID, attribute)
		if err != nil {
			t.Fatalf("read %s of node %s/%s: %v", attribute, node.Kind, node.ID, err)
		}
		if !held || value != want {
			t.Errorf("node %s/%s carries %s as the tuple %q (held %t), want %q",
				node.Kind, node.ID, attribute, value, held, want)
		}
	}
}

func requireTypeNodeValuesAreTheirTuples(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select n.kind, n.id, n.attributes::text,
		       coalesce((
		           select jsonb_object_agg(newest.kind, newest.to_id)
		           from (
		               select distinct on (t.kind) t.kind, t.to_id
		               from graph_tuples t
		               where t.from_kind = n.kind and t.from_id = n.id and t.to_kind = $3 and t.asserted
		               order by t.kind, t.seq desc
		           ) newest
		       ), '{}')::text
		from graph_nodes n where n.kind in ($1, $2)
		order by n.kind, n.id
	`, schemanodes.KindSupertag, schemanodes.KindAttribute, graphstore.KindValue)
	if err != nil {
		t.Fatalf("read the type nodes and their value tuples: %v", err)
	}
	defer rows.Close()
	compared := 0
	for rows.Next() {
		var kind, id, attributesText, tuplesText string
		if err := rows.Scan(&kind, &id, &attributesText, &tuplesText); err != nil {
			t.Fatalf("read a type node and its value tuples: %v", err)
		}
		var attributes map[string]json.RawMessage
		if err := json.Unmarshal([]byte(attributesText), &attributes); err != nil {
			t.Fatalf("read the attributes of %s/%s: %v", kind, id, err)
		}
		var tuples map[string]string
		if err := json.Unmarshal([]byte(tuplesText), &tuples); err != nil {
			t.Fatalf("read the value tuples of %s/%s: %v", kind, id, err)
		}
		for name := range tuples {
			if graphstore.IsBaseAttribute(name) {
				delete(tuples, name)
			}
		}
		for name, raw := range attributes {
			want := string(raw)
			var text string
			if json.Unmarshal(raw, &text) == nil {
				want = text
			}
			held, stated := tuples[name]
			switch {
			case !stated:
				t.Errorf("type node %s/%s carries %s = %s on its row and no value tuple states it: a type migration appends a value tuple for each value it sets, and writes %s",
					kind, id, name, want, typeMigrationShape)
			case held != want:
				t.Errorf("type node %s/%s carries %s = %s on its row, and its newest value tuple states %s: a type migration appends a value tuple for each value it moves, and writes %s",
					kind, id, name, want, held, typeMigrationShape)
			}
			compared++
		}
		for name, held := range tuples {
			if _, carried := attributes[name]; !carried {
				t.Errorf("type node %s/%s states %s = %s as its newest value tuple, which its row carries no attribute for", kind, id, name, held)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the type nodes and their value tuples: %v", err)
	}
	if compared == 0 {
		t.Fatalf("no type node carries an attribute value, so the comparison of rows with their tuples proved nothing")
	}
	t.Logf("every type node's %d attribute value(s) are the newest value tuples out of it", compared)
}

func requireEveryBlockTypeCarriesTheFilesVersion(t *testing.T, ctx context.Context, pool *store.Pool, file pmdoc.BlockSchema) {
	t.Helper()
	requireEveryBlockTypeCarriesVersion(t, ctx, pool, file.Version)
}

func requireEveryBlockTypeCarriesVersion(t *testing.T, ctx context.Context, pool *store.Pool, version int) {
	t.Helper()
	nodes, err := graphstore.NodesOfKind[schemanodes.SupertagAttributes](ctx, pool, schemanodes.KindSupertag)
	if err != nil {
		t.Fatalf("read the supertag nodes: %v", err)
	}
	compared := 0
	for _, node := range nodes {
		carried := node.Attributes.(schemanodes.SupertagAttributes)
		if !carried.BlockType || node.State != graphstore.StateLive {
			continue
		}
		compared++
		if got := carried.Version; got != version {
			t.Errorf("block type %s carries version %d, want version %d: a type migration moves every block type's supertag node to the expected version, and writes %s",
				node.ID, got, version, typeMigrationShape)
		}
	}
	if compared == 0 {
		t.Fatalf("the store holds no live block type's supertag node, so no version was compared with the expected version")
	}
}

func requireAttributeNodesMatchTheFile(t *testing.T, ctx context.Context, pool *store.Pool, file pmdoc.BlockSchema, drift *schemaDrift) {
	t.Helper()
	nodes, err := graphstore.NodesOfKind[schemanodes.AttributeAttributes](ctx, pool, schemanodes.KindAttribute)
	if err != nil {
		t.Fatalf("read the attribute nodes: %v", err)
	}
	held := map[string]graphstore.Node{}
	for _, node := range nodes {
		held[node.ID] = node
		requireBaseAttributes(t, ctx, pool, node)
		if node.Supertag != schemanodes.KindAttribute {
			t.Errorf("attribute node %q carries supertag %q, want %q", node.ID, node.Supertag, schemanodes.KindAttribute)
		}
	}
	wanted := map[string]struct{}{}
	for _, typ := range file.Types {
		tied := map[string]struct{}{}
		tuples, err := graphstore.CurrentIn(ctx, pool, schemanodes.KindSupertag, typ.Name, []string{schemanodes.TupleAttributeOf})
		if err != nil {
			t.Fatalf("read the attributes tied to %q: %v", typ.Name, err)
		}
		for _, tuple := range tuples {
			tied[tuple.FromID] = struct{}{}
		}
		for position, declared := range typ.Attributes {
			id := typ.Name + "/" + schemanodes.StoreName(typ.Name, declared.Name)
			wanted[id] = struct{}{}
			if _, tiedToType := tied[id]; !tiedToType {
				t.Errorf("no %s tuple ties attribute node %q to supertag %q", schemanodes.TupleAttributeOf, id, typ.Name)
				drift.add(id)
			}
			node, inStore := held[id]
			if !inStore {
				t.Errorf("%s declares attribute %q of %q, which the store holds no node for", blockSchemaFile, declared.Name, typ.Name)
				drift.add(id)
				continue
			}
			requireAttributeNodeCarries(t, ctx, pool, node, typ.Name, position, declared, drift)
		}
		if len(tied) != len(typ.Attributes) {
			t.Errorf("supertag %q is tied to %d attribute nodes, want the %d its type declares", typ.Name, len(tied), len(typ.Attributes))
			drift.add(typ.Name)
		}
	}
	var storeOnly []storeOnlyNode
	for _, id := range slices.Sorted(maps.Keys(held)) {
		if _, declared := wanted[id]; declared {
			continue
		}
		ties, err := graphstore.CurrentOut(ctx, pool, schemanodes.KindAttribute, id, []string{schemanodes.TupleAttributeOf})
		if err != nil {
			t.Fatalf("read the type attribute node %q is tied to: %v", id, err)
		}
		if len(ties) == 1 && !servedType(file, ties[0].ToID) {
			storeOnly = append(storeOnly, storeOnlyNode{node: held[id], tie: ties[0]})
			continue
		}
		t.Errorf("the store holds attribute node %q, which %s declares nowhere", id, blockSchemaFile)
		drift.add(id)
	}
	requireStoreOnlyAttributesMatchTheirMigrations(t, ctx, pool, file, storeOnly)
}

type storeOnlyNode struct {
	node graphstore.Node
	tie  graphstore.Tuple
}

var storeOnlyAttribute = regexp.MustCompile(`\('attribute', '([a-z_ ]+)/([a-z_]+)', 'attribute', '[a-z_]+', '[a-z_]+', '((?:[^']|'')*)'`)

func requireStoreOnlyAttributesMatchTheirMigrations(t *testing.T, ctx context.Context, pool *store.Pool, file pmdoc.BlockSchema, nodes []storeOnlyNode) {
	t.Helper()
	type declaration struct {
		supertag, name, kind, migration string
		position                        int
	}
	declared := map[string]declaration{}
	migrations := loadStoreMigrations(t)
	for _, migration := range migrations {
		if migration.Baseline != nil {
			continue
		}
		for _, match := range storeOnlyAttribute.FindAllStringSubmatch(migration.SQL, -1) {
			if servedType(file, match[1]) {
				continue
			}
			id := match[1] + "/" + match[2]
			var carried struct {
				Kind     string `json:"kind"`
				Name     string `json:"name"`
				Position *int   `json:"position"`
			}
			if err := json.Unmarshal([]byte(strings.ReplaceAll(match[3], "''", "'")), &carried); err != nil {
				t.Fatalf("read the attributes of attribute node %q in %s: %v", id, migration.Name, err)
			}
			if carried.Name != match[2] || carried.Kind == "" || carried.Position == nil {
				t.Fatalf("%s writes attribute node %q with attributes %s, want its name %q, a kind and a position",
					migration.Name, id, match[3], match[2])
			}
			declared[id] = declaration{
				supertag: match[1], name: match[2], kind: carried.Kind, migration: migration.Name, position: *carried.Position,
			}
		}
	}
	if len(declared) == 0 {
		t.Fatalf("no type migration declares an attribute of a type with no block type, so no node of one was held to its migration")
	}
	held := map[string]bool{}
	for _, attribute := range nodes {
		node := attribute.node
		held[node.ID] = true
		want, ok := declared[node.ID]
		if !ok {
			t.Errorf("the store holds attribute node %q of a type with no block type, which no migration of the store declares", node.ID)
			continue
		}
		if tie := attribute.tie; tie.ToKind != schemanodes.KindSupertag || tie.ToID != want.supertag {
			t.Errorf("attribute node %q is tied to %s:%s, want one %s tuple to supertag %q as %s declares it",
				node.ID, tie.ToKind, tie.ToID, schemanodes.TupleAttributeOf, want.supertag, want.migration)
		}
		carried := node.Attributes.(schemanodes.AttributeAttributes)
		var keys []string
		if err := pool.QueryRow(ctx, `
			select array(select jsonb_object_keys(attributes) order by 1) from graph_nodes where kind = $1 and id = $2
		`, node.Kind, node.ID).Scan(&keys); err != nil {
			t.Fatalf("read the stored keys of %s: %v", node.ID, err)
		}
		if carried.Name != want.name || carried.StoreName != want.name || string(carried.Kind) != want.kind ||
			carried.Position != want.position || !slices.Equal(keys, []string{"kind", "name", "position", "store_name"}) {
			t.Errorf("attribute node %q carries %+v (keys %v), want name and store name %q, kind %q and position %d as %s declares it",
				node.ID, carried, keys, want.name, want.kind, want.position, want.migration)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(declared)) {
		if !held[id] {
			t.Errorf("%s declares attribute %q of a type with no block type, which the store holds no node for", declared[id].migration, id)
		}
	}
	t.Logf("the store holds %d attribute node(s) of the types with no block type, each as its type migration declares it", len(nodes))
}

func requireAttributeNodeCarries(t *testing.T, ctx context.Context, pool *store.Pool, node graphstore.Node, typeName string, position int, declared pmdoc.BlockAttribute, drift *schemaDrift) {
	t.Helper()
	carried := node.Attributes.(schemanodes.AttributeAttributes)
	if name := carried.Name; name != declared.Name {
		t.Errorf("attribute node %q carries name %q, want %q", node.ID, name, declared.Name)
		drift.add(node.ID)
	}
	if held, want := carried.StoreName, schemanodes.StoreName(typeName, declared.Name); held != want {
		t.Errorf("attribute node %q carries store name %v, want %q", node.ID, held, want)
		drift.add(node.ID)
	}
	wanted := mustMarshal(t, withCreationsOf(declared.BlockAttributeSchema, carried.BlockAttributeSchema))
	var hasPosition, matchesSchema bool
	var stored string
	if err := pool.QueryRow(ctx, `
		select attributes ? 'position', schema = $3::jsonb, schema::text
		from graph_nodes
		cross join lateral (select attributes - array['name', 'store_name', 'position'] as schema) as shape
		where kind = $1 and id = $2
	`, node.Kind, node.ID, wanted).Scan(&hasPosition, &matchesSchema, &stored); err != nil {
		t.Fatalf("read the stored keys of %s: %v", node.ID, err)
	}
	if !hasPosition || carried.Position != position {
		t.Errorf("attribute node %q carries position %d (present: %t), want %d", node.ID, carried.Position, hasPosition, position)
		drift.add(node.ID)
	}
	if !matchesSchema {
		t.Errorf("attribute node %q carries %s, want the file's %s", node.ID, stored, wanted)
		drift.add(node.ID)
	}
}

func withCreationsOf(declared, carried pmdoc.BlockAttributeSchema) pmdoc.BlockAttributeSchema {
	declared.CreatableSince = carried.CreatableSince
	if declared.IssueTreeCreatableSince > 0 && carried.IssueTreeCreatableSince > 0 {
		declared.IssueTreeCreatableSince = carried.IssueTreeCreatableSince
	}
	declared.ChoiceVersions = maps.Clone(declared.ChoiceVersions)
	for choice, versions := range declared.ChoiceVersions {
		versions.CreatableSince = carried.ChoiceVersions[choice].CreatableSince
		declared.ChoiceVersions[choice] = versions
	}
	return declared
}

func requireTheStoreBuildsTheFilesSchema(t *testing.T, ctx context.Context, pool *store.Pool, file pmdoc.BlockSchema, drift *schemaDrift) {
	t.Helper()
	stored, err := schemanodes.Read(ctx, pool)
	if err != nil {
		t.Fatalf("build the schema from the store's nodes: %v", err)
	}
	served := pmdoc.AsServed(stored)
	if string(mustMarshal(t, served)) != string(mustMarshal(t, file)) {
		t.Errorf("the schema this build serves from the store's nodes is\n%s\nwant the file's\n%s", mustMarshal(t, served), mustMarshal(t, file))
		drift.compare(served, file)
	}
}

const typeMigrationShape = "each type or attribute node with its value tuples, and every block type's supertag node at the file's version"

type schemaDrift struct {
	names                     []string
	fileVersion, storeVersion int
}

func (d *schemaDrift) add(name string) {
	if !slices.Contains(d.names, name) {
		d.names = append(d.names, name)
	}
}

func (d *schemaDrift) compare(built, file pmdoc.BlockSchema) {
	if built.Version != file.Version {
		d.fileVersion, d.storeVersion = file.Version, built.Version
	}
	builtOrder, fileOrder := commonTypes(built, file), commonTypes(file, built)
	for index, name := range fileOrder {
		if builtOrder[index] != name {
			d.add(name)
		}
	}
	for _, want := range file.Types {
		index := slices.IndexFunc(built.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == want.Name })
		if index < 0 || built.Types[index].Content != want.Content || built.Types[index].Render != want.Render ||
			built.Types[index].WaitsOnPerson != want.WaitsOnPerson ||
			!slices.Equal(built.Types[index].Parents, want.Parents) ||
			built.Types[index].Since != want.Since || built.Types[index].CreatableSince != want.CreatableSince {
			d.add(want.Name)
			continue
		}
		for _, attribute := range want.Attributes {
			if held, declared := built.Types[index].Attributes.Lookup(attribute.Name); !declared || !reflect.DeepEqual(held, attribute.BlockAttributeSchema) {
				d.add(want.Name + "/" + schemanodes.StoreName(want.Name, attribute.Name))
			}
		}
	}
	for _, typ := range built.Types {
		if !slices.ContainsFunc(file.Types, func(want pmdoc.BlockTypeSchema) bool { return want.Name == typ.Name }) {
			d.add(typ.Name)
		}
	}
}

func commonTypes(of, in pmdoc.BlockSchema) []string {
	var names []string
	for _, typ := range of.Types {
		if slices.ContainsFunc(in.Types, func(other pmdoc.BlockTypeSchema) bool { return other.Name == typ.Name }) {
			names = append(names, typ.Name)
		}
	}
	return names
}

func (d *schemaDrift) report(t *testing.T) {
	t.Helper()
	if len(d.names) == 0 && d.fileVersion == d.storeVersion {
		return
	}
	what := "the block schema"
	if len(d.names) > 0 {
		what = strings.Join(slices.Sorted(slices.Values(d.names)), ", ")
	}
	versions := ""
	if d.fileVersion != d.storeVersion {
		versions = fmt.Sprintf(", and the file is at version %d where the store's nodes build version %d", d.fileVersion, d.storeVersion)
	}
	t.Errorf("pmdoc/schema/blocks.json and the store's type nodes disagree on %s%s. "+
		"A change to pmdoc/schema/blocks.json needs a store migration of its own: "+
		"it writes the node of each type or attribute the change adds or alters, with its tuples, and moves every block type's supertag node to the new version. "+
		"It leaves alone each creatable_since that a running release serves: a build creates an element from the later of the store's number and the file's (pmdoc.Install). "+
		"Write one for this change. It runs once, as the runner applies every file, and joins no second run in this file (typeMigrations).",
		what, versions)
}

func TestASecondRunOfTheTypeMigrationsLeavesTheSameNodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := openThroughMigration(t, backfillVersion).Pool
	before, beforeTuples := schemaRows(t, ctx, pool)
	for _, migration := range typeMigrations {
		text, err := os.ReadFile(filepath.Clean(migration))
		if err != nil {
			t.Fatalf("read the type migration %s: %v", filepath.Base(migration), err)
		}
		if _, err := pool.Exec(ctx, string(text)); err != nil {
			t.Fatalf("run the type migration %s a second time: %v", filepath.Base(migration), err)
		}
	}
	after, afterTuples := schemaRows(t, ctx, pool)
	if !slices.Equal(before, after) {
		t.Errorf("a second run of the type migrations left different nodes\nbefore: %v\nafter:  %v", before, after)
	}
	if beforeTuples != afterTuples {
		t.Errorf("a second run of the type migrations left %d tuples, want the %d the first run wrote", afterTuples, beforeTuples)
	}
	requireTypeNodeValuesAreTheirTuples(t, ctx, pool)
}

func schemaRows(t *testing.T, ctx context.Context, pool *store.Pool) ([]string, int) {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select kind || ' ' || id || ' ' || supertag || ' ' || visibility || ' ' || state || ' ' ||
			attributes::text || ' ' || made_at::text || ' ' || made_by::text || ' ' || source_event::text
		from graph_nodes
		where kind in ('supertag', 'attribute')
		order by kind, id
	`)
	if err != nil {
		t.Fatalf("read the type nodes: %v", err)
	}
	defer rows.Close()
	var written []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a type node: %v", err)
		}
		written = append(written, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the type nodes: %v", err)
	}
	var tuples int
	if err := pool.QueryRow(ctx, `
		select count(*) from graph_tuples where from_kind in ('supertag', 'attribute')
	`).Scan(&tuples); err != nil {
		t.Fatalf("count the type nodes' tuples: %v", err)
	}
	return written, tuples
}

func readBlockSchemaFile(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean(blockSchemaFile))
	if err != nil {
		t.Fatalf("read %s: %v", blockSchemaFile, err)
	}
	return decodeSchema(t, body)
}

func decodeSchema(t *testing.T, body []byte) pmdoc.BlockSchema {
	t.Helper()
	var value pmdoc.BlockSchema
	if err := json.Unmarshal(body, &value); err != nil {
		t.Fatalf("decode a block schema: %v", err)
	}
	return value
}

func mustMarshal(t *testing.T, value any) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return encoded
}

func missing(left, right []string) []string {
	var only []string
	for _, name := range left {
		if !slices.Contains(right, name) {
			only = append(only, name)
		}
	}
	if only == nil {
		return []string{}
	}
	return only
}
