package sqlcheck

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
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
// state are all inside such subqueries is keyed where each of them is keyed at its own level
// (boundRead), as `not exists (select 1 from issues where key = $1)` reads one issue. A WITH whose
// top-level command is an INSERT, an UPDATE or a DELETE is a write, which the write fence holds. A
// statement keyed itself that calls a function whose body is not reads tree state project-wide:
// the rows the body reads are the project's, whatever the caller does with them. Inside a body an
// argument the call binds is a parameter, as $n is, and one it does not bind is none
// (bindArguments). The tree is PostgreSQL's parser's, through pg_query_go.
func isProjectRead(text string) (bool, error) {
	s := loaded.Load()
	if s == nil {
		return false, errNotLoaded
	}
	classedMu.Lock()
	defer classedMu.Unlock()
	if known, ok := classed[text]; ok {
		return known.read, known.err
	}
	read, err := classify(text, nil, "", s, nil)
	classed[text] = class{read, err}
	return read, err
}

// parameters are the names a query level reads a bound value by beside $n: inside a function's
// body each input argument its call binds, bare and qualified by the function's name
// (bindArguments), and in any level the rows of a function over parameters in its FROM, by the
// name of their relation (levelParameters). A name is a column reference's names joined by dots;
// "<relation>.*" admits each column of that relation. Inside a body the parameters hold positional,
// and $n is a parameter only where they hold "$n".
type parameters map[string]bool

// positional marks the parameters of a function's body, where $n names the body's nth argument,
// which is a parameter only where the call binds it.
const positional = "$"

// classify is isProjectRead of text over s, with arguments the parameters of the body text is a
// statement of (nil for a statement Go sends), sqlFunction the name of that function where it is
// written in SQL, whose columns hide its arguments (unhidden), and the functions whose bodies hold
// this one (expanded, so a function that calls itself ends), with classedMu held. A text the parser
// refuses answers its error: the statement is not classed.
func classify(text string, arguments parameters, sqlFunction string, s *schema, expanded []string) (bool, error) {
	tree, err := parseJSON(text)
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
		params := arguments
		if sqlFunction != "" {
			params = unhidden(statement.Stmt, arguments, sqlFunction, s)
		}
		if read, err := classifyCalls(statement.Stmt, params, s, expanded); read || err != nil {
			return read, err
		}
		selected, ok := statement.Stmt["SelectStmt"].(map[string]any)
		if !ok || !readsTable(selected, s.tables) {
			continue
		}
		if with, ok := selected["withClause"].(map[string]any); ok && with["recursive"] == true {
			return true, nil
		}
		if !boundRead(selected, params, s, false) {
			return true, nil
		}
	}
	return false, nil
}

// boundRead is whether a key binds every read of tables node, a SELECT, makes: its keys bind it
// (statementKeysWithin), or every read of tree state it makes is inside a subquery a NOT holds
// (negatedSubqueries) and a key binds each of those, since the NOT negates what the subquery
// answers and not the rows it reads. For such a subquery (own) the keys are its own level's, not
// those of a subquery inside it: in `not exists (select 1 from issues where project = $1 and exists
// (select 1 from claims where token = $2 …))` the inner token binds nothing of the issues read.
func boundRead(node any, params parameters, s *schema, own bool) bool {
	keyed := node
	if own {
		keyed = withoutSubqueries(node)
	}
	if statementKeysWithin(keyed, nil, params, s.functions).bound() {
		return true
	}
	rest, negated := negatedSubqueries(node, false, params, s.functions)
	if len(negated) == 0 || readsTable(rest, s.tables) {
		return false
	}
	for _, subquery := range negated {
		if readsTable(subquery.query, s.tables) && !boundRead(subquery.query, subquery.params, s, true) {
			return false
		}
	}
	return true
}

// withoutSubqueries is node with each subquery of an expression (SubLink) left out: the level the
// query itself reads, whose keys bind its own rows.
func withoutSubqueries(node any) any {
	switch typed := node.(type) {
	case []any:
		kept := make([]any, len(typed))
		for i, item := range typed {
			kept[i] = withoutSubqueries(item)
		}
		return kept
	case map[string]any:
		if _, ok := typed["SubLink"]; ok {
			return nil
		}
		kept := make(map[string]any, len(typed))
		for key, value := range typed {
			kept[key] = withoutSubqueries(value)
		}
		return kept
	}
	return node
}

