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

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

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
	"page", "interaction", "delivery_attempt", "component", "conclusion", "supersession", "supertag", "attribute",
}

func TestNamedMergeMigrationsKeepThePreviousSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.OpenThroughMigration(t, 20270101221737)
	pool := database.Pool
	read := func(version int) pmdoc.BlockSchema {
		t.Helper()
		requireEveryBlockTypeCarriesVersion(t, ctx, pool, version)
		schema, err := schemanodes.Read(ctx, pool)
		if err != nil {
			t.Fatalf("build schema %d from the store: %v", version, err)
		}
		return schema
	}
	want := read(26)
	planAt := slices.IndexFunc(want.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "plan_task" })
	if planAt < 0 {
		t.Fatal("the version 26 store has no plan_task type")
	}
	for _, step := range []struct {
		migration, version int
		name               string
		kind               pmdoc.BlockAttributeKind
		targets            []string
	}{
		{20270101221744, 27, "merge_of", pmdoc.BlockAttributeString, nil},
		{20270101221746, 28, "check", pmdoc.BlockAttributeBlockList, []string{"check"}},
	} {
		if err := storetest.MigrateThrough(ctx, database, step.migration); err != nil {
			t.Fatalf("apply schema migration %d: %v", step.migration, err)
		}
		got := read(step.version)
		want.Version = step.version
		plan := &want.Types[planAt]
		plan.Attributes = append(plan.Attributes, pmdoc.BlockAttribute{Name: step.name, BlockAttributeSchema: pmdoc.BlockAttributeSchema{
			Kind: step.kind, Since: step.version, CreatableSince: step.version, Targets: step.targets,
		}})
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("migration %d leaves the schema\n%s\nwant the prior schema with only its version and plan_task.%s added\n%s",
				step.migration, mustMarshal(t, got), step.name, mustMarshal(t, want))
		}
		if step.name == "check" {
			served := pmdoc.AsServed(got).Types[planAt].Attributes.Get("check")
			if served.CreatableSince != 29 {
				t.Errorf("check creation opens from schema %d, want 29 so this build only reads it", served.CreatableSince)
			}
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
		if node.Type.Supertag() != schemanodes.KindSupertag {
			t.Errorf("supertag node %q carries supertag %q, want %q", node.ID, node.Type.Supertag(), schemanodes.KindSupertag)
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
			node.Type.Kind(), node.ID, node.Visibility, node.State, graphstore.VisibilityProject, graphstore.StateLive)
	}
	if node.SourceEvent != graphstore.NoEvent {
		t.Errorf("node %s/%s records event %d, want the sentinel %d: the seed records no event",
			node.Type.Kind(), node.ID, node.SourceEvent, graphstore.NoEvent)
	}
	for attribute, want := range map[string]string{"visibility": node.Visibility, "state": node.State} {
		value, held, err := graphstoretest.CurrentValue(ctx, pool, node.Type.Kind(), node.ID, attribute)
		if err != nil {
			t.Fatalf("read %s of node %s/%s: %v", attribute, node.Type.Kind(), node.ID, err)
		}
		if !held || value != want {
			t.Errorf("node %s/%s carries %s as the tuple %q (held %t), want %q",
				node.Type.Kind(), node.ID, attribute, value, held, want)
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
		if node.Type.Supertag() != schemanodes.KindAttribute {
			t.Errorf("attribute node %q carries supertag %q, want %q", node.ID, node.Type.Supertag(), schemanodes.KindAttribute)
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
		`, node.Type.Kind(), node.ID).Scan(&keys); err != nil {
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
	`, node.Type.Kind(), node.ID, wanted).Scan(&hasPosition, &matchesSchema, &stored); err != nil {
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
		"Write one for this change.",
		what, versions)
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
