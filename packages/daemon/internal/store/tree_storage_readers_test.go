//go:build cgo

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

var treeStorageWords = map[string]string{
	"parent":    "parent",
	"parents":   "parent",
	"ancestor":  "ancestry",
	"ancestors": "ancestry",
	"ancestry":  "ancestry",
	"lineage":   "lineage",
	"mirror":    "mirror",
	"mirrors":   "mirror",
	"mirrored":  "mirror",
	"tree":      "tree",
	"trees":     "tree",
	"handover":  "handover",
	"handovers": "handover",
	"child":     "child wait",
	"children":  "child wait",
}

var treeStorageCategories = []string{"parent", "ancestry", "lineage", "mirror", "tree", "handover", "linger", "child wait"}

type treeStorageHidden struct {
	name, category string
	migration      int
	reason         string
}

var treeStorageHiddenByName = []treeStorageHidden{
	{"issues.view_of", "ancestry", 20261114064234, "the ancestor whose requirement blocks the issue's spec is a view on"},
	{"design_gates.basis_issue", "ancestry", 20261114064234, "the ancestor whose approval opens the root's design-gate step, or whose open approval request the step waits on"},
	{"design_gates.rests_on", "ancestry", 20261114064234, "every ancestor a basis has opened the step on in this generation"},
	{"issue_stops_seen.by_key", "ancestry", 20261228153519, "the issue above whose stop reached the issue"},
	{"dispatch_issues", "mirror", 52, "the daemon's mirror of what Dispatch says about every issue of its project"},
	{"dispatch_claims", "mirror", 56, "the daemon's mirror of who Dispatch shows holding each issue's claim"},
	{"root_asks", "mirror", 56, "the daemon's mirror of Dispatch's state of each ask of a root"},
	{"dispatch_issue_refills", "mirror", 20261120055717, "the mark of each project whose mirror rows its first boot on that release refills"},
	{"dispatch_recovery_generations", "mirror", 20261229130633, "a Dispatch listing that repository recovery stages; only a published generation joins the mirror reads"},
	{"dispatch_recovery_rows", "mirror", 20261229130633, "the rows of a staged Dispatch listing; only a published generation joins the mirror reads"},
	{"published_dispatch_recovery_rows", "mirror", 20261229130633, "the rows of the published staged listing, which join the mirror reads"},
	{"issues.memory_carried", "handover", 20261104153554, "the hand-over's mark"},
	{"experiment_assignments.carried", "handover", 20261111045636, "the hand-over's own mark, as issues.memory_carried is"},
	{"design_gates.carried", "handover", 20261127204213, "the mark of a gate row that the re-admission's carry copied from an old root's gate"},
	{"outbox.first_reading", "handover", 20270101045242, "the Dispatch reading of the issue at which a person's handover was first attempted"},
	{"issues.taken_back", "tree", 53, "whether the issue has stood in a phase of its own as part of the tree it now roots or belongs to"},
	{"issues.members_owed", "tree", 20261123224717, "the mark that a re-admitted tree's members have still to come back"},
	{"architect_stalled_notices", "tree", 20261113181500, "the mark that the project's controller has been told a root's own architect has stalled, keyed by the tree the issue stands in and the generation of that tree's run"},
	{"architect_stalled_notices.generation", "tree", 20261113181500, "the generation of the run of the tree the issue stands in"},
	{"architect_stalled_notices.arm", "tree", 20261113181500, "the arm of the admission pass that read the root, in the key of the tree run's mark"},
	{"architect_stalled_notices.told_at", "tree", 20261113181500, "when the controller was told; the mark of the tree run stays told"},
	{"issues.released_for_wait_at", "child wait", 20261111214351, "when the daemon took the slot of an issue that waits on a blocker or on an open child"},
}

var treeStorageKeptForRollback = map[string]string{
	"claims.tree_epoch": "written by the rollback target legion-v61.0.1, so a drop breaks a rollback",
}

func TestTheListedTreeStorageIsAbsentOnceItsLastReaderIsGone(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the daemon's migrations: %v", err)
	}
	lineage := treeStorageLineageOf(all)
	for _, problem := range lineage.problems {
		t.Errorf("UNKNOWN: %s", problem)
	}
	for _, hidden := range treeStorageHiddenByName {
		if !slices.Contains(treeStorageCategories, hidden.category) {
			t.Errorf("treeStorageHiddenByName gives %s the category %q, which is none of %q", hidden.name, hidden.category, treeStorageCategories)
		}
		if !slices.Contains(lineage.created[treeColumnOf(hidden.name)], hidden.migration) {
			t.Errorf("treeStorageHiddenByName names %s as made by migration %d, which makes no such table or column: correct the entry", hidden.name, hidden.migration)
		}
	}

	catalog := treeStorageCatalogOf(t, migratedStore(t))
	root := filepath.Join(testcheckout.RepositoryRoot(t), "packages/daemon")
	sources, problems := treeStorageProductSources(root)
	reads, readProblems := catalog.readsOf(sources)
	for _, problem := range append(problems, readProblems...) {
		t.Errorf("UNKNOWN: %s", problem)
	}
	if reads.tables["issues"] == "" || reads.tables["claims"] == "" {
		t.Fatalf("UNKNOWN: the %d product statements read no issues or no claims table: the extraction sees nothing, so it passes nothing", reads.statements)
	}
	items := treeStorageInventory(catalog, lineage)
	t.Logf("listed tree storage in the schema: %d tables and columns; product statements: %d from %d texts of %s", len(items), reads.statements, len(sources), root)

	listed := map[string]treeStorageItem{}
	for _, item := range items {
		listed[item.String()] = item
	}
	for _, name := range slices.Sorted(maps.Keys(treeStorageKeptForRollback)) {
		item, ok := listed[name]
		switch {
		case !ok:
			t.Errorf("treeStorageKeptForRollback names %s, which is no listed tree storage of the schema: remove the entry", name)
		case reads.readerOf(item.treeColumn) != "":
			t.Errorf("treeStorageKeptForRollback names %s, which %s reads: remove the entry", name, reads.readerOf(item.treeColumn))
		}
	}

	for _, item := range items {
		t.Run(item.String(), func(t *testing.T) {
			if reason, kept := treeStorageKeptForRollback[item.String()]; kept {
				t.Logf("%s (%s) stays unread: %s", item, item.category, reason)
				return
			}
			reader := reads.readerOf(item.treeColumn)
			if reader == "" {
				t.Errorf("%s (%s) stays in the daemon's schema though no product statement reads it: listed by %s; drop it in a migration once its last reader is gone", item, item.category, item.why)
				return
			}
			t.Logf("%s (%s) is read by %s", item, item.category, reader)
		})
	}

	t.Run("control: the rule of product sources", treeStorageSourceRuleControl)
	t.Run("control: planted storage through the whole pipeline", func(t *testing.T) {
		treeStoragePipelineControl(t, all)
	})
}

type treeColumn struct {
	table, column string
}

func treeColumnOf(name string) treeColumn {
	if table, column, ok := strings.Cut(name, "."); ok {
		return treeColumn{table, column}
	}
	return treeColumn{table: name}
}

func (c treeColumn) String() string {
	if c.column == "" {
		return c.table
	}
	return c.table + "." + c.column
}

func treeRelationName(schema, name string) string {
	if schema == "" || schema == "public" {
		return name
	}
	return schema + "." + name
}

func treeStorageCategory(name string) string {
	words := strings.Split(strings.ToLower(name), "_")
	for i, word := range words {
		if category, ok := treeStorageWords[word]; ok {
			return category
		}
		if strings.HasPrefix(word, "linger") {
			return "linger"
		}
		if (word == "hand" || word == "handed") && i+1 < len(words) && words[i+1] == "over" {
			return "handover"
		}
	}
	return ""
}

type treeListing struct {
	category, why string
}

type treeStorageItem struct {
	treeColumn
	treeListing
}

type treeLineage struct {
	model    map[string][]string
	listed   map[treeColumn]treeListing
	created  map[treeColumn][]int
	hidden   map[string]treeStorageHidden
	problems []string
}

func treeStorageLineageOf(all []migrations.Migration) *treeLineage {
	l := &treeLineage{
		model:   map[string][]string{},
		listed:  map[treeColumn]treeListing{},
		created: map[treeColumn][]int{},
		hidden:  map[string]treeStorageHidden{},
	}
	for _, hidden := range treeStorageHiddenByName {
		l.hidden[hidden.name] = hidden
	}
	for _, migration := range all {
		tree, err := pgquery.Parse(migration.SQL)
		if err != nil {
			l.problems = append(l.problems, fmt.Sprintf("migration %d does not parse with PostgreSQL's parser, so its renames and copies go unread: %v", migration.Version, err))
			continue
		}
		for _, raw := range tree.GetStmts() {
			l.statement(raw.GetStmt(), migration.Version)
		}
	}
	return l
}

func (l *treeLineage) own(c treeColumn) (treeListing, bool) {
	name := c.column
	if name == "" {
		name = c.table[strings.LastIndex(c.table, ".")+1:]
	}
	if category := treeStorageCategory(name); category != "" {
		return treeListing{category, "its name"}, true
	}
	if hidden, ok := l.hidden[c.String()]; ok {
		return treeListing{hidden.category, fmt.Sprintf("treeStorageHiddenByName: %s (migration %d)", hidden.reason, hidden.migration)}, true
	}
	listing, ok := l.listed[c]
	return listing, ok
}

func (l *treeLineage) listing(c treeColumn) (treeListing, bool) {
	if listing, ok := l.own(c); ok || c.column == "" {
		return listing, ok
	}
	if table, ok := l.own(treeColumn{table: c.table}); ok {
		return treeListing{table.category, "its table " + c.table + ", listed by " + table.why}, true
	}
	return treeListing{}, false
}

func (l *treeLineage) define(table string, columns []string, version int) {
	l.dropTable(table)
	l.model[table] = columns
	l.created[treeColumn{table: table}] = append(l.created[treeColumn{table: table}], version)
	for _, column := range columns {
		c := treeColumn{table, column}
		l.created[c] = append(l.created[c], version)
	}
}

func (l *treeLineage) dropTable(table string) {
	delete(l.model, table)
	for c := range l.listed {
		if c.table == table {
			delete(l.listed, c)
		}
	}
}

func (l *treeLineage) renameTable(old, renamed string, version int) {
	columns := l.model[old]
	carried := map[treeColumn]treeListing{}
	if listing, ok := l.own(treeColumn{table: old}); ok {
		carried[treeColumn{table: renamed}] = listing
	}
	for _, column := range columns {
		if listing, ok := l.own(treeColumn{old, column}); ok {
			carried[treeColumn{renamed, column}] = listing
		}
	}
	l.define(renamed, columns, version)
	l.dropTable(old)
	for c, listing := range carried {
		if _, ok := l.own(c); !ok {
			l.listed[c] = treeListing{listing.category, fmt.Sprintf("a rename of %s by migration %d, which was listed by %s", treeColumn{old, c.column}, version, listing.why)}
		}
	}
}

func (l *treeLineage) renameColumn(table, old, renamed string, version int) {
	listing, listed := l.own(treeColumn{table, old})
	if i := slices.Index(l.model[table], old); i >= 0 {
		l.model[table][i] = renamed
	}
	delete(l.listed, treeColumn{table, old})
	c := treeColumn{table, renamed}
	l.created[c] = append(l.created[c], version)
	if _, ok := l.own(c); listed && !ok {
		l.listed[c] = treeListing{listing.category, fmt.Sprintf("a rename of %s.%s by migration %d, which was listed by %s", table, old, version, listing.why)}
	}
}

func (l *treeLineage) copied(target treeColumn, from []treeColumn, version int) {
	if target.table == "" || target.column == "" {
		return
	}
	if _, ok := l.listing(target); ok {
		return
	}
	for _, source := range from {
		if source == target {
			continue
		}
		if listing, ok := l.listing(source); ok {
			l.listed[target] = treeListing{listing.category, fmt.Sprintf("a copy of %s by migration %d, which is listed by %s", source, version, listing.why)}
			return
		}
	}
}

