package main

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The tree comparison compares what one test left on B's tree with what the same test left on
// H's: every table of its database (storetest.ReadDatabaseDump) and every exchange its GitHub
// stand-ins recorded (githubtest's recorder), through compareR4BToH, the one comparator of the
// proof. compareIdentifierTreeDumps is the adapter both the owner tree tests and the merge-bot
// runtime runs call.
//
// The adapter turns each side into an r4Observation: one table per database table, keyed by its
// primary key (a keyless row by its content's digest), the exchanges as the table github_requests,
// the schema of every column as the table identifier_tree_schema, and the caller's ExtraTables as
// given. It pairs the rows of each other table by their contents, with only the values it binds
// set aside and B's ids that the binder pairs read as H's, and binds each pair's generated values
// one to one to the source that minted them:
//
//   - a column whose schema default or identity mints it (nextval, identity, gen_random_uuid,
//     pg_current_xact_id, now(), clock_timestamp()), named by that default;
//   - a column the caller names in Generated, with the code that mints it;
//   - a column whose foreign key, or the caller's References, names such a column: compared through
//     the referenced column's pairs.
//
// A generated id binds one to one across the whole comparison, and a generated time lies in its
// own side's run window (the dump's WindowStart to WindowEnd), at the offset Generated names where
// the code adds one; two equal values compare exactly, so a fake clock's fixed values stay exact. A
// string that differs only by ids the binder pairs binds to those pairs (embedded-id-bijection), in
// the dump's tables and in ExtraTables alike. Every other value, schema entry and request byte
// compares exactly. LoneCRColumns names the columns whose H value may be B's with each lone CR a
// line feed: a pair whose B value holds a lone CR and whose H value differs takes
// r4TransformLoneCRToLF there, and no other location does.
type identifierTreeSide struct {
	// Role names the side in the comparison's differences, "B" or "H" where empty.
	Role string
	Dump storetest.DatabaseDump
	// Requests is every exchange of the side's stand-ins; nil holds no github_requests table.
	Requests []githubtest.Exchange
	// ExtraTables are tables the caller builds, compared by the keys it gives them.
	ExtraTables map[string][]r4TableRow
}

// identifierTreeBinding is an id pair the caller binds before the comparison: Left on B, Right on
// H, and the source that minted both.
type identifierTreeBinding struct{ Left, Right, Source string }

type identifierTreeGeneratedKind int

const (
	// identifierTreeGeneratedID binds one to one, as a whole value.
	identifierTreeGeneratedID identifierTreeGeneratedKind = iota + 1
	// identifierTreeGeneratedTime lies in its side's run window, at one of the binding's offsets.
	identifierTreeGeneratedTime
	// identifierTreeGeneratedTemplateTime lies at or before its side's run window: the template the
	// test's database was cloned from wrote it.
	identifierTreeGeneratedTemplateTime
)

// identifierTreeGenerated is a column, "table.column", whose values each run mints, and the code
// that mints them. A time the code mints at an offset from its clock names the offsets: both sides'
// values then lie in their windows at one same offset. A time the code writes as a member of each
// object of a JSON array column is named "table.column[].member": it binds at that member of each
// element as a column's time does, and the rows pair with it set aside.
type identifierTreeGenerated struct {
	Column  string
	Kind    identifierTreeGeneratedKind
	Source  string
	Offsets []time.Duration
}

// identifierTreeCompareConfig is what a caller adds to the dumps' own schema. TableIDPaths,
// TableTimestamps, Permitted and TablePermissions are r4ComparisonConfig's, merged over the
// adapter's own entries. References names, "table.column" to "table.column", a column that copies
// the ids another mints, where no foreign key says so. RequestTimes names the top-level members of
// a request's or answer's JSON body that hold a time its stand-in minted: each is lifted out of the
// body's text, which then compares exactly, and binds as Generated does. RecordedTables and
// RecordedColumns ("table" to columns) are taken out of the comparison and named in its bindings
// with each side's count. TokenColumns ("table.column") bind each distinct value one to one, as one
// token per run. TakeOut, called for each dump table, returns the keys of rows of each side that a
// difference it explains made, which leave the comparison named with its words, or the error of a
// difference it would explain that breaks its bounds, which is a difference. PairPermissions,
// called for each pair of rows of a dump table, returns permissions at locations of that pair
// (r4TableLocation with leftKey).
type identifierTreeCompareConfig struct {
	Binder           *identifierIDBinder
	Bindings         []identifierTreeBinding
	Generated        []identifierTreeGenerated
	References       map[string]string
	RequestTimes     []identifierTreeGenerated
	LoneCRColumns    []string
	RecordedTables   []string
	RecordedColumns  map[string][]string
	TokenColumns     []string
	TableIDPaths     map[string]string
	TableTimestamps  map[string]identifierTimestampBinding
	Permitted        []r4PermittedTransform
	TablePermissions []r4TablePermission
	TakeOut          func(table string, left, right []r4TableRow) (leftKeys, rightKeys []string, why string, err error)
	PairPermissions  func(table, leftKey string, left, right map[string]any) []r4TablePermission
	Control          bool
}

const (
	identifierTreeRequestsTable = "github_requests"
	identifierTreeSchemaTable   = "identifier_tree_schema"
)

// identifierTreeTable is one table of a side: its rows, and whether the caller keyed them
// (ExtraTables), which the adapter then pairs by those keys alone.
type identifierTreeTable struct {
	keyed bool
	rows  []r4TableRow
}

// identifierTreeColumns is, by table, the columns whose values the adapter binds rather than
// compares exactly, each with the source it binds them to.
type identifierTreeColumns map[string]map[string]identifierTreeGenerated

func (c identifierTreeColumns) add(table, column string, g identifierTreeGenerated) {
	if c[table] == nil {
		c[table] = map[string]identifierTreeGenerated{}
	}
	c[table][column] = g
}

func identifierTreeColumnSet(columns []string) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, tc := range columns {
		table, column, _ := strings.Cut(tc, ".")
		if out[table] == nil {
			out[table] = map[string]bool{}
		}
		out[table][column] = true
	}
	return out
}

func compareIdentifierTreeDumps(b, h identifierTreeSide, cfg identifierTreeCompareConfig) identifierComparisonResult {
	var pre []string
	binder := cfg.Binder
	if binder == nil {
		binder = newIdentifierIDBinder()
	}
	for _, bound := range cfg.Bindings {
		if err := binder.BindPair(bound.Left, bound.Right, bound.Source); err != nil {
			pre = append(pre, "binding: "+err.Error())
		}
	}
	sides := [2]identifierTreeSide{b, h}
	windows := [2]identifierTimeWindow{identifierTreeWindow(b.Dump), identifierTreeWindow(h.Dump)}
	var tables [2]map[string]*identifierTreeTable
	for i, side := range sides {
		var err error
		if tables[i], err = identifierTreeTablesOf(side, cfg.RecordedTables, cfg.RequestTimes); err != nil {
			pre = append(pre, fmt.Sprintf("%s: %v", identifierTreeRole(side, i), err))
		}
	}
	if len(pre) > 0 && (tables[0] == nil || tables[1] == nil) {
		refused := identifierComparisonResult{Mode: compareBToH}
		refused.refuse(strings.Join(pre, "; "))
		return refused
	}
	bindings := identifierTreeTakeRecorded(tables, cfg)
	names := sortedMapKeys(tables[0], tables[1])
	paired := func(name string) (l, r *identifierTreeTable, ok bool) {
		l, r = tables[0][name], tables[1][name]
		return l, r, l != nil && r != nil && !l.keyed && !r.keyed
	}
	if cfg.TakeOut != nil {
		for _, name := range names {
			l, r, ok := paired(name)
			if !ok {
				continue
			}
			lKeys, rKeys, why, err := cfg.TakeOut(name, l.rows, r.rows)
			if err != nil {
				pre = append(pre, err.Error())
			}
			for i, keys := range [2][]string{lKeys, rKeys} {
				t := [2]*identifierTreeTable{l, r}[i]
				for _, key := range keys {
					t.rows = slices.DeleteFunc(t.rows, func(row r4TableRow) bool { return row.Key == key })
					bindings = append(bindings, identifierBindingRecord{
						Path: fmt.Sprintf("table:%s[%s]", name, key), Kind: "taken-out", Source: identifierTreeRole(sides[i], i) + ": " + why,
					})
				}
			}
		}
	}

	ids, times := identifierTreeColumns{}, identifierTreeColumns{}
	elementTimes := map[string]map[string]map[string]identifierTreeGenerated{}
	for _, side := range sides {
		identifierTreeSchemaGenerated(side.Dump, ids, times)
	}
	for _, g := range cfg.Generated {
		table, column, _ := strings.Cut(g.Column, ".")
		if array, member, element := strings.Cut(column, "[]."); element {
			if g.Kind == identifierTreeGeneratedID {
				pre = append(pre, fmt.Sprintf("generated %s: an id binds as a whole column, not as a member of an array's elements", g.Column))
				continue
			}
			if elementTimes[table] == nil {
				elementTimes[table] = map[string]map[string]identifierTreeGenerated{}
			}
			if elementTimes[table][array] == nil {
				elementTimes[table][array] = map[string]identifierTreeGenerated{}
			}
			elementTimes[table][array][member] = g
			continue
		}
		if g.Kind == identifierTreeGeneratedID {
			ids.add(table, column, g)
		} else {
			times.add(table, column, g)
		}
	}
	references := map[string]map[string]string{}
	reference := func(table, column, referenced string) {
		if references[table] == nil {
			references[table] = map[string]string{}
		}
		references[table][column] = referenced
	}
	for _, side := range sides {
		for table, t := range side.Dump.Tables {
			for column, c := range t.Columns {
				referenced, refColumn, ok := strings.Cut(c.References, ".")
				if _, generated := ids[referenced][refColumn]; ok && generated {
					reference(table, column, c.References)
				}
			}
		}
	}
	for tc, referenced := range cfg.References {
		table, column, _ := strings.Cut(tc, ".")
		reference(table, column, referenced)
	}
	tokens := identifierTreeColumnSet(cfg.TokenColumns)
	loneCR := identifierTreeColumnSet(cfg.LoneCRColumns)
	masked := func(table, column string) bool {
		_, id := ids[table][column]
		_, generatedTime := times[table][column]
		return id || generatedTime || references[table][column] != "" || tokens[table][column]
	}
	elementMembers := map[string]map[string][]string{}
	for table, arrays := range elementTimes {
		elementMembers[table] = map[string][]string{}
		for array, members := range arrays {
			elementMembers[table][array] = slices.Sorted(maps.Keys(members))
		}
	}

	taken := map[string][2][]bool{}
	pairs := map[string][][2]int{}
	for _, name := range names {
		if l, r, ok := paired(name); ok {
			taken[name] = [2][]bool{make([]bool, len(l.rows)), make([]bool, len(r.rows))}
		}
	}
	bind := func(name string, p [2]int) {
		l, r, _ := paired(name)
		lRow, rRow := l.rows[p[0]], r.rows[p[1]]
		binder.pairRow(name, lRow.Key, rRow.Key)
		for _, column := range slices.Sorted(maps.Keys(ids[name])) {
			if err := identifierTreeBindGenerated(binder, name, column, ids[name][column], lRow.Columns[column], rRow.Columns[column]); err != nil {
				pre = append(pre, fmt.Sprintf("table:%s[%s].%s %v", name, lRow.Key, column, err))
			}
		}
		for _, column := range slices.Sorted(maps.Keys(tokens[name])) {
			ls, lok := lRow.Columns[column].(string)
			rs, rok := rRow.Columns[column].(string)
			if lok && rok && ls != "" && rs != "" {
				if err := binder.BindPair(ls, rs, "token "+name+"."+column); err != nil {
					pre = append(pre, fmt.Sprintf("table:%s[%s].%s %v", name, lRow.Key, column, err))
				}
			}
		}
		pairs[name] = append(pairs[name], p)
	}
	// Rows pair by content in rounds, since a row that holds an id another table's row mints pairs
	// only once that row's pair is bound.
	for progress := true; progress; {
		progress = false
		for _, name := range names {
			l, r, ok := paired(name)
			if !ok {
				continue
			}
			found := identifierTreePairRows(l.rows, r.rows, taken[name], func(column string) bool { return masked(name, column) }, elementMembers[name], loneCR[name], ids[name], binder)
			for _, p := range found {
				bind(name, p)
			}
			progress = progress || len(found) > 0
		}
	}
	for _, name := range names {
		l, r, ok := paired(name)
		if !ok {
			continue
		}
		rByKey := map[string]int{}
		held := taken[name]
		for i, row := range r.rows {
			if !held[1][i] {
				rByKey[row.Key] = i
			}
		}
		for i, row := range l.rows {
			if j, found := rByKey[row.Key]; found && !held[0][i] {
				held[0][i], held[1][j] = true, true
				delete(rByKey, row.Key)
				bind(name, [2]int{i, j})
			}
		}
	}

	idPaths := map[string]string{}
	var permitted []r4PermittedTransform
	var tablePermissions []r4TablePermission
	for _, name := range names {
		l, r, _ := paired(name)
		for _, p := range pairs[name] {
			lRow, rRow := l.rows[p[0]], r.rows[p[1]]
			root := fmt.Sprintf("table:%s[%s]", name, lRow.Key)
			present := func(column string) bool { return lRow.Columns[column] != nil && rRow.Columns[column] != nil }
			for column, g := range ids[name] {
				if present(column) {
					idPaths[root+"."+column] = g.Column
				}
			}
			for column, referenced := range references[name] {
				if present(column) {
					idPaths[root+"."+column] = referenced
				}
			}
			for column := range tokens[name] {
				ls, _ := lRow.Columns[column].(string)
				rs, _ := rRow.Columns[column].(string)
				if ls != "" && rs != "" {
					idPaths[root+"."+column] = "token " + name + "." + column
				}
			}
			for column := range loneCR[name] {
				identifierTreeLoneCRLeaves(root+"."+column, lRow.Columns[column], rRow.Columns[column], func(path string) {
					permitted = append(permitted, r4PermittedTransform{
						RuleID:   "R4 lone CR as LF in " + name + "." + column,
						Location: r4TableLocation(name, lRow.Key, strings.TrimPrefix(path, root+".")),
						Kind:     r4TransformLoneCRToLF,
					})
				})
			}
			for _, column := range slices.Sorted(maps.Keys(lRow.Columns)) {
				if !masked(name, column) && !loneCR[name][column] {
					identifierTreeEmbeddedIDs(binder, root+"."+column, lRow.Columns[column], rRow.Columns[column], idPaths)
				}
			}
			if cfg.PairPermissions != nil {
				tablePermissions = append(tablePermissions, cfg.PairPermissions(name, lRow.Key, lRow.Columns, rRow.Columns)...)
			}
		}
	}
	for _, name := range names {
		l, r := tables[0][name], tables[1][name]
		if l == nil || r == nil || !l.keyed || !r.keyed {
			continue
		}
		right := map[string]r4TableRow{}
		for _, row := range r.rows {
			right[row.Key] = row
		}
		for _, row := range l.rows {
			if other, ok := right[row.Key]; ok {
				for _, column := range slices.Sorted(maps.Keys(row.Columns)) {
					identifierTreeEmbeddedIDs(binder, fmt.Sprintf("table:%s[%s].%s", name, row.Key, column), row.Columns[column], other.Columns[column], idPaths)
				}
			}
		}
	}

	timestamps := map[string]identifierTimestampBinding{}
	for table, columns := range times {
		for column, g := range columns {
			timestamps[table+"."+column] = identifierTimestampBinding{SourceColumn: g.Source, Derived: identifierTreeTimeBinding(g, windows)}
		}
	}
	for table, arrays := range elementTimes {
		for array, members := range arrays {
			longest := 0
			for _, side := range tables {
				if t := side[table]; t != nil {
					for _, row := range t.rows {
						if elements, ok := row.Columns[array].([]any); ok {
							longest = max(longest, len(elements))
						}
					}
				}
			}
			for member, g := range members {
				for i := range longest {
					timestamps[fmt.Sprintf("%s.%s[%d].%s", table, array, i, member)] = identifierTimestampBinding{SourceColumn: g.Source, Derived: identifierTreeTimeBinding(g, windows)}
				}
			}
		}
	}
	for _, g := range cfg.RequestTimes {
		for _, member := range []string{"body", "response_body"} {
			timestamps[identifierTreeRequestsTable+"."+member+"."+g.Column] = identifierTimestampBinding{SourceColumn: g.Source, Derived: identifierTreeTimeBinding(g, windows)}
		}
	}
	maps.Copy(timestamps, cfg.TableTimestamps)
	maps.Copy(idPaths, cfg.TableIDPaths)

	var observed [2]r4Observation
	for i, side := range sides {
		observed[i] = r4Observation{Role: identifierTreeRole(side, i), Tables: map[string][]r4TableRow{}, Window: windows[i]}
		for name, table := range tables[i] {
			observed[i].Tables[name] = table.rows
		}
	}
	res := compareR4BToH(observed[0], observed[1], r4ComparisonConfig{
		IDBinder: binder, TableIDPaths: idPaths, TableTimestamps: timestamps,
		Permitted:        slices.Concat(permitted, cfg.Permitted),
		TablePermissions: slices.Concat(tablePermissions, cfg.TablePermissions),
		Control:          cfg.Control,
	})
	res.Bindings = append(bindings, res.Bindings...)
	if len(pre) > 0 {
		res.Differences = append(pre, res.Differences...)
		res.Equal = false
	}
	return res
}

