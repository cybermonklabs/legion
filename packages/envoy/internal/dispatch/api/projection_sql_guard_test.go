package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus/censustest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var anchorKeysOutsideTheTuple = []string{"block_id", "orphaned", "quote"}

type sqlProjectionFinding struct {
	table  string
	clause string
	held   bool
}

type sqlDynamicAccount struct {
	kind    string
	command string
	operand string
}

type sqlProjectionReport struct {
	writes          []sqlProjectionFinding
	dynamicResolved []sqlDynamicAccount
	unresolved      []string
}

func inspectSQLForProjectionWrites(sql string) (sqlProjectionReport, error) {
	columns := censustest.ProjectedColumns()
	var out sqlProjectionReport
	err := eventidtest.Walk(sql, eventidtest.Visitor{
		SQLNode: func(kind string, body json.RawMessage, statement string, _ int) error {
			switch kind {
			case "InsertStmt":
				if table, ok := projectedTargetRelation(body, "relation", columns); ok {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "insert into " + table, held: true})
				}
			case "DeleteStmt":
				if table, ok := projectedTargetRelation(body, "relation", columns); ok {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "delete from " + table, held: true})
				}
			case "TruncateStmt":
				fields, ok := eventidtest.ObjectFields(body)
				if !ok {
					return nil
				}
				relations, _ := eventidtest.RawList(fields["relations"])
				for _, rel := range relations {
					if table, ok := projectedRangeVar(rel, columns); ok {
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "truncate " + table, held: true})
					}
				}
			case "CopyStmt":
				fields, ok := eventidtest.ObjectFields(body)
				if !ok || string(fields["is_from"]) != "true" {
					return nil
				}
				if table, ok := projectedRangeVar(fields["relation"], columns); ok {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "copy " + table + " from", held: true})
				}
			case "UpdateStmt":
				fields, ok := eventidtest.ObjectFields(body)
				if !ok {
					return nil
				}
				if table, ok := projectedRangeVar(fields["relation"], columns); ok {
					clause, held := classifyUpdateTargets(table, fields["relation"], fields["targetList"], columns)
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: clause, held: held})
				}
			case "MergeStmt":
				fields, ok := eventidtest.ObjectFields(body)
				if !ok {
					return nil
				}
				table, ok := projectedRangeVar(fields["relation"], columns)
				if !ok {
					return nil
				}
				clauses, ok := eventidtest.RawList(fields["mergeWhenClauses"])
				if !ok || len(clauses) == 0 {
					out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unreadable actions", held: true})
					return nil
				}
				for _, item := range clauses {
					clauseBody, ok := eventidtest.NamedNode(item, "MergeWhenClause")
					if !ok {
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unreadable clause", held: true})
						continue
					}
					action, ok := eventidtest.ObjectFields(clauseBody)
					if !ok {
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unreadable clause", held: true})
						continue
					}
					switch eventidtest.RawString(action["commandType"]) {
					case "CMD_INSERT":
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge insert into " + table, held: true})
					case "CMD_DELETE":
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge delete from " + table, held: true})
					case "CMD_UPDATE":
						clause, held := classifyUpdateTargets(table, fields["relation"], action["targetList"], columns)
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge " + clause, held: held})
					case "CMD_NOTHING":
					default:
						out.writes = append(out.writes, sqlProjectionFinding{table: table, clause: "merge into " + table + " with unrecognized action", held: true})
					}
				}
			}
			return nil
		},
		DynamicSQL: func(event eventidtest.DynamicEvent) error {
			if account, ok := matchVerifiedTextTreeDDL(event); ok {
				out.dynamicResolved = append(out.dynamicResolved, account)
				return nil
			}
			detail := event.Reason
			if event.Query != "" {
				detail += ": " + compactSQL(event.Query)
			} else if event.Statement != "" {
				detail += ": " + compactSQL(event.Statement)
			}
			out.unresolved = append(out.unresolved, detail)
			return nil
		},
	})
	return out, err
}

func projectedTargetRelation(body json.RawMessage, field string, columns map[string]map[string]string) (string, bool) {
	fields, ok := eventidtest.ObjectFields(body)
	if !ok {
		return "", false
	}
	return projectedRangeVar(fields[field], columns)
}

func projectedRangeVar(raw json.RawMessage, columns map[string]map[string]string) (string, bool) {
	rel, ok := eventidtest.RelationFields(raw)
	if !ok {
		return "", false
	}
	schema := eventidtest.RawString(rel["schemaname"])
	if schema != "" && schema != "public" {
		return "", false
	}
	name := eventidtest.RawString(rel["relname"])
	if _, ok := columns[name]; !ok {
		return "", false
	}
	return name, true
}

func classifyUpdateTargets(table string, relation, raw json.RawMessage, columns map[string]map[string]string) (string, bool) {
	qualifier := table
	if rel, ok := eventidtest.RelationFields(relation); ok {
		if alias, ok := eventidtest.ObjectFields(rel["alias"]); ok {
			qualifier = eventidtest.RawString(alias["aliasname"])
		}
	}
	targets, ok := eventidtest.RawList(raw)
	if !ok || len(targets) == 0 {
		return "update " + table + ", whose set list the parser could not read", true
	}
	tableCols := columns[table]
	named := make([]string, 0, len(targets))
	held := false
	for _, item := range targets {
		body, ok := eventidtest.NamedNode(item, "ResTarget")
		if !ok {
			named = append(named, "unreadable target")
			held = true
			continue
		}
		tf, ok := eventidtest.ObjectFields(body)
		if !ok {
			named = append(named, "unreadable target")
			held = true
			continue
		}
		col := eventidtest.RawString(tf["name"])
		if col == "" {
			named = append(named, "unnamed target")
			held = true
			continue
		}
		_, hasIndirection := tf["indirection"]
		_, isMultiAssign := eventidtest.NamedNode(tf["val"], "MultiAssignRef")
		states, projected := tableCols[col]
		switch {
		case table == "comments" && col == "anchor" && !hasIndirection && !isMultiAssign:
			write, projects := classifyAnchorValue(tf["val"], tableCols["anchor"], qualifier)
			named = append(named, write)
			held = held || projects
		case projected:
			named = append(named, col+" ("+states+")")
			held = true
		default:
			named = append(named, col)
		}
	}
	return "update " + table + " setting " + strings.Join(named, ", "), held
}