func (l *treeLineage) statement(node *pgquery.Node, version int) {
	switch {
	case node.GetCreateStmt() != nil:
		create := node.GetCreateStmt()
		table := treeRangeVarName(create.GetRelation())
		if _, exists := l.model[table]; exists && create.GetIfNotExists() {
			return
		}
		var columns []string
		for _, inherited := range create.GetInhRelations() {
			columns = append(columns, l.model[treeRangeVarName(inherited.GetRangeVar())]...)
		}
		for _, element := range create.GetTableElts() {
			if def := element.GetColumnDef(); def != nil {
				columns = append(columns, def.GetColname())
			}
			if like := element.GetTableLikeClause(); like != nil {
				columns = append(columns, l.model[treeRangeVarName(like.GetRelation())]...)
			}
		}
		l.define(table, columns, version)
	case node.GetCreateTableAsStmt() != nil:
		create := node.GetCreateTableAsStmt()
		table := treeRangeVarName(create.GetInto().GetRel())
		if _, exists := l.model[table]; exists && create.GetIfNotExists() {
			return
		}
		output := newSQLReader(l.model).query(create.GetQuery(), nil)
		names := treeStrings(create.GetInto().GetColNames())
		if len(names) < len(output.columns) {
			names = append(names, output.columns[len(names):]...)
		}
		l.define(table, names, version)
		for i, name := range names {
			if i < len(output.columns) {
				l.copied(treeColumn{table, name}, output.origin(i), version)
			}
		}
	case node.GetViewStmt() != nil:
		view := node.GetViewStmt()
		output := newSQLReader(l.model).query(view.GetQuery(), nil)
		names := treeStrings(view.GetAliases())
		if len(names) < len(output.columns) {
			names = append(names, output.columns[len(names):]...)
		}
		l.define(treeRangeVarName(view.GetView()), names, version)
	case node.GetAlterTableStmt() != nil:
		alter := node.GetAlterTableStmt()
		table := treeRangeVarName(alter.GetRelation())
		for _, item := range alter.GetCmds() {
			command := item.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pgquery.AlterTableType_AT_AddColumn:
				name := command.GetDef().GetColumnDef().GetColname()
				if _, exists := l.model[table]; !exists && alter.GetMissingOk() {
					continue
				}
				if name != "" && !slices.Contains(l.model[table], name) {
					l.model[table] = append(l.model[table], name)
					c := treeColumn{table, name}
					l.created[c] = append(l.created[c], version)
				}
			case pgquery.AlterTableType_AT_DropColumn:
				l.model[table] = slices.DeleteFunc(slices.Clone(l.model[table]), func(column string) bool { return column == command.GetName() })
				delete(l.listed, treeColumn{table, command.GetName()})
			}
		}
	case node.GetRenameStmt() != nil:
		rename := node.GetRenameStmt()
		switch rename.GetRenameType() {
		case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW, pgquery.ObjectType_OBJECT_FOREIGN_TABLE:
			old := treeRangeVarName(rename.GetRelation())
			if _, exists := l.model[old]; exists {
				l.renameTable(old, treeRelationName(rename.GetRelation().GetSchemaname(), rename.GetNewname()), version)
			}
		case pgquery.ObjectType_OBJECT_COLUMN:
			l.renameColumn(treeRangeVarName(rename.GetRelation()), rename.GetSubname(), rename.GetNewname(), version)
		}
	case node.GetDropStmt() != nil:
		drop := node.GetDropStmt()
		switch drop.GetRemoveType() {
		case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW, pgquery.ObjectType_OBJECT_FOREIGN_TABLE:
			for _, object := range drop.GetObjects() {
				names := treeStrings(object.GetList().GetItems())
				if len(names) == 1 {
					l.dropTable(names[0])
				} else if len(names) > 1 {
					l.dropTable(treeRelationName(names[len(names)-2], names[len(names)-1]))
				}
			}
		}
	case node.GetDoStmt() != nil:
		for _, statement := range plpgsqlStatements(treeDoBlock(node.GetDoStmt())) {
			l.statement(statement, version)
		}
	case node.GetSelectStmt() != nil, node.GetInsertStmt() != nil, node.GetUpdateStmt() != nil, node.GetDeleteStmt() != nil, node.GetMergeStmt() != nil:
		var copies []sqlCopy
		reader := newSQLReader(l.model)
		reader.copies = &copies
		reader.statement(node, nil)
		for _, c := range copies {
			l.copied(c.target, c.from, version)
		}
	}
}

func treeStorageInventory(catalog *treeCatalog, lineage *treeLineage) []treeStorageItem {
	var items []treeStorageItem
	for _, relation := range catalog.relations {
		if listing, ok := lineage.listing(treeColumn{table: relation}); ok {
			items = append(items, treeStorageItem{treeColumn{table: relation}, listing})
		}
		if catalog.plainViews[relation] {
			continue
		}
		for _, column := range catalog.columns[relation] {
			c := treeColumn{relation, column}
			if listing, ok := lineage.listing(c); ok {
				items = append(items, treeStorageItem{c, listing})
			}
		}
	}
	return items
}

type treeCatalog struct {
	relations  []string
	plainViews map[string]bool
	columns    map[string][]string
	views      map[string]sqlEffect
	functions  map[string]sqlEffect
	triggers   map[string][]string
}

func treeStorageCatalogOf(t *testing.T, store *Store) *treeCatalog {
	t.Helper()
	ctx := context.Background()
	c := &treeCatalog{plainViews: map[string]bool{}, columns: map[string][]string{}, views: map[string]sqlEffect{}, functions: map[string]sqlEffect{}, triggers: map[string][]string{}}
	const systemSchema = `n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_%'`
	rows, err := store.Pool().Query(ctx, `select n.nspname::text, c.relname::text, c.relkind::text, coalesce(a.attname::text, ''),
			case when c.relkind in ('v', 'm') then pg_get_viewdef(c.oid) else '' end
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		left join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind in ('r', 'p', 'v', 'm', 'f') and `+systemSchema+`
		order by 1, 2, a.attnum`)
	if err != nil {
		t.Fatalf("read the daemon's schema: %v", err)
	}
	definitions := map[string]string{}
	for rows.Next() {
		var schema, relation, kind, column, definition string
		if err := rows.Scan(&schema, &relation, &kind, &column, &definition); err != nil {
			t.Fatalf("read the daemon's schema: %v", err)
		}
		name := treeRelationName(schema, relation)
		if _, ok := c.columns[name]; !ok {
			c.relations = append(c.relations, name)
			c.columns[name] = nil
			c.plainViews[name] = kind == "v"
		}
		if column != "" {
			c.columns[name] = append(c.columns[name], column)
		}
		if definition != "" {
			definitions[name] = definition
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the daemon's schema: %v", err)
	}
	if _, ok := c.columns["issues"]; !ok {
		t.Fatalf("UNKNOWN: the migrated schema holds no issues table among %d relations: the check reads the wrong schema", len(c.relations))
	}
	for name, definition := range definitions {
		c.views[name] = c.effectOf(treeParsed(definition))
	}

	rows, err = store.Pool().Query(ctx, `select p.proname::text, l.lanname::text, p.prosrc, pg_get_functiondef(p.oid)
		from pg_proc p
		join pg_namespace n on n.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		where p.prokind in ('f', 'p') and l.lanname in ('sql', 'plpgsql') and `+systemSchema)
	if err != nil {
		t.Fatalf("read the daemon's functions: %v", err)
	}
	bodies := map[string][]*pgquery.Node{}
	for rows.Next() {
		var name, language, source, definition string
		if err := rows.Scan(&name, &language, &source, &definition); err != nil {
			t.Fatalf("read the daemon's functions: %v", err)
		}
		switch language {
		case "plpgsql":
			bodies[name] = append(bodies[name], plpgsqlStatements(definition)...)
		case "sql":
			statements := treeParsed(source)
			if len(statements) == 0 {
				statements = treeSQLBody(definition)
			}
			bodies[name] = append(bodies[name], statements...)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the daemon's functions: %v", err)
	}
	for name, statements := range bodies {
		c.functions[name] = c.effectOf(statements)
	}

	rows, err = store.Pool().Query(ctx, `select tn.nspname::text, c.relname::text, p.proname::text
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_namespace tn on tn.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal`)
	if err != nil {
		t.Fatalf("read the daemon's triggers: %v", err)
	}
	for rows.Next() {
		var schema, relation, function string
		if err := rows.Scan(&schema, &relation, &function); err != nil {
			t.Fatalf("read the daemon's triggers: %v", err)
		}
		name := treeRelationName(schema, relation)
		if !slices.Contains(c.triggers[name], function) {
			c.triggers[name] = append(c.triggers[name], function)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the daemon's triggers: %v", err)
	}
	return c
}

func (c *treeCatalog) effectOf(statements []*pgquery.Node) sqlEffect {
	reader := newSQLReader(c.columns)
	for _, statement := range statements {
		reader.statement(statement, nil)
	}
	return reader.effect
}

func treeParsed(text string) []*pgquery.Node {
	tree, err := pgquery.Parse(text)
	if err != nil {
		return nil
	}
	var statements []*pgquery.Node
	for _, raw := range tree.GetStmts() {
		statements = append(statements, raw.GetStmt())
	}
	return statements
}

func treeSQLBody(definition string) []*pgquery.Node {
	var statements []*pgquery.Node
	var collect func(*pgquery.Node)
	collect = func(node *pgquery.Node) {
		if list := node.GetList(); list != nil {
			for _, item := range list.GetItems() {
				collect(item)
			}
			return
		}
		if node.GetNode() != nil {
			statements = append(statements, node)
		}
	}
	for _, statement := range treeParsed(definition) {
		if create := statement.GetCreateFunctionStmt(); create != nil && create.GetSqlBody() != nil {
			collect(create.GetSqlBody())
		}
	}
	return statements
}

type treeSource struct {
	where    string
	variants []string
	embedded bool
}

func (s treeSource) parsed() (*pgquery.ParseResult, error) {
	var first error
	for _, text := range s.variants {
		tree, err := pgquery.Parse(text)
		if err == nil {
			return tree, nil
		}
		if first == nil {
			first = err
		}
	}
	return nil, first
}

type treeReads struct {
	columns    map[treeColumn]string
	tables     map[string]string
	writes     map[string]string
	calls      map[string]string
	statements int
}

func (r *treeReads) readerOf(c treeColumn) string {
	if c.column == "" {
		return r.tables[c.table]
	}
	return r.columns[c]
}

func (r *treeReads) add(effect sqlEffect, where string) {
	keep := func(seen map[string]string, key string) {
		if _, ok := seen[key]; !ok {
			seen[key] = where
		}
	}
	for c := range effect.columns {
		if _, ok := r.columns[c]; !ok {
			r.columns[c] = where
		}
	}
	for table := range effect.tables {
		keep(r.tables, table)
	}
	for table := range effect.writes {
		keep(r.writes, table)
	}
	for function := range effect.calls {
		keep(r.calls, function)
	}
}

func (c *treeCatalog) readsOf(sources []treeSource) (*treeReads, []string) {
	reads := &treeReads{columns: map[treeColumn]string{}, tables: map[string]string{}, writes: map[string]string{}, calls: map[string]string{}}
	var problems []string
	for _, source := range sources {
		tree, err := source.parsed()
		if err != nil {
			if source.embedded {
				problems = append(problems, fmt.Sprintf("%s is embedded SQL that PostgreSQL's parser refuses, so its reads go unread: %v", source.where, err))
			}
			continue
		}
		for _, raw := range tree.GetStmts() {
			reader := newSQLReader(c.columns)
			reader.statement(raw.GetStmt(), nil)
			reads.add(reader.effect, source.where)
			reads.statements++
		}
	}
	reached := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, view := range slices.Sorted(maps.Keys(c.views)) {
			if by := reads.tables[view]; by != "" && !reached["view "+view] {
				reached["view "+view] = true
				reads.add(c.views[view], fmt.Sprintf("the view %s, which %s reads", view, by))
				changed = true
			}
		}
		for _, function := range slices.Sorted(maps.Keys(c.functions)) {
			if reached["function "+function] {
				continue
			}
			why := ""
			if by := reads.calls[function]; by != "" {
				why = fmt.Sprintf("the function %s, which %s calls", function, by)
			}
			for _, table := range slices.Sorted(maps.Keys(c.triggers)) {
				if by := reads.writes[table]; why == "" && by != "" && slices.Contains(c.triggers[table], function) {
					why = fmt.Sprintf("the trigger function %s of %s, which %s writes", function, table, by)
				}
			}
			if why != "" {
				reached["function "+function] = true
				reads.add(c.functions[function], why)
				changed = true
			}
		}
	}
	return reads, problems
}

var treeSQLCandidate = regexp.MustCompile(`(?i)\b(select|table|update|delete|insert|merge|copy|call|do)\b`)

func treeStorageOutsideProduct(dir string) bool {
	for _, element := range strings.Split(filepath.ToSlash(dir), "/") {
		switch {
		case element == "testdata", element == "e2e", element == "migrations",
			strings.HasPrefix(element, "test"), strings.HasSuffix(element, "test"),
			strings.HasPrefix(element, "fake"), strings.HasSuffix(element, "fake"),
			strings.Contains(element, "fixture"), strings.Contains(element, "mock"),
			strings.Contains(element, "rollback"), strings.Contains(element, "way_back"):
			return true
		}
	}
	return false
}

func treeStorageProductSQLFile(file string) bool {
	name := path.Base(file)
	return strings.HasSuffix(name, ".sql") && !strings.HasSuffix(name, ".up.sql") && !strings.HasSuffix(name, ".down.sql") &&
		!strings.Contains(name, "way_back") && !strings.Contains(name, "rollback") && !treeStorageOutsideProduct(path.Dir(file))
}

func treeStorageProductSources(root string) ([]treeSource, []string) {
	var problems []string
	dirs := map[string][]string{}
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if rel == "." {
				return nil
			}
			if strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") || treeStorageOutsideProduct(rel) {
				return fs.SkipDir
			}
			if _, err := os.Stat(filepath.Join(name, "go.mod")); err == nil {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			dirs[filepath.Dir(name)] = append(dirs[filepath.Dir(name)], name)
		}
		return nil
	})
	if err != nil {
		return nil, []string{fmt.Sprintf("walk the daemon's source at %s: %v", root, err)}
	}
	fileset := token.NewFileSet()
	parsed := map[string][]*ast.File{}
	embedded := map[string]bool{}
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		for _, name := range dirs[dir] {
			file, err := parser.ParseFile(fileset, name, nil, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				problems = append(problems, fmt.Sprintf("parse %s: %v", name, err))
				continue
			}
			parsed[dir] = append(parsed[dir], file)
			for _, pattern := range treeEmbedPatterns(file) {
				files, problem := treeEmbedded(root, dir, pattern)
				if problem != "" {
					problems = append(problems, fmt.Sprintf("%s: %s", name, problem))
				}
				for _, file := range files {
					embedded[file] = true
				}
			}
		}
	}
	eval := newTreeGoEval()
	module := treeModulePath(root, parsed)
	var files []*treeGoFile
	for _, dir := range slices.Sorted(maps.Keys(parsed)) {
		rel, _ := filepath.Rel(root, dir)
		importPath := path.Join(module, filepath.ToSlash(rel))
		for _, file := range parsed[dir] {
			files = append(files, eval.add(importPath, file))
		}
	}
	eval.link()
	var sources []treeSource
	seen := map[string]bool{}
	for _, file := range files {
		eval.walk(file, func(expr ast.Expr, text treeText) {
			key := text.key()
			if seen[key] {
				return
			}
			seen[key] = true
			position := fileset.Position(expr.Pos())
			where, _ := filepath.Rel(root, position.Filename)
			sources = append(sources, treeSource{where: filepath.ToSlash(where) + ":" + strconv.Itoa(position.Line), variants: text.variants()})
		})
	}
	for _, file := range slices.Sorted(maps.Keys(embedded)) {
		rel, _ := filepath.Rel(root, file)
		if !treeStorageProductSQLFile(filepath.ToSlash(rel)) {
			continue
		}
		text, err := os.ReadFile(file)
		if err != nil {
			problems = append(problems, fmt.Sprintf("read %s: %v", file, err))
			continue
		}
		sources = append(sources, treeSource{where: filepath.ToSlash(rel), variants: []string{string(text)}, embedded: true})
	}
	return sources, problems
}