func identifierTreeRole(side identifierTreeSide, index int) string {
	if side.Role != "" {
		return side.Role
	}
	return [2]string{"B", "H"}[index]
}

func identifierTreeWindow(dump storetest.DatabaseDump) identifierTimeWindow {
	return identifierTimeWindow{Start: dump.WindowStart, End: dump.WindowEnd}
}

// identifierTreeTablesOf is side's tables: each dump table, the schema table, github_requests where
// side holds requests, and side's ExtraTables. An extra table may stand in for a dump table only
// where that dump table is recorded alone.
func identifierTreeTablesOf(side identifierTreeSide, recordedTables []string, requestTimes []identifierTreeGenerated) (map[string]*identifierTreeTable, error) {
	tables := map[string]*identifierTreeTable{}
	schema := &identifierTreeTable{}
	for _, name := range slices.Sorted(maps.Keys(side.Dump.Tables)) {
		dumped := side.Dump.Tables[name]
		table := &identifierTreeTable{rows: make([]r4TableRow, 0, len(dumped.Rows))}
		seen := map[string]int{}
		for i, raw := range dumped.Rows {
			decoded, err := decodeStrictJSON(raw)
			columns, ok := decoded.(map[string]any)
			if err != nil || !ok {
				return nil, fmt.Errorf("table %s row %d is not a JSON object: %v", name, i, err)
			}
			key, err := identifierTreeRowKey(dumped.PrimaryKey, columns, raw)
			if err != nil {
				return nil, fmt.Errorf("table %s row %d: %w", name, i, err)
			}
			if seen[key]++; seen[key] > 1 {
				key += "#" + strconv.Itoa(seen[key])
			}
			table.rows = append(table.rows, r4TableRow{Key: key, Columns: columns})
		}
		tables[name] = table
		primaryKey := make([]any, len(dumped.PrimaryKey))
		for i, column := range dumped.PrimaryKey {
			primaryKey[i] = column
		}
		schema.rows = append(schema.rows, r4TableRow{Key: "table=" + name, Columns: map[string]any{
			"kind": dumped.Kind, "partition_of": dumped.PartitionOf, "primary_key": primaryKey,
		}})
		for _, column := range slices.Sorted(maps.Keys(dumped.Columns)) {
			c := dumped.Columns[column]
			schema.rows = append(schema.rows, r4TableRow{Key: "table=" + name + ",column=" + column, Columns: map[string]any{
				"type": c.Type, "default": c.Default, "identity": c.Identity, "references": c.References,
			}})
		}
	}
	tables[identifierTreeSchemaTable] = schema
	if side.Requests != nil {
		rows, err := identifierTreeRequestRows(side, requestTimes)
		if err != nil {
			return nil, err
		}
		tables[identifierTreeRequestsTable] = &identifierTreeTable{rows: rows}
	}
	for _, name := range slices.Sorted(maps.Keys(side.ExtraTables)) {
		if _, dumped := tables[name]; dumped && !slices.Contains(recordedTables, name) {
			return nil, fmt.Errorf("extra table %s would stand in for the dump's table of that name, which is not recorded alone", name)
		}
		tables[name] = &identifierTreeTable{keyed: true, rows: side.ExtraTables[name]}
	}
	return tables, nil
}

// identifierTreeRowKey is a row's key: col=value for each primary key column, in the key's order,
// or for a keyless row the digest of its JSON text.
func identifierTreeRowKey(primaryKey []string, columns map[string]any, raw json.RawMessage) (string, error) {
	if len(primaryKey) == 0 {
		return "row=" + sha256HexString(string(raw)), nil
	}
	parts := make([]string, len(primaryKey))
	for i, column := range primaryKey {
		value, ok := columns[column]
		if !ok {
			return "", fmt.Errorf("primary key column %s is missing", column)
		}
		parts[i] = column + "=" + identifierTreeScalar(value)
	}
	return strings.Join(parts, ","), nil
}

func identifierTreeScalar(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case nil:
		return "null"
	default:
		encoded, _ := json.Marshal(v)
		return string(encoded)
	}
}

// identifierTreeTakeRecorded takes the recorded tables and columns out of both sides and names
// each in a binding with the count each side held.
func identifierTreeTakeRecorded(tables [2]map[string]*identifierTreeTable, cfg identifierTreeCompareConfig) []identifierBindingRecord {
	var recorded []identifierBindingRecord
	for _, name := range cfg.RecordedTables {
		var counts [2]int
		for i := range tables {
			if t := tables[i][name]; t != nil && !t.keyed {
				counts[i] = len(t.rows)
				delete(tables[i], name)
			}
		}
		recorded = append(recorded, identifierBindingRecord{
			Path: "table:" + name, Kind: "recorded-only", Source: fmt.Sprintf("B %d rows, H %d rows", counts[0], counts[1]),
		})
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.RecordedColumns)) {
		for _, column := range cfg.RecordedColumns[name] {
			var counts [2]int
			for i := range tables {
				t := tables[i][name]
				if t == nil {
					continue
				}
				for j, row := range t.rows {
					if _, held := row.Columns[column]; held {
						counts[i]++
						columns := maps.Clone(row.Columns)
						delete(columns, column)
						t.rows[j].Columns = columns
					}
				}
			}
			recorded = append(recorded, identifierBindingRecord{
				Path: fmt.Sprintf("table:%s.%s", name, column), Kind: "recorded-only", Source: fmt.Sprintf("B %d values, H %d values", counts[0], counts[1]),
			})
		}
	}
	return recorded
}

// identifierTreeSchemaGenerated adds each column of dump that its schema default or identity
// mints.
func identifierTreeSchemaGenerated(dump storetest.DatabaseDump, ids, times identifierTreeColumns) {
	for table, t := range dump.Tables {
		for column, c := range t.Columns {
			def := strings.ToLower(c.Default)
			source := table + "." + column
			switch {
			case c.Identity != "":
				ids.add(table, column, identifierTreeGenerated{Column: source, Kind: identifierTreeGeneratedID, Source: "identity column " + source})
			case strings.HasPrefix(def, "nextval("), strings.HasPrefix(def, "gen_random_uuid("), strings.HasPrefix(def, "uuidv7("),
				strings.HasPrefix(def, "uuid_generate_"), strings.HasPrefix(def, "pg_current_xact_id("), strings.HasPrefix(def, "txid_current("):
				ids.add(table, column, identifierTreeGenerated{Column: source, Kind: identifierTreeGeneratedID, Source: "column default " + c.Default})
			case def == "now()", def == "clock_timestamp()", def == "current_timestamp", def == "statement_timestamp()", def == "transaction_timestamp()":
				times.add(table, column, identifierTreeGenerated{Column: source, Kind: identifierTreeGeneratedTime, Source: "column default " + c.Default})
			}
		}
	}
}

// identifierTreePairRows pairs the rows of one table of each side that taken does not hold yet,
// and marks each pair taken. Rows pair by their contents, with masked columns set aside, each
// member elementMembers names set aside from each object of its array column, each lone CR of a
// loneCR column read as a line feed and each id of a left row that the binder pairs read as its
// right partner; rows alike pair in the order of their generated ids, and a group the two sides
// hold unequally many of pairs as far as the smaller goes.
func identifierTreePairRows(left, right []r4TableRow, taken [2][]bool, masked func(string) bool, elementMembers map[string][]string, loneCR map[string]bool, ids map[string]identifierTreeGenerated, binder *identifierIDBinder) [][2]int {
	signature := func(row r4TableRow, rewrite bool) string {
		kept := make(map[string]any, len(row.Columns))
		for column, value := range row.Columns {
			if masked(column) {
				continue
			}
			if members := elementMembers[column]; len(members) > 0 {
				value = identifierTreeWithoutElementMembers(value, members)
			}
			if rewrite {
				value = identifierTreeRewritten(binder, value)
			}
			if loneCR[column] {
				value = identifierTreeLineFeeds(value)
			}
			kept[column] = value
		}
		encoded, _ := json.Marshal(kept)
		return string(encoded)
	}
	order := slices.Sorted(maps.Keys(ids))
	group := func(rows []r4TableRow, held []bool, rewrite bool) map[string][]int {
		out := map[string][]int{}
		for i, row := range rows {
			if !held[i] {
				s := signature(row, rewrite)
				out[s] = append(out[s], i)
			}
		}
		for _, indexes := range out {
			slices.SortFunc(indexes, func(a, b int) int {
				for _, column := range order {
					if c := identifierTreeCompareValues(rows[a].Columns[column], rows[b].Columns[column]); c != 0 {
						return c
					}
				}
				return strings.Compare(rows[a].Key, rows[b].Key)
			})
		}
		return out
	}
	lGroups, rGroups := group(left, taken[0], true), group(right, taken[1], false)
	var pairs [][2]int
	for _, s := range slices.Sorted(maps.Keys(lGroups)) {
		ls, rs := lGroups[s], rGroups[s]
		for i := range min(len(ls), len(rs)) {
			pairs = append(pairs, [2]int{ls[i], rs[i]})
			taken[0][ls[i]], taken[1][rs[i]] = true, true
		}
	}
	return pairs
}