func classifyAnchorValue(val json.RawMessage, states, qualifier string) (string, bool) {
	keys, ok := anchorJSONBSetKeys(val, qualifier)
	if !ok || len(keys) == 0 {
		return "anchor (" + states + ")", true
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	named := "the anchor's " + strings.Join(keys, " and ") + " key"
	if len(keys) > 1 {
		named += "s"
	}
	for _, key := range keys {
		if !slices.Contains(anchorKeysOutsideTheTuple, key) {
			return named + " (" + states + ")", true
		}
	}
	return named, false
}

func anchorJSONBSetKeys(val json.RawMessage, qualifier string) ([]string, bool) {
	if isAnchorColumnRef(val, qualifier) {
		return []string{}, true
	}
	call, ok := eventidtest.NamedNode(val, "FuncCall")
	if !ok {
		return nil, false
	}
	fields, ok := eventidtest.ObjectFields(call)
	if !ok {
		return nil, false
	}
	for field := range fields {
		switch field {
		case "funcname", "args", "funcformat", "location":
		default:
			return nil, false
		}
	}
	if !funcNameMatches(fields["funcname"], "jsonb_set") {
		return nil, false
	}
	args, ok := eventidtest.RawList(fields["args"])
	if !ok || (len(args) != 3 && len(args) != 4) {
		return nil, false
	}
	key, ok := singleAnchorKeyPath(args[1])
	if !ok {
		return nil, false
	}
	inner, ok := anchorJSONBSetKeys(args[0], qualifier)
	if !ok {
		return nil, false
	}
	return append(inner, key), true
}

func isAnchorColumnRef(val json.RawMessage, qualifier string) bool {
	ref, ok := eventidtest.NamedNode(val, "ColumnRef")
	if !ok {
		return false
	}
	fields, ok := eventidtest.ObjectFields(ref)
	if !ok {
		return false
	}
	parts, ok := eventidtest.RawList(fields["fields"])
	if !ok || len(parts) == 0 || len(parts) > 2 {
		return false
	}
	return eventidtest.RawStringValue(parts[len(parts)-1]) == "anchor" &&
		(len(parts) == 1 || eventidtest.RawStringValue(parts[0]) == qualifier)
}

func singleAnchorKeyPath(val json.RawMessage) (string, bool) {
	if cast, ok := eventidtest.NamedNode(val, "TypeCast"); ok {
		cf, ok := eventidtest.ObjectFields(cast)
		if !ok {
			return "", false
		}
		val = cf["arg"]
	}
	if arr, ok := eventidtest.NamedNode(val, "A_ArrayExpr"); ok {
		af, ok := eventidtest.ObjectFields(arr)
		if !ok {
			return "", false
		}
		elems, ok := eventidtest.RawList(af["elements"])
		if !ok || len(elems) != 1 {
			return "", false
		}
		key, ok := eventidtest.PlainStringConstant(elems[0])
		if !ok || !isSimpleIdentifierKey(key) {
			return "", false
		}
		return key, true
	}
	text, ok := eventidtest.PlainStringConstant(val)
	if !ok || !strings.HasPrefix(text, "{") || !strings.HasSuffix(text, "}") {
		return "", false
	}
	key := text[1 : len(text)-1]
	if !isSimpleIdentifierKey(key) {
		return "", false
	}
	return key, true
}

func isSimpleIdentifierKey(key string) bool {
	if key == "" {
		return false
	}
	for i := range len(key) {
		c := key[i]
		if (c >= 'a' && c <= 'z') || c == '_' || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func funcNameMatches(raw json.RawMessage, want string) bool {
	parts, ok := eventidtest.RawList(raw)
	if !ok {
		return false
	}
	switch len(parts) {
	case 1:
		return eventidtest.RawStringValue(parts[0]) == want
	case 2:
		return eventidtest.RawStringValue(parts[0]) == "pg_catalog" && eventidtest.RawStringValue(parts[1]) == want
	default:
		return false
	}
}

func matchVerifiedTextTreeDDL(event eventidtest.DynamicEvent) (sqlDynamicAccount, bool) {
	if event.Reason != "execute" || !event.Execute || len(event.Expr) == 0 || len(event.PLpgSQLTree) == 0 {
		return sqlDynamicAccount{}, false
	}
	template, args, ok := eventidtest.FormatCall(event.Expr)
	if !ok || len(args) != 1 {
		return sqlDynamicAccount{}, false
	}
	varName, ok := singleUnqualifiedColumnRef(args[0])
	if !ok {
		return sqlDynamicAccount{}, false
	}
	switch template {
	case "drop table public.%I":
		if !hasVerifiedLeftoverTableOperand(event.PLpgSQLTree, varName) {
			return sqlDynamicAccount{}, false
		}
		return sqlDynamicAccount{
			kind:    "ddl_drop_text_trees_leftover",
			command: compactSQL(template),
			operand: varName + " from pg_class where relname = 'text_trees_legacy' or relname ~ '^text_trees_v[0-9]+$'",
		}, true
	case "alter table public.text_trees add constraint text_trees_legacy_versions %s not valid",
		"alter table public.text_trees add constraint text_trees_legacy_versions %s":
		if !hasVerifiedConstraintDefOperand(event.PLpgSQLTree, varName) {
			return sqlDynamicAccount{}, false
		}
		return sqlDynamicAccount{
			kind:    "ddl_alter_text_trees_constraint",
			command: compactSQL(template),
			operand: varName + " from pg_get_constraintdef on text_trees[_legacy] or integer format('CHECK (version < %s)', ...)",
		}, true
	default:
		return sqlDynamicAccount{}, false
	}
}

func singleUnqualifiedColumnRef(raw json.RawMessage) (string, bool) {
	ref, ok := eventidtest.NamedNode(raw, "ColumnRef")
	if !ok {
		return "", false
	}
	fields, ok := eventidtest.ObjectFields(ref)
	if !ok {
		return "", false
	}
	parts, ok := eventidtest.RawList(fields["fields"])
	if !ok || len(parts) != 1 {
		return "", false
	}
	name := eventidtest.RawStringValue(parts[0])
	if name == "" {
		return "", false
	}
	return name, true
}

var textTreeOperandQueries = map[string][]string{
	"leftover": {`select c.relname from pg_class c
		where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
		and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
		and not exists (select from pg_inherits i where i.inhrelid = c.oid)`},
	"checked": {`select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions' and convalidated`},
	"bound": {
		`select pg_get_constraintdef(c.oid) from pg_constraint c
			where c.conrelid = to_regclass('public.text_trees_legacy') and c.conname = 'text_trees_legacy_versions'`,
		`select format('CHECK (version < %s)', coalesce(greatest(
			(select max(version) from public.text_trees),
			(select max(version) from public.text_tree_builds)), 0) + 1)`,
	},
}

func hasVerifiedLeftoverTableOperand(tree json.RawMessage, name string) bool {
	return name == "leftover" && verifiedTextTreeOperand(tree, name)
}

func hasVerifiedConstraintDefOperand(tree json.RawMessage, name string) bool {
	return (name == "checked" || name == "bound") && verifiedTextTreeOperand(tree, name)
}

func verifiedTextTreeOperand(tree json.RawMessage, name string) bool {
	var functions []struct {
		Function struct {
			Datums []map[string]json.RawMessage `json:"datums"`
			Action json.RawMessage              `json:"action"`
		} `json:"PLpgSQL_function"`
	}
	if err := json.Unmarshal(tree, &functions); err != nil || len(functions) != 1 {
		return false
	}
	dno := -1
	for index, datum := range functions[0].Function.Datums {
		for kind, raw := range datum {
			fields, _ := eventidtest.ObjectFields(raw)
			if eventidtest.RawString(fields["refname"]) != name {
				continue
			}
			typ, _ := eventidtest.ObjectFields(fields["datatype"])
			declared, _ := eventidtest.ObjectFields(typ["PLpgSQL_type"])
			if dno != -1 || kind != "PLpgSQL_var" ||
				eventidtest.RawString(declared["typname"]) != "text" ||
				rawIntField(fields["lineno"]) <= 0 ||
				(len(fields["default_val"]) != 0 && string(fields["default_val"]) != "null") {
				return false
			}
			dno = index
		}
	}
	if dno < 0 {
		return false
	}
	want := textTreeOperandQueries[name]
	seen := make([]bool, len(want))
	valid := true
	walkPLNodes(functions[0].Function.Action, func(kind string, body json.RawMessage) {
		if !strings.HasPrefix(kind, "PLpgSQL_stmt_") {
			return
		}
		fields, _ := eventidtest.ObjectFields(body)
		query := ""
		switch kind {
		case "PLpgSQL_stmt_block", "PLpgSQL_stmt_if", "PLpgSQL_stmt_return":
		case "PLpgSQL_stmt_execsql":
			if targetVarMatches(fields["target"], dno, name) {
				query = plExprQuery(fields["sqlstmt"])
			}
		case "PLpgSQL_stmt_fors":
			if targetVarMatches(fields["var"], dno, name) {
				query = plExprQuery(fields["query"])
			}
		case "PLpgSQL_stmt_dynexecute":
			if string(fields["into"]) == "true" || len(fields["target"]) != 0 {
				valid = false
			}
		default:
			valid = false
		}
		if query == "" {
			return
		}
		matched := false
		for index, expected := range want {
			if sameSQLTree(query, expected) && !seen[index] {
				seen[index], matched = true, true
				break
			}
		}
		if !matched {
			valid = false
		}
	})
	return valid && !slices.Contains(seen, false)
}

func sameSQLTree(left, right string) bool {
	tree := func(sql string) (string, bool) {
		var roots []json.RawMessage
		current := ""
		err := eventidtest.Walk(sql, eventidtest.Visitor{
			SQLNode: func(kind string, body json.RawMessage, statement string, _ int) error {
				if current != statement {
					current = statement
					root, _ := json.Marshal(map[string]json.RawMessage{kind: body})
					roots = append(roots, root)
				}
				return nil
			},
		})
		var value any
		if err != nil || len(roots) != 1 || json.Unmarshal(roots[0], &value) != nil {
			return "", false
		}
		var strip func(any)
		strip = func(value any) {
			switch value := value.(type) {
			case map[string]any:
				delete(value, "location")
				for _, child := range value {
					strip(child)
				}
			case []any:
				for _, child := range value {
					strip(child)
				}
			}
		}
		strip(value)
		canonical, err := json.Marshal(value)
		return string(canonical), err == nil
	}
	a, okA := tree(left)
	b, okB := tree(right)
	return okA && okB && a == b
}

func targetVarMatches(raw json.RawMessage, dno int, varName string) bool {
	if len(raw) == 0 || string(raw) == "null" {
		return false
	}
	if v, ok := eventidtest.NamedNode(raw, "PLpgSQL_var"); ok {
		vf, ok := eventidtest.ObjectFields(v)
		return ok && eventidtest.RawString(vf["refname"]) == varName
	}
	if row, ok := eventidtest.NamedNode(raw, "PLpgSQL_row"); ok {
		rf, ok := eventidtest.ObjectFields(row)
		if !ok {
			return false
		}
		fields, _ := eventidtest.RawList(rf["fields"])
		for _, f := range fields {
			if ff, ok := eventidtest.ObjectFields(f); ok && rawIntField(ff["varno"]) == dno {
				return true
			}
		}
	}
	return false
}

func plExprQuery(raw json.RawMessage) string {
	expr, ok := eventidtest.NamedNode(raw, "PLpgSQL_expr")
	if !ok {
		return ""
	}
	ef, ok := eventidtest.ObjectFields(expr)
	if !ok {
		return ""
	}
	return eventidtest.RawString(ef["query"])
}

func rawIntField(raw json.RawMessage) int {
	var n int
	_ = json.Unmarshal(raw, &n)
	return n
}

func walkPLNodes(raw json.RawMessage, fn func(kind string, body json.RawMessage)) {
	if obj, ok := eventidtest.ObjectFields(raw); ok {
		for kind, body := range obj {
			fn(kind, body)
			walkPLNodes(body, fn)
		}
		return
	}
	if list, ok := eventidtest.RawList(raw); ok {
		for _, item := range list {
			walkPLNodes(item, fn)
		}
	}
}

func compactSQL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

var (
	runsTextAsSQL    = regexp.MustCompile(`(?i)\bexecute\b|dblink|ts_stat|ts_rewrite|query_to_xml`)
	languageWord     = regexp.MustCompile(`(?i)\blanguage\b`)
	readableLanguage = regexp.MustCompile(`\b[lL][aA][nN][gG][uU][aA][gG][eE]\s+(?:[pP][lL][pP][gG])?[sS][qQ][lL](?:[\s;]|$)`)
	hidesText        = regexp.MustCompile(`\\|[uU]&|'(?:[ \t\f\v]|--[^\n\r]*)*[\n\r](?:[ \t\f\v\n\r]|--[^\n\r]*[\n\r])*'`)
)

// couldWriteAProjection says whether sql needs the parser to clear it. A statement that writes a
// projected table names it, unless it runs from text: through EXECUTE, a function that takes SQL
// text, or a routine in a language the parser does not read. A name shows in the source only where
// no escape and no string continued on another line hides it, so a text that holds either goes to
// the parser too. A trigger's EXECUTE FUNCTION clause runs no text and still goes to the parser:
// PL/pgSQL can run a variable named function, so the two words do not tell them apart.
func couldWriteAProjection(sql string) bool {
	lower := strings.ToLower(sql)
	for table := range censustest.ProjectedColumns() {
		if strings.Contains(lower, table) {
			return true
		}
	}
	languages := len(languageWord.FindAllStringIndex(sql, -1))
	return runsTextAsSQL.MatchString(sql) || hidesText.MatchString(sql) ||
		languages != len(readableLanguage.FindAllStringIndex(sql, -1))
}

const readDynamicSQLAgain = "Its digest in readDynamicSQL stands for a person's reading: read each statement that the text builds, " +
	"make sure that none writes a row of a projected table, and store the new digest only then."

// readDynamicSQL is each migration that runs text which inspectSQLForProjectionWrites cannot follow, with the digest of
// the statements that a person read and what that text does. None of it writes a row of a projected table.
var readDynamicSQL = map[string]struct{ sha256, runs string }{
	"20261225193617_search_items_candidates.up.sql": {"d6dd63bea6477cd11ef493b4c33c7ec76c254354bca9cc0598ef5568ecfa47e4",
		"one select from search_items, of parts that dispatch_search_items_statement holds, with the caller's values bound"},
	"20261227064953_text_tree_partition_access.up.sql": {"7045d73003c69f2993caa63846e9a603fde4602f4f6a6ecfa85c573841204e83",
		"the lock, row security, policies and rights of each partition of text_trees"},
	"20261227064953_text_tree_partition_access.down.sql": {"abd968f106b3f4b015b70935d2a4eceeee43cf8749973f98a822d4cfe3fbcbe1",
		"the row security, policies and rights that each partition of text_trees had before"},
	"20261227084500_block_pointer_schema_targets.up.sql": {"b0229f1e613dc39601f4592478eea738a896f57c8d88b5f3016b3571aa926566",
		"the stored definition of dispatch_kept_ask_counts_v1 with one of its selects replaced"},
	"20261227084500_block_pointer_schema_targets.down.sql": {"fa8acd9c6fcb3ee4a7ac80d76bdfc5c6dc3eb549dc0c14f16ef9b39f8a47100f",
		"the stored definition of dispatch_kept_ask_counts_v1 with that select put back"},
	"20261227150000_search_builtin_candidates.up.sql": {"e0eb0acacdb6b5fc3e27323008c2d2fcd55657f85659b0dd61e8eccd20f1a426",
		"one select around the statement of dispatch_search_items_statement, with the caller's values bound"},
}

var sqlCommentLine = regexp.MustCompile(`(?m)^[ \t]*--.*\n`)

func dynamicSQLWasRead(name, sql string) bool {
	read, listed := readDynamicSQL[name]
	return listed && fmt.Sprintf("%x", sha256.Sum256([]byte(sqlCommentLine.ReplaceAllString(sql, "")))) == read.sha256
}

// readMigrationHolding is the migration whose text was read and holds the body of a stored function, or "".
func readMigrationHolding(migrations fs.FS, body string) (string, error) {
	for name := range readDynamicSQL {
		sql, err := fs.ReadFile(migrations, "migrations/"+name)
		if err != nil {
			return "", err
		}
		if dynamicSQLWasRead(name, string(sql)) && strings.Contains(string(sql), body) {
			return name, nil
		}
	}
	return "", nil
}

type sqlInspection struct {
	report sqlProjectionReport
	err    error
}

func inspectEachSQL(t *testing.T, texts []string) func(sql string) (sqlProjectionReport, error) {
	t.Helper()
	distinct := slices.Compact(slices.Sorted(slices.Values(texts)))
	inspections := make([]sqlInspection, len(distinct))
	var next atomic.Int64
	var workers sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), apiTestParallelism, len(distinct)) {
		workers.Go(func() {
			for i := int(next.Add(1)) - 1; i < len(distinct); i = int(next.Add(1)) - 1 {
				inspections[i].report, inspections[i].err = inspectSQLForProjectionWrites(distinct[i])
			}
		})
	}
	testwait.Returns(t, "PostgreSQL's parser to read each SQL text", workers.Wait)
	return func(sql string) (sqlProjectionReport, error) {
		i, found := slices.BinarySearch(distinct, sql)
		if !found {
			return sqlProjectionReport{}, errors.New("this text was not given to the parser")
		}
		return inspections[i].report, inspections[i].err
	}
}

func requireNoMigrationWritesAProjection(t *testing.T) {
	t.Helper()
	migrations := store.Migrations()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatalf("read the migrations: %v", err)
	}
	read, upCount, downCount := 0, 0, 0
	expectedDynamic := []string{
		"20261221081301_text_trees_legacy_validate.down.sql: alter table public.text_trees add constraint text_trees_legacy_versions %s not valid",
		"20261221081302_text_trees_partitioned.down.sql: alter table public.text_trees add constraint text_trees_legacy_versions %s",
		"20261221081302_text_trees_partitioned.down.sql: drop table public.%I",
	}
	var actualDynamic []string
	needsReading := map[string]bool{}
	var dynamicInventory []string
	type migration struct{ name, sql string }
	var suspects []migration
	var texts []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Errorf("unexpected subdirectory in migrations: %s", entry.Name())
			continue
		}
		if !strings.HasSuffix(entry.Name(), ".sql") {
			t.Errorf("unexpected non-SQL file in migrations: %s", entry.Name())
			continue
		}
		body, err := fs.ReadFile(migrations, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read migration %s: %v", entry.Name(), err)
		}
		if strings.TrimSpace(string(body)) == "" {
			t.Errorf("migration %s is empty", entry.Name())
		}
		read++
		if strings.HasSuffix(entry.Name(), ".up.sql") {
			upCount++
		} else if strings.HasSuffix(entry.Name(), ".down.sql") {
			downCount++
		}
		if couldWriteAProjection(string(body)) {
			suspects = append(suspects, migration{entry.Name(), string(body)})
			texts = append(texts, string(body))
		}
	}
	inspect := inspectEachSQL(t, texts)
	for _, suspect := range suspects {
		name := suspect.name
		report, err := inspect(suspect.sql)
		if err != nil {
			t.Errorf("migration %s failed PostgreSQL parse: %v", name, err)
			continue
		}
		for _, write := range report.writes {
			if !write.held {
				t.Logf("migration %s: %s: no column it sets is one a tuple projects", name, write.clause)
				continue
			}
			t.Errorf("migration %s writes %s: %s", name, write.table, write.clause)
		}
		for _, dyn := range report.dynamicResolved {
			dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: %s (%s; %s)", name, dyn.kind, dyn.command, dyn.operand))
			actualDynamic = append(actualDynamic, name+": "+dyn.command)
		}
		needsReading[name] = len(report.unresolved) != 0
		read, listed := readDynamicSQL[name]
		wasRead := dynamicSQLWasRead(name, suspect.sql)
		if listed && !wasRead {
			t.Errorf("migration %s has changed since it was read. %s", name, readDynamicSQLAgain)
		}
		for _, unresolved := range report.unresolved {
			if wasRead {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: %s (%s)", name, read.runs, unresolved))
				continue
			}
			if name == openRoleFile && openRoleRuns(suspect.sql, unresolved) {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s: rights and policies of dispatch_open (%s)", name, unresolved))
				continue
			}
			t.Errorf("migration %s holds unresolved dynamic SQL: %s", name, unresolved)
		}
	}
	for name := range readDynamicSQL {
		if !needsReading[name] {
			t.Errorf("readDynamicSQL lists %s, which runs no text that the guard cannot follow", name)
		}
	}
	if read == 0 || upCount == 0 || downCount == 0 {
		t.Fatalf("incomplete migration inventory: read=%d up=%d down=%d", read, upCount, downCount)
	}
	slices.Sort(actualDynamic)
	if !slices.Equal(actualDynamic, expectedDynamic) {
		t.Errorf("dynamic migration commands = %v, want the three verified DDL sites %v", actualDynamic, expectedDynamic)
	}
	t.Logf("%d migrations read (%d up, %d down), %d of them parsed, %d dynamic DDL commands verified and accounted for:\n  %s",
		read, upCount, downCount, len(suspects), len(dynamicInventory), strings.Join(dynamicInventory, "\n  "))
}