func treeModulePath(root string, parsed map[string][]*ast.File) string {
	if text, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for _, line := range strings.Split(string(text), "\n") {
			if module, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
				return strings.Trim(strings.TrimSpace(module), `"`)
			}
		}
	}
	votes := map[string]int{}
	for dir := range parsed {
		rel, _ := filepath.Rel(root, dir)
		if rel == "." {
			continue
		}
		suffix := "/" + filepath.ToSlash(rel)
		for _, files := range parsed {
			for _, file := range files {
				for _, spec := range file.Imports {
					if imported, err := strconv.Unquote(spec.Path.Value); err == nil && strings.HasSuffix(imported, suffix) {
						votes[strings.TrimSuffix(imported, suffix)]++
					}
				}
			}
		}
	}
	module := ""
	for _, candidate := range slices.Sorted(maps.Keys(votes)) {
		if votes[candidate] > votes[module] {
			module = candidate
		}
	}
	return module
}

const treePlaceholder = "legion_tree_unknown"

type treeSegment struct {
	text     string
	unknown  bool
	optional bool
}

type treeText []treeSegment

var treeUnknown = treeText{{unknown: true}}

func treeKnown(text string) treeText {
	return treeText{{text: text}}
}

func (t treeText) known() (string, bool) {
	var text strings.Builder
	for _, segment := range t {
		if segment.unknown || segment.optional {
			return "", false
		}
		text.WriteString(segment.text)
	}
	return text.String(), true
}

func (t treeText) render(placeholder string, optional bool) string {
	var text strings.Builder
	for _, segment := range t {
		switch {
		case segment.optional && !optional:
		case segment.unknown:
			text.WriteString(placeholder)
		default:
			text.WriteString(segment.text)
		}
	}
	return text.String()
}

func (t treeText) key() string {
	var key strings.Builder
	for _, segment := range t {
		switch {
		case segment.unknown:
			key.WriteString("\x01")
		case segment.optional:
			key.WriteString("\x02" + segment.text + "\x03")
		default:
			key.WriteString(segment.text)
		}
	}
	return key.String()
}

func (t treeText) variants() []string {
	var texts []string
	for _, placeholder := range []string{treePlaceholder, ""} {
		for _, optional := range []bool{true, false} {
			if text := t.render(placeholder, optional); !slices.Contains(texts, text) {
				texts = append(texts, text)
			}
		}
	}
	for _, text := range slices.Clone(texts) {
		texts = append(texts, "select "+text)
	}
	return texts
}

type treeGoPackage struct {
	name    string
	consts  map[string]treeGoDecl
	vars    map[string]treeGoDecl
	funcs   map[string]treeGoFunc
	named   map[string]bool
	strings map[string]bool
}

type treeGoFile struct {
	pkg     *treeGoPackage
	ast     *ast.File
	imports map[string]string
}

type treeGoDecl struct {
	file *treeGoFile
	expr ast.Expr
}

type treeGoFunc struct {
	file *treeGoFile
	decl *ast.FuncDecl
}

type treeGoFrame struct {
	file  *treeGoFile
	env   map[string]treeText
	depth int
}

type treeGoEval struct {
	packages map[string]*treeGoPackage
	files    []*treeGoFile
	values   map[treeGoDecl]treeText
	active   map[treeGoDecl]bool
	calls    map[string]treeText
}

func newTreeGoEval() *treeGoEval {
	return &treeGoEval{packages: map[string]*treeGoPackage{}, values: map[treeGoDecl]treeText{}, active: map[treeGoDecl]bool{}, calls: map[string]treeText{}}
}

func (e *treeGoEval) add(importPath string, file *ast.File) *treeGoFile {
	pkg := e.packages[importPath]
	if pkg == nil {
		pkg = &treeGoPackage{name: file.Name.Name, consts: map[string]treeGoDecl{}, vars: map[string]treeGoDecl{}, funcs: map[string]treeGoFunc{}, named: map[string]bool{}, strings: map[string]bool{}}
		e.packages[importPath] = pkg
	}
	f := &treeGoFile{pkg: pkg, ast: file, imports: map[string]string{}}
	e.files = append(e.files, f)
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			var last []ast.Expr
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					values := s.Values
					target := pkg.vars
					if d.Tok == token.CONST {
						target = pkg.consts
						if len(values) == 0 {
							values = last
						}
						last = values
					}
					if len(values) != len(s.Names) {
						continue
					}
					for i, name := range s.Names {
						if _, declared := target[name.Name]; !declared && name.Name != "_" {
							target[name.Name] = treeGoDecl{f, values[i]}
						}
					}
				case *ast.TypeSpec:
					pkg.named[s.Name.Name] = true
					if underlying, ok := s.Type.(*ast.Ident); ok && underlying.Name == "string" {
						pkg.strings[s.Name.Name] = true
					}
				}
			}
		case *ast.FuncDecl:
			if _, declared := pkg.funcs[d.Name.Name]; !declared && d.Recv == nil && d.Body != nil {
				pkg.funcs[d.Name.Name] = treeGoFunc{f, d}
			}
		}
	}
	return f
}

func (e *treeGoEval) link() {
	for _, f := range e.files {
		for _, spec := range f.ast.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			name := path.Base(imported)
			if pkg := e.packages[imported]; pkg != nil {
				name = pkg.name
			}
			if spec.Name != nil {
				name = spec.Name.Name
			}
			if name != "_" && name != "." {
				f.imports[name] = imported
			}
		}
	}
}

func (e *treeGoEval) walk(file *treeGoFile, record func(ast.Expr, treeText)) {
	var visit func(ast.Node, map[string]treeText)
	visit = func(node ast.Node, env map[string]treeText) {
		ast.Inspect(node, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				if x.Body != nil {
					visit(x.Body, treeLocals(env, x.Recv, x.Type, x.Body))
				}
				return false
			case *ast.FuncLit:
				visit(x.Body, treeLocals(env, nil, x.Type, x.Body))
				return false
			case *ast.BasicLit, *ast.BinaryExpr, *ast.CallExpr:
				expr := x.(ast.Expr)
				text := e.eval(expr, treeGoFrame{file: file, env: env})
				if slices.ContainsFunc(text, func(segment treeSegment) bool { return !segment.unknown && segment.text != "" }) &&
					treeSQLCandidate.MatchString(text.render(treePlaceholder, true)) {
					record(expr, text)
					return false
				}
			}
			return true
		})
	}
	visit(file.ast, nil)
}

func treeLocals(outer map[string]treeText, recv *ast.FieldList, ftype *ast.FuncType, body *ast.BlockStmt) map[string]treeText {
	env := map[string]treeText{}
	maps.Copy(env, outer)
	add := func(name string) {
		if name != "_" {
			env[name] = treeUnknown
		}
	}
	fields := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			for _, name := range field.Names {
				add(name.Name)
			}
		}
	}
	fields(recv)
	fields(ftype.Params)
	fields(ftype.Results)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.DEFINE {
				for _, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						add(id.Name)
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range x.Names {
				add(name.Name)
			}
		case *ast.TypeSpec:
			add(x.Name.Name)
		case *ast.RangeStmt:
			if x.Tok == token.DEFINE {
				for _, expr := range []ast.Expr{x.Key, x.Value} {
					if id, ok := expr.(*ast.Ident); ok {
						add(id.Name)
					}
				}
			}
		case *ast.FuncLit:
			fields(x.Type.Params)
			fields(x.Type.Results)
		}
		return true
	})
	return env
}

func (e *treeGoEval) eval(expr ast.Expr, f treeGoFrame) treeText {
	switch x := expr.(type) {
	case *ast.BasicLit:
		switch x.Kind {
		case token.STRING:
			if text, err := strconv.Unquote(x.Value); err == nil {
				return treeKnown(text)
			}
		case token.INT:
			if n, err := strconv.ParseInt(strings.ReplaceAll(x.Value, "_", ""), 0, 64); err == nil {
				return treeKnown(strconv.FormatInt(n, 10))
			}
		}
	case *ast.ParenExpr:
		return e.eval(x.X, f)
	case *ast.Ident:
		if value, local := f.env[x.Name]; local {
			return value
		}
		return e.global(f.file.pkg, x.Name)
	case *ast.SelectorExpr:
		if pkg := e.imported(x.X, f); pkg != nil {
			return e.global(pkg, x.Sel.Name)
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return slices.Concat(e.eval(x.X, f), e.eval(x.Y, f))
		}
	case *ast.CallExpr:
		return e.call(x, f)
	}
	return treeUnknown
}