// scoped is a subquery with the parameters in scope where it stands: the rows of functions over
// parameters of the levels that hold it (levelParameters).
type scoped struct {
	query  any
	params parameters
}

// negatedSubqueries is node with every subquery a NOT holds left out, and those subqueries (the
// subselect of each SubLink inside a NOT's argument), outer ones only, each with the parameters in
// scope there: a subquery's own subqueries are read with it.
func negatedSubqueries(node any, negated bool, params parameters, functions map[string]function) (any, []scoped) {
	switch typed := node.(type) {
	case []any:
		var rest []any
		var found []scoped
		for _, item := range typed {
			kept, more := negatedSubqueries(item, negated, params, functions)
			rest, found = append(rest, kept), append(found, more...)
		}
		return rest, found
	case map[string]any:
		if link, ok := typed["SubLink"].(map[string]any); ok && negated {
			return nil, []scoped{{link["subselect"], params}}
		}
		if boolean, ok := typed["BoolExpr"].(map[string]any); ok && boolean["boolop"] == "NOT_EXPR" {
			negated = true
		}
		level := levelParameters(typed, params, functions)
		rest := map[string]any{}
		var found []scoped
		for key, value := range typed {
			within := level
			if key == "withClause" {
				within = params
			}
			kept, more := negatedSubqueries(value, negated, within, functions)
			rest[key], found = kept, append(found, more...)
		}
		return rest, found
	}
	return node, nil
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
// $n, to which each query level adds the rows its FROM reads of a function over parameters
// (levelParameters): every key of an AND's arguments, of a comparison's own key and of any other
// node's parts; only the keys every branch of an OR, and every part of a set operation (UNION,
// INTERSECT, EXCEPT) that reads a relation, holds (a part such as `select unnest($1)` reads no
// row); none under a NOT; and a WITH query's own keys where the body reads it (its RangeVar), never
// from the WITH clause itself, so a keyed WITH query the body never reads, or reads only under a
// NOT, binds nothing.
func statementKeysWithin(node any, ctes map[string]statementKeys, params parameters, functions map[string]function) statementKeys {
	var keys statementKeys
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			keys = keys.and(statementKeysWithin(item, ctes, params, functions))
		}
	case map[string]any:
		if clause, ok := typed["withClause"]; ok && clause != nil {
			body := maps.Clone(typed)
			delete(body, "withClause")
			return statementKeysWithin(body, withQueryKeys(clause, ctes, params, functions), params, functions)
		}
		params = levelParameters(typed, params, functions)
		if isSetOperation(typed) {
			switch left, right := typed["larg"], typed["rarg"]; {
			case !readsRelation(left):
				return statementKeysWithin(right, ctes, params, functions)
			case !readsRelation(right):
				return statementKeysWithin(left, ctes, params, functions)
			default:
				return statementKeysWithin(left, ctes, params, functions).or(statementKeysWithin(right, ctes, params, functions))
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
						keys = statementKeysWithin(arg, ctes, params, functions)
					} else {
						keys = keys.or(statementKeysWithin(arg, ctes, params, functions))
					}
				}
				return keys
			}
			return statementKeysWithin(boolean["args"], ctes, params, functions)
		}
		if expr, ok := typed["A_Expr"].(map[string]any); ok {
			keys = keyCompared(expr, params)
		}
		for _, value := range typed {
			keys = keys.and(statementKeysWithin(value, ctes, params, functions))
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
func withQueryKeys(clause any, outer map[string]statementKeys, params parameters, functions map[string]function) map[string]statementKeys {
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
			known[name] = statementKeysWithin(common["ctequery"], known, params, functions)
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

// isParameter is whether node is a parameter, through casts and lower(): $n (inside a function's
// body, only an argument its call binds), or a column reference params names (an argument of a
// function inside its body, a row of a function over parameters).
func isParameter(node any, params parameters) bool {
	typed, _ := node.(map[string]any)
	if ref, ok := typed["ParamRef"].(map[string]any); ok {
		number, _ := ref["number"].(float64)
		return !params[positional] || params["$"+strconv.Itoa(int(number))]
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
		return len(args) == 1 && lastName(call["funcname"]) == "lower" && isParameter(args[0], params)
	}
	return false
}

// lastName is the last of a list of String nodes, a function's name without its schema.
func lastName(node any) string {
	names := nodeNames(node)
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1]
}

// asMap is node as an object of the parse tree, nil where it is none.
func asMap(node any) map[string]any {
	typed, _ := node.(map[string]any)
	return typed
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