// identifierTreeWithoutElementMembers is value, a JSON array, with members taken out of each of
// its objects; any other value is value as it is.
func identifierTreeWithoutElementMembers(value any, members []string) any {
	elements, ok := value.([]any)
	if !ok {
		return value
	}
	out := make([]any, len(elements))
	for i, element := range elements {
		if object, ok := element.(map[string]any); ok {
			element = wtobWithout(object, members...)
		}
		out[i] = element
	}
	return out
}

// identifierTreeRewritten is value with each whole id token of its strings that the binder pairs
// written as its right partner.
func identifierTreeRewritten(binder *identifierIDBinder, value any) any {
	switch v := value.(type) {
	case string:
		tokens := identifierEmbeddedTokens(v)
		changed := false
		for i, token := range tokens {
			if partner, bound := binder.leftToRight[token]; bound && binder.leftSource[token] != "" {
				tokens[i], changed = partner, true
			}
		}
		if changed {
			return strings.Join(tokens, "")
		}
		return v
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			out[k] = identifierTreeRewritten(binder, child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = identifierTreeRewritten(binder, child)
		}
		return out
	default:
		return v
	}
}

func identifierTreeLineFeeds(value any) any {
	switch v := value.(type) {
	case string:
		return r4StringLoneCRToLF(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, child := range v {
			out[k] = identifierTreeLineFeeds(child)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, child := range v {
			out[i] = identifierTreeLineFeeds(child)
		}
		return out
	default:
		return v
	}
}

func identifierTreeCompareValues(a, b any) int {
	an, aNumber := a.(json.Number)
	bn, bNumber := b.(json.Number)
	if aNumber && bNumber {
		ai, aErr := strconv.ParseInt(an.String(), 10, 64)
		bi, bErr := strconv.ParseInt(bn.String(), 10, 64)
		if aErr == nil && bErr == nil {
			return cmp.Compare(ai, bi)
		}
	}
	return strings.Compare(identifierTreeScalar(a), identifierTreeScalar(b))
}

// identifierTreeBindGenerated binds a pair's values of a generated id column: an integer among
// the column's own key pairs, any other value among the binder's value pairs.
func identifierTreeBindGenerated(binder *identifierIDBinder, table, column string, g identifierTreeGenerated, left, right any) error {
	if left == nil || right == nil {
		return nil
	}
	ls, lok := jsonScalarString(left)
	rs, rok := jsonScalarString(right)
	if !lok || !rok {
		return fmt.Errorf("generated id must hold a string or an integer, got left=%T right=%T", left, right)
	}
	_, lNumber := left.(json.Number)
	_, rNumber := right.(json.Number)
	if lNumber && rNumber {
		kind := table + "." + column
		if !binder.keyFree(kind, ls, rs) {
			return fmt.Errorf("pairs %s with %s, which %s already pairs otherwise (%s)", ls, rs, kind, g.Source)
		}
		binder.bindKey(kind, ls, rs)
		return nil
	}
	return binder.BindPair(ls, rs, g.Column+" ("+g.Source+")")
}

// identifierTreeLoneCRLeaves calls permit with the path of each string under path whose left value
// holds a lone CR and whose right value differs from it.
func identifierTreeLoneCRLeaves(path string, left, right any, permit func(path string)) {
	switch l := left.(type) {
	case string:
		if r, ok := right.(string); ok && r != l && r4StringHoldsLoneCR(l) {
			permit(path)
		}
	case map[string]any:
		r, _ := right.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(l)) {
			identifierTreeLoneCRLeaves(path+"."+k, l[k], r[k], permit)
		}
	case []any:
		r, _ := right.([]any)
		for i := range l {
			if i < len(r) {
				identifierTreeLoneCRLeaves(fmt.Sprintf("%s[%d]", path, i), l[i], r[i], permit)
			}
		}
	}
}

// identifierTreeEmbeddedIDs binds, at its path, each string under path that differs only by ids
// the binder pairs (identifierEmbeddedBoundIDs).
func identifierTreeEmbeddedIDs(binder *identifierIDBinder, path string, left, right any, idPaths map[string]string) {
	switch l := left.(type) {
	case string:
		if r, ok := right.(string); ok && r != l {
			if sources, bound := identifierEmbeddedBoundIDs(l, r, binder); bound {
				idPaths[path] = "carries " + strings.Join(sources, "+")
			}
		}
	case map[string]any:
		r, _ := right.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(l)) {
			identifierTreeEmbeddedIDs(binder, path+"."+k, l[k], r[k], idPaths)
		}
	case []any:
		r, _ := right.([]any)
		for i := range l {
			if i < len(r) {
				identifierTreeEmbeddedIDs(binder, fmt.Sprintf("%s[%d]", path, i), l[i], r[i], idPaths)
			}
		}
	}
}

// identifierTreeParseTime is a generated time as a dump or a body writes it, and whether it carries
// no fraction of a second, as a time GitHub prints does.
func identifierTreeParseTime(value any) (time.Time, bool, error) {
	text, ok := value.(string)
	if !ok {
		return time.Time{}, false, fmt.Errorf("a generated time must be a string, got %T", value)
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	return at, !strings.Contains(text, "."), err
}

// identifierTreeTimeBinding binds a generated time: two equal values compare exactly, a permission
// of the same location judges two that differ, and otherwise each value must lie in its own side's
// run window at one same offset of g's (at or before its start for a template's time). A time
// printed to the second lies in a window whose start is cut to the second.
func identifierTreeTimeBinding(g identifierTreeGenerated, windows [2]identifierTimeWindow) func(path string, left, right any, permit func(left, right any) error, res *identifierComparisonResult) {
	offsets := g.Offsets
	if len(offsets) == 0 {
		offsets = []time.Duration{0}
	}
	return func(path string, left, right any, permit func(left, right any) error, res *identifierComparisonResult) {
		if jsonEqualExact(left, right) {
			return
		}
		if permit != nil {
			if err := permit(left, right); err != nil {
				res.differ(fmt.Sprintf("%s failed its permission: %v", path, err), identifierGeneratedFact("timestamp", path, "failed its permission", left, right))
				return
			}
			res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: "r4-permission", Source: g.Source})
			return
		}
		var at [2]time.Time
		var whole [2]bool
		for i, value := range []any{left, right} {
			var err error
			if at[i], whole[i], err = identifierTreeParseTime(value); err != nil {
				res.differ(fmt.Sprintf("%s %s generated time does not parse: %v", path, [2]string{"left", "right"}[i], err), identifierGeneratedFact("timestamp", path, "generated time does not parse", left, right))
				return
			}
		}
		inside := func(i int, offset time.Duration) bool {
			window := windows[i]
			if window.Start.IsZero() || window.End.IsZero() {
				return false
			}
			if whole[i] {
				window.Start = window.Start.Truncate(time.Second)
			}
			if g.Kind == identifierTreeGeneratedTemplateTime {
				return !at[i].After(window.Start)
			}
			return window.contains(at[i].Add(-offset))
		}
		for _, offset := range offsets {
			if inside(0, offset) && inside(1, offset) {
				kind := "run-window"
				switch {
				case g.Kind == identifierTreeGeneratedTemplateTime:
					kind = "template-time"
				case offset != 0:
					kind = "run-window+" + offset.String()
				}
				res.Bindings = append(res.Bindings, identifierBindingRecord{Path: path, Kind: kind, Source: g.Source})
				return
			}
		}
		res.differ(fmt.Sprintf("%s generated times %s (left, window %s to %s) and %s (right, window %s to %s) do not lie in their windows at one offset of %v (%s)",
			path, at[0].Format(time.RFC3339Nano), windows[0].Start.Format(time.RFC3339Nano), windows[0].End.Format(time.RFC3339Nano),
			at[1].Format(time.RFC3339Nano), windows[1].Start.Format(time.RFC3339Nano), windows[1].End.Format(time.RFC3339Nano), offsets, g.Source),
			identifierGeneratedFact("timestamp", path, "time outside its run window", left, right))
	}
}

// identifierTreeRequestRows is a row of each exchange of side, keyed by its place in the
// recording. An installation token a stand-in's mint of the same recording answered is written as
// that mint's ordinal, and an App JWT as its issuer once it reads as one: each run signs and mints
// its own, as the harness binds them (r4NativeGitHubWireRows). Each member requestTimes names is
// lifted out of a JSON body's text (identifierTreeBodyOf).
func identifierTreeRequestRows(side identifierTreeSide, requestTimes []identifierTreeGenerated) ([]r4TableRow, error) {
	minted := map[string]int{}
	for _, exchange := range side.Requests {
		if exchange.Method != "POST" || !strings.HasPrefix(exchange.EscapedPath, "/app/installations/") || !strings.HasSuffix(exchange.EscapedPath, "/access_tokens") || exchange.Status/100 != 2 {
			continue
		}
		var answer struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(exchange.ResponseBody, &answer) == nil && answer.Token != "" {
			if _, held := minted[answer.Token]; !held {
				minted[answer.Token] = len(minted) + 1
			}
		}
	}
	members := make([]string, len(requestTimes))
	for i, g := range requestTimes {
		members[i] = g.Column
	}
	rows := make([]r4TableRow, 0, len(side.Requests))
	for i, exchange := range side.Requests {
		columns := map[string]any{"server": json.Number(strconv.Itoa(exchange.Server))}
		if exchange.Call != "" {
			columns["call"] = exchange.Call
			for name, raw := range map[string]json.RawMessage{"arguments": exchange.Arguments, "answer": exchange.Answer} {
				decoded, err := decodeStrictJSON(raw)
				if err != nil {
					return nil, fmt.Errorf("exchange %d %s %s: %w", i, exchange.Call, name, err)
				}
				columns[name] = decoded
			}
			columns["error"] = exchange.Error
		} else {
			headers := map[string]any{}
			for name, values := range exchange.Headers {
				list := make([]any, len(values))
				for j, value := range values {
					if name == "Authorization" {
						value = identifierTreeAuthorization(value, minted, identifierTreeWindow(side.Dump))
					}
					list[j] = value
				}
				headers[name] = list
			}
			columns["method"], columns["escaped_path"], columns["raw_query"] = exchange.Method, exchange.EscapedPath, exchange.RawQuery
			columns["headers"], columns["status"] = headers, json.Number(strconv.Itoa(exchange.Status))
			columns["body"], columns["response_body"] = identifierTreeBodyOf(exchange.Body, members), identifierTreeBodyOf(exchange.ResponseBody, members)
		}
		rows = append(rows, r4TableRow{Key: "exchange=" + strconv.Itoa(i), Columns: columns})
	}
	return rows, nil
}

// identifierTreeBodyOf is a body as its text, or its base64 under "base64" where it is not UTF-8. A
// JSON object body that holds a member of members as a string once in its text is its text with
// that string written as <member>, under "text", beside the member's value.
func identifierTreeBodyOf(body []byte, members []string) any {
	if !utf8.Valid(body) {
		return map[string]any{"base64": base64.StdEncoding.EncodeToString(body)}
	}
	text := string(body)
	var object map[string]any
	if len(members) == 0 || json.Unmarshal(body, &object) != nil {
		return text
	}
	lifted := map[string]any{}
	for _, member := range members {
		value, ok := object[member].(string)
		if !ok {
			continue
		}
		encoded, _ := json.Marshal(value)
		if strings.Count(text, string(encoded)) != 1 {
			continue
		}
		placeholder, _ := json.Marshal("<" + member + ">")
		text = strings.Replace(text, string(encoded), string(placeholder), 1)
		lifted[member] = value
	}
	if len(lifted) == 0 {
		return text
	}
	lifted["text"] = text
	return lifted
}

