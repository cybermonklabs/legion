package sqlcheck

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// keyColumns are the columns whose comparison to a bound value keys a relation of tree state to the
// rows of the key it names (isProjectRead). A relation keyed by another column is read
// project-wide to the classifier: give its read the guard, or add its column here where the column
// names one key's rows. issue_release_id names one issue's release, a row keyed by its issue;
// write_id and outbox_row each name one status write's row.
var keyColumns = []string{"key", "issue", "tree", "token", "claim", "claim_token", "id", "issue_key", "artifact_id", "issue_release_id", "write_id", "outbox_row"}

// classedMu guards classed. A parse inside it takes libpgquery.Lock, which no holder of that lock
// waits on classedMu under.
var classedMu sync.Mutex

// classed is each text isProjectRead has classed, with its class.
var classed = map[string]class{}

type class struct {
	read bool
	err  error
}

// isProjectRead is whether text reads tree state project-wide: a statement of it whose top-level
// command is a SELECT reads a table of tree state (Load) that is not keyed at its query level, or
// walks a recursive WITH that reads one, or a statement of it calls a function whose body does.
//
// Each query level is judged on its own (levels.go): the SELECT itself, each part of a UNION,
// INTERSECT or EXCEPT, each WITH query, each subquery of a FROM, and each subquery of an expression
// (an EXISTS, an IN, a scalar or ARRAY subquery, under a NOT or not). Every table of tree state a
// level reads must be keyed there on its own: one of keyColumns, or a repository with its number or
// branch, compared (=, = any()) to a bound value, in the level's WHERE or in a join's condition
// (an outer join's keys only its nullable side). A bound value is a parameter ($n, or inside a
// function's body an argument its call binds), a column of a relation already keyed at that level
// or at a level that holds it (`claims c join issues i on i.key = c.issue where c.token = $1` keys
// both), a row of a function over bound values (`unnest($1) k`), or a subquery whose one output is
// one. A constant binds nothing, and neither does a column of an unkeyed relation, so `issues i,
// claims c where i.key = $1` reads every claim. Only the keys every branch of an OR gives a
// relation key it, and a NOT keys nothing: under `$1 is null or key = any($1)`, a null parameter
// reads every row. A subquery is keyed by its own level's keys, with the keyed columns of the levels
// that hold it in sight. It keys a relation of theirs only as a semi-join: a key column IN a
// subquery whose one output is a bound value, or compared inside a positive EXISTS to a value the
// subquery binds with its own keys (`exists (select 1 from issues i where i.key = h.issue and
// i.tree = $2)` keys h by its issue), since the rows such a condition lets through are those of the
// keyed rows alone. The classifier does not use an EXISTS over an aggregate with no GROUP BY or
// over a subquery with HAVING to bind a key (semijoin). A subquery of the FROM that is not keyed on
// its own is keyed where the level compares one of its plain outputs to a bound value and
// PostgreSQL would push that equality into it, which it does not past a window function
// (pushedDown). A WITH whose top-level command is an INSERT, an UPDATE or a DELETE is a write,
// which the write fence holds. A keyed statement that calls a function with an unkeyed body reads
// tree state project-wide:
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
// refuses answers its error: the statement is not classed. A statement whose top-level command is
// not a SELECT is judged for the functions it calls alone.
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
		_, selects := statement.Stmt["SelectStmt"]
		j, err := judgeStatement(statement.Stmt, &scope{s: s, params: params, expanded: expanded, reads: selects})
		if j.read || err != nil {
			return j.read, err
		}
	}
	return false, nil
}

// namesTable is whether node, a parse tree, names one of tables, or any table where tables is nil:
// in a relation, a RangeVar of a FROM, or as the table an INSERT, UPDATE or DELETE inside it
// writes and answers (`with held as (update outbox … returning …) select * from held`), whose
// parse tree holds its relname without a RangeVar.
func namesTable(node any, tables map[string]bool) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return namesTable(item, tables) })
	case map[string]any:
		if name, ok := typed["relname"].(string); ok && (tables == nil || tables[name]) {
			return true
		}
		for _, value := range typed {
			if namesTable(value, tables) {
				return true
			}
		}
	}
	return false
}

// statementKeys is which keys a relation is compared by to a bound value.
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