type catalogRoutine struct {
	label    string
	language string
	prokind  string
	extname  string
	probin   string
	prosrc   string
	defSQL   string
}

func requireNoStoredFunctionWritesAProjection(t *testing.T, ctx context.Context, run *projectionRun) {
	t.Helper()
	routines, err := readCatalogRoutines(ctx, run, `
		select
			p.oid::regprocedure::text,
			l.lanname,
			p.prokind::text,
			coalesce(e.extname, ''),
			coalesce(p.probin, ''),
			coalesce(p.prosrc, ''),
			case when p.prokind in ('f', 'p') and l.lanname in ('sql', 'plpgsql')
				then pg_get_functiondef(p.oid) else '' end
		from pg_proc p
		join pg_namespace n on n.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		left join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e'
		left join pg_extension e on e.oid = d.refobjid
		where n.nspname = current_schema()
		order by 1
	`)
	if err != nil {
		t.Fatalf("read stored routines of current_schema(): %v", err)
	}
	if len(routines) == 0 {
		t.Fatal("no stored function was read, so nothing was checked")
	}
	triggers, err := readCatalogRoutines(ctx, run, `
		select
			c.relname || '.' || t.tgname
				|| case when t.tgdeferrable then ' (deferrable constraint trigger)' else '' end
				|| ' -> ' || pn.nspname || '.' || p.oid::regprocedure::text,
			l.lanname,
			p.prokind::text,
			coalesce(e.extname, ''),
			coalesce(p.probin, ''),
			coalesce(p.prosrc, ''),
			case when p.prokind in ('f', 'p') and l.lanname in ('sql', 'plpgsql')
				then pg_get_functiondef(p.oid) else '' end
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_namespace n on n.oid = c.relnamespace
		join pg_proc p on p.oid = t.tgfoid
		join pg_namespace pn on pn.oid = p.pronamespace
		join pg_language l on l.oid = p.prolang
		left join pg_depend d on d.classid = 'pg_proc'::regclass and d.objid = p.oid and d.deptype = 'e'
		left join pg_extension e on e.oid = d.refobjid
		where not t.tgisinternal and n.nspname = current_schema()
		order by 1
	`)
	if err != nil {
		t.Fatalf("read non-internal triggers of current_schema(): %v", err)
	}
	if len(triggers) == 0 {
		t.Fatal("no trigger was read, so nothing was checked")
	}
	sqlChecked := 0
	extC := map[string]int{}
	extInternalAgg := map[string]int{}
	var dynamicInventory []string
	var definitions []string
	for _, r := range slices.Concat(routines, triggers) {
		if strings.TrimSpace(r.defSQL) != "" {
			definitions = append(definitions, r.defSQL)
		}
	}
	inspect := inspectEachSQL(t, definitions)
	checkRoutine := func(kind string, r catalogRoutine) {
		switch {
		case r.language == "sql" || r.language == "plpgsql":
			if r.prokind != "f" && r.prokind != "p" {
				t.Errorf("%s %s has language %s with unexpected prokind %q", kind, r.label, r.language, r.prokind)
				return
			}
			if strings.TrimSpace(r.defSQL) == "" {
				t.Errorf("%s %s has empty pg_get_functiondef output", kind, r.label)
				return
			}
			sqlChecked++
			report, err := inspect(r.defSQL)
			if err != nil {
				t.Errorf("%s %s failed PostgreSQL parse: %v", kind, r.label, err)
				return
			}
			for _, write := range report.writes {
				if !write.held {
					t.Logf("%s %s: %s: no column it sets is one a tuple projects", kind, r.label, write.clause)
					continue
				}
				t.Errorf("%s %s writes %s: %s", kind, r.label, write.table, write.clause)
			}
			for _, dyn := range report.dynamicResolved {
				dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s %s: %s (%s)", kind, r.label, dyn.kind, dyn.command))
				t.Errorf("%s %s unexpectedly holds dynamic DDL: %s", kind, r.label, dyn.command)
			}
			readIn := ""
			if len(report.unresolved) != 0 {
				if readIn, err = readMigrationHolding(store.Migrations(), r.prosrc); err != nil {
					t.Errorf("look for the migration that holds %s %s: %v", kind, r.label, err)
				}
			}
			for _, unresolved := range report.unresolved {
				if readIn != "" {
					dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s %s: %s (%s)", kind, r.label, readDynamicSQL[readIn].runs, unresolved))
					continue
				}
				if r.label == "dispatch_equal_request_roles()" && changesOnlyRequestRoles(r.defSQL) {
					dynamicInventory = append(dynamicInventory, fmt.Sprintf("%s %s: rights and policies of dispatch_open", kind, r.label))
					continue
				}
				t.Errorf("%s %s holds unresolved dynamic SQL: %s", kind, r.label, unresolved)
			}
		case r.language == "c" && r.extname != "" && r.probin != "" && r.prosrc != "":
			extC[r.extname]++
		case r.language == "internal" && r.extname != "" && r.prokind == "a" && r.prosrc == "aggregate_dummy":
			extInternalAgg[r.extname]++
		default:
			t.Errorf("%s %s has unverified non-SQL implementation: lang=%q prokind=%q ext=%q probin=%q",
				kind, r.label, r.language, r.prokind, r.extname, r.probin)
		}
	}
	for _, r := range routines {
		checkRoutine("stored function", r)
	}
	routineSQLChecked := sqlChecked
	if sqlChecked == 0 {
		t.Fatal("no SQL or PL/pgSQL stored function was read, so nothing was checked")
	}
	for _, tr := range triggers {
		checkRoutine("trigger", tr)
	}
	t.Logf("%d total schema routines (%d SQL/PLpgSQL checked, extension C entry points=%v, extension internal aggregates=%v), %d non-internal triggers (%d SQL/PLpgSQL) checked, %d dynamic commands accounted",
		len(routines), routineSQLChecked, extC, extInternalAgg, len(triggers), sqlChecked-routineSQLChecked, len(dynamicInventory))
}