// identifierTreeAuthorization is an Authorization value with its credential written as the run's
// own: a token a mint of the recording answered as that mint's ordinal, a JWT signed by the App as
// its issuer, where its issue time lies in the run's window give or take githubapp's skew. Any other
// value stays as it is.
func identifierTreeAuthorization(value string, minted map[string]int, window identifierTimeWindow) string {
	scheme, credential, found := strings.Cut(value, " ")
	if !found {
		return value
	}
	if n, ok := minted[credential]; ok {
		return scheme + " <installation token of mint " + strconv.Itoa(n) + ">"
	}
	parts := strings.Split(credential, ".")
	if len(parts) != 3 {
		return value
	}
	var header struct {
		Alg string `json:"alg"`
	}
	var claims struct {
		Iss json.RawMessage `json:"iss"`
		Iat int64           `json:"iat"`
		Exp int64           `json:"exp"`
	}
	for i, into := range []any{&header, &claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil || json.Unmarshal(raw, into) != nil {
			return value
		}
	}
	issued := time.Unix(claims.Iat, 0)
	skew := identifierTimeWindow{Start: window.Start.Add(-2 * time.Minute).Truncate(time.Second), End: window.End}
	if header.Alg != "RS256" || len(claims.Iss) == 0 || claims.Exp <= claims.Iat || !skew.contains(issued) {
		return value
	}
	return scheme + " <App JWT " + header.Alg + " iss=" + string(claims.Iss) + ">"
}

// identifierTreeOwnerLoneCRColumns are the eight stores whose GitHub text or build log line H
// keeps with each lone CR a line feed (spec v12 R4).
var identifierTreeOwnerLoneCRColumns = []string{
	"delivery_pull_requests.unfetchable_reason",
	"pull_request_window_facts.unread_causes",
	"merge_window_code_owners.unread",
	"merge_bot_merges.refused_reason",
	"merge_bot_stagings.landing_failure",
	"merge_bot_stagings.discard_reason",
	"merge_bot_staging_left.test",
	"merge_bot_staging_left.log",
}

// identifierTreeOwnerCopies are the columns of the tables the window head repair test makes
// (window_head_repair_test.go, recordVersions and its first subtest), whose triggers copy
// pull_request_window_facts.unread_causes: they take the conversion of what they copy.
var identifierTreeOwnerCopies = []string{"facts_versions.cause", "facts_versions.causes"}

// identifierTreeOwnerGenerated are the values the owner tests' code mints with no schema default
// to say so, each with the code that mints it.
var identifierTreeOwnerGenerated = []identifierTreeGenerated{
	{Column: "merge_bot_groups.id", Kind: identifierTreeGeneratedID, Source: "uuid.NewV7 of the staging rig's group (mergebot/staging_test.go recordGroup) and of the bot's (mergebot/bot.go:436)"},
	{Column: "merge_bot_stagings.id", Kind: identifierTreeGeneratedID, Source: "uuid.NewV7 of a staging (mergebot/staging.go:245)"},
	{Column: "merge_bot_stagings.group_id", Kind: identifierTreeGeneratedID, Source: "uuid.NewV7 of the group a staging starts from: merge_bot_groups.id where a group row holds it (mergebot/bot.go:436, the staging rig's recordGroup), the store tests' newID otherwise (mergebot/mergebotstore/store_test.go)"},
	{Column: "facts_versions.xid", Kind: identifierTreeGeneratedID, Source: "txid_current() of the transaction the test's trigger records (delivery/window_head_repair_test.go recordVersions)"},
	{Column: "delivery_pull_requests.unfetchable_at", Kind: identifierTreeGeneratedTime, Source: "now() of MarkPullRequestUnfetchable (delivery/store.go:611)"},
	{Column: "design_gate_publications.published_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a design gate publication (api/issue_design_gates.go:313)"},
	{Column: "merge_bot_groups.pass_at", Kind: identifierTreeGeneratedTime, Source: "select now() of the staging rig's group (mergebot/staging_test.go recordGroup)"},
	{Column: "merge_bot_merges.posted_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a success post (mergebot/mergebotstore/landing.go:60)"},
	{Column: "merge_bot_merges.confirmed_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a confirmed merge (mergebot/mergebotstore/landing.go:94)"},
	{Column: "merge_bot_merges.refused_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a merge's first recorded refusal (mergebot/mergebotstore/landing.go:114)"},
	{Column: "merge_bot_merges.failure_posted_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a merge's first recorded failure post (mergebot/mergebotstore/landing.go:128)"},
	{Column: "merge_bot_merges.layers[].landed_at", Kind: identifierTreeGeneratedTime, Source: "a layer's merged_at, or its squash commit's committer date, as the run's GitHub stand-in answers it (mergebot/landing.go:166,377,645)"},
	{Column: "merge_bot_queue_reads.read_at", Kind: identifierTreeGeneratedTime, Source: "the queue read's start (delivery/window_queue.go:391)"},
	{Column: "merge_window_queues.read_at", Kind: identifierTreeGeneratedTime, Source: "the queue read's start (delivery/window_queue.go:342)"},
	{Column: "merge_window_repositories.read_at", Kind: identifierTreeGeneratedTime, Source: "the repository read's start (delivery/window_reconcile.go:878)"},
	{Column: "merge_window_reconcile_attempts.attempted_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a repository's read attempt (delivery/window_reconcile.go:742)"},
	{Column: "merge_window_reconcile_attempts.first_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of the attempt on a pass's first repository (delivery/window_reconcile.go:742)"},
	{Column: "merge_bot_staging_claims.claimed_at", Kind: identifierTreeGeneratedTime, Source: "now() of the staging claim (mergebot/mergebotstore/staging.go:330)"},
	{Column: "merge_bot_staging_pushes.sent_at", Kind: identifierTreeGeneratedTime, Source: "now() of a staging push's send (mergebot/mergebotstore/staging.go:251)"},
	{Column: "merge_bot_staging_pushes.completed_at", Kind: identifierTreeGeneratedTime, Source: "now() of a staging push's completion (mergebot/mergebotstore/staging_completion.go:18)"},
	{Column: "merge_bot_stagings.tested_at", Kind: identifierTreeGeneratedTime, Source: "now() of a staging's verdict (mergebot/mergebotstore/staging.go:305)"},
	{Column: "merge_bot_staging_left.told_at", Kind: identifierTreeGeneratedTime, Source: "merge_bot_tells.told_at, now() of the tell, which the trigger merge_bot_mark_notice_told copies onto the departure (store/migrations/20261212234348_merge_bot_pending_walk_and_told_markers.up.sql:34)"},
	{Column: "merge_bot_run_causes.at", Kind: identifierTreeGeneratedTime, Source: "now() of InFlightStaging's read (mergebot/mergebotstore/staging.go:26), the staging step's database clock (mergebot/staging.go:115) that a red run's cause takes as RunCause.At (mergebot/staging.go:552)"},
	{Column: "merge_bot_stagings.ended_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a staging's end (mergebot/mergebotstore/discard.go:35, landing.go)"},
	{Column: "merge_bot_stagings.discarded_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a staging's discard (mergebot/mergebotstore/discard.go:47)"},
	{Column: "merge_window_code_owners.read_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of the code-owners read (delivery/window_code_owners.go:74)"},
	{Column: "pull_request_window_files.read_at", Kind: identifierTreeGeneratedTime, Source: "the change list's read (delivery/window_code_owners.go:418)"},
	{Column: "merge_window_file_failures.failed_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a failed change list read (delivery/window_code_owners.go:375)"},
	{Column: "merge_window_events.event_at", Kind: identifierTreeGeneratedTime, Source: "the journaled event's own time (store/migrations/20261217165232_merge_window_events.up.sql)"},
	{Column: "pull_request_heads.checked_at", Kind: identifierTreeGeneratedTime, Source: "the head batch's moment (delivery/pull_request_heads.go:2122)"},
	{Column: "pull_request_window_facts.mergeable_read_at", Kind: identifierTreeGeneratedTime, Source: "the mergeability read's moment (delivery/window_mergeable.go:26)"},
	{Column: "merge_window_mergeable_attempts.attempted_at", Kind: identifierTreeGeneratedTime, Source: "clock_timestamp() of a mergeability read attempt (delivery/window_mergeable.go:142)"},
	{Column: "search_coverage_issues.waited_since", Kind: identifierTreeGeneratedTime, Source: "greatest(embeddings.pending_since, issues.created_at) (store/migrations/20261124011834_search_coverage_counts.up.sql:249)"},
	{Column: "pull_request_window_facts.queue_retry_at", Kind: identifierTreeGeneratedTime, Offsets: []time.Duration{delivery.WindowReconcileInterval},
		Source: "clock_timestamp() plus WindowReconcileInterval after a refused queue read (delivery/window_queue.go:77,87)"},
	{Column: "pull_request_link_reads.due_at", Kind: identifierTreeGeneratedTime, Offsets: []time.Duration{0, time.Minute},
		Source: "clock_timestamp(), or plus windowLinkRetryAfter (a minute) after a refused head repair (delivery/pull_request_heads.go:2149,2277; window_reconcile.go:331)"},
}

// identifierTreeOwnerReferences are columns that copy the ids another column mints with no
// foreign key to say so.
var identifierTreeOwnerReferences = map[string]string{
	"merge_bot_staging_left.staging":   "merge_bot_stagings.id",
	"merge_bot_staging_pushes.staging": "merge_bot_stagings.id",
}

// identifierTreeOwnerRequestTimes are the times the owner tests' stand-ins mint in a body: the
// token mints' expiry, an hour after the stand-in's clock (delivery/github_prs_test.go:153-161,
// mergebot/stack_land_test.go:113).
var identifierTreeOwnerRequestTimes = []identifierTreeGenerated{
	{Column: "expires_at", Kind: identifierTreeGeneratedTime, Offsets: []time.Duration{time.Hour}, Source: "a stand-in's token mint: its clock's moment plus an hour"},
}

// identifierTreeOwnerConfig is the comparison of an owner tree test's two dumps, b's and h's.
func identifierTreeOwnerConfig(test string, b, h identifierTreeSide) identifierTreeCompareConfig {
	binder := newIdentifierIDBinder()
	windows := [2]identifierTimeWindow{identifierTreeWindow(b.Dump), identifierTreeWindow(h.Dump)}
	refusalGuard := identifierTreeRefusalGuard(b, h)
	cfg := identifierTreeCompareConfig{
		Binder:        binder,
		Generated:     identifierTreeOwnerGenerated,
		References:    identifierTreeOwnerReferences,
		RequestTimes:  identifierTreeOwnerRequestTimes,
		LoneCRColumns: slices.Concat(identifierTreeOwnerLoneCRColumns, identifierTreeOwnerCopies),
		PairPermissions: func(table, leftKey string, left, right map[string]any) []r4TablePermission {
			if table != "search_coverage_issues" {
				return refusalGuard(table, leftKey, left, right)
			}
			if l, r := left["inputs"], right["inputs"]; l == nil || r == nil || jsonEqualExact(l, r) {
				return nil
			}
			return []r4TablePermission{{
				RuleID:   "search coverage inputs",
				Location: r4TableLocation(table, leftKey, "inputs"),
				Check:    func(l, r any) error { return identifierTreeSearchInputs(l, r, binder, windows) },
			}}
		},
	}
	switch {
	case strings.HasSuffix(test, identifierTreeGuardWriteRow):
		cfg.TakeOut = identifierTreeGuardWrite(1, b, h)
	case strings.HasSuffix(test, identifierTreeGuardSkipRow):
		cfg.TakeOut = identifierTreeGuardWrite(0, b, h)
	case strings.HasSuffix(test, identifierTreeRefusalGuardTest):
		cfg.Generated = slices.Concat(identifierTreeOwnerGenerated, identifierTreeRefusalGuardMigrationGenerated)
	}
	return cfg
}