func (e *treeGoEval) imported(expr ast.Expr, f treeGoFrame) *treeGoPackage {
	id, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	if _, local := f.env[id.Name]; local {
		return nil
	}
	return e.packages[f.file.imports[id.Name]]
}

func (e *treeGoEval) global(pkg *treeGoPackage, name string) treeText {
	decl, ok := pkg.consts[name]
	if !ok {
		decl, ok = pkg.vars[name]
	}
	if !ok {
		return treeUnknown
	}
	if value, done := e.values[decl]; done {
		return value
	}
	if e.active[decl] {
		return treeUnknown
	}
	e.active[decl] = true
	value := e.eval(decl.expr, treeGoFrame{file: decl.file})
	delete(e.active, decl)
	e.values[decl] = value
	return value
}

func treeReturnsString(ftype *ast.FuncType, pkg *treeGoPackage) bool {
	results := ftype.Results
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) > 1 {
		return false
	}
	result, ok := results.List[0].Type.(*ast.Ident)
	return ok && (result.Name == "string" || pkg.strings[result.Name])
}

func (e *treeGoEval) call(x *ast.CallExpr, f treeGoFrame) treeText {
	if f.depth > 32 {
		return treeUnknown
	}
	switch fun := x.Fun.(type) {
	case *ast.Ident:
		if _, local := f.env[fun.Name]; local {
			return treeUnknown
		}
		pkg := f.file.pkg
		if (fun.Name == "string" || pkg.named[fun.Name]) && len(x.Args) == 1 {
			return e.eval(x.Args[0], f)
		}
		if fn, ok := pkg.funcs[fun.Name]; ok {
			return e.inline(fn, x, f)
		}
	case *ast.SelectorExpr:
		id, ok := fun.X.(*ast.Ident)
		if !ok {
			return treeUnknown
		}
		if _, local := f.env[id.Name]; local {
			return treeUnknown
		}
		imported, ok := f.file.imports[id.Name]
		if !ok {
			return treeUnknown
		}
		if pkg := e.packages[imported]; pkg != nil {
			if pkg.named[fun.Sel.Name] && len(x.Args) == 1 {
				return e.eval(x.Args[0], f)
			}
			if fn, ok := pkg.funcs[fun.Sel.Name]; ok {
				return e.inline(fn, x, f)
			}
			return treeUnknown
		}
		return e.library(imported+"."+fun.Sel.Name, x.Args, f)
	case *ast.FuncLit:
		if len(x.Args) == 0 && treeReturnsString(fun.Type, f.file.pkg) {
			env := map[string]treeText{}
			maps.Copy(env, f.env)
			return e.body(fun.Body, treeGoFrame{file: f.file, env: env, depth: f.depth + 1})
		}
	}
	return treeUnknown
}

func (e *treeGoEval) inline(fn treeGoFunc, x *ast.CallExpr, f treeGoFrame) treeText {
	if !treeReturnsString(fn.decl.Type, fn.file.pkg) {
		return treeUnknown
	}
	args := make([]treeText, len(x.Args))
	for i, arg := range x.Args {
		args[i] = e.eval(arg, f)
	}
	var key strings.Builder
	fmt.Fprintf(&key, "%p", fn.decl)
	for _, arg := range args {
		key.WriteString("\x00" + arg.key())
	}
	if value, done := e.calls[key.String()]; done {
		return value
	}
	e.calls[key.String()] = treeUnknown
	env := map[string]treeText{}
	bound := 0
	for _, field := range fn.decl.Type.Params.List {
		_, variadic := field.Type.(*ast.Ellipsis)
		names := field.Names
		if len(names) == 0 {
			names = []*ast.Ident{{Name: "_"}}
		}
		for _, name := range names {
			value := treeUnknown
			if !variadic && !x.Ellipsis.IsValid() && bound < len(args) {
				value = args[bound]
			}
			env[name.Name] = value
			bound++
			if variadic {
				bound = len(args)
			}
		}
	}
	if bound != len(args) {
		return treeUnknown
	}
	value := e.body(fn.decl.Body, treeGoFrame{file: fn.file, env: env, depth: f.depth + 1})
	e.calls[key.String()] = value
	return value
}

func (e *treeGoEval) body(block *ast.BlockStmt, f treeGoFrame) treeText {
	if value, returned := e.exec(block.List, f); returned {
		return value
	}
	return treeUnknown
}

func (e *treeGoEval) exec(statements []ast.Stmt, f treeGoFrame) (treeText, bool) {
	for _, statement := range statements {
		switch s := statement.(type) {
		case *ast.ReturnStmt:
			if len(s.Results) == 1 {
				return e.eval(s.Results[0], f), true
			}
			return treeUnknown, true
		case *ast.AssignStmt:
			e.assign(s, f)
		case *ast.DeclStmt:
			gen, ok := s.Decl.(*ast.GenDecl)
			if !ok || (gen.Tok != token.VAR && gen.Tok != token.CONST) {
				continue
			}
			for _, spec := range gen.Specs {
				values := spec.(*ast.ValueSpec)
				for i, name := range values.Names {
					f.env[name.Name] = treeUnknown
					if len(values.Values) == len(values.Names) {
						f.env[name.Name] = e.eval(values.Values[i], f)
					}
				}
			}
		case *ast.BlockStmt:
			if value, returned := e.exec(s.List, f); returned {
				return value, true
			}
		case *ast.IfStmt:
			if s.Init != nil {
				e.exec([]ast.Stmt{s.Init}, f)
			}
			e.branch(s.Body.List, f)
			if s.Else != nil {
				e.branch([]ast.Stmt{s.Else}, f)
			}
		case *ast.RangeStmt:
			if s.Tok == token.DEFINE {
				for _, expr := range []ast.Expr{s.Key, s.Value} {
					if id, ok := expr.(*ast.Ident); ok {
						f.env[id.Name] = treeUnknown
					}
				}
			}
			e.branch(s.Body.List, f)
		case *ast.ForStmt:
			if s.Init != nil {
				e.exec([]ast.Stmt{s.Init}, f)
			}
			e.branch(s.Body.List, f)
		case *ast.SwitchStmt:
			if s.Init != nil {
				e.exec([]ast.Stmt{s.Init}, f)
			}
			for _, clause := range s.Body.List {
				e.branch(clause.(*ast.CaseClause).Body, f)
			}
		}
	}
	return nil, false
}

func (e *treeGoEval) assign(s *ast.AssignStmt, f treeGoFrame) {
	if len(s.Lhs) != len(s.Rhs) {
		for _, lhs := range s.Lhs {
			if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
				f.env[id.Name] = treeUnknown
			}
		}
		return
	}
	values := make([]treeText, len(s.Rhs))
	for i, rhs := range s.Rhs {
		values[i] = e.eval(rhs, f)
	}
	for i, lhs := range s.Lhs {
		id, ok := lhs.(*ast.Ident)
		if !ok || id.Name == "_" {
			continue
		}
		switch s.Tok {
		case token.DEFINE, token.ASSIGN:
			f.env[id.Name] = values[i]
		case token.ADD_ASSIGN:
			previous, ok := f.env[id.Name]
			if !ok {
				previous = treeUnknown
			}
			f.env[id.Name] = slices.Concat(previous, values[i])
		default:
			f.env[id.Name] = treeUnknown
		}
	}
}

func (e *treeGoEval) branch(statements []ast.Stmt, f treeGoFrame) {
	inner := treeGoFrame{file: f.file, env: maps.Clone(f.env), depth: f.depth}
	e.exec(statements, inner)
	for name, before := range f.env {
		after := inner.env[name]
		switch {
		case slices.Equal(after, before):
		case len(after) > len(before) && slices.Equal(after[:len(before)], before):
			appended := slices.Clone(after[len(before):])
			for i := range appended {
				appended[i].optional = true
			}
			f.env[name] = slices.Concat(before, appended)
		default:
			f.env[name] = treeUnknown
		}
	}
}

func (e *treeGoEval) list(expr ast.Expr, f treeGoFrame) ([]treeText, bool) {
	switch x := expr.(type) {
	case *ast.CompositeLit:
		items := make([]treeText, 0, len(x.Elts))
		for _, element := range x.Elts {
			if _, keyed := element.(*ast.KeyValueExpr); keyed {
				return nil, false
			}
			items = append(items, e.eval(element, f))
		}
		return items, true
	case *ast.Ident:
		if _, local := f.env[x.Name]; local {
			return nil, false
		}
		if decl, ok := f.file.pkg.vars[x.Name]; ok && f.depth < 32 {
			return e.list(decl.expr, treeGoFrame{file: decl.file, depth: f.depth + 1})
		}
	case *ast.SelectorExpr:
		if pkg := e.imported(x.X, f); pkg != nil && f.depth < 32 {
			if decl, ok := pkg.vars[x.Sel.Name]; ok {
				return e.list(decl.expr, treeGoFrame{file: decl.file, depth: f.depth + 1})
			}
		}
	}
	return nil, false
}

func (e *treeGoEval) library(name string, args []ast.Expr, f treeGoFrame) treeText {
	known := func(i int) (string, bool) {
		if i >= len(args) {
			return "", false
		}
		return e.eval(args[i], f).known()
	}
	switch name {
	case "strings.Join":
		if len(args) != 2 {
			return treeUnknown
		}
		items, ok := e.list(args[0], f)
		if !ok {
			return treeUnknown
		}
		separator := e.eval(args[1], f)
		out := treeText{}
		for i, item := range items {
			if i > 0 {
				out = slices.Concat(out, separator)
			}
			out = slices.Concat(out, item)
		}
		return out
	case "strings.ReplaceAll":
		old, ok := known(1)
		replacement, ok2 := known(2)
		if !ok || !ok2 || len(args) != 3 {
			return treeUnknown
		}
		var out treeText
		for _, segment := range e.eval(args[0], f) {
			if !segment.unknown {
				segment.text = strings.ReplaceAll(segment.text, old, replacement)
			}
			out = append(out, segment)
		}
		return out
	case "strings.ToLower", "strings.ToUpper", "strings.TrimSpace":
		text, ok := known(0)
		if !ok || len(args) != 1 {
			return treeUnknown
		}
		switch name {
		case "strings.ToLower":
			return treeKnown(strings.ToLower(text))
		case "strings.ToUpper":
			return treeKnown(strings.ToUpper(text))
		}
		return treeKnown(strings.TrimSpace(text))
	case "strconv.Itoa", "strconv.FormatInt", "strconv.FormatUint":
		text, ok := known(0)
		if base, _ := known(1); ok && (len(args) == 1 || base == "10") {
			return treeKnown(text)
		}
	case "strconv.Quote":
		if text, ok := known(0); ok && len(args) == 1 {
			return treeKnown(strconv.Quote(text))
		}
	case "fmt.Sprintf":
		return e.sprintf(args, f)
	}
	return treeUnknown
}

func (e *treeGoEval) sprintf(args []ast.Expr, f treeGoFrame) treeText {
	if len(args) == 0 {
		return treeUnknown
	}
	format, ok := e.eval(args[0], f).known()
	if !ok {
		return treeUnknown
	}
	var out treeText
	var literal strings.Builder
	next := 1
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			literal.WriteByte(format[i])
			continue
		}
		if i++; i >= len(format) {
			return treeUnknown
		}
		if format[i] == '%' {
			literal.WriteByte('%')
			continue
		}
		if next >= len(args) {
			return treeUnknown
		}
		value := e.eval(args[next], f)
		next++
		switch format[i] {
		case 's', 'v', 'd':
		case 'q':
			text, ok := value.known()
			if !ok {
				return treeUnknown
			}
			value = treeKnown(strconv.Quote(text))
		default:
			return treeUnknown
		}
		out = slices.Concat(out, treeKnown(literal.String()), value)
		literal.Reset()
	}
	return slices.Concat(out, treeKnown(literal.String()))
}

