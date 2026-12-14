//go:build cgo

package record

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

// isProjectRead is whether text, a statement the walk lists for a tree-state table, reads that
// state project-wide: its top-level command is a SELECT (a WITH's among them), and it walks a
// recursive WITH or no key binds it. A key binds it where one of keyColumns, or a repository with
// its number or branch, is compared to a parameter (or any() of one), and neither a NOT nor an OR
// with a branch the key does not bind holds the comparison: under `$1 is null or key = any($1)`,
// a null parameter reads every row. A UNION, INTERSECT or EXCEPT is keyed only where each of its
// parts is, as an OR's branches are, each part with the keys of the WITH queries it reads: under
// `… where project = $1 union all … where issue = any($2)`, the first part reads every row of
// the project. A WITH whose top-level command is an INSERT, an UPDATE or a DELETE is a write,
// which the write fence holds. The tree is PostgreSQL's parser's, of the text with each part the
// walk could not read ({label}) as a number.
func isProjectRead(text string) (bool, error) {
	tree, err := pg_query.ParseToJSON(claimwalk.Unread.ReplaceAllString(text, "0"))
	if err != nil {
		return false, err
	}
	var parsed struct {
		Stmts []struct {
			Stmt map[string]any `json:"stmt"`
		} `json:"stmts"`
	}
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
		return false, err
	}
	if len(parsed.Stmts) != 1 {
		return false, nil
	}
	selected, ok := parsed.Stmts[0].Stmt["SelectStmt"].(map[string]any)
	if !ok {
		return false, nil
	}
	if with, ok := selected["withClause"].(map[string]any); ok && with["recursive"] == true {
		return true, nil
	}
	keys := statementKeysOf(selected)
	return !keys.column && !(keys.repo && keys.repoPart), nil
}

// statementKeys is which keys a statement compares to a parameter.
type statementKeys struct {
	column, repo, repoPart bool
}

func (k statementKeys) and(other statementKeys) statementKeys {
	return statementKeys{k.column || other.column, k.repo || other.repo, k.repoPart || other.repoPart}
}

func (k statementKeys) or(other statementKeys) statementKeys {
	return statementKeys{k.column && other.column, k.repo && other.repo, k.repoPart && other.repoPart}
}

// statementKeysOf is the keys that bind node, a parse tree (statementKeysWithin, with no WITH
// query known).
func statementKeysOf(node any) statementKeys {
	return statementKeysWithin(node, nil)
}

// statementKeysWithin is the keys that bind node, a parse tree, where ctes are the keys of each
// WITH query its statement holds, by name: every key of an AND's arguments, of a comparison's own
// key and of any other node's parts; only the keys every branch of an OR, and every part of a set
// operation (UNION, INTERSECT, EXCEPT), holds; none under a NOT; and a WITH query's own keys where
// the body reads it (its RangeVar), never from the WITH clause itself, so a keyed WITH query the
// body never reads, or reads only under a NOT, binds nothing.
func statementKeysWithin(node any, ctes map[string]statementKeys) statementKeys {
	var keys statementKeys
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			keys = keys.and(statementKeysWithin(item, ctes))
		}
	case map[string]any:
		if clause, ok := typed["withClause"]; ok && clause != nil {
			body := maps.Clone(typed)
			delete(body, "withClause")
			return statementKeysWithin(body, withQueryKeys(clause, ctes))
		}
		if op, _ := typed["op"].(string); strings.HasPrefix(op, "SETOP_") && op != "SETOP_NONE" {
			return statementKeysWithin(typed["larg"], ctes).or(statementKeysWithin(typed["rarg"], ctes))
		}
		if relation, ok := typed["RangeVar"].(map[string]any); ok {
			if name, _ := relation["relname"].(string); relation["schemaname"] == nil {
				return ctes[name]
			}
			return keys
		}
		if boolean, ok := typed["BoolExpr"].(map[string]any); ok {
			args, _ := boolean["args"].([]any)
			switch op, _ := boolean["boolop"].(string); op {
			case "NOT_EXPR":
				return statementKeys{}
			case "OR_EXPR":
				for i, arg := range args {
					if i == 0 {
						keys = statementKeysWithin(arg, ctes)
					} else {
						keys = keys.or(statementKeysWithin(arg, ctes))
					}
				}
				return keys
			}
			return statementKeysWithin(boolean["args"], ctes)
		}
		if expr, ok := typed["A_Expr"].(map[string]any); ok {
			keys = keyCompared(expr)
		}
		for _, value := range typed {
			keys = keys.and(statementKeysWithin(value, ctes))
		}
	}
	return keys
}

// withQueryKeys is outer and the keys of each query of clause, a WITH clause, by its name: each
// query read with the keys of the queries before it.
func withQueryKeys(clause any, outer map[string]statementKeys) map[string]statementKeys {
	with, ok := clause.(map[string]any)
	if !ok {
		return outer
	}
	known := maps.Clone(outer)
	if known == nil {
		known = map[string]statementKeys{}
	}
	queries, _ := with["ctes"].([]any)
	for _, query := range queries {
		typed, _ := query.(map[string]any)
		common, _ := typed["CommonTableExpr"].(map[string]any)
		if name, ok := common["ctename"].(string); ok {
			known[name] = statementKeysWithin(common["ctequery"], known)
		}
	}
	return known
}