// identifierTreeRefusalGuardMigrationGenerated are the time and transaction-id columns that the
// RefuseMerge tree test's own migrations write. That test runs the migrations itself, through the
// last one before 20261221010251 from a template its binary makes and the rest in the test, around
// the refusal it seeds between the two, and opens its run window after them, so each value they
// wrote was minted at or before the window opened, at a time that differs between B's run and H's.
// Every other column of those rows compares by value; an ordinary owner test clones the shared
// template both trees' runs clone, and takes no such binding.
var identifierTreeRefusalGuardMigrationGenerated = []identifierTreeGenerated{
	{Column: "schema_migrations.applied_at", Kind: identifierTreeGeneratedTemplateTime, Source: "now() of each migration the test's database ran before its run window opened"},
	{Column: "graph_tuples.at", Kind: identifierTreeGeneratedTemplateTime, Source: "the graph tuple a migration of the test's database wrote before its run window opened"},
	{Column: "graph_nodes.made_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the graph node a migration of the test's database wrote before its run window opened"},
	{Column: "issue_resolved_fill.completed_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the end of the fill a migration of the test's database ran before its run window opened"},
	{Column: "priority_members_fields_fill.completed_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the end of the fill a migration of the test's database ran before its run window opened"},
	{Column: "priority_members_fill.completed_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the end of the fill a migration of the test's database ran before its run window opened"},
	{Column: "priority_members_order_fill.completed_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the end of the fill a migration of the test's database ran before its run window opened"},
	{Column: "search_items_fill.completed_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the end of the fill a migration of the test's database ran before its run window opened"},
	{Column: "meaning_vectors_fill.progress_at", Kind: identifierTreeGeneratedTemplateTime, Source: "the fill's progress a migration of the test's database recorded before its run window opened"},
	{Column: "embeddings_rate_limit.last_refill_at", Kind: identifierTreeGeneratedTemplateTime, Source: "now() of the rate limit's row a migration of the test's database wrote before its run window opened"},
	{Column: "issue_resolved_fill.migration_xid", Kind: identifierTreeGeneratedID, Source: "the transaction id of the migration of the test's database that started the fill, before its run window opened"},
	{Column: "priority_members_fields_fill.migration_xid", Kind: identifierTreeGeneratedID, Source: "the transaction id of the migration of the test's database that started the fill, before its run window opened"},
	{Column: "priority_members_fill.migration_xid", Kind: identifierTreeGeneratedID, Source: "the transaction id of the migration of the test's database that started the fill, before its run window opened"},
	{Column: "priority_members_order_fill.migration_xid", Kind: identifierTreeGeneratedID, Source: "the transaction id of the migration of the test's database that started the fill, before its run window opened"},
}

// identifierTreeSearchInputs checks search_coverage_issues.inputs, which
// search_coverage_issue_inputs writes from the issue's created_at, its source, its embedding's id
// and that row's xmin (store/migrations/20261124011834_search_coverage_counts.up.sql:250): each
// side's created_at, as epoch seconds, lies in its run window, its xmin is the transaction id the
// binder pairs (search_term_queue.xid, pg_current_xact_id() of the same transaction), and every
// other part is the same.
func identifierTreeSearchInputs(left, right any, binder *identifierIDBinder, windows [2]identifierTimeWindow) error {
	ls, lok := left.(string)
	rs, rok := right.(string)
	if !lok || !rok {
		return fmt.Errorf("inputs must be strings, got %T and %T", left, right)
	}
	lp, rp := strings.Split(ls, ":"), strings.Split(rs, ":")
	if len(lp) != len(rp) || len(lp) < 3 {
		return fmt.Errorf("inputs %q and %q have no common form", ls, rs)
	}
	for i, part := range []string{lp[0], rp[0]} {
		seconds, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return fmt.Errorf("created_at %q of inputs is not epoch seconds: %v", part, err)
		}
		whole, fraction := math.Modf(seconds)
		at := time.Unix(int64(whole), int64(math.Round(fraction*1e6))*int64(time.Microsecond))
		if !windows[i].contains(at) {
			return fmt.Errorf("created_at %s of inputs lies outside its run window", at.Format(time.RFC3339Nano))
		}
	}
	if _, bound := binder.match(lp[2], rp[2]); lp[2] != rp[2] && !bound {
		return fmt.Errorf("xmin %s and %s of inputs are no pair the binder holds", lp[2], rp[2])
	}
	if !slices.Equal(lp[1:2], rp[1:2]) || !slices.Equal(lp[3:], rp[3:]) {
		return fmt.Errorf("inputs %q and %q differ beyond created_at and xmin", ls, rs)
	}
	return nil
}

// identifierTreeRefusalCalls is the table in which the RefuseMerge tree test
// (identifierTreeRefusalGuardTest) records each call it makes: the journal row, the refusal the
// test stored on it (stored_reason, stored_kind), the call's kind and reason, and its answer, ""
// for nil.
const identifierTreeRefusalCalls = "identifier_tree_refuse_merge_calls"

// identifierTreeRefusalSeeds is the table in which the RefuseMerge tree test keeps a copy of each
// journal row it seeded before the kind's migration, as the migrations left it, taken before its
// run window opens. Its retries then change those rows otherwise on B than on H, so this copy is
// where the two trees' migrated rows compare; no permission covers it, so each value compares as
// stored.
const identifierTreeRefusalSeeds = "identifier_tree_refuse_merge_seeds"

// identifierTreeRefusalGuardTest is the RefuseMerge tree test (mergebot/mergebotstore/lone_cr_test.go).
const identifierTreeRefusalGuardTest = "TestRefuseMergeStoresEachLoneCRAsALineFeedAndTakesARetryOfAReasonStoredRaw"

// identifierTreeRefusalGuardRule is R4's permission for RefuseMerge's guard over a stored refusal
// that differs from a call's only in a lone CR against an LF: the second difference of spec v14
// line 38, where code without H's guard cannot record what H's records, which Verification v18
// line 146 permits as "a RefuseMerge call's recorded refusal, of the row's kind or of any kind on a
// row whose kind is empty, where B cannot record it", and line 180 names among "the guards' first
// converting write and match or skip".
const identifierTreeRefusalGuardRule = "R4 the guards' first converting write and match or skip: a RefuseMerge call's recorded refusal where B cannot record it"

// identifierTreeRefusalCall is one row of identifierTreeRefusalCalls; merge is its journal row's id.
type identifierTreeRefusalCall struct {
	merge, storedReason, storedKind, kind, reason, answer string
}

func identifierTreeRefusalCallOf(row map[string]any) identifierTreeRefusalCall {
	text := func(column string) string { s, _ := row[column].(string); return s }
	return identifierTreeRefusalCall{merge: identifierTreeScalar(row["merge_id"]), storedReason: text("stored_reason"), storedKind: text("stored_kind"),
		kind: text("kind"), reason: text("reason"), answer: text("answer")}
}

// guarded is whether the call's own inputs, the refusal the test stored on the row and the call's
// kind and reason, show the precondition under which B's guard refuses what H's takes: the two
// reasons differ as stored and are equal once each lone CR becomes LF, and the call's kind is the
// row's or the row's kind is empty. It reads no answer and no row the call left.
func (c identifierTreeRefusalCall) guarded() bool {
	return c.storedReason != c.reason && r4StringLoneCRToLF(c.storedReason) == r4StringLoneCRToLF(c.reason) &&
		(c.kind == c.storedKind || c.storedKind == "")
}

// identifierTreeCannotRecord is RefuseMerge's answer where its update takes no row
// (mergebot/mergebotstore/landing.go:117).
func identifierTreeCannotRecord(merge string) string {
	return "merge " + merge + " cannot record this refusal"
}

// identifierTreeRefusalCallsOf is side's recorded calls by their journal row's id, in call order.
func identifierTreeRefusalCallsOf(side identifierTreeSide) map[string][]identifierTreeRefusalCall {
	out := map[string][]identifierTreeRefusalCall{}
	for _, raw := range side.Dump.Tables[identifierTreeRefusalCalls].Rows {
		decoded, _ := decodeStrictJSON(raw)
		if row, ok := decoded.(map[string]any); ok {
			call := identifierTreeRefusalCallOf(row)
			out[call.merge] = append(out[call.merge], call)
		}
	}
	return out
}

// identifierTreeRefusalGuard is identifierTreeRefusalGuardRule's permissions of a pair of rows,
// given only where the call's inputs are guarded. Of a recorded call: B's answer, that its row
// cannot record the refusal, against H's nil. Of a journal row with such calls: B's refused_kind
// against H's, where B's row holds the refusal the test stored and H's the calls' reason with each
// lone CR a line feed and the calls' kind (identifierTreeRefusalGuardRow). Every other column of
// the two rows compares as before: refused_reason through the lone-CR rule, refused_at through its
// clock binding, the rest exactly.
func identifierTreeRefusalGuard(b, h identifierTreeSide) func(table, leftKey string, left, right map[string]any) []r4TablePermission {
	calls := [2]map[string][]identifierTreeRefusalCall{identifierTreeRefusalCallsOf(b), identifierTreeRefusalCallsOf(h)}
	return func(table, leftKey string, left, right map[string]any) []r4TablePermission {
		switch table {
		case identifierTreeRefusalCalls:
			call := identifierTreeRefusalCallOf(left)
			if !call.guarded() || jsonEqualExact(left["answer"], right["answer"]) {
				return nil
			}
			return []r4TablePermission{{RuleID: identifierTreeRefusalGuardRule, Location: r4TableLocation(table, leftKey, "answer"), Check: func(l, r any) error {
				if want := identifierTreeCannotRecord(call.merge); l != want || r != "" {
					return fmt.Errorf("B answers %q and H %q; the rule takes B's %q against H's nil", l, r, want)
				}
				return nil
			}}}
		case "merge_bot_merges":
			if jsonEqualExact(left["refused_kind"], right["refused_kind"]) {
				return nil
			}
			bCalls, hCalls := calls[0][identifierTreeScalar(left["id"])], calls[1][identifierTreeScalar(right["id"])]
			if !slices.ContainsFunc(bCalls, identifierTreeRefusalCall.guarded) {
				return nil
			}
			return []r4TablePermission{{RuleID: identifierTreeRefusalGuardRule, Location: r4TableLocation(table, leftKey, "refused_kind"), Check: func(any, any) error {
				return identifierTreeRefusalGuardRow(bCalls, hCalls, left, right)
			}}}
		}
		return nil
	}
}

// identifierTreeRefusalGuardRow holds a journal row's pair to the rule's outcome, from bCalls and
// hCalls, each side's calls on the row in order. Each side made the same calls. A guarded call the
// two sides answered alike made no difference and compares as recorded; at least one guarded call
// was answered otherwise, and each such call answered on B that the row cannot record it and on H
// nil, all of them with one stored refusal, kind and reason. B's row holds that stored refusal and
// kind, and H's the call's reason with each lone CR a line feed and the call's kind. A later call
// of another kind on a row whose kind was empty is guarded too, and H refuses it as B does, since
// its first call set the kind.
func identifierTreeRefusalGuardRow(bCalls, hCalls []identifierTreeRefusalCall, left, right map[string]any) error {
	if len(bCalls) != len(hCalls) {
		return fmt.Errorf("B made %d calls on the row and H %d", len(bCalls), len(hCalls))
	}
	var first *identifierTreeRefusalCall
	for i, call := range bCalls {
		other := hCalls[i]
		if call.storedReason != other.storedReason || call.storedKind != other.storedKind || call.kind != other.kind || call.reason != other.reason {
			return fmt.Errorf("call %d on the row differs: B %+v, H %+v", i+1, call, other)
		}
		if !call.guarded() || call.answer == other.answer {
			continue
		}
		if want := identifierTreeCannotRecord(call.merge); call.answer != want || other.answer != "" {
			return fmt.Errorf("guarded call %d answers %q on B and %q on H; the rule takes B's %q against H's nil", i+1, call.answer, other.answer, want)
		}
		if first == nil {
			first = &bCalls[i]
		} else if call.storedReason != first.storedReason || call.storedKind != first.storedKind || call.kind != first.kind || call.reason != first.reason {
			return fmt.Errorf("the row's guarded calls %+v and %+v differ", *first, call)
		}
	}
	if first == nil {
		return fmt.Errorf("no guarded call on the row was answered otherwise on B than on H")
	}
	if left["refused_reason"] != first.storedReason || left["refused_kind"] != first.storedKind {
		return fmt.Errorf("B's row holds the refusal %q of kind %q, not the stored %q of kind %q", left["refused_reason"], left["refused_kind"], first.storedReason, first.storedKind)
	}
	if want := r4StringLoneCRToLF(first.reason); right["refused_reason"] != want || right["refused_kind"] != first.kind {
		return fmt.Errorf("H's row holds the refusal %q of kind %q, not the call's %q of kind %q", right["refused_reason"], right["refused_kind"], want, first.kind)
	}
	return nil
}

// The window head repair rows whose stored cause differs from GitHub's new one only in a lone CR
// against a line feed, where the window's guard compares the stored cause with
// windowStoredCause(new) (delivery/window_reconcile.go:2046), which converts on H alone. In the
// (e) row H writes #44's stored cause again with its lone CR a line feed, where B finds GitHub's
// text equal to what it stored and writes nothing. In the guard row B writes GitHub's lone CR over
// the line feed stored, notifies and starts a judgement, where H finds the two equal once
// converted and skips (spec v12 line 38).
const (
	identifierTreeGuardWriteRow = "/a_refused_head_repair's_reason_stored_with_a_lone_carriage_return_is_written_again_with_a_line_feed_once/github-answers-the-lone-cr"
	identifierTreeGuardSkipRow  = "/a_refused_head_repair's_reason_stored_with_a_line_feed_is_the_reason_of_GitHub's_lone_carriage_return"
)