func treeEmbedPatterns(file *ast.File) []string {
	var patterns []string
	for _, group := range file.Comments {
		for _, comment := range group.List {
			rest, ok := strings.CutPrefix(comment.Text, "//go:embed ")
			if !ok {
				continue
			}
			for rest = strings.TrimSpace(rest); rest != ""; rest = strings.TrimSpace(rest) {
				var pattern string
				switch rest[0] {
				case '"', '`':
					end := strings.IndexByte(rest[1:], rest[0])
					if end < 0 {
						return append(patterns, rest)
					}
					pattern = rest[1 : end+1]
					if rest[0] == '"' {
						if unquoted, err := strconv.Unquote(rest[:end+2]); err == nil {
							pattern = unquoted
						}
					}
					rest = rest[end+2:]
				default:
					end := strings.IndexAny(rest, " \t")
					if end < 0 {
						end = len(rest)
					}
					pattern, rest = rest[:end], rest[end:]
				}
				patterns = append(patterns, pattern)
			}
		}
	}
	return patterns
}

func treeEmbedded(root, dir, pattern string) ([]string, string) {
	all := strings.HasPrefix(pattern, "all:")
	pattern = strings.TrimPrefix(pattern, "all:")
	matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pattern)))
	if err != nil {
		return nil, fmt.Sprintf("the go:embed pattern %q does not resolve: %v", pattern, err)
	}
	var files []string
	for _, match := range matches {
		info, err := os.Stat(match)
		if err != nil {
			return files, fmt.Sprintf("the go:embed pattern %q names %s, which does not read: %v", pattern, match, err)
		}
		if !info.IsDir() {
			files = append(files, match)
			continue
		}
		_ = filepath.WalkDir(match, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			base := entry.Name()
			if name != match && !all && (strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
				if entry.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !entry.IsDir() {
				files = append(files, name)
			}
			return nil
		})
	}
	if len(files) == 0 && strings.HasSuffix(pattern, ".sql") {
		rel, _ := filepath.Rel(root, dir)
		return nil, fmt.Sprintf("the go:embed pattern %q of %s matches no file of the source this test reads, so the SQL it embeds goes unread (under Bazel, the test's data misses it)", pattern, filepath.ToSlash(rel))
	}
	return files, ""
}

type plpgsqlQuery struct {
	text string
	mode float64
}

var plpgsqlAssignment = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_$."\[\]]*\s*:?=\s*`)

func plpgsqlStatements(definition string) []*pgquery.Node {
	output, err := pgquery.ParsePlPgSqlToJSON(definition)
	if err != nil {
		return nil
	}
	var tree any
	if err := json.Unmarshal([]byte(output), &tree); err != nil {
		return nil
	}
	var queries []plpgsqlQuery
	var visit func(any)
	visit = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				visit(item)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(typed)) {
				if expr, ok := typed[key].(map[string]any); ok && key == "PLpgSQL_expr" {
					if text, ok := expr["query"].(string); ok && text != "" {
						mode, _ := expr["parseMode"].(float64)
						queries = append(queries, plpgsqlQuery{text, mode})
					}
				}
				visit(typed[key])
			}
		}
	}
	visit(tree)
	var statements []*pgquery.Node
	for _, query := range queries {
		candidates := []string{query.text, "select " + query.text}
		if assignment := plpgsqlAssignment.FindStringIndex(query.text); assignment != nil {
			candidates = append(candidates, "select "+query.text[assignment[1]:])
		}
		for _, candidate := range candidates {
			if parsed := treeParsed(candidate); parsed != nil {
				statements = append(statements, parsed...)
				break
			}
		}
	}
	return statements
}

func treeDoBlock(do *pgquery.DoStmt) string {
	body, language := "", "plpgsql"
	for _, arg := range do.GetArgs() {
		switch option := arg.GetDefElem(); option.GetDefname() {
		case "as":
			body = option.GetArg().GetString_().GetSval()
		case "language":
			language = option.GetArg().GetString_().GetSval()
		}
	}
	if language != "plpgsql" {
		return ""
	}
	tag := "$do_block$"
	for strings.Contains(body, tag) {
		tag = "$" + strings.Trim(tag, "$") + "_$"
	}
	return "create function do_block() returns void language plpgsql as " + tag + body + tag
}

func treeRangeVarName(relation *pgquery.RangeVar) string {
	return treeRelationName(relation.GetSchemaname(), relation.GetRelname())
}

func treeStrings(nodes []*pgquery.Node) []string {
	var names []string
	for _, node := range nodes {
		if name := node.GetString_(); name != nil {
			names = append(names, name.GetSval())
		}
	}
	return names
}

type sqlEffect struct {
	columns map[treeColumn]bool
	tables  map[string]bool
	writes  map[string]bool
	calls   map[string]bool
}

type sqlCopy struct {
	target treeColumn
	from   []treeColumn
}

type sqlRel struct {
	name    string
	table   string
	columns []string
	real    []string
	from    [][]treeColumn
}

func (rel *sqlRel) index(column string) int {
	return slices.Index(rel.columns, column)
}

func (rel *sqlRel) origin(i int) []treeColumn {
	if rel.table != "" {
		column := rel.columns[i]
		if rel.real != nil {
			column = rel.real[i]
		}
		return []treeColumn{{rel.table, column}}
	}
	if i < len(rel.from) {
		return rel.from[i]
	}
	return nil
}

func (rel *sqlRel) renamed(names []string) *sqlRel {
	out := &sqlRel{name: rel.name, table: rel.table, columns: slices.Clone(rel.columns), from: rel.from}
	if rel.table != "" {
		out.real = slices.Clone(rel.columns)
		if rel.real != nil {
			out.real = slices.Clone(rel.real)
		}
	}
	for i, name := range names {
		if i < len(out.columns) {
			out.columns[i] = name
			continue
		}
		out.columns = append(out.columns, name)
		if out.real != nil {
			out.real = append(out.real, name)
		}
	}
	return out
}

type sqlScope struct {
	outer *sqlScope
	ctes  map[string]*sqlRel
	rels  []*sqlRel
}

func (s *sqlScope) find(name string) *sqlRel {
	for ; s != nil; s = s.outer {
		for _, rel := range s.rels {
			if rel.name == name {
				return rel
			}
		}
	}
	return nil
}

func (s *sqlScope) cte(name string) *sqlRel {
	for ; s != nil; s = s.outer {
		if rel, ok := s.ctes[name]; ok {
			return rel
		}
	}
	return nil
}

type sqlReader struct {
	columns map[string][]string
	effect  sqlEffect
	capture func([]treeColumn)
	copies  *[]sqlCopy
}

func newSQLReader(columns map[string][]string) *sqlReader {
	return &sqlReader{columns: columns, effect: sqlEffect{
		columns: map[treeColumn]bool{},
		tables:  map[string]bool{},
		writes:  map[string]bool{},
		calls:   map[string]bool{},
	}}
}

func (r *sqlReader) emit(columns []treeColumn) {
	if r.capture != nil && len(columns) > 0 {
		r.capture(columns)
	}
}

func (r *sqlReader) use(rel *sqlRel, i int) {
	for _, c := range rel.origin(i) {
		r.effect.columns[c] = true
		r.effect.tables[c.table] = true
	}
	if rel.table != "" {
		r.effect.tables[rel.table] = true
	}
	r.emit(rel.origin(i))
}

func (r *sqlReader) useAll(rel *sqlRel) {
	for i := range rel.columns {
		r.use(rel, i)
	}
	if rel.table != "" {
		r.effect.tables[rel.table] = true
	}
}

func (r *sqlReader) origins(node *pgquery.Node, scope *sqlScope) []treeColumn {
	var got []treeColumn
	outer := r.capture
	r.capture = func(columns []treeColumn) { got = append(got, columns...) }
	r.expr(node, scope)
	r.capture = outer
	r.emit(got)
	return got
}

func (r *sqlReader) statement(node *pgquery.Node, scope *sqlScope) {
	switch {
	case node == nil:
	case node.GetSelectStmt() != nil, node.GetInsertStmt() != nil, node.GetUpdateStmt() != nil, node.GetDeleteStmt() != nil, node.GetMergeStmt() != nil:
		r.query(node, scope)
	case node.GetCreateTableAsStmt() != nil:
		r.query(node.GetCreateTableAsStmt().GetQuery(), scope)
	case node.GetViewStmt() != nil:
		r.query(node.GetViewStmt().GetQuery(), scope)
	case node.GetExplainStmt() != nil:
		r.statement(node.GetExplainStmt().GetQuery(), scope)
	case node.GetDeclareCursorStmt() != nil:
		r.statement(node.GetDeclareCursorStmt().GetQuery(), scope)
	case node.GetPrepareStmt() != nil:
		r.statement(node.GetPrepareStmt().GetQuery(), scope)
	case node.GetCopyStmt() != nil:
		c := node.GetCopyStmt()
		switch {
		case c.GetQuery() != nil:
			r.statement(c.GetQuery(), scope)
		case c.GetIsFrom():
			r.effect.writes[treeRangeVarName(c.GetRelation())] = true
		default:
			rel := r.relation(c.GetRelation(), scope, false)
			r.effect.tables[rel.table] = true
			names := treeStrings(c.GetAttlist())
			if len(names) == 0 {
				r.useAll(rel)
			}
			for _, name := range names {
				if i := rel.index(name); i >= 0 {
					r.use(rel, i)
				}
			}
		}
	case node.GetTruncateStmt() != nil:
		for _, relation := range node.GetTruncateStmt().GetRelations() {
			r.effect.writes[treeRangeVarName(relation.GetRangeVar())] = true
		}
	case node.GetCallStmt() != nil:
		r.walk(node.GetCallStmt().GetFunccall().ProtoReflect(), scope)
	case node.GetDoStmt() != nil:
		for _, statement := range plpgsqlStatements(treeDoBlock(node.GetDoStmt())) {
			r.statement(statement, scope)
		}
	}
}

func (r *sqlReader) query(node *pgquery.Node, scope *sqlScope) *sqlRel {
	return r.queryAs(node, scope, false)
}

func (r *sqlReader) queryAs(node *pgquery.Node, scope *sqlScope, derived bool) *sqlRel {
	switch {
	case node.GetSelectStmt() != nil:
		return r.selectStmt(node.GetSelectStmt(), scope, derived)
	case node.GetInsertStmt() != nil:
		return r.insertStmt(node.GetInsertStmt(), scope, derived)
	case node.GetUpdateStmt() != nil:
		return r.updateStmt(node.GetUpdateStmt(), scope, derived)
	case node.GetDeleteStmt() != nil:
		return r.deleteStmt(node.GetDeleteStmt(), scope, derived)
	case node.GetMergeStmt() != nil:
		return r.mergeStmt(node.GetMergeStmt(), scope, derived)
	}
	r.expr(node, scope)
	return &sqlRel{}
}

func (r *sqlReader) with(clause *pgquery.WithClause, outer *sqlScope) *sqlScope {
	if clause == nil {
		return outer
	}
	scope := &sqlScope{outer: outer, ctes: map[string]*sqlRel{}}
	for _, item := range clause.GetCtes() {
		cte := item.GetCommonTableExpr()
		if cte == nil {
			continue
		}
		names := treeStrings(cte.GetAliascolnames())
		if clause.GetRecursive() {
			scope.ctes[cte.GetCtename()] = &sqlRel{columns: names}
		}
		rel := r.queryAs(cte.GetCtequery(), scope, true)
		if len(names) > 0 {
			rel = rel.renamed(names)
		}
		scope.ctes[cte.GetCtename()] = rel
	}
	return scope
}