func readCatalogRoutines(ctx context.Context, run *projectionRun, query string) ([]catalogRoutine, error) {
	rows, err := run.database.Pool.Query(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []catalogRoutine
	for rows.Next() {
		var r catalogRoutine
		if err := rows.Scan(&r.label, &r.language, &r.prokind, &r.extname, &r.probin, &r.prosrc, &r.defSQL); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

func TestSQLProjectionGuardSemanticRules(t *testing.T) {
	t.Parallel()
	rejected := []struct {
		name      string
		sql       string
		wantTable string
		wantUnres bool
		wantErr   bool
	}{
		{
			name:      "down_migration_insert",
			sql:       `insert into comments (id, body) values ('00000000-0000-0000-0000-000000000001', 'backfill');`,
			wantTable: "comments",
		},
		{
			name:      "down_migration_delete_document_blocks",
			sql:       `delete from document_blocks where artifact_id = '00000000-0000-0000-0000-000000000001';`,
			wantTable: "document_blocks",
		},
		{
			name:      "qualified_public_table_update",
			sql:       `update public.comments set author = '{"kind":"user","id":"alice"}'::jsonb where id = $1;`,
			wantTable: "comments",
		},
		{
			name:      "quoted_lowercase_table_and_column",
			sql:       `update "public"."comments" set "author" = '{"kind":"user","id":"alice"}'::jsonb where id = $1;`,
			wantTable: "comments",
		},
		{
			name:      "catalog_qualified_table_update",
			sql:       `update current_database.public.comments set author = '{}'::jsonb;`,
			wantTable: "comments",
		},
		{
			name:      "another_relations_anchor",
			sql:       `update comments c set anchor = jsonb_set(a.anchor, '{quote}', '"q"'::jsonb) from asks a where c.ask_id = a.id;`,
			wantTable: "comments",
		},
		{
			name:      "trigger_records_anchor",
			sql:       `update comments c set anchor = jsonb_set(new.anchor, '{quote}', '"q"'::jsonb);`,
			wantTable: "comments",
		},
		{
			name: "nested_plpgsql_function_in_do",
			sql: `do $outer$ begin
				create function nested_writer() returns void language plpgsql as $inner$
				begin update comments set author = '{}'::jsonb; end $inner$;
			end $outer$`,
			wantTable: "comments",
		},
		{
			name: "nested_plpgsql_function_in_sql_body",
			sql: `create function outer_writer() returns void language sql as $outer$
				create function nested_writer() returns void language plpgsql as $inner$
				begin delete from block_refs; end $inner$;
			$outer$`,
			wantTable: "block_refs",
		},
		{
			name:      "protected_assignment_after_is_distinct_from",
			sql:       `update comments set body = case when body is distinct from 'x' then 'x' else body end, author = '{"kind":"user","id":"alice"}'::jsonb where id = $1;`,
			wantTable: "comments",
		},
		{
			name:      "anchor_artifact_id_update",
			sql:       `update comments set anchor = jsonb_set(anchor, '{artifact_id}', '"a"'::jsonb) where id = $1;`,
			wantTable: "comments",
		},
		{
			name:      "anchor_whole_replace",
			sql:       `update comments set anchor = '{"block_id":"b"}'::jsonb where id = $1;`,
			wantTable: "comments",
		},
		{
			name: "dormant_plpgsql_branch",
			sql: `create function dormant_writer() returns void language plpgsql as $$
begin
  if false then
    update block_refs set to_id = 'x';
  end if;
end $$;`,
			wantTable: "block_refs",
		},
		{
			name: "trigger_on_other_table",
			sql: `create function issue_trig() returns trigger language plpgsql as $$
begin
  insert into comments (id, body) values (gen_random_uuid(), 'from trigger');
  return new;
end $$;
create trigger issues_bad after insert on issues for each row execute function issue_trig();`,
			wantTable: "comments",
		},
		{
			name: "constant_execute_protected_write",
			sql: `do $$
begin
  execute 'delete from comments where id is not null';
end $$;`,
			wantTable: "comments",
		},
		{
			name: "unverified_dynamic_execute_format",
			sql: `do $$
declare stmt text;
begin
  stmt := 'insert into comments (id) values (gen_random_uuid())';
  execute format('alter table public.text_trees add constraint text_trees_legacy_versions %s not valid', stmt);
end $$;`,
			wantUnres: true,
		},
		{
			name:      "copy_from_projected",
			sql:       `copy comments (id, body) from stdin;`,
			wantTable: "comments",
		},
		{
			name:      "truncate_projected",
			sql:       `truncate table public.document_blocks;`,
			wantTable: "document_blocks",
		},
		{
			name:      "merge_into_projected",
			sql:       `merge into block_refs b using (select 1) s on false when matched then update set to_id = 'x';`,
			wantTable: "block_refs",
		},
		{
			name:    "parser_error_cannot_disappear",
			sql:     `update comments set ( = ;`,
			wantErr: true,
		},
		{
			name:      "unicode_escaped_table",
			sql:       `insert into U&"\0063omments" (id) values (gen_random_uuid());`,
			wantTable: "comments",
		},
		{
			name:      "body_with_an_escaped_table",
			sql:       `do e'begin delete from \x63omments; end';`,
			wantTable: "comments",
		},
		{
			name:      "body_with_a_unicode_escaped_table",
			sql:       `do u&'begin delete from \0063omments; end';`,
			wantTable: "comments",
		},
		{
			name:      "body_continued_on_another_line",
			sql:       "do 'begin delete from com'\n'ments; end';",
			wantTable: "comments",
		},
		{
			name:      "body_continued_after_a_comment",
			sql:       "do 'begin delete from com' -- the name goes on\n'ments; end';",
			wantUnres: true,
		},
		{
			name:      "routine_with_an_escaped_table",
			sql:       `create function w() returns void language plpgsql as e'begin delete from block\x5frefs; end';`,
			wantTable: "block_refs",
		},
		{
			name:      "body_with_an_escaped_execute",
			sql:       `do e'begin \x65xecute current_setting(\'app.stmt\'); end';`,
			wantUnres: true,
		},
		{
			name:      "execute_of_a_function_in_a_schema_named_function",
			sql:       `do $$ begin execute function .stmt(); end $$;`,
			wantUnres: true,
		},
		{
			name:      "language_that_only_starts_with_sql",
			sql:       `create function w() returns void language "sql-x" as 'opaque';`,
			wantUnres: true,
		},
		{
			name:      "execute_of_a_variable_named_function",
			sql:       `do $$ declare function text := 'delete from com' || 'ments'; begin execute function operator(pg_catalog.||) ''; end $$;`,
			wantUnres: true,
		},
		{
			name:      "execute_using_a_variable_named_function",
			sql:       `do $$ declare function text := 'delete from com' || 'ments'; begin execute function using ('x'); end $$;`,
			wantUnres: true,
		},
		{
			name:      "upper_case_execute",
			sql:       `DO $$ BEGIN EXECUTE CURRENT_SETTING('app.stmt'); END $$;`,
			wantUnres: true,
		},
		{
			name:      "upper_case_table",
			sql:       `DELETE FROM PUBLIC.COMMENTS;`,
			wantTable: "comments",
		},
		{
			name:      "unicode_escape_of_its_own_character",
			sql:       `delete from U&"!0063omments" uescape '!';`,
			wantTable: "comments",
		},
		{
			name:      "body_continued_after_an_indent",
			sql:       "do 'begin delete from com'\n  'ments; end';",
			wantTable: "comments",
		},
		{
			name:      "language_quoted_with_a_doubled_quote",
			sql:       `create function w() returns void language "sql""x" as 'opaque';`,
			wantUnres: true,
		},
		{
			name:      "language_with_a_longer_name",
			sql:       `create function w() returns void language sqlx as 'opaque';`,
			wantUnres: true,
		},
		{
			name:      "text_search_rewrite_text",
			sql:       `select ts_rewrite('a'::tsquery, command) from pending_commands;`,
			wantUnres: true,
		},
		{
			name: "dynamic_execute_that_names_no_table",
			sql: `do $$
declare stmt text := current_setting('app.stmt');
begin
  execute stmt;
end $$;`,
			wantUnres: true,
		},
		{
			name:      "routine_in_an_unread_language",
			sql:       `create function native_writer() returns void language /* native */ c as 'writer', 'write';`,
			wantUnres: true,
		},
		{
			name:      "remote_sql_text",
			sql:       `select dblink_exec('dbname=dispatch', command) from pending_commands;`,
			wantUnres: true,
		},
		{
			name:      "query_text_as_xml",
			sql:       `select query_to_xml(command, true, true, '') from pending_commands;`,
			wantUnres: true,
		},
		{
			name:      "text_search_query_text",
			sql:       `select word from pending_commands, ts_stat(command);`,
			wantUnres: true,
		},
	}
	var rejectedSQL []string
	for _, tc := range rejected {
		rejectedSQL = append(rejectedSQL, tc.sql)
	}
	inspectRejected := inspectEachSQL(t, rejectedSQL)
	for _, tc := range rejected {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			t.Parallel()
			if !couldWriteAProjection(tc.sql) {
				t.Fatal("the migration check would skip this text unparsed")
			}
			report, err := inspectRejected(tc.sql)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected parse error, got clean report %+v", report)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			if tc.wantUnres {
				if len(report.unresolved) == 0 {
					t.Fatalf("expected unresolved dynamic SQL finding, got %+v", report)
				}
				return
			}
			found := false
			for _, w := range report.writes {
				if w.held && w.table == tc.wantTable {
					found = true
				}
			}
			if !found {
				t.Fatalf("expected held write on %s, got %+v", tc.wantTable, report)
			}
		})
	}

	if couldWriteAProjection(`create function touch() returns trigger language plpgsql as $$ begin return new; end $$;
create index issues_title on issues (title);`) {
		t.Error("the migration check would parse a text that names no projected table and runs no SQL from text")
	}

	allowed := []struct {
		name        string
		sql         string
		wantDynamic int
	}{
		{
			name: "nonprojected_table_write",
			sql:  `insert into issues (key, title) values ('CORE-1', 'ok'); update issues set title = 'new';`,
		},
		{
			name: "quoted_mixed_case_homonym",
			sql:  `update "Comments" set author = '{"kind":"user","id":"alice"}'::jsonb;`,
		},
		{
			name: "other_schema_homonym",
			sql:  `insert into archive.comments (id, author) values (gen_random_uuid(), '{}'::jsonb);`,
		},
		{
			name: "nonprojected_column_update_with_is_distinct_from",
			sql:  `update comments set body = case when body is distinct from 'x' then 'x' else body end, written_version = 2 where id = $1;`,
		},
		{
			name: "safe_anchor_keys_block_id_orphaned_quote",
			sql:  `update comments set anchor = jsonb_set(jsonb_set(jsonb_set(anchor, '{block_id}'::text[], '"b1"'::jsonb), '{orphaned}', 'true'::jsonb), array['quote'], '"q"'::jsonb) where id = $1;`,
		},
		{
			name: "safe_anchor_on_target_alias",
			sql:  `update comments c set anchor = jsonb_set(c.anchor, '{quote}', '"q"'::jsonb);`,
		},
		{
			name: "verified_text_trees_leftover_drop_ddl",
			sql: `do $$
declare leftover text;
begin
  for leftover in
    select c.relname from pg_class c
     where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
       and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
       and not exists (select from pg_inherits i where i.inhrelid = c.oid)
  loop
    execute format('drop table public.%I', leftover);
  end loop;
end $$;`,
			wantDynamic: 1,
		},
	}
	for _, tc := range allowed {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			t.Parallel()
			report, err := inspectSQLForProjectionWrites(tc.sql)
			if err != nil {
				t.Fatalf("unexpected parse error: %v", err)
			}
			for _, w := range report.writes {
				if w.held {
					t.Errorf("unexpected held write: %+v", w)
				}
			}
			if len(report.unresolved) != 0 {
				t.Errorf("unexpected unresolved dynamic SQL: %v", report.unresolved)
			}
			if len(report.dynamicResolved) != tc.wantDynamic {
				t.Errorf("dynamicResolved = %d, want %d (%+v)", len(report.dynamicResolved), tc.wantDynamic, report.dynamicResolved)
			}
		})
	}
}

