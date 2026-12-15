package sqlcheck

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
)

// keyColumns are the columns whose comparison to a parameter binds a read of tree state to the rows
// of the key it names (isProjectRead). A read bound by another column is a project read to the
// classifier: give it the guard, or add its column here where the column names one key's rows.
var keyColumns = []string{"key", "issue", "tree", "token", "claim", "claim_token", "id", "issue_key", "artifact_id"}

// classedMu guards classed. A parse inside it takes libpgquery.Lock, which no holder of that lock
// waits on classedMu under.
var classedMu sync.Mutex

// classed is each text isProjectRead has classed, with its class.
var classed = map[string]class{}

type class struct {
	read bool
	err  error
}

// isProjectRead is whether text reads tree state project-wide: one of its statements, or of the
// body of a function one of them calls, has a SELECT (a WITH's among them) as its top-level
// command, reads a table of tree state (Load), and walks a recursive WITH or no key binds it. A key
// binds it where one of keyColumns, or a repository with its number or branch, is compared to a
// parameter (or any() of one), and neither a NOT nor an OR with a branch the key does not bind
// holds the comparison: under `$1 is null or key = any($1)`, a null parameter reads every row. A
// UNION, INTERSECT or EXCEPT is keyed only where each of its parts that reads a relation is, as an
// OR's branches are, each part with the keys of the WITH queries it reads: under `… where project =
// $1 union all … where issue = any($2)`, the first part reads every row of the project. A NOT
// negates what a subquery under it answers, not the rows it reads: a statement whose reads of tree
// state are all inside such subqueries is keyed where each of them is (boundRead), as `not exists
// (select 1 from issues where key = $1)` reads one issue. A WITH whose top-level command is an
// INSERT, an UPDATE or a DELETE is a write, which the write fence holds. A statement keyed itself
// that calls a function whose body is not reads tree state project-wide: the rows the body reads
// are the project's, whatever the caller does with them. Inside a body the function's own
// arguments are parameters, as $n is, since its caller binds them (parameters). The tree is
// PostgreSQL's parser's, through pg_query_go.
func isProjectRead(text string) (bool, error) {
	tables, bodies := treeState.Load(), functions.Load()
	if tables == nil || bodies == nil {
		return false, errNotLoaded
	}
	classedMu.Lock()
	defer classedMu.Unlock()
	if known, ok := classed[text]; ok {
		return known.read, known.err
	}
	read, err := classify(text, nil, *tables, *bodies, nil)
	classed[text] = class{read, err}
	return read, err
}

// parameters are the names a statement reads a bound value by beside $n: inside a function's body
// its input arguments, bare and qualified by its name (inputArguments), and in a statement the rows
// of unnest() over parameters, by the name of their relation (withUnnestedRows). A name is a
// column reference's names joined by dots; "<relation>.*" admits each column of that relation.
type parameters map[string]bool

// classify is isProjectRead of text over tables, with arguments the parameters of the body text is
// a statement of (nil for a statement Go sends), the bodies of the database's own functions and the
// functions whose bodies hold this one (expanded, so a function that calls itself ends), with
// classedMu held.
func classify(text string, arguments parameters, tables map[string]bool, bodies map[string]function, expanded []string) (bool, error) {
	tree, err := parseJSON(text)
	if err != nil {
		// PL/pgSQL runs an expression as the body of a SELECT, and holds the expression alone, which
		// the statement parser refuses: `design_news_recipient(a, b, c)` is a body's query.
		if wrapped, wrappedErr := parseJSON("select " + text); wrappedErr == nil {
			tree, err = wrapped, nil
		}
	}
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
	for _, statement := range parsed.Stmts {
		if read, err := classifyCalls(statement.Stmt, tables, bodies, expanded); read || err != nil {
			return read, err
		}
		selected, ok := statement.Stmt["SelectStmt"].(map[string]any)
		if !ok || !readsTable(selected, tables) {
			continue
		}
		if with, ok := selected["withClause"].(map[string]any); ok && with["recursive"] == true {
			return true, nil
		}
		if !boundRead(selected, withUnnestedRows(selected, arguments), tables) {
			return true, nil
		}
	}
	return false, nil
}

// boundRead is whether a key binds every read of tables node, a SELECT, makes: its own keys bind
// it (statementKeysWithin), or every read of tree state it makes is inside a subquery a NOT holds
// (negatedSubqueries) and a key binds each of those, since the NOT negates what the subquery
// answers and not the rows it reads.
func boundRead(node any, params parameters, tables map[string]bool) bool {
	if statementKeysWithin(node, nil, params).bound() {
		return true
	}
	rest, negated := negatedSubqueries(node, false)
	if len(negated) == 0 || readsTable(rest, tables) {
		return false
	}
	for _, subquery := range negated {
		if readsTable(subquery, tables) && !boundRead(subquery, params, tables) {
			return false
		}
	}
	return true
}