func (r *sqlReader) selectStmt(s *pgquery.SelectStmt, outer *sqlScope, derived bool) *sqlRel {
	if s == nil {
		return &sqlRel{}
	}
	scope := r.with(s.GetWithClause(), outer)
	if s.GetLarg() != nil || s.GetRarg() != nil {
		left, right := r.selectStmt(s.GetLarg(), scope, derived), r.selectStmt(s.GetRarg(), scope, derived)
		out := &sqlRel{columns: left.columns}
		for i := range left.columns {
			from := slices.Clone(left.origin(i))
			if i < len(right.columns) {
				from = append(from, right.origin(i)...)
			}
			out.from = append(out.from, from)
		}
		r.expr(s.GetLimitCount(), scope)
		r.expr(s.GetLimitOffset(), scope)
		return out
	}
	if rows := s.GetValuesLists(); len(rows) > 0 {
		out := &sqlRel{}
		for _, row := range rows {
			for i, item := range row.GetList().GetItems() {
				if i >= len(out.columns) {
					out.columns = append(out.columns, fmt.Sprintf("column%d", i+1))
					out.from = append(out.from, nil)
				}
				out.from[i] = append(out.from[i], r.origins(item, scope)...)
			}
		}
		return out
	}
	level := &sqlScope{outer: scope}
	for _, item := range s.GetFromClause() {
		r.from(item, level)
	}
	out := r.targets(s.GetTargetList(), level, derived)
	r.expr(s.GetWhereClause(), level)
	for _, list := range [][]*pgquery.Node{s.GetGroupClause(), s.GetWindowClause(), s.GetDistinctClause()} {
		for _, item := range list {
			r.expr(item, level)
		}
	}
	r.expr(s.GetHavingClause(), level)
	for _, item := range s.GetSortClause() {
		if ref := item.GetSortBy().GetNode().GetColumnRef(); ref != nil && len(ref.GetFields()) == 1 && out.index(ref.GetFields()[0].GetString_().GetSval()) >= 0 {
			continue
		}
		r.expr(item, level)
	}
	r.expr(s.GetLimitCount(), level)
	r.expr(s.GetLimitOffset(), level)
	return out
}

func (r *sqlReader) relation(relation *pgquery.RangeVar, scope *sqlScope, ctes bool) *sqlRel {
	name := relation.GetRelname()
	visible := name
	if alias := relation.GetAlias().GetAliasname(); alias != "" {
		visible = alias
	}
	var rel *sqlRel
	if cte := scope.cte(name); ctes && relation.GetSchemaname() == "" && cte != nil {
		rel = &sqlRel{name: visible, columns: cte.columns, from: cte.from}
	} else {
		table := treeRangeVarName(relation)
		rel = &sqlRel{name: visible, table: table, columns: r.columns[table]}
	}
	if names := treeStrings(relation.GetAlias().GetColnames()); len(names) > 0 {
		rel = rel.renamed(names)
	}
	return rel
}

func (r *sqlReader) from(node *pgquery.Node, level *sqlScope) {
	switch {
	case node.GetRangeVar() != nil:
		rel := r.relation(node.GetRangeVar(), level, true)
		if rel.table != "" {
			r.effect.tables[rel.table] = true
		}
		level.rels = append(level.rels, rel)
	case node.GetRangeSubselect() != nil:
		sub := node.GetRangeSubselect()
		scope := level.outer
		if sub.GetLateral() {
			scope = level
		}
		inner := r.queryAs(sub.GetSubquery(), scope, true)
		rel := &sqlRel{name: sub.GetAlias().GetAliasname(), columns: inner.columns, from: inner.from}
		if names := treeStrings(sub.GetAlias().GetColnames()); len(names) > 0 {
			rel = rel.renamed(names)
		}
		level.rels = append(level.rels, rel)
	case node.GetJoinExpr() != nil:
		join := node.GetJoinExpr()
		r.from(join.GetLarg(), level)
		r.from(join.GetRarg(), level)
		for _, name := range treeStrings(join.GetUsingClause()) {
			r.column(name, level)
		}
		r.expr(join.GetQuals(), level)
	case node.GetRangeFunction() != nil:
		function := node.GetRangeFunction()
		for _, item := range function.GetFunctions() {
			r.expr(item, level)
		}
		rel := &sqlRel{name: function.GetAlias().GetAliasname(), columns: treeStrings(function.GetAlias().GetColnames())}
		level.rels = append(level.rels, rel)
	case node.GetRangeTableSample() != nil:
		r.from(node.GetRangeTableSample().GetRelation(), level)
	default:
		r.expr(node, level)
	}
}

func (r *sqlReader) targets(list []*pgquery.Node, level *sqlScope, derived bool) *sqlRel {
	out := &sqlRel{}
	for _, item := range list {
		target := item.GetResTarget()
		if target == nil {
			r.expr(item, level)
			continue
		}
		value := target.GetVal()
		if ref := value.GetColumnRef(); ref != nil && len(ref.GetFields()) > 0 && ref.GetFields()[len(ref.GetFields())-1].GetAStar() != nil {
			for _, rel := range r.starred(ref, level) {
				if !derived {
					r.useAll(rel)
				}
				for i, column := range rel.columns {
					out.columns = append(out.columns, column)
					out.from = append(out.from, rel.origin(i))
				}
			}
			continue
		}
		from := r.origins(value, level)
		name := target.GetName()
		if name == "" {
			name = treeOutputName(value)
		}
		out.columns = append(out.columns, name)
		out.from = append(out.from, from)
	}
	return out
}

func treeOutputName(node *pgquery.Node) string {
	switch {
	case node.GetColumnRef() != nil:
		names := treeStrings(node.GetColumnRef().GetFields())
		if len(names) > 0 {
			return names[len(names)-1]
		}
	case node.GetFuncCall() != nil:
		names := treeStrings(node.GetFuncCall().GetFuncname())
		if len(names) > 0 {
			return names[len(names)-1]
		}
	case node.GetTypeCast() != nil:
		return treeOutputName(node.GetTypeCast().GetArg())
	}
	return "?column?"
}

func (r *sqlReader) starred(ref *pgquery.ColumnRef, scope *sqlScope) []*sqlRel {
	names := treeStrings(ref.GetFields())
	if len(names) > 0 {
		if rel := scope.find(names[len(names)-1]); rel != nil {
			return []*sqlRel{rel}
		}
		return nil
	}
	for ; scope != nil; scope = scope.outer {
		if len(scope.rels) > 0 {
			return scope.rels
		}
	}
	return nil
}

func (r *sqlReader) columnRef(ref *pgquery.ColumnRef, scope *sqlScope) {
	fields := ref.GetFields()
	if len(fields) == 0 {
		return
	}
	if fields[len(fields)-1].GetAStar() != nil {
		for _, rel := range r.starred(ref, scope) {
			r.useAll(rel)
		}
		return
	}
	names := treeStrings(fields)
	if len(names) != len(fields) {
		return
	}
	if len(names) == 1 {
		r.column(names[0], scope)
		return
	}
	if rel := scope.find(names[len(names)-2]); rel != nil {
		if i := rel.index(names[len(names)-1]); i >= 0 {
			r.use(rel, i)
		}
	}
}

func (r *sqlReader) column(name string, scope *sqlScope) {
	for s := scope; s != nil; s = s.outer {
		found := false
		for _, rel := range s.rels {
			if i := rel.index(name); i >= 0 {
				r.use(rel, i)
				found = true
			}
		}
		if found {
			return
		}
	}
	if rel := scope.find(name); rel != nil {
		r.useAll(rel)
	}
}

func (r *sqlReader) target(relation *pgquery.RangeVar, scope *sqlScope) *sqlRel {
	rel := r.relation(relation, scope, false)
	r.effect.writes[rel.table] = true
	return rel
}

func (r *sqlReader) assign(target *sqlRel, item *pgquery.Node, scope *sqlScope) {
	set := item.GetResTarget()
	if set == nil {
		r.expr(item, scope)
		return
	}
	from := r.origins(set.GetVal(), scope)
	if r.copies != nil && set.GetName() != "" {
		*r.copies = append(*r.copies, sqlCopy{treeColumn{target.table, set.GetName()}, from})
	}
}

func (r *sqlReader) copyInto(target *sqlRel, names []string, source *sqlRel) {
	if r.copies == nil {
		return
	}
	if len(names) == 0 {
		names = target.columns
	}
	for i, name := range names {
		if i < len(source.columns) {
			*r.copies = append(*r.copies, sqlCopy{treeColumn{target.table, name}, source.origin(i)})
		}
	}
}

func treeTargetNames(list []*pgquery.Node) []string {
	var names []string
	for _, item := range list {
		if target := item.GetResTarget(); target != nil {
			names = append(names, target.GetName())
		}
	}
	return names
}

func (r *sqlReader) insertStmt(s *pgquery.InsertStmt, outer *sqlScope, derived bool) *sqlRel {
	scope := r.with(s.GetWithClause(), outer)
	target := r.target(s.GetRelation(), scope)
	if source := s.GetSelectStmt(); source != nil {
		r.copyInto(target, treeTargetNames(s.GetCols()), r.query(source, scope))
	}
	if conflict := s.GetOnConflictClause(); conflict != nil {
		onConflict := &sqlScope{outer: scope, rels: []*sqlRel{target, {name: "excluded"}}}
		for _, item := range conflict.GetInfer().GetIndexElems() {
			element := item.GetIndexElem()
			if i := target.index(element.GetName()); i >= 0 && element.GetName() != "" {
				r.use(target, i)
			}
			r.expr(element.GetExpr(), onConflict)
		}
		r.expr(conflict.GetInfer().GetWhereClause(), onConflict)
		for _, item := range conflict.GetTargetList() {
			r.assign(target, item, onConflict)
		}
		r.expr(conflict.GetWhereClause(), onConflict)
	}
	return r.targets(s.GetReturningList(), &sqlScope{outer: scope, rels: []*sqlRel{target}}, derived)
}

func (r *sqlReader) updateStmt(s *pgquery.UpdateStmt, outer *sqlScope, derived bool) *sqlRel {
	scope := r.with(s.GetWithClause(), outer)
	target := r.target(s.GetRelation(), scope)
	level := &sqlScope{outer: scope, rels: []*sqlRel{target}}
	for _, item := range s.GetFromClause() {
		r.from(item, level)
	}
	for _, item := range s.GetTargetList() {
		r.assign(target, item, level)
	}
	r.expr(s.GetWhereClause(), level)
	return r.targets(s.GetReturningList(), level, derived)
}

func (r *sqlReader) deleteStmt(s *pgquery.DeleteStmt, outer *sqlScope, derived bool) *sqlRel {
	scope := r.with(s.GetWithClause(), outer)
	target := r.target(s.GetRelation(), scope)
	level := &sqlScope{outer: scope, rels: []*sqlRel{target}}
	for _, item := range s.GetUsingClause() {
		r.from(item, level)
	}
	r.expr(s.GetWhereClause(), level)
	return r.targets(s.GetReturningList(), level, derived)
}

func (r *sqlReader) mergeStmt(s *pgquery.MergeStmt, outer *sqlScope, derived bool) *sqlRel {
	scope := r.with(s.GetWithClause(), outer)
	target := r.target(s.GetRelation(), scope)
	level := &sqlScope{outer: scope, rels: []*sqlRel{target}}
	r.from(s.GetSourceRelation(), level)
	r.expr(s.GetJoinCondition(), level)
	for _, item := range s.GetMergeWhenClauses() {
		when := item.GetMergeWhenClause()
		r.expr(when.GetCondition(), level)
		if when.GetCommandType() != pgquery.CmdType_CMD_INSERT {
			for _, set := range when.GetTargetList() {
				r.assign(target, set, level)
			}
			continue
		}
		values := &sqlRel{}
		for i, value := range when.GetValues() {
			values.columns = append(values.columns, fmt.Sprintf("column%d", i+1))
			values.from = append(values.from, r.origins(value, level))
		}
		r.copyInto(target, treeTargetNames(when.GetTargetList()), values)
	}
	return r.targets(s.GetReturningList(), level, derived)
}

func (r *sqlReader) expr(node *pgquery.Node, scope *sqlScope) {
	switch {
	case node == nil || node.GetNode() == nil:
	case node.GetColumnRef() != nil:
		r.columnRef(node.GetColumnRef(), scope)
	case node.GetSelectStmt() != nil, node.GetInsertStmt() != nil, node.GetUpdateStmt() != nil, node.GetDeleteStmt() != nil, node.GetMergeStmt() != nil:
		r.query(node, scope)
	default:
		r.fields(node.ProtoReflect(), scope)
	}
}