const openRoleFile = "20261225163006_open_role.up.sql"

var (
	formatConstant   = regexp.MustCompile(`(?i)\bformat\s*\(\s*'([^']*)'`)
	requestRoleTexts = []string{" (%I)", "revoke all on %s from dispatch_open", "; grant %s on %s to dispatch_open",
		"create policy dispatch_open_role on %s to dispatch_open using (true) with check (true)", "drop policy dispatch_open_role on %s"}
	otherTextSource = regexp.MustCompile(`(?i):=|\binto\b`)
	executedText    = regexp.MustCompile(`(?i)\bexecute\b[^;]*`)
)

func changesOnlyRequestRoles(definition string) bool {
	var texts []string
	for _, match := range formatConstant.FindAllStringSubmatch(definition, -1) {
		texts = append(texts, match[1])
	}
	return slices.Equal(texts, requestRoleTexts) && !otherTextSource.MatchString(definition) &&
		slices.Equal(executedText.FindAllString(definition, -1), []string{"execute change"})
}

func requestRolesFunction(migration string) string {
	_, made, _ := strings.Cut(migration, "create function public.dispatch_equal_request_roles()")
	definition, _, _ := strings.Cut(made, "$$;")
	return definition
}

func openRoleRuns(migration, unresolved string) bool {
	return unresolved == "execute: pg_catalog.format('revoke dispatch_app from dispatch_open granted by %s', held.grantor)" ||
		unresolved == "execute: change" && changesOnlyRequestRoles(requestRolesFunction(migration))
}