// identifierTreeGuardWrite takes out of facts_versions, the record the row's triggers keep of each
// transaction that updates #44's facts, the one transaction of side extra (0 B, 1 H) that the
// guard's difference explains: the transaction whose removal leaves that side's transactions the
// other's, in order, by count and by cause read with each lone CR a line feed. Its rows may hold
// nothing but their sequence, their transaction id and the side's own stored cause of #44, as
// pull_request_window_facts holds it after the run (B's raw text, H's with the line feed), in
// cause, the state reason, and causes, the whole of unread_causes. A side holding more than one
// transaction beyond the other's, or whose extra transaction holds anything else, is a difference.
// The dumps hold no notification and no judgement row the write makes.
func identifierTreeGuardWrite(extra int, b, h identifierTreeSide) func(table string, left, right []r4TableRow) ([]string, []string, string, error) {
	role := [2]string{"B", "H"}[extra]
	return func(table string, left, right []r4TableRow) ([]string, []string, string, error) {
		if table != "facts_versions" {
			return nil, nil, "", nil
		}
		sides := [2][][]r4TableRow{identifierTreeTransactions(left), identifierTreeTransactions(right)}
		more, fewer := sides[extra], sides[1-extra]
		switch {
		case len(more) == len(fewer):
			return nil, nil, "", nil
		case len(more) != len(fewer)+1:
			return nil, nil, "", fmt.Errorf("table:facts_versions %s holds %d transactions of #44's facts beside the other side's %d, and the guard's write explains one", role, len(more), len(fewer))
		}
		causes := [2]map[string]any{identifierTreeStoredCauses(b), identifierTreeStoredCauses(h)}
		state := [2]string{}
		for i := range causes {
			state[i], _ = causes[i]["state"].(string)
		}
		if !r4StringHoldsLoneCR(state[0]) || r4StringLoneCRToLF(state[0]) != state[1] {
			return nil, nil, "", fmt.Errorf("table:facts_versions the guard's write explains a cause that differs only in a lone CR against a line feed, and #44's stored causes are B %q and H %q", state[0], state[1])
		}
		var refused error
		for i := range more {
			if !identifierTreeSameTransactions(slices.Concat(more[:i], more[i+1:]), fewer) {
				continue
			}
			keys, err := identifierTreeGuardRows(more[i], role, state[extra], causes[extra])
			if err == nil {
				return [2][]string{keys, nil}[extra], [2][]string{nil, keys}[extra], role + "'s one extra write of #44's facts, the window guard's difference: it compares the stored cause with windowStoredCause of GitHub's (delivery/window_reconcile.go:2046)", nil
			}
			if refused == nil {
				refused = err
			}
		}
		if refused == nil {
			refused = fmt.Errorf("table:facts_versions no one transaction of %s's leaves its transactions of #44's facts the other side's", role)
		}
		return nil, nil, "", refused
	}
}

// identifierTreeGuardRows is the keys of tx's rows where each holds only its sequence, its
// transaction id and its side's stored cause of #44, state in cause and causes whole in causes.
func identifierTreeGuardRows(tx []r4TableRow, role, state string, causes map[string]any) ([]string, error) {
	keys := make([]string, len(tx))
	for i, row := range tx {
		for _, column := range slices.Sorted(maps.Keys(row.Columns)) {
			value := row.Columns[column]
			switch column {
			case "seq", "xid":
			case "cause":
				if value != state {
					return nil, fmt.Errorf("table:facts_versions[%s].cause %s's extra transaction writes %q where the guard's write may hold only %s's new cause %q", row.Key, role, value, role, state)
				}
			case "causes":
				if !jsonEqualExact(value, causes) {
					return nil, fmt.Errorf("table:facts_versions[%s].causes %s's extra transaction writes %v where the guard's write may hold only %s's new causes %v", row.Key, role, value, role, causes)
				}
			default:
				if value != nil {
					return nil, fmt.Errorf("table:facts_versions[%s].%s %s's extra transaction writes %v, which the guard's write does not explain", row.Key, column, role, value)
				}
			}
		}
		keys[i] = row.Key
	}
	return keys, nil
}

// identifierTreeTransactions is rows of facts_versions in sequence order, grouped by transaction.
func identifierTreeTransactions(rows []r4TableRow) [][]r4TableRow {
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, func(a, b r4TableRow) int { return identifierTreeCompareValues(a.Columns["seq"], b.Columns["seq"]) })
	var out [][]r4TableRow
	for _, row := range sorted {
		if n := len(out); n > 0 && jsonEqualExact(out[n-1][0].Columns["xid"], row.Columns["xid"]) {
			out[n-1] = append(out[n-1], row)
		} else {
			out = append(out, []r4TableRow{row})
		}
	}
	return out
}

// identifierTreeSameTransactions reports whether a and b hold as many transactions, each of as
// many rows, whose last causes match once each lone CR is read as a line feed.
func identifierTreeSameTransactions(a, b [][]r4TableRow) bool {
	cause := func(tx []r4TableRow) string {
		text, _ := tx[len(tx)-1].Columns["cause"].(string)
		return r4StringLoneCRToLF(text)
	}
	return slices.EqualFunc(a, b, func(x, y []r4TableRow) bool { return len(x) == len(y) && cause(x) == cause(y) })
}

// identifierTreeStoredCauses is unread_causes of #44's pull_request_window_facts row in side's dump.
func identifierTreeStoredCauses(side identifierTreeSide) map[string]any {
	for _, raw := range side.Dump.Tables["pull_request_window_facts"].Rows {
		decoded, _ := decodeStrictJSON(raw)
		row, _ := decoded.(map[string]any)
		if number, _ := row["number"].(json.Number); number == "44" {
			causes, _ := row["unread_causes"].(map[string]any)
			return causes
		}
	}
	return nil
}

// identifierTreeControl is a change of a side's dump the comparison must refuse, with the words its
// difference must hold; apply reports whether the sides held what the change needs. A control with
// only set changes the owner test whose name ends so alone; one with configure changes the
// comparison instead of, or beside, the dumps.
type identifierTreeControl struct {
	name      string
	want      string
	only      string
	apply     func(b, h *identifierTreeSide) bool
	configure func(cfg *identifierTreeCompareConfig)
}

var identifierTreeControls = []identifierTreeControl{
	{name: "an H row changed beyond the conversion", want: "value mismatch", apply: identifierTreeChangeRow},
	{name: "an extra H row", want: "unexpected extra row on right", apply: identifierTreeExtraRow},
	{name: "an extra H request", want: "table:" + identifierTreeRequestsTable + "[", apply: identifierTreeExtraRequest},
	{name: "an eight-column value converted where B holds no lone CR", want: "value mismatch", apply: identifierTreeConvertWithoutLoneCR},
	{name: "a run cause's time outside H's run window", want: "do not lie in their windows", apply: identifierTreeRunCauseOutsideWindow},
	{name: "a second B write in the guard row", want: "and the guard's write explains one", only: identifierTreeGuardSkipRow, apply: identifierTreeSecondGuardWrite},
	{name: "a B write of another value in the guard row", want: "where the guard's write may hold only B's new cause", only: identifierTreeGuardSkipRow, apply: identifierTreeOtherGuardWrite},
	// identifierTreeRefusalGuardRule taken out, B's guarded row changed in another column, and the
	// guarded calls' reason made to differ from the stored one beyond its line endings while every
	// row they left stays as it is.
	{name: "the refusal guard's permission removed", want: ".refused_kind value mismatch", only: identifierTreeRefusalGuardTest,
		apply: identifierTreeHoldsGuardedRefusal, configure: identifierTreeWithoutRule(identifierTreeRefusalGuardRule)},
	{name: "a B row changed in another column under a guarded call", want: ".action value mismatch", only: identifierTreeRefusalGuardTest,
		apply: identifierTreeGuardedRowChanged},
	{name: "a call whose reason differs from the stored one beyond its line endings", want: ".refused_kind value mismatch", only: identifierTreeRefusalGuardTest,
		apply: identifierTreeUnguardedCalls},
	// The tell's time on a departure, merge_bot_staging_left.told_at, out of H's run window, on H's
	// departure alone, or on a second departure of H's; and a time the RefuseMerge tree test's own
	// migrations wrote moved into H's run window.
	{name: "a departure's told_at outside H's run window", want: ".told_at generated times", apply: identifierTreeToldAtOutsideWindow},
	{name: "a departure told on H alone", want: ".told_at", apply: identifierTreeToldOnHAlone},
	{name: "a second told departure on H", want: "table:merge_bot_staging_left[", apply: identifierTreeSecondToldDeparture},
	{name: "a time the test's own migrations wrote inside H's run window", want: ".applied_at generated times", only: identifierTreeRefusalGuardTest,
		apply: identifierTreeMigrationTimeInsideWindow},
	{name: "a migrated seeded row whose reason H holds with its lone CR a line feed", want: ".refused_reason value mismatch", only: identifierTreeRefusalGuardTest,
		apply: identifierTreeSeedReasonConverted},
}

// identifierTreeLastVersion is the facts_versions row of the highest sequence among rows.
func identifierTreeLastVersion(rows []map[string]any) map[string]any {
	var last map[string]any
	for _, row := range rows {
		if last == nil || identifierTreeCompareValues(row["seq"], last["seq"]) > 0 {
			last = row
		}
	}
	return last
}

// identifierTreeSecondGuardWrite gives B one more transaction of #44's facts: a copy of its last
// facts_versions row under a new sequence and transaction id.
func identifierTreeSecondGuardWrite(b, _ *identifierTreeSide) bool {
	return identifierTreeEditRows(b, "facts_versions", func(rows []map[string]any) ([]map[string]any, bool) {
		last := identifierTreeLastVersion(rows)
		if last == nil {
			return rows, false
		}
		extra := maps.Clone(last)
		for _, column := range []string{"seq", "xid"} {
			n, err := strconv.ParseInt(identifierTreeScalar(last[column]), 10, 64)
			if err != nil {
				return rows, false
			}
			extra[column] = json.Number(strconv.FormatInt(n+1000, 10))
		}
		return append(rows, extra), true
	})
}

// identifierTreeOtherGuardWrite makes B's last transaction of #44's facts write a cause other than
// the one B stored.
func identifierTreeOtherGuardWrite(b, _ *identifierTreeSide) bool {
	return identifierTreeEditRows(b, "facts_versions", func(rows []map[string]any) ([]map[string]any, bool) {
		last := identifierTreeLastVersion(rows)
		text, ok := last["cause"].(string)
		if !ok {
			return rows, false
		}
		last["cause"] = text + " (another value)"
		return rows, true
	})
}

// identifierTreeEditRows decodes each row of table of h's dump, lets edit change them, and keeps
// what edit returns; edit answers whether it changed one.
func identifierTreeEditRows(h *identifierTreeSide, table string, edit func(rows []map[string]any) ([]map[string]any, bool)) bool {
	dumped, ok := h.Dump.Tables[table]
	if !ok {
		return false
	}
	rows := make([]map[string]any, len(dumped.Rows))
	for i, raw := range dumped.Rows {
		decoded, err := decodeStrictJSON(raw)
		if rows[i], ok = decoded.(map[string]any); err != nil || !ok {
			return false
		}
	}
	rows, changed := edit(rows)
	if !changed {
		return false
	}
	tables := maps.Clone(h.Dump.Tables)
	dumped.Rows = make([]json.RawMessage, len(rows))
	for i, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			return false
		}
		dumped.Rows[i] = encoded
	}
	tables[table] = dumped
	h.Dump.Tables = tables
	return true
}

// identifierTreeChangeRow changes a text value, one no schema default writes, of a row the test
// wrote, of a table keyed by values the test gives.
func identifierTreeChangeRow(_, h *identifierTreeSide) bool {
	for _, table := range []string{"delivery_pull_requests", "merge_bot_staging_left", "merge_window_code_owners"} {
		dumped := h.Dump.Tables[table]
		if identifierTreeEditRows(h, table, func(rows []map[string]any) ([]map[string]any, bool) {
			for _, row := range rows {
				for _, column := range slices.Sorted(maps.Keys(row)) {
					c := dumped.Columns[column]
					if text, ok := row[column].(string); ok && c.Type == "text" && c.Default == "" && !slices.Contains(dumped.PrimaryKey, column) &&
						!slices.Contains(identifierTreeOwnerLoneCRColumns, table+"."+column) {
						row[column] = text + " (changed)"
						return rows, true
					}
				}
			}
			return rows, false
		}) {
			return true
		}
	}
	return false
}

// identifierTreeExtraRow adds a copy of a row the test wrote, under another text key.
func identifierTreeExtraRow(_, h *identifierTreeSide) bool {
	for _, table := range []string{"delivery_pull_requests", "merge_window_code_owners", "pull_request_window_facts"} {
		dumped := h.Dump.Tables[table]
		if identifierTreeEditRows(h, table, func(rows []map[string]any) ([]map[string]any, bool) {
			for _, row := range rows {
				extra := maps.Clone(row)
				for _, column := range dumped.PrimaryKey {
					if text, ok := extra[column].(string); ok && dumped.Columns[column].Type == "text" {
						extra[column] = text + "-extra"
						return append(rows, extra), true
					}
				}
			}
			return rows, false
		}) {
			return true
		}
	}
	return false
}