// keyCompared is expr's key when it is `column = parameter`, either way round, or
// `column = any(parameter)`.
func keyCompared(expr map[string]any) statementKeys {
	var keys statementKeys
	kind, _ := expr["kind"].(string)
	if kind != "" && kind != "AEXPR_OP" && kind != "AEXPR_OP_ANY" {
		return keys
	}
	if name := nodeNames(expr["name"]); len(name) != 1 || name[0] != "=" {
		return keys
	}
	left, right := expr["lexpr"], expr["rexpr"]
	for _, side := range [][2]any{{left, right}, {right, left}} {
		if !isParameter(side[1]) {
			continue
		}
		switch column := columnName(side[0]); {
		case slices.Contains(keyColumns, column):
			keys.column = true
		case column == "repo":
			keys.repo = true
		case column == "number" || column == "branch":
			keys.repoPart = true
		}
	}
	return keys
}

// columnName is the last name of node's column reference, through lower() for a repository.
func columnName(node any) string {
	typed, _ := node.(map[string]any)
	if call, ok := typed["FuncCall"].(map[string]any); ok {
		if name := nodeNames(call["funcname"]); len(name) == 0 || name[len(name)-1] != "lower" {
			return ""
		}
		args, _ := call["args"].([]any)
		if len(args) != 1 {
			return ""
		}
		return columnName(args[0])
	}
	column, ok := typed["ColumnRef"].(map[string]any)
	if !ok {
		return ""
	}
	fields := nodeNames(column["fields"])
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

// isParameter is whether node is a parameter, through casts and lower().
func isParameter(node any) bool {
	typed, _ := node.(map[string]any)
	if _, ok := typed["ParamRef"]; ok {
		return true
	}
	if cast, ok := typed["TypeCast"].(map[string]any); ok {
		return isParameter(cast["arg"])
	}
	if call, ok := typed["FuncCall"].(map[string]any); ok {
		args, _ := call["args"].([]any)
		name := nodeNames(call["funcname"])
		return len(args) == 1 && len(name) > 0 && name[len(name)-1] == "lower" && isParameter(args[0])
	}
	return false
}

// nodeNames is the strings of a list of String nodes.
func nodeNames(node any) []string {
	items, _ := node.([]any)
	var names []string
	for _, item := range items {
		typed, _ := item.(map[string]any)
		if text, ok := typed["String"].(map[string]any); ok {
			if value, ok := text["sval"].(string); ok {
				names = append(names, value)
			}
		}
	}
	return names
}

// A key binds a read only where neither a NOT nor an OR with a branch the key does not bind holds
// it: an empty-string or null test of the key's parameter beside the key under an OR reads every
// row when the parameter is empty, and a recursive WITH walks rows the key it starts from does not
// name. An OR every branch of which a key binds stays keyed. A UNION's parts combine as an OR's
// branches do: it is keyed only where every part is, each part with the keys of the WITH queries
// it reads. Each row is a statement and whether it reads tree state project-wide. The control is
// the rows a key binds, which stay keyed.
func TestAKeyBindsAReadOnlyOutsideAnOrOrANot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text    string
		project bool
	}{
		{`select key from issues where key = $1`, false},
		{`select key from issues where $1 = key`, false},
		{`select key from issues where project = $1 and key = any($2::text[])`, false},
		{`select key from issues where project = $1 and ($2 = '' or tree = $2) and key = $3`, false},
		{`select number from pull_requests where lower(repo) = lower($1) and number = $2`, false},
		{`with moved as (update issues set title = $2 where key = $1 returning key) select key from moved`, false},
		{`select exists (select 1 from claims where project = $1 and issue = $2) or exists (select 1 from outbox where issue = $2)`, false},
		{`select h.issue from holds h where h.project = $1 and (exists (select 1 from issues i where i.tree = $2) or exists (select 1 from claims c where c.tree = $2))`, false},
		{`select key from issues where (project = $1 or key = $2)`, true},
		{`select key from issues where project = $1`, true},
		{`select key from issues where ($1 = '' or tree = $1)`, true},
		{`select key from issues where project = $1 and ($2::text[] is null or key = any($2))`, true},
		{`select key from issues where not (key = $1)`, true},
		{`select number from pull_requests where lower(repo) = lower($1)`, true},
		{`with recursive up as (select key, parent from issues where key = any($1)
			union all select i.key, i.parent from issues i join up on i.key = up.parent) select key from up`, true},
		{`update issues set title = $2 where project = $1`, false},
		{`select key from issues where project = $1 union select key from issues where key = $2`, true},
		{`(select token from claims c where c.project = $1 and not c.retired) union all
			(select token from claims c where c.issue = any($2) and c.project = $1 and c.retired) order by token`, true},
		{`select key from issues where key = $1 union all select key from issues where key = $2
			union all select key from issues where project = $3`, true},
		{`select key from issues where key = $1 union all select key from issues where key = any($2)`, false},
		{`with marked as (update claims set state = $2 where token = $1 returning state)
			select state from marked union all select state from claims where token = $1 and not exists (select 1 from marked)`, false},
		{`with c as (select key from issues where key = $1) select key from c union all select key from issues where project = $2`, true},
		{`with mine as (select key from issues where key = $1) select key from issues where project = $2`, true},
		{`with mine as (select key from issues where key = $1) select key from issues i where i.key = $2
			and not exists (select 1 from mine where mine.key = i.key)`, false},
		{`with mine as (select key from issues where key = $1) select key from mine`, false},
		{`select issue from step_starts where declared_wait is not null and not (declared_wait ? 'endedAt')
			and issue in (select key from issues where tree = any($1))`, false},
		{`select issue from step_starts where declared_wait is not null and not (declared_wait ? 'endedAt')
			and issue in (select key from issues where project = $1)`, true},
	} {
		got, err := isProjectRead(row.text)
		if err != nil {
			t.Errorf("%q: %v", row.text, err)
			continue
		}
		if got != row.project {
			t.Errorf("%q reads tree state project-wide: %v, want %v", row.text, got, row.project)
		}
	}
}