func TestSQLProjectionGuardKnowsTheTextsOfTheRequestRoles(t *testing.T) {
	t.Parallel()
	body, err := fs.ReadFile(store.Migrations(), "migrations/"+openRoleFile)
	if err != nil {
		t.Fatal(err)
	}
	definition := requestRolesFunction(string(body))
	if !changesOnlyRequestRoles(definition) {
		t.Fatalf("the function's own text is not known:\n%s", definition)
	}
	for _, control := range []struct{ name, old, replacement string }{
		{"another statement", "'drop policy dispatch_open_role on %s'", "'delete from %s'"},
		{"one more statement", "execute change;", "execute 'delete from comments'; execute change;"},
		{"another source of the text", "execute change;", "change := 'delete from comments'; execute change;"},
	} {
		if strings.Count(definition, control.old) != 1 {
			t.Fatalf("control: %s: the function does not hold %q once", control.name, control.old)
		}
		if changesOnlyRequestRoles(strings.Replace(definition, control.old, control.replacement, 1)) {
			t.Errorf("control: %s is taken for a right or a policy", control.name)
		}
	}
}

func TestSQLProjectionGuardAccountsForDynamicOperands(t *testing.T) {
	t.Parallel()
	migrations := store.Migrations()
	for _, file := range []string{
		"20261221081301_text_trees_legacy_validate.down.sql",
		"20261221081302_text_trees_partitioned.down.sql",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			body, err := fs.ReadFile(migrations, "migrations/"+file)
			if err != nil {
				t.Fatal(err)
			}
			original := string(body)
			wantCommands := 1
			if strings.Contains(file, "20261221081302") {
				wantCommands = 2
			}
			report, err := inspectSQLForProjectionWrites(original)
			if err != nil || len(report.unresolved) != 0 || len(report.dynamicResolved) != wantCommands {
				t.Fatalf("original DDL commands: %v, unresolved %v, accounted %v", err, report.unresolved, report.dynamicResolved)
			}
			mutations := []struct{ name, old, replacement string }{
				{"constraint operand changed", "pg_get_constraintdef(", "'CHECK (version < 1); delete from comments;' || pg_get_constraintdef("},
				{"constraint predicate widened", "conname = 'text_trees_legacy_versions'", "conname = 'text_trees_legacy_versions' or true"},
			}
			if wantCommands == 2 {
				mutations = append(mutations,
					struct{ name, old, replacement string }{
						"projected table added to loop", "c.relname = 'text_trees_legacy'", "c.relname = 'text_trees_legacy' or c.relname = 'comments'",
					},
					struct{ name, old, replacement string }{
						"loop target changed", "select c.relname from pg_class c", "select 'comments' from pg_class c",
					},
					struct{ name, old, replacement string }{
						"dynamic reassignment", "loop\n    execute format", "loop\n    execute 'select ''comments''' into leftover;\n    execute format",
					},
					struct{ name, old, replacement string }{
						"direct reassignment", "loop\n    execute format", "loop\n    leftover := 'comments';\n    execute format",
					},
				)
			}
			for _, mutation := range mutations {
				t.Run(mutation.name, func(t *testing.T) {
					if strings.Count(original, mutation.old) != 1 {
						t.Fatal("the mutation does not select exactly one operand")
					}
					changed := strings.Replace(original, mutation.old, mutation.replacement, 1)
					report, err := inspectSQLForProjectionWrites(changed)
					if err != nil {
						t.Fatalf("the control failed to parse instead of detecting its operand: %v", err)
					}
					if len(report.unresolved) == 0 {
						t.Fatalf("changed operand was admitted: %+v", report.dynamicResolved)
					}
				})
			}
		})
	}
}