func identifierTreeExtraRequest(_, h *identifierTreeSide) bool {
	for i := len(h.Requests) - 1; i >= 0; i-- {
		if h.Requests[i].Method != "" {
			extra := h.Requests[i]
			extra.EscapedPath += "/extra"
			h.Requests = append(slices.Clone(h.Requests), extra)
			return true
		}
	}
	return false
}

// identifierTreeConvertWithoutLoneCR writes, in an eight-column value whose B holds a carriage
// return but no lone one, each carriage return of H's as a line feed.
func identifierTreeConvertWithoutLoneCR(b, h *identifierTreeSide) bool {
	for _, store := range identifierTreeOwnerLoneCRColumns {
		table, column, _ := strings.Cut(store, ".")
		held := map[string]bool{}
		if dumped, ok := b.Dump.Tables[table]; ok {
			for _, raw := range dumped.Rows {
				decoded, _ := decodeStrictJSON(raw)
				row, _ := decoded.(map[string]any)
				if text, ok := row[column].(string); ok && strings.Contains(text, "\r") && !r4StringHoldsLoneCR(text) {
					held[text] = true
				}
			}
		}
		if identifierTreeEditRows(h, table, func(rows []map[string]any) ([]map[string]any, bool) {
			for _, row := range rows {
				if text, ok := row[column].(string); ok && held[text] {
					row[column] = strings.ReplaceAll(text, "\r", "\n")
					return rows, true
				}
			}
			return rows, false
		}) {
			return true
		}
	}
	return false
}

// identifierTreeRunCauseOutsideWindow moves the time of a run cause H recorded to an hour before
// H's run window.
func identifierTreeRunCauseOutsideWindow(_, h *identifierTreeSide) bool {
	before := h.Dump.WindowStart.Add(-time.Hour).Format(time.RFC3339Nano)
	return identifierTreeEditRows(h, "merge_bot_run_causes", func(rows []map[string]any) ([]map[string]any, bool) {
		for _, row := range rows {
			if _, ok := row["at"].(string); ok {
				row["at"] = before
				return rows, true
			}
		}
		return rows, false
	})
}

// runIdentifierTreeControls runs each control, as a subtest, on the first pair of names, in their
// order, that compares equal and holds what the control changes: the change must make the
// comparison fail, naming what changed. A control no equal pair can take is a failure.
func runIdentifierTreeControls(t *testing.T, names []string, pair func(name string) ([2]identifierTreeSide, error)) {
	t.Helper()
	runIdentifierTreeControlList(t, identifierTreeControls, names, pair)
}

// runIdentifierTreeControlList is runIdentifierTreeControls over controls.
func runIdentifierTreeControlList(t *testing.T, controls []identifierTreeControl, names []string, pair func(name string) ([2]identifierTreeSide, error)) {
	t.Helper()
	for _, control := range controls {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			for _, name := range names {
				if !strings.HasSuffix(name, control.only) {
					continue
				}
				sides, err := pair(name)
				if err != nil || !compareIdentifierTreeDumps(sides[0], sides[1], identifierTreeOwnerConfig(name, sides[0], sides[1])).Equal {
					continue
				}
				b, h := sides[0], sides[1]
				if !control.apply(&b, &h) {
					continue
				}
				cfg := identifierTreeOwnerConfig(name, b, h)
				cfg.Control = true
				if control.configure != nil {
					control.configure(&cfg)
				}
				res := compareIdentifierTreeDumps(b, h, cfg)
				t.Logf("control on %s: equal=%t differences:\n  %s", name, res.Equal, strings.Join(res.Differences, "\n  "))
				if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.Contains(d, control.want) }) {
					t.Fatalf("on %s the control compared equal=%t without a difference naming %q", name, res.Equal, control.want)
				}
				return
			}
			t.Fatal("no owner dump that compares equal holds what the control changes")
		})
	}
}

// Each control's change of a synthetic owner dump that compares equal to the other side's makes
// the comparison fail, naming what changed. The dumps are written here, so the controls need no
// owner test's run; TestIdentifierTreeDumpsCompareBToH runs them on the owner tests' dumps. The
// merge journal's controls run on the synthetic journal alone.
func TestIdentifierTreeComparisonControls(t *testing.T) {
	t.Parallel()
	pairs := identifierTreeSyntheticPairs(t)
	names := slices.Sorted(maps.Keys(pairs))
	for _, name := range names {
		sides := pairs[name]
		res := compareIdentifierTreeDumps(sides[0], sides[1], identifierTreeOwnerConfig(name, sides[0], sides[1]))
		kinds := map[string]int{}
		for _, binding := range res.Bindings {
			kinds[binding.Kind]++
		}
		t.Logf("synthetic %s equal=%t bindings=%v", name, res.Equal, kinds)
		if !res.Equal {
			t.Fatalf("the synthetic dumps of %s differ:\n  %s", name, strings.Join(res.Differences, "\n  "))
		}
	}
	runIdentifierTreeControls(t, names, func(name string) ([2]identifierTreeSide, error) { return pairs[name], nil })
	runIdentifierTreeControlList(t, identifierTreeMergeJournalControls, []string{identifierTreeSyntheticMergeJournal},
		func(name string) ([2]identifierTreeSide, error) { return pairs[name], nil })
}

// identifierTreeSyntheticRefusalGuard names the synthetic pair of the RefuseMerge tree test: a row
// whose empty-kind refusal stored with a lone CR B's guard refuses to take a call's same reason with
// a line feed, twice, where H's takes it once and again, and a row whose refusal stored the same
// way both take as given, each call recorded beside its rows.
const identifierTreeSyntheticRefusalGuard = "synthetic/" + identifierTreeRefusalGuardTest

// identifierTreeGuardedEmptyKind is whether call is guarded on a row whose kind is empty, where H's
// row takes the call's kind and B's keeps none.
func identifierTreeGuardedEmptyKind(call identifierTreeRefusalCall) bool {
	return call.guarded() && call.storedKind == "" && call.kind != ""
}

// identifierTreeHoldsGuardedRefusal is whether b recorded a guarded call on a row whose kind is
// empty.
func identifierTreeHoldsGuardedRefusal(b, _ *identifierTreeSide) bool {
	for _, calls := range identifierTreeRefusalCallsOf(*b) {
		if slices.ContainsFunc(calls, identifierTreeGuardedEmptyKind) {
			return true
		}
	}
	return false
}

// identifierTreeWithoutRule takes the pair permissions of rule out of a comparison.
func identifierTreeWithoutRule(rule string) func(*identifierTreeCompareConfig) {
	return func(cfg *identifierTreeCompareConfig) {
		pairs := cfg.PairPermissions
		cfg.PairPermissions = func(table, leftKey string, left, right map[string]any) []r4TablePermission {
			return slices.DeleteFunc(pairs(table, leftKey, left, right), func(p r4TablePermission) bool { return p.RuleID == rule })
		}
	}
}

// identifierTreeGuardedRowChanged changes the action of a merge_bot_merges row of B's with a
// guarded call on it whose kind was empty.
func identifierTreeGuardedRowChanged(b, _ *identifierTreeSide) bool {
	calls := identifierTreeRefusalCallsOf(*b)
	return identifierTreeEditRows(b, "merge_bot_merges", func(rows []map[string]any) ([]map[string]any, bool) {
		for _, row := range rows {
			if action, ok := row["action"].(string); ok && slices.ContainsFunc(calls[identifierTreeScalar(row["id"])], identifierTreeGuardedEmptyKind) {
				row["action"] = action + " (changed)"
				return rows, true
			}
		}
		return rows, false
	})
}

// identifierTreeUnguardedCalls gives each guarded call of either side a reason with more words
// than the stored one, so its inputs no longer hold the precondition, and leaves every other row.
func identifierTreeUnguardedCalls(b, h *identifierTreeSide) bool {
	changed := 0
	for _, side := range []*identifierTreeSide{b, h} {
		if identifierTreeEditRows(side, identifierTreeRefusalCalls, func(rows []map[string]any) ([]map[string]any, bool) {
			edited := false
			for _, row := range rows {
				if identifierTreeRefusalCallOf(row).guarded() {
					row["reason"] = row["reason"].(string) + " Read its run."
					edited = true
				}
			}
			return rows, edited
		}) {
			changed++
		}
	}
	return changed == 2
}

// identifierTreeToldAtOutsideWindow moves the told_at of a departure of H's that holds one to an
// hour before H's run window.
func identifierTreeToldAtOutsideWindow(_, h *identifierTreeSide) bool {
	before := h.Dump.WindowStart.Add(-time.Hour).Format(time.RFC3339Nano)
	return identifierTreeEditRows(h, "merge_bot_staging_left", func(rows []map[string]any) ([]map[string]any, bool) {
		for _, row := range rows {
			if _, ok := row["told_at"].(string); ok {
				row["told_at"] = before
				return rows, true
			}
		}
		return rows, false
	})
}

// identifierTreeToldOnHAlone takes the told_at off a departure of B's that holds one, so H's same
// departure alone was told.
func identifierTreeToldOnHAlone(b, _ *identifierTreeSide) bool {
	return identifierTreeEditRows(b, "merge_bot_staging_left", func(rows []map[string]any) ([]map[string]any, bool) {
		for _, row := range rows {
			if _, ok := row["told_at"].(string); ok {
				row["told_at"] = nil
				return rows, true
			}
		}
		return rows, false
	})
}

// identifierTreeSecondToldDeparture gives H a copy of one of its told departures, of another pull
// request, so H told one departure more than B.
func identifierTreeSecondToldDeparture(_, h *identifierTreeSide) bool {
	return identifierTreeEditRows(h, "merge_bot_staging_left", func(rows []map[string]any) ([]map[string]any, bool) {
		for _, row := range rows {
			if _, ok := row["told_at"].(string); !ok {
				continue
			}
			number, err := strconv.ParseInt(identifierTreeScalar(row["number"]), 10, 64)
			if err != nil {
				return rows, false
			}
			second := maps.Clone(row)
			second["number"] = json.Number(strconv.FormatInt(number+100, 10))
			return append(rows, second), true
		}
		return rows, false
	})
}

// identifierTreeMigrationTimeInsideWindow moves the applied_at of a migration H's database ran to
// a second after H's run window opened.
func identifierTreeMigrationTimeInsideWindow(_, h *identifierTreeSide) bool {
	inside := h.Dump.WindowStart.Add(time.Second).Format(time.RFC3339Nano)
	return identifierTreeEditRows(h, "schema_migrations", func(rows []map[string]any) ([]map[string]any, bool) {
		if len(rows) == 0 {
			return rows, false
		}
		rows[len(rows)-1]["applied_at"] = inside
		return rows, true
	})
}

// identifierTreeSeedReasonConverted writes each lone carriage return of the reason of one of H's
// migrated seeded rows, in identifierTreeRefusalSeeds, as a line feed.
func identifierTreeSeedReasonConverted(_, h *identifierTreeSide) bool {
	return identifierTreeEditRows(h, identifierTreeRefusalSeeds, func(rows []map[string]any) ([]map[string]any, bool) {
		for _, row := range rows {
			if reason, ok := row["refused_reason"].(string); ok && r4StringHoldsLoneCR(reason) {
				row["refused_reason"] = r4StringLoneCRToLF(reason)
				return rows, true
			}
		}
		return rows, false
	})
}

// identifierTreeSyntheticMergeJournal names the synthetic pair of the merge journal: a merge the
// bot refused and posted the failure of, and a stack of two layers it confirmed, each time minted
// in its own side's run.
const identifierTreeSyntheticMergeJournal = "synthetic/merge-journal"

// identifierTreeMergeJournalControls move one of the journal's minted times of H's run out of
// H's run window, or give H's layer a landing time B's lacks: each must fail, naming the place.
var identifierTreeMergeJournalControls = []identifierTreeControl{
	{name: "a refusal's time outside H's run window", want: ".refused_at generated times", apply: identifierTreeMergeTimeOutsideWindow("refused_at")},
	{name: "a failure post's time outside H's run window", want: ".failure_posted_at generated times", apply: identifierTreeMergeTimeOutsideWindow("failure_posted_at")},
	{name: "a layer's landing time outside H's run window", want: ".layers[0].landed_at generated times", apply: identifierTreeLandedAt(func(h *identifierTreeSide, layer map[string]any) bool {
		if _, ok := layer["landed_at"]; !ok {
			return false
		}
		layer["landed_at"] = h.Dump.WindowStart.Add(-time.Hour).Format(time.RFC3339Nano)
		return true
	})},
	{name: "a landing time on H's layer alone", want: ".layers[0].landed_at", apply: identifierTreeLandedAt(func(h *identifierTreeSide, layer map[string]any) bool {
		if _, ok := layer["landed_at"]; ok {
			return false
		}
		layer["landed_at"] = h.Dump.WindowStart.Add(time.Minute).Format(time.RFC3339Nano)
		return true
	})},
}