// negatedSubqueries is node with every subquery a NOT holds left out, and those subqueries (the
// subselect of each SubLink inside a NOT's argument), outer ones only: a subquery's own subqueries
// are read with it.
func negatedSubqueries(node any, negated bool) (any, []any) {
	switch typed := node.(type) {
	case []any:
		var rest []any
		var found []any
		for _, item := range typed {
			kept, more := negatedSubqueries(item, negated)
			rest, found = append(rest, kept), append(found, more...)
		}
		return rest, found
	case map[string]any:
		if link, ok := typed["SubLink"].(map[string]any); ok && negated {
			return nil, []any{link["subselect"]}
		}
		if boolean, ok := typed["BoolExpr"].(map[string]any); ok && boolean["boolop"] == "NOT_EXPR" {
			negated = true
		}
		rest := map[string]any{}
		var found []any
		for key, value := range typed {
			kept, more := negatedSubqueries(value, negated)
			rest[key], found = kept, append(found, more...)
		}
		return rest, found
	}
	return node, nil
}

// classifyCalls is whether the body of a function node calls, or of one those bodies call, reads
// tree state project-wide. A function the database holds under a name the statement calls and whose
// body this package could not read answers the error that says so: a read inside it would be seen
// as none.
func classifyCalls(node any, tables map[string]bool, bodies map[string]function, expanded []string) (bool, error) {
	for _, name := range calledFunctions(node) {
		called, ours := bodies[name]
		if !ours || slices.Contains(expanded, name) {
			continue
		}
		if called.err != nil {
			return false, called.err
		}
		for _, body := range called.bodies {
			for _, statement := range body.statements {
				read, err := classify(statement, body.arguments, tables, bodies, append(expanded, name))
				if read || err != nil {
					return read, err
				}
			}
		}
	}
	return false, nil
}

// calledFunctions is the name of each function node calls, innermost names included, each once.
func calledFunctions(node any) []string {
	var names []string
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			names = append(names, calledFunctions(item)...)
		}
	case map[string]any:
		for key, value := range typed {
			if key == "FuncCall" {
				if call, ok := value.(map[string]any); ok {
					if parts := nodeNames(call["funcname"]); len(parts) > 0 {
						names = append(names, parts[len(parts)-1])
					}
				}
			}
			names = append(names, calledFunctions(value)...)
		}
	}
	return slices.Compact(slices.Sorted(slices.Values(names)))
}

// readsTable is whether node, a parse tree, reads one of tables: names it in a relation, a RangeVar
// of a FROM, or the table an INSERT, UPDATE or DELETE inside it writes and answers (`with held as
// (update outbox … returning …) select * from held`).
func readsTable(node any, tables map[string]bool) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return readsTable(item, tables) })
	case map[string]any:
		if name, ok := typed["relname"].(string); ok && tables[name] {
			return true
		}
		for _, value := range typed {
			if readsTable(value, tables) {
				return true
			}
		}
	}
	return false
}

// statementKeys is which keys a statement compares to a parameter.
type statementKeys struct {
	column, repo, repoPart bool
}

// bound is whether the keys bind a read to one key's rows: a key column, or a repository with its
// number or branch.
func (k statementKeys) bound() bool {
	return k.column || (k.repo && k.repoPart)
}

func (k statementKeys) and(other statementKeys) statementKeys {
	return statementKeys{k.column || other.column, k.repo || other.repo, k.repoPart || other.repoPart}
}

// or is the keys both of two branches hold: a read each branch binds, by whichever key, is bound.
func (k statementKeys) or(other statementKeys) statementKeys {
	if k.bound() && other.bound() {
		return statementKeys{column: true}
	}
	return statementKeys{k.column && other.column, k.repo && other.repo, k.repoPart && other.repoPart}
}

// statementKeysWithin is the keys that bind node, a parse tree, where ctes are the keys of each
// WITH query its statement holds, by name, and params the names it reads a bound value by beside
// $n: every key of an AND's arguments, of a comparison's own key and of any other node's parts; only
// the keys every branch of an OR, and every part of a set operation (UNION, INTERSECT, EXCEPT) that
// reads a relation, holds (a part such as `select unnest($1)` reads no row); none under a NOT; and a
// WITH query's own keys where the body reads it (its RangeVar), never from the WITH clause itself,
// so a keyed WITH query the body never reads, or reads only under a NOT, binds nothing.
func statementKeysWithin(node any, ctes map[string]statementKeys, params parameters) statementKeys {
	var keys statementKeys
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			keys = keys.and(statementKeysWithin(item, ctes, params))
		}
	case map[string]any:
		if clause, ok := typed["withClause"]; ok && clause != nil {
			body := maps.Clone(typed)
			delete(body, "withClause")
			return statementKeysWithin(body, withQueryKeys(clause, ctes, params), params)
		}
		if op, _ := typed["op"].(string); strings.HasPrefix(op, "SETOP_") && op != "SETOP_NONE" {
			switch left, right := typed["larg"], typed["rarg"]; {
			case !readsRelation(left):
				return statementKeysWithin(right, ctes, params)
			case !readsRelation(right):
				return statementKeysWithin(left, ctes, params)
			default:
				return statementKeysWithin(left, ctes, params).or(statementKeysWithin(right, ctes, params))
			}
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
						keys = statementKeysWithin(arg, ctes, params)
					} else {
						keys = keys.or(statementKeysWithin(arg, ctes, params))
					}
				}
				return keys
			}
			return statementKeysWithin(boolean["args"], ctes, params)
		}
		if expr, ok := typed["A_Expr"].(map[string]any); ok {
			keys = keyCompared(expr, params)
		}
		for _, value := range typed {
			keys = keys.and(statementKeysWithin(value, ctes, params))
		}
	}
	return keys
}