// TestDynamicSQLCountsAsReadOnlyInTheTextThatWasRead: one more statement in a listed migration, the same text in another
// migration, or another body of its function is text that nobody read. A comment is not a part of the text.
func TestDynamicSQLCountsAsReadOnlyInTheTextThatWasRead(t *testing.T) {
	t.Parallel()
	const oneMore = "\ndo $$ begin execute 'delete from ' || quote_ident('comments'); end $$;"
	runsText := regexp.MustCompile(`(?s)create function public\.(\w+)\(.*?\bas \$\$(.*?)\$\$`)
	migrations := store.Migrations()
	functions := 0
	for name := range readDynamicSQL {
		body, err := fs.ReadFile(migrations, "migrations/"+name)
		if err != nil {
			t.Fatal(err)
		}
		sql := string(body)
		if !dynamicSQLWasRead(name, sql) {
			t.Errorf("migration %s has changed since it was read. %s", name, readDynamicSQLAgain)
		}
		before, err := inspectSQLForProjectionWrites(sql)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		after, err := inspectSQLForProjectionWrites(sql + oneMore)
		if err != nil || len(after.unresolved) != len(before.unresolved)+1 || dynamicSQLWasRead(name, sql+oneMore) {
			t.Errorf("%s with one more statement holds %d unresolved texts (%v), before %d, and counts as read %t; want one more, unread",
				name, len(after.unresolved), err, len(before.unresolved), dynamicSQLWasRead(name, sql+oneMore))
		}
		if !dynamicSQLWasRead(name, "-- Another comment.\n"+sql) {
			t.Errorf("%s counts as unread once a comment line is added", name)
		}
		if dynamicSQLWasRead("20991231000000_"+name, sql) {
			t.Errorf("the text of %s counts as read in another migration", name)
		}
		for _, function := range runsText.FindAllStringSubmatch(sql, -1) {
			label, stored := function[1], function[2]
			if !strings.Contains(stored, "execute") {
				continue
			}
			functions++
			if found, err := readMigrationHolding(migrations, stored); err != nil || found != name {
				t.Errorf("the body of %s was read in %q (%v), want %s", label, found, err, name)
			}
			if found, err := readMigrationHolding(migrations, strings.Replace(stored, "execute", "execute 'select 1'; execute", 1)); err != nil || found != "" {
				t.Errorf("another body of %s was read in %q (%v), want in none", label, found, err)
			}
		}
	}
	if functions == 0 {
		t.Error("no listed migration holds a function that runs text, so no stored function was checked")
	}
}