// identifierTreeMergeTimeOutsideWindow moves column of a merge_bot_merges row of H's that holds
// one to an hour before H's run window.
func identifierTreeMergeTimeOutsideWindow(column string) func(_, h *identifierTreeSide) bool {
	return func(_, h *identifierTreeSide) bool {
		before := h.Dump.WindowStart.Add(-time.Hour).Format(time.RFC3339Nano)
		return identifierTreeEditRows(h, "merge_bot_merges", func(rows []map[string]any) ([]map[string]any, bool) {
			for _, row := range rows {
				if _, ok := row[column].(string); ok {
					row[column] = before
					return rows, true
				}
			}
			return rows, false
		})
	}
}

// identifierTreeLandedAt lets edit change the first layer of a merge_bot_merges row of H's, and
// reports whether it did.
func identifierTreeLandedAt(edit func(h *identifierTreeSide, layer map[string]any) bool) func(_, h *identifierTreeSide) bool {
	return func(_, h *identifierTreeSide) bool {
		return identifierTreeEditRows(h, "merge_bot_merges", func(rows []map[string]any) ([]map[string]any, bool) {
			for _, row := range rows {
				layers, _ := row["layers"].([]any)
				if len(layers) == 0 {
					continue
				}
				if layer, ok := layers[0].(map[string]any); ok && edit(h, layer) {
					return rows, true
				}
			}
			return rows, false
		})
	}
}

// identifierTreeSyntheticPairs are B's and H's dumps of four owner tests, B's run an hour before
// H's, each pair equal under the owner comparison: one whose rows and stand-in exchanges hold run
// times, a token mint and its expiry, and a stored text whose lone CR H keeps as a line feed; the
// window head repair's guard row, where B writes #44's facts once more than H; the merge journal,
// whose refusal, failure post and layer landing times each run mints; and the RefuseMerge tree
// test's guarded row (identifierTreeSyntheticRefusalGuard).
func identifierTreeSyntheticPairs(t *testing.T) map[string][2]identifierTreeSide {
	t.Helper()
	text := storetest.DatabaseColumn{Type: "text"}
	bigint := storetest.DatabaseColumn{Type: "bigint"}
	jsonb := storetest.DatabaseColumn{Type: "jsonb"}
	timestamptz := storetest.DatabaseColumn{Type: "timestamp with time zone"}
	table := func(primaryKey []string, columns map[string]storetest.DatabaseColumn, rows ...map[string]any) storetest.DatabaseTable {
		dumped := storetest.DatabaseTable{Kind: "r", PrimaryKey: primaryKey, Columns: columns}
		for _, row := range rows {
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			dumped.Rows = append(dumped.Rows, raw)
		}
		return dumped
	}
	starts := map[string]time.Time{"B": time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), "H": time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC)}
	dump := func(role string, tables map[string]storetest.DatabaseTable) storetest.DatabaseDump {
		return storetest.DatabaseDump{WindowStart: starts[role], WindowEnd: starts[role].Add(5 * time.Minute), Tables: tables}
	}
	at := func(role string, offset time.Duration) string {
		return starts[role].Add(offset).Format(time.RFC3339Nano)
	}

	ownerRows := func(role string) identifierTreeSide {
		reason := "GitHub refused the read: 404\rNot Found"
		if role == "H" {
			reason = r4StringLoneCRToLF(reason)
		}
		return identifierTreeSide{
			Role: role,
			Dump: dump(role, map[string]storetest.DatabaseTable{
				"delivery_pull_requests": table([]string{"repo", "number"},
					map[string]storetest.DatabaseColumn{"repo": text, "number": bigint, "head_sha": text, "unfetchable_reason": text, "unfetchable_at": timestamptz},
					map[string]any{"repo": "octo/widgets", "number": 7, "head_sha": "4f2c1e0", "unfetchable_reason": "GitHub refused the read: 502\r\nBad Gateway", "unfetchable_at": at(role, time.Minute+123456*time.Microsecond)},
					map[string]any{"repo": "octo/widgets", "number": 8, "head_sha": "9b0d3a7", "unfetchable_reason": reason, "unfetchable_at": at(role, 2*time.Minute)},
				),
				"merge_bot_run_causes": table([]string{"repo", "number"},
					map[string]storetest.DatabaseColumn{"repo": text, "number": bigint, "cause": text, "at": timestamptz},
					map[string]any{"repo": "octo/widgets", "number": 7, "cause": "the staging build failed", "at": at(role, 3*time.Minute)},
				),
			}),
			Requests: []githubtest.Exchange{
				{Server: 1, Method: "POST", EscapedPath: "/app/installations/11/access_tokens", Status: 201,
					ResponseBody: []byte(`{"token":"ghs_standin","expires_at":"` + starts[role].Add(time.Hour+time.Minute).Format(time.RFC3339) + `"}`)},
				{Server: 1, Method: "GET", EscapedPath: "/repos/octo/widgets/pulls/7", Headers: http.Header{"Authorization": {"token ghs_standin"}}, Status: 200,
					ResponseBody: []byte(`{"number":7,"head":{"sha":"4f2c1e0"}}`)},
			},
		}
	}

	guardRow := func(role string) identifierTreeSide {
		stored := "the head repair was refused: 403\nForbidden"
		written := "the head repair was refused: 403\rForbidden"
		version := func(seq, xid int, cause string) map[string]any {
			return map[string]any{"seq": seq, "xid": xid, "cause": cause, "causes": map[string]any{"state": cause}}
		}
		versions, final := []map[string]any{version(1, 9001, stored)}, stored
		if role == "B" {
			versions, final = []map[string]any{version(1, 7001, stored), version(2, 7002, written)}, written
		}
		return identifierTreeSide{
			Role: role,
			Dump: dump(role, map[string]storetest.DatabaseTable{
				"pull_request_window_facts": table([]string{"repo", "number"},
					map[string]storetest.DatabaseColumn{"repo": text, "number": bigint, "unread_causes": jsonb},
					map[string]any{"repo": "octo/widgets", "number": 44, "unread_causes": map[string]any{"state": final}},
				),
				"facts_versions": table([]string{"seq"},
					map[string]storetest.DatabaseColumn{"seq": {Type: "bigint", Default: "nextval('facts_versions_seq_seq'::regclass)"}, "xid": bigint, "cause": text, "causes": jsonb},
					versions...,
				),
			}),
		}
	}

	mergeJournal := func(role string) identifierTreeSide {
		layer := func(number int, head, commit string, landed time.Duration) map[string]any {
			out := map[string]any{"number": number, "head": head, "commit": commit}
			if landed > 0 {
				out["landed_at"] = at(role, landed)
			}
			return out
		}
		return identifierTreeSide{
			Role: role,
			Dump: dump(role, map[string]storetest.DatabaseTable{
				"merge_bot_merges": table([]string{"id"},
					map[string]storetest.DatabaseColumn{"id": {Type: "bigint", Identity: "a"}, "action": text, "refused_kind": text, "refused_reason": text,
						"confirmed_at": timestamptz, "refused_at": timestamptz, "failure_posted_at": timestamptz, "layers": jsonb},
					map[string]any{"id": 1, "action": "failure_posted", "refused_kind": "github_refused", "refused_reason": "GitHub refused the merge of #7: 405 Base branch was modified",
						"confirmed_at": nil, "refused_at": at(role, 2*time.Minute), "failure_posted_at": at(role, 3*time.Minute), "layers": []any{layer(7, "4f2c1e0", "", 0)}},
					map[string]any{"id": 2, "action": "confirmed", "refused_kind": "", "refused_reason": "", "confirmed_at": at(role, 4*time.Minute+2*time.Second),
						"refused_at": nil, "failure_posted_at": nil,
						"layers": []any{layer(8, "9b0d3a7", "1e4f0a2", 4*time.Minute), layer(9, "77c1d05", "2b6e9c4", 4*time.Minute+time.Second)}},
				),
			}),
		}
	}

	refusalGuard := func(role string) identifierTreeSide {
		stored := "GitHub refused the merge of #7: status 405: Required status check \"pr-title\"\ris failing."
		retry := r4StringLoneCRToLF(stored)
		kind, reason, answer, given := "", stored, identifierTreeCannotRecord("1"), stored
		if role == "H" {
			kind, reason, answer, given = mergebot.RefusedByGitHub, retry, "", retry
		}
		call := func(n, merge int, storedKind, kind, reason, answer string) map[string]any {
			return map[string]any{"call": n, "merge_id": merge, "stored_reason": stored, "stored_kind": storedKind, "kind": kind, "reason": reason, "answer": answer}
		}
		return identifierTreeSide{
			Role: role,
			Dump: dump(role, map[string]storetest.DatabaseTable{
				"merge_bot_merges": table([]string{"id"},
					map[string]storetest.DatabaseColumn{"id": {Type: "bigint", Identity: "a"}, "action": text, "refused_kind": text, "refused_reason": text,
						"refused_at": timestamptz, "layers": jsonb},
					map[string]any{"id": 1, "action": "success_posted", "refused_kind": kind, "refused_reason": reason, "refused_at": nil,
						"layers": []any{map[string]any{"number": 1, "head": "head-1", "commit": ""}}},
					map[string]any{"id": 2, "action": "success_posted", "refused_kind": mergebot.RefusedByGitHub, "refused_reason": given, "refused_at": nil,
						"layers": []any{map[string]any{"number": 2, "head": "head-2", "commit": ""}}},
				),
				identifierTreeRefusalCalls: table([]string{"call"},
					map[string]storetest.DatabaseColumn{"call": {Type: "bigint", Identity: "a"}, "merge_id": {Type: "bigint", References: "merge_bot_merges.id"},
						"stored_reason": text, "stored_kind": text, "kind": text, "reason": text, "answer": text},
					call(1, 1, "", mergebot.RefusedByGitHub, retry, answer),
					call(2, 1, "", mergebot.RefusedByGitHub, retry, answer),
					call(3, 1, "", mergebot.RefusedStackMergeFailed, retry, identifierTreeCannotRecord("1")),
					call(4, 2, mergebot.RefusedByGitHub, mergebot.RefusedByGitHub, stored, ""),
				),
				identifierTreeRefusalSeeds: table([]string{"id"},
					map[string]storetest.DatabaseColumn{"id": {Type: "bigint", References: "merge_bot_merges.id"}, "refused_kind": text, "refused_reason": text,
						"refused_at": timestamptz, "layers": jsonb},
					map[string]any{"id": 1, "refused_kind": "", "refused_reason": stored, "refused_at": nil,
						"layers": []any{map[string]any{"number": 1, "head": "head-1", "commit": ""}}},
					map[string]any{"id": 2, "refused_kind": mergebot.RefusedByGitHub, "refused_reason": stored, "refused_at": nil,
						"layers": []any{map[string]any{"number": 2, "head": "head-2", "commit": ""}}},
				),
				"schema_migrations": table([]string{"version"},
					map[string]storetest.DatabaseColumn{"version": bigint, "applied_at": {Type: "timestamp with time zone", Default: "now()"}, "name": text},
					map[string]any{"version": 20261221001222, "applied_at": at(role, -time.Minute), "name": "20261221001222_meaning_vectors_fill_progress_at.up.sql"},
				),
			}),
		}
	}

	departureTell := func(role string) identifierTreeSide {
		return identifierTreeSide{
			Role: role,
			Dump: dump(role, map[string]storetest.DatabaseTable{
				"merge_bot_staging_left": table([]string{"repo", "number"},
					map[string]storetest.DatabaseColumn{"repo": text, "number": bigint, "test": text, "told_at": timestamptz},
					map[string]any{"repo": "acme/widgets", "number": 1, "test": "#1's merge squash-1-of-1 is not one commit on base", "told_at": at(role, 2*time.Minute)},
				),
			}),
		}
	}

	return map[string][2]identifierTreeSide{
		"synthetic/owner-rows": {ownerRows("B"), ownerRows("H")},
		"synthetic/TestWindowReconcileRecordsAndLogsEachUnreadCause" + identifierTreeGuardSkipRow: {guardRow("B"), guardRow("H")},
		identifierTreeSyntheticMergeJournal: {mergeJournal("B"), mergeJournal("H")},
		identifierTreeSyntheticRefusalGuard: {refusalGuard("B"), refusalGuard("H")},
		"synthetic/departure-tell":          {departureTell("B"), departureTell("H")},
	}
}