// readsRelation is whether node, a parse tree, names a relation (a RangeVar): a table, a view or a
// WITH query. A function's rows (unnest($1)) are no relation, and a call of one of the database's
// own functions is classed on its own (classifyCalls).
func readsRelation(node any) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(typed, readsRelation)
	case map[string]any:
		if _, ok := typed["RangeVar"]; ok {
			return true
		}
		for _, value := range typed {
			if readsRelation(value) {
				return true
			}
		}
	}
	return false
}

// withQueryKeys is outer and the keys of each query of clause, a WITH clause, by its name: each
// query read with the keys of the queries before it.
func withQueryKeys(clause any, outer map[string]statementKeys, params parameters) map[string]statementKeys {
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
			known[name] = statementKeysWithin(common["ctequery"], known, params)
		}
	}
	return known
}

// keyCompared is expr's key when it is `column = parameter`, either way round, or
// `column = any(parameter)`.
func keyCompared(expr map[string]any, params parameters) statementKeys {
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
		if !isParameter(side[1], params) {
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

// isParameter is whether node is a parameter, through casts and lower(): $n, or a column reference
// params names (a function's argument inside its body, a row of unnest() over parameters).
func isParameter(node any, params parameters) bool {
	typed, _ := node.(map[string]any)
	if _, ok := typed["ParamRef"]; ok {
		return true
	}
	if column, ok := typed["ColumnRef"].(map[string]any); ok {
		fields := nodeNames(column["fields"])
		return len(fields) != 0 && (params[strings.Join(fields, ".")] || (len(fields) == 2 && params[fields[0]+".*"]))
	}
	if cast, ok := typed["TypeCast"].(map[string]any); ok {
		return isParameter(cast["arg"], params)
	}
	if call, ok := typed["FuncCall"].(map[string]any); ok {
		args, _ := call["args"].([]any)
		name := nodeNames(call["funcname"])
		return len(args) == 1 && len(name) > 0 && name[len(name)-1] == "lower" && isParameter(args[0], params)
	}
	return false
}

// withUnnestedRows is params with the rows of each unnest() over parameters in node's FROM lists,
// a set the caller binds: by its alias, bare and as "<alias>.*" (`unnest($1) k`, `unnest(p_repos,
// p_numbers) pr(repo, number)`), or as unnest where it has none. A row of unnest() over anything
// else (a column, a subquery) is no parameter.
func withUnnestedRows(node any, params parameters) parameters {
	var found []string
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			if function, ok := typed["RangeFunction"].(map[string]any); ok && unnestsParameters(function, params) {
				alias, _ := function["alias"].(map[string]any)
				name, _ := alias["aliasname"].(string)
				if name == "" {
					name = "unnest"
				}
				found = append(found, name)
			}
			for _, value := range typed {
				walk(value)
			}
		}
	}
	walk(node)
	if len(found) == 0 {
		return params
	}
	with := maps.Clone(params)
	if with == nil {
		with = parameters{}
	}
	for _, name := range found {
		with[name], with[name+".*"] = true, true
	}
	return with
}

// unnestsParameters is whether a RangeFunction is one call of unnest whose every argument is a
// parameter.
func unnestsParameters(function map[string]any, params parameters) bool {
	calls, _ := function["functions"].([]any)
	if len(calls) != 1 {
		return false
	}
	pair, _ := calls[0].(map[string]any)
	list, _ := pair["List"].(map[string]any)
	items, _ := list["items"].([]any)
	if len(items) == 0 {
		return false
	}
	first, _ := items[0].(map[string]any)
	call, ok := first["FuncCall"].(map[string]any)
	if !ok {
		return false
	}
	if name := nodeNames(call["funcname"]); len(name) == 0 || name[len(name)-1] != "unnest" {
		return false
	}
	args, _ := call["args"].([]any)
	return len(args) != 0 && !slices.ContainsFunc(args, func(arg any) bool { return !isParameter(arg, params) })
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