func (r *sqlReader) walk(message protoreflect.Message, scope *sqlScope) {
	switch item := message.Interface().(type) {
	case *pgquery.Node:
		r.expr(item, scope)
		return
	case *pgquery.ColumnRef:
		r.columnRef(item, scope)
		return
	case *pgquery.SelectStmt:
		r.selectStmt(item, scope, false)
		return
	case *pgquery.RangeVar:
		r.effect.tables[treeRangeVarName(item)] = true
		return
	case *pgquery.FuncCall:
		if names := treeStrings(item.GetFuncname()); len(names) > 0 {
			r.effect.calls[names[len(names)-1]] = true
		}
	}
	r.fields(message, scope)
}

func (r *sqlReader) fields(message protoreflect.Message, scope *sqlScope) {
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				r.walk(list.Get(i).Message(), scope)
			}
			return true
		}
		r.walk(value.Message(), scope)
		return true
	})
}

func treeStorageSourceRuleControl(t *testing.T) {
	for dir, outside := range map[string]bool{
		"cmd/legion":                                  false,
		"cmd/legion-store-check":                      false,
		"internal/record":                             false,
		"internal/store":                              false,
		"internal/agentsession/sessionlog":            false,
		"internal/testpg/pgplan":                      true,
		"internal/record/recordtest":                  true,
		"internal/fixturegit":                         true,
		"internal/apifixture":                         true,
		"internal/runtime/fake":                       true,
		"internal/modelfake":                          true,
		"internal/repocache/fakegcs":                  true,
		"internal/agentsession/e2e/mockmodel":         true,
		"internal/daemon/testdata/launch-adapter":     true,
		"internal/store/migrations":                   true,
		"internal/agentsession/sessionlog/migrations": true,
		"cmd/migration-rollback-check":                true,
		"internal/plantedwayback/way_back":            true,
	} {
		if got := treeStorageOutsideProduct(dir); got != outside {
			t.Errorf("treeStorageOutsideProduct(%q) = %v, want %v", dir, got, outside)
		}
	}
	for file, product := range map[string]bool{
		"cmd/legion-store-check/owed_starts.sql":                      true,
		"internal/planted/reads.sql":                                  true,
		"internal/planted/reads.up.sql":                               false,
		"internal/planted/reads.down.sql":                             false,
		"internal/planted/holds_way_back.sql":                         false,
		"internal/planted/rollback.sql":                               false,
		"internal/planted/testdata/reads.sql":                         false,
		"internal/agentsession/sessionlog/migrations/0001_log.up.sql": false,
		"internal/planted/reads.go":                                   false,
	} {
		if got := treeStorageProductSQLFile(file); got != product {
			t.Errorf("treeStorageProductSQLFile(%q) = %v, want %v", file, got, product)
		}
	}
}

const treeStoragePlantedObjects = `
create table linger_copy (issue text primary key, root text, generation bigint);
alter table issues add column parent_copy text;
create view linger_copy_view as select root from linger_copy;
create view linger_copy_pair as select issue, root from linger_copy;
create materialized view linger_copy_kept as select issue, root from linger_copy;
create table planted_trigger_target (x text);
create function planted_touch() returns trigger language plpgsql as $$
begin
  perform 1 from linger_copy where generation = 0;
  return new;
end $$;
create trigger planted_touch after insert on planted_trigger_target for each row execute function planted_touch();
create function planted_count(k text) returns bigint language sql stable as $$ select count(*) from linger_copy where issue = k $$;
`

func treeStoragePlantedMigrations(all []migrations.Migration) []migrations.Migration {
	next := all[len(all)-1].Version + 1
	return []migrations.Migration{
		{Version: next, Name: "planted_links", SQL: `create table planted_links (parent text, note text);`},
		{Version: next + 1, Name: "planted_rename", SQL: `alter table planted_links rename column parent to origin;
			alter table planted_links rename to planted_edges;`},
		{Version: next + 2, Name: "planted_copies", SQL: `create table planted_copies (origin_copy text, other text);
			insert into planted_copies (origin_copy, other) select origin, note from planted_edges;`},
		{Version: next + 3, Name: "planted_snapshot", SQL: `create table planted_snapshot as select e.origin as kept, e.note from planted_edges e;`},
		{Version: next + 4, Name: "planted_update", SQL: `alter table planted_copies add column from_update text;
			update planted_copies set from_update = upper(e.origin) from planted_edges e where e.note = planted_copies.other;`},
	}
}

var treeStoragePlantedItems = []string{
	"issues.parent_copy",
	"linger_copy", "linger_copy.issue", "linger_copy.root", "linger_copy.generation",
	"linger_copy_view", "linger_copy_pair", "linger_copy_kept", "linger_copy_kept.issue", "linger_copy_kept.root",
	"planted_edges.origin", "planted_copies.origin_copy", "planted_snapshot.kept", "planted_copies.from_update",
}

func treeStoragePlantedGo(constants ...string) string {
	var text strings.Builder
	text.WriteString("package planted\n\nimport (\n\t_ \"embed\"\n\t\"fmt\"\n)\n\n//go:embed reads.sql\nvar reads string\n\nfunc fail(err error) error {\n\treturn fmt.Errorf(\"select parent_copy from issues: %w\", err)\n}\n\n// select parent_copy from issues\nconst (\n\tnone = \"\"\n")
	for i, constant := range constants {
		fmt.Fprintf(&text, "\tq%d = %s\n", i, strconv.Quote(constant))
	}
	text.WriteString(")\n")
	return text.String()
}

func treeStoragePlantedTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if _, ok := files["internal/planted/planted.go"]; !ok {
		files["internal/planted/planted.go"] = treeStoragePlantedGo()
	}
	if _, ok := files["internal/planted/reads.sql"]; !ok {
		files["internal/planted/reads.sql"] = "select 1"
	}
	if _, ok := files["go.mod"]; !ok {
		files["go.mod"] = "module planted.example\n\ngo 1.24\n"
	}
	for name, text := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func treeStoragePipelineControl(t *testing.T, all []migrations.Migration) {
	ctx := context.Background()
	store := migratedStore(t)
	planted := treeStoragePlantedMigrations(all)
	for _, migration := range planted {
		if _, err := store.Pool().Exec(ctx, migration.SQL); err != nil {
			t.Fatalf("apply the planted migration %s: %v", migration.Name, err)
		}
	}
	if _, err := store.Pool().Exec(ctx, treeStoragePlantedObjects); err != nil {
		t.Fatalf("plant the storage: %v", err)
	}
	lineage := treeStorageLineageOf(append(slices.Clone(all), planted...))
	for _, problem := range lineage.problems {
		t.Errorf("UNKNOWN: %s", problem)
	}

	type outcome struct {
		listed  map[string]treeStorageItem
		unread  []string
		readers map[string]string
	}
	run := func(t *testing.T, files map[string]string) outcome {
		t.Helper()
		catalog := treeStorageCatalogOf(t, store)
		sources, problems := treeStorageProductSources(treeStoragePlantedTree(t, files))
		reads, readProblems := catalog.readsOf(sources)
		for _, problem := range append(problems, readProblems...) {
			t.Errorf("UNKNOWN: %s", problem)
		}
		o := outcome{listed: map[string]treeStorageItem{}, readers: map[string]string{}}
		for _, item := range treeStorageInventory(catalog, lineage) {
			o.listed[item.String()] = item
			o.readers[item.String()] = reads.readerOf(item.treeColumn)
			if o.readers[item.String()] == "" && slices.Contains(treeStoragePlantedItems, item.String()) {
				o.unread = append(o.unread, item.String())
			}
		}
		slices.Sort(o.unread)
		return o
	}

	writes := []string{
		"insert into linger_copy (issue, root, generation) values ($1, $2, $3) on conflict do nothing",
		"delete from linger_copy",
		"update issues set parent_copy = $1 where key = $2",
		"insert into planted_edges (origin, note) values ($1, $2) returning 1",
		"update planted_copies set origin_copy = $1, from_update = $2",
		"insert into planted_snapshot (kept) values ($1)",
	}
	everyPlanted := []string{
		"issues.parent_copy", "linger_copy", "linger_copy.generation", "linger_copy.issue", "linger_copy.root",
		"linger_copy_kept", "linger_copy_kept.issue", "linger_copy_kept.root", "linger_copy_pair", "linger_copy_view",
		"planted_copies.from_update", "planted_copies.origin_copy", "planted_edges.origin", "planted_snapshot.kept",
	}

	t.Run("listed by name, by rename and by copy", func(t *testing.T) {
		o := run(t, map[string]string{})
		var got []string
		for name := range o.listed {
			if slices.Contains(treeStoragePlantedItems, name) {
				got = append(got, name)
			}
		}
		if slices.Sort(got); !slices.Equal(got, everyPlanted) {
			t.Fatalf("the inventory lists %q of the planted storage, want %q", got, everyPlanted)
		}
		for name, why := range map[string]string{
			"planted_edges.origin":       "a rename of planted_links.parent",
			"planted_copies.origin_copy": "a copy of planted_edges.origin",
			"planted_snapshot.kept":      "a copy of planted_edges.origin",
			"planted_copies.from_update": "a copy of planted_edges.origin",
		} {
			if item := o.listed[name]; item.category != "parent" || !strings.Contains(item.why, why) {
				t.Errorf("the inventory lists %s as (%s) by %q, want (parent) by %q", name, item.category, item.why, why)
			}
		}
		for _, name := range []string{"planted_edges", "planted_edges.note", "planted_copies", "planted_copies.other", "planted_snapshot", "planted_snapshot.note", "planted_trigger_target.x"} {
			if item, ok := o.listed[name]; ok {
				t.Errorf("the inventory lists %s (%s) by %q, which holds no tree state", name, item.category, item.why)
			}
		}
	})

	t.Run("writes alone leave it named", func(t *testing.T) {
		o := run(t, map[string]string{"internal/planted/planted.go": treeStoragePlantedGo(writes...)})
		if !slices.Equal(o.unread, everyPlanted) {
			t.Fatalf("with writes alone the check names %q, want %q", o.unread, everyPlanted)
		}
	})

	t.Run("a reader clears it", func(t *testing.T) {
		o := run(t, map[string]string{
			"internal/planted/planted.go": treeStoragePlantedGo(append(slices.Clone(writes),
				"select root from linger_copy where issue = $1",
				"select i.key from issues i where i.parent_copy is not null",
				"select origin from planted_edges",
				"select issue, root from linger_copy_kept")...),
			"internal/planted/reads.sql": "select origin_copy, from_update from planted_copies;\nselect kept from planted_snapshot;",
		})
		want := []string{"linger_copy.generation", "linger_copy_pair", "linger_copy_view"}
		if !slices.Equal(o.unread, want) {
			t.Fatalf("with a reader of each but linger_copy.generation and the plain views the check names %q, want %q", o.unread, want)
		}
	})

	t.Run("a plain view is listed without its columns, a materialized view with them", func(t *testing.T) {
		read := run(t, map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select issue from linger_copy_pair")})
		if read.readers["linger_copy_pair"] == "" || slices.Contains(read.unread, "linger_copy_pair") {
			t.Errorf("a product statement reads the plain view linger_copy_pair, but the check names it among %q", read.unread)
		}
		unread := run(t, map[string]string{})
		if !slices.Contains(unread.unread, "linger_copy_pair") {
			t.Errorf("no product statement reads the plain view linger_copy_pair, but the check names only %q", unread.unread)
		}
		for _, o := range []outcome{read, unread} {
			for _, name := range []string{"linger_copy_pair.issue", "linger_copy_pair.root", "linger_copy_view.root"} {
				if item, ok := o.listed[name]; ok {
					t.Errorf("the inventory lists %s (%s) by %q, a column of a plain view, which holds no data", name, item.category, item.why)
				}
			}
			for _, name := range []string{"linger_copy_kept.issue", "linger_copy_kept.root"} {
				if _, ok := o.listed[name]; !ok {
					t.Errorf("the inventory does not list %s, a column of a materialized view, which holds data", name)
				}
			}
		}
	})

	t.Run("read boundaries", func(t *testing.T) {
		for _, c := range []struct {
			name         string
			files        map[string]string
			read, unread []string
		}{
			{
				name:   "comments",
				files:  map[string]string{"internal/planted/reads.sql": "-- select generation from linger_copy\nselect root /* generation, issue */ from linger_copy; /* select issue from linger_copy */"},
				read:   []string{"linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.generation", "linger_copy.issue"},
			},
			{
				name:   "string literals and error strings",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select root from linger_copy where root = 'generation' or root = E'issue'")},
				read:   []string{"linger_copy.root"},
				unread: []string{"linger_copy.generation", "linger_copy.issue", "issues.parent_copy"},
			},
			{
				name:   "dollar quotes",
				files:  map[string]string{"internal/planted/reads.sql": "select $q$generation$q$, $$issue$$, root from linger_copy"},
				read:   []string{"linger_copy.root"},
				unread: []string{"linger_copy.generation", "linger_copy.issue"},
			},
			{
				name:   "a quoted insert target",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo(`insert into "linger_copy" ("issue", "root") values ($1, $2)`)},
				unread: []string{"linger_copy", "linger_copy.issue", "linger_copy.root"},
			},
			{
				name:   "insert returning 1",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("insert into linger_copy (issue) values ($1) returning 1")},
				unread: []string{"linger_copy", "linger_copy.issue"},
			},
			{
				name:   "insert returning a column",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("insert into linger_copy (issue) values ($1) returning root")},
				read:   []string{"linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.issue"},
			},
			{
				name:   "another statement in the same text",
				files:  map[string]string{"internal/planted/reads.sql": "insert into linger_copy (issue, root) values ($1, $2);\nselect tree from handovers where issue = $1;"},
				read:   []string{"handovers", "handovers.tree", "handovers.issue"},
				unread: []string{"linger_copy", "linger_copy.issue", "linger_copy.root"},
			},
			{
				name:   "a column of another joined table",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select h.issue from handovers h join linger_copy l on l.root = h.tree")},
				read:   []string{"linger_copy", "linger_copy.root", "handovers.issue", "handovers.tree"},
				unread: []string{"linger_copy.issue", "linger_copy.generation", "handovers.cancelled"},
			},
			{
				name:   "an unqualified column of one of two tables",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select generation, cancelled from handovers join linger_copy on root = tree")},
				read:   []string{"linger_copy.generation", "linger_copy.root", "handovers.cancelled", "handovers.tree"},
				unread: []string{"linger_copy.issue", "handovers.issue"},
			},
			{
				name:  "a comparison after a comma",
				files: map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select key, parent_copy = 'x' from issues")},
				read:  []string{"issues.parent_copy"},
			},
			{
				name:   "update t set c = c",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("update linger_copy set root = root")},
				read:   []string{"linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.issue", "linger_copy.generation"},
			},
			{
				name:   "a where clause of a write",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("delete from linger_copy where generation < $1")},
				read:   []string{"linger_copy", "linger_copy.generation"},
				unread: []string{"linger_copy.issue", "linger_copy.root"},
			},
			{
				name:   "excluded.c and a named conflict target",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("insert into linger_copy (issue, root) values ($1, $2) on conflict (issue) do update set root = excluded.root")},
				read:   []string{"linger_copy", "linger_copy.issue"},
				unread: []string{"linger_copy.root", "linger_copy.generation"},
			},
			{
				name:   "a conflict with no target",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("insert into linger_copy (issue) values ($1) on conflict do nothing")},
				unread: []string{"linger_copy", "linger_copy.issue"},
			},
			{
				name: "split literals folded as constants",
				files: map[string]string{
					"internal/planted/planted.go": treeStoragePlantedGo(),
					"internal/planted/names.go":   "package planted\n\nconst lingerTable = \"linger_\" + \"copy\"\n",
					"internal/planted/query.go":   "package planted\n\nconst lingerRead = \"select generation from \" + lingerTable + \" where issue = $1\"\n",
				},
				read:   []string{"linger_copy", "linger_copy.generation", "linger_copy.issue"},
				unread: []string{"linger_copy.root"},
			},
			{
				name: "a package variable joined from helpers of another package",
				files: map[string]string{
					"internal/plantedsql/sql.go": "package plantedsql\n\nconst table = \"linger_copy\"\n\ntype Fragment string\n\nfunc Columns(alias string) Fragment {\n\tlist := alias + \".generation\"\n\tlist += \", \" + alias + \".root\"\n\treturn Fragment(list)\n}\n\nfunc From(alias string) string {\n\treturn table + \" \" + alias\n}\n",
					"internal/planted/query.go":  "package planted\n\nimport \"planted.example/internal/plantedsql\"\n\ntype builtSQL string\n\nvar columns = string(plantedsql.Columns(\"l\"))\n\nvar read builtSQL = \"select \" + builtSQL(columns) + \" from \" + builtSQL(plantedsql.From(\"l\"))\n",
				},
				read:   []string{"linger_copy", "linger_copy.generation", "linger_copy.root"},
				unread: []string{"linger_copy.issue"},
			},
			{
				name: "a fragment a helper builds in a loop, in a tree whose go.mod names no module",
				files: map[string]string{
					"go.mod":                     "go 1.24\n",
					"internal/plantedsql/sql.go": "package plantedsql\n\nvar names = []string{\"a\", \"b\"}\n\nfunc Arms() string {\n\tarms := \"\"\n\tfor i, name := range names {\n\t\tif i > 0 {\n\t\t\tarms += \" \"\n\t\t}\n\t\tarms += \"when '\" + name + \"' then 1\"\n\t}\n\treturn arms\n}\n",
					"internal/planted/query.go":  "package planted\n\nimport \"planted.example/internal/plantedsql\"\n\nvar read = \"select case root \" + plantedsql.Arms() + \" else 0 end from linger_copy\"\n",
				},
				read:   []string{"linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.issue", "linger_copy.generation"},
			},
			{
				name:   "an unknown part of a statement",
				files:  map[string]string{"internal/planted/query.go": "package planted\n\nfunc read(filter string) string {\n\treturn \"select root from linger_copy where \" + filter\n}\n"},
				read:   []string{"linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.issue", "linger_copy.generation"},
			},
			{
				name:   "fmt.Sprintf",
				files:  map[string]string{"internal/planted/query.go": "package planted\n\nimport \"fmt\"\n\nvar read = fmt.Sprintf(\"select %s from %s\", \"generation\", \"linger_\"+\"copy\")\n"},
				read:   []string{"linger_copy", "linger_copy.generation"},
				unread: []string{"linger_copy.issue", "linger_copy.root"},
			},
			{
				name:   "a CTE named like the table",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("with linger_copy as (select key as root from issues) select root from linger_copy")},
				unread: []string{"linger_copy", "linger_copy.root"},
			},
			{
				name:   "a star in a CTE the outer query narrows",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("with c as materialized (select * from linger_copy where issue = $1) select c.root from c")},
				read:   []string{"linger_copy", "linger_copy.root", "linger_copy.issue"},
				unread: []string{"linger_copy.generation"},
			},
			{
				name:  "a star over a star",
				files: map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select * from (select * from linger_copy) s")},
				read:  []string{"linger_copy", "linger_copy.root", "linger_copy.issue", "linger_copy.generation"},
			},
			{
				name:   "a whole row of a CTE",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("with c as (select * from linger_copy) select to_jsonb(c) from c")},
				read:   []string{"linger_copy", "linger_copy.root", "linger_copy.issue", "linger_copy.generation"},
				unread: []string{"linger_copy_view"},
			},
			{
				name:   "a view read by a product statement",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select root from linger_copy_view")},
				read:   []string{"linger_copy_view", "linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.issue", "linger_copy.generation"},
			},
			{
				name:   "a view no product statement reads",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select 1")},
				unread: []string{"linger_copy_view", "linger_copy", "linger_copy.root"},
			},
			{
				name:   "a trigger function on a written table",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("insert into planted_trigger_target (x) values ($1)")},
				read:   []string{"linger_copy", "linger_copy.generation"},
				unread: []string{"linger_copy.issue", "linger_copy.root"},
			},
			{
				name:   "a function a product statement calls",
				files:  map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select planted_count($1)")},
				read:   []string{"linger_copy", "linger_copy.issue"},
				unread: []string{"linger_copy.root", "linger_copy.generation"},
			},
			{
				name:   "the embedded SQL of a product file",
				files:  map[string]string{"internal/planted/reads.sql": "select root from linger_copy"},
				read:   []string{"linger_copy", "linger_copy.root"},
				unread: []string{"linger_copy.issue"},
			},
		} {
			t.Run(c.name, func(t *testing.T) {
				o := run(t, c.files)
				for _, name := range append(slices.Clone(c.read), c.unread...) {
					if _, ok := o.listed[name]; !ok {
						t.Errorf("the case names %s, which the inventory does not list", name)
					}
				}
				for _, name := range c.read {
					if o.readers[name] == "" {
						t.Errorf("no statement reads %s, want a read", name)
					}
				}
				for _, name := range c.unread {
					if o.readers[name] != "" {
						t.Errorf("%s reads %s, want no read", o.readers[name], name)
					}
				}
			})
		}
	})

	t.Run("sources outside the product read nothing", func(t *testing.T) {
		reader := "select parent_copy from issues"
		for name, files := range map[string]map[string]string{
			"a _test.go file":               {"internal/planted/planted_test.go": "package planted\n\nconst q = \"" + reader + "\"\n"},
			"a test-support package":        {"internal/plantedtest/reads.go": "package plantedtest\n\nconst q = \"" + reader + "\"\n"},
			"a test-prefixed package":       {"internal/testplanted/reads.go": "package testplanted\n\nconst q = \"" + reader + "\"\n"},
			"a fake package":                {"internal/fakeplanted/reads.go": "package fakeplanted\n\nconst q = \"" + reader + "\"\n"},
			"a fixture package":             {"internal/plantedfixture/reads.go": "package plantedfixture\n\nconst q = \"" + reader + "\"\n"},
			"a mock package":                {"internal/mockplanted/reads.go": "package mockplanted\n\nconst q = \"" + reader + "\"\n"},
			"an e2e package":                {"internal/planted/e2e/reads.go": "package e2e\n\nconst q = \"" + reader + "\"\n"},
			"a testdata package":            {"internal/planted/testdata/reads.go": "package testdata\n\nconst q = \"" + reader + "\"\n"},
			"a rollback tool":               {"cmd/planted-rollback-check/reads.go": "package main\n\nconst q = \"" + reader + "\"\n"},
			"a nested module":               {"nested/go.mod": "module nested\n", "nested/reads.go": "package nested\n\nconst q = \"" + reader + "\"\n"},
			"a loose .sql file":             {"internal/planted/loose.sql": reader},
			"embedded testdata SQL":         {"internal/planted/testdata/reads.sql": reader, "internal/planted/embeds.go": "package planted\n\nimport \"embed\"\n\n//go:embed testdata/reads.sql\nvar fixture embed.FS\n"},
			"embedded way-back SQL":         {"internal/planted/undo_way_back.sql": reader, "internal/planted/embeds.go": "package planted\n\nimport _ \"embed\"\n\n//go:embed undo_way_back.sql\nvar undo string\n"},
			"embedded up migrations":        {"internal/plantedlog/schema/0001_log.up.sql": reader, "internal/plantedlog/pg.go": "package plantedlog\n\nimport \"embed\"\n\n//go:embed schema/*.up.sql\nvar schema embed.FS\n"},
			"a migrations package":          {"internal/planted/migrations/0001_planted.up.sql": reader, "internal/planted/migrations/embed.go": "package migrations\n\nimport \"embed\"\n\n//go:embed *.up.sql\nvar files embed.FS\n"},
			"a comment and an error string": {},
		} {
			t.Run(name, func(t *testing.T) {
				o := run(t, files)
				if o.readers["issues.parent_copy"] != "" {
					t.Errorf("%s reads issues.parent_copy, want no read", o.readers["issues.parent_copy"])
				}
			})
		}
	})

	t.Run("dropping the storage clears it", func(t *testing.T) {
		if _, err := store.Pool().Exec(ctx, `drop table linger_copy cascade; drop table planted_edges; alter table issues drop column parent_copy`); err != nil {
			t.Fatal(err)
		}
		o := run(t, map[string]string{"internal/planted/planted.go": treeStoragePlantedGo("select 1")})
		want := []string{"planted_copies.from_update", "planted_copies.origin_copy", "planted_snapshot.kept"}
		if !slices.Equal(o.unread, want) {
			t.Fatalf("after the drop of linger_copy, its view, planted_edges and issues.parent_copy the check names %q, want %q", o.unread, want)
		}
	})
}
