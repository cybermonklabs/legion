package sqlcheck

import (
	"maps"
	"slices"
)

// key keys the level's relations by quals until no more is keyed: a relation is keyed once its keys
// bind it, or once its rows are bound, and a relation keyed keys the ones its columns are compared
// to.
func (lv *level) key(quals []qual) {
	for changed := true; changed; {
		changed = false
		keys := map[*relation]statementKeys{}
		for _, q := range quals {
			for r, k := range lv.keysOf(q) {
				keys[r] = keys[r].and(k)
			}
		}
		for _, r := range lv.relations {
			if r.read && r.push != nil {
				if columns := lv.boundOutputs(r, quals); len(columns) != 0 && r.push(columns) {
					changed = true
				}
			}
			rowsBound := r.rows != nil && r.rows()
			if (keys[r].bound() || rowsBound) && !r.keyed {
				r.keyed, changed = true, true
			}
		}
	}
}

// boundOutputs is the columns of r, a subquery of the FROM, that quals compare outside any OR or
// NOT to a bound value.
func (lv *level) boundOutputs(r *relation, quals []qual) []string {
	var columns []string
	for _, q := range quals {
		if !slices.Contains(q.targets, r) {
			continue
		}
		for _, conjunct := range conjuncts(q.expr) {
			for _, side := range equality(conjunct, false) {
				if own, column := lv.column(side[0], []*relation{r}); own == r && lv.boundValue(side[1]) {
					columns = append(columns, column)
				}
			}
		}
	}
	return columns
}

// keysOf is the keys q gives the relations it may key.
func (lv *level) keysOf(q qual) map[*relation]statementKeys {
	keys := lv.keysIn(q.expr, q.targets)
	for _, column := range q.using {
		left, right := owner(column, q.left), owner(column, q.right)
		if left == nil || right == nil {
			continue
		}
		leftKey, rightKey := left.keyOf(column), right.keyOf(column)
		if leftKey == (statementKeys{}) && rightKey == (statementKeys{}) {
			continue
		}
		if keys == nil {
			keys = map[*relation]statementKeys{}
		}
		if rightKey != (statementKeys{}) && slices.Contains(q.targets, right) && left.boundColumn(column) {
			keys[right] = keys[right].and(rightKey)
		}
		if leftKey != (statementKeys{}) && slices.Contains(q.targets, left) && right.boundColumn(column) {
			keys[left] = keys[left].and(leftKey)
		}
	}
	return keys
}

// keysIn is the keys node, a condition, gives targets: every key of an AND's arguments; only the
// keys every branch of an OR gives a relation; none under a NOT; a key expression compared to
// a bound value (`c.token = $1`, `i.key = c.issue` once c is keyed, `key = any($1)`);
// a key column IN a subquery whose one output is a bound value; and a key column an EXISTS
// compares to a value its subquery binds (semijoin).
func (lv *level) keysIn(node any, targets []*relation) map[*relation]statementKeys {
	typed := asMap(node)
	if boolean := asMap(typed["BoolExpr"]); boolean != nil {
		args := asList(boolean["args"])
		switch boolean["boolop"] {
		case "NOT_EXPR":
			return nil
		case "OR_EXPR":
			var keys map[*relation]statementKeys
			for i, arg := range args {
				branch := lv.keysIn(arg, targets)
				if i == 0 {
					keys = branch
					continue
				}
				for r, k := range keys {
					if other, ok := branch[r]; ok {
						keys[r] = k.or(other)
					} else {
						delete(keys, r)
					}
				}
			}
			return keys
		}
		keys := map[*relation]statementKeys{}
		for _, arg := range args {
			for r, k := range lv.keysIn(arg, targets) {
				keys[r] = keys[r].and(k)
			}
		}
		return keys
	}
	keys := map[*relation]statementKeys{}
	for _, side := range equality(node, true) {
		if r, key := lv.expressionKey(side[0], targets); r != nil && key != (statementKeys{}) && lv.boundValue(side[1]) {
			keys[r] = keys[r].and(key)
		}
	}
	if link := asMap(typed["SubLink"]); link != nil {
		switch link["subLinkType"] {
		case "ANY_SUBLINK":
			if name := nodeNames(link["operName"]); len(name) == 0 || slices.Equal(name, []string{"="}) {
				if r, column := lv.column(link["testexpr"], targets); r != nil && r.keyOf(column) != (statementKeys{}) {
					if j, err := judgeStatement(asMap(link["subselect"]), lv.inner(), false); err == nil && !j.read && oneBoundOutput(j) {
						keys[r] = keys[r].and(r.keyOf(column))
					}
				}
			}
		case nil, "EXISTS_SUBLINK":
			for r, k := range lv.semijoin(asMap(asMap(link["subselect"])["SelectStmt"]), targets) {
				keys[r] = keys[r].and(k)
			}
		}
	}
	return keys
}

// expressionKey includes the indexed recipient selector for a retro wake. It bounds one
// recipient's rows even when their workers ran in a different physical tree.
func (lv *level) expressionKey(node any, targets []*relation) (*relation, statementKeys) {
	if r, column := lv.column(node, targets); r != nil {
		return r, r.keyOf(column)
	}
	args := asList(asMap(asMap(node)["CoalesceExpr"])["args"])
	if len(args) == 2 && asMap(args[0])["ColumnRef"] != nil && asMap(args[1])["ColumnRef"] != nil {
		r, recipient := lv.column(args[0], targets)
		fallback, tree := lv.column(args[1], targets)
		if r != nil && r == fallback && r.table == "run_retros" && recipient == "recipient_root" && tree == "tree" {
			return r, statementKeys{column: true}
		}
	}
	return nil, statementKeys{}
}

// semijoin is the keys an EXISTS gives targets through query, its subquery: a key column of a
// relation of this level that the subquery's WHERE, or an inner join of its FROM, compares outside
// any OR or NOT to a value the subquery binds with its own keys. `exists (select 1 from issues i
// where i.key = h.issue and i.tree = $2)` keys h by its issue, as `h.issue in (select i.key from
// issues i where i.tree = $2)` does: the rows of h it answers are those of tree $2's issues. An
// EXISTS over an aggregate with no GROUP BY, or with a HAVING, keys nothing: the aggregate answers
// one row whatever it reads, so `exists (select count(*) from issues i where i.key = h.issue and
// i.tree = $2)` is true of every row of h.
func (lv *level) semijoin(query map[string]any, targets []*relation) map[*relation]statementKeys {
	if query == nil || isSetOperation(query) || query["withClause"] != nil || query["havingClause"] != nil ||
		(len(asList(query["groupClause"])) == 0 && callsWhere(query["targetList"], lv.aggregate)) {
		return nil
	}
	sub := &level{sc: lv.inner().withParams(levelParameters(query, lv.sc.params, lv.sc.s.functions))}
	quals := sub.collect(query["fromClause"])
	quals = append(quals, qual{expr: query["whereClause"], targets: slices.Clone(sub.relations)})
	sub.key(quals)
	keys := map[*relation]statementKeys{}
	for _, q := range quals {
		if len(q.targets) == 0 || len(q.targets) != len(q.left)+len(q.right) && q.left != nil {
			continue
		}
		for _, conjunct := range conjuncts(q.expr) {
			for _, side := range equality(conjunct, false) {
				if own, _ := sub.column(side[0], sub.relations); own != nil {
					continue
				}
				if r, column := lv.column(side[0], targets); r != nil && r.keyOf(column) != (statementKeys{}) && sub.boundValue(side[1]) {
					keys[r] = keys[r].and(r.keyOf(column))
				}
			}
		}
	}
	return keys
}

// equality is the two sides of node, a condition, in both orders, where it is an equality: `a = b`,
// by PostgreSQL's `=` however it is spelled (`OPERATOR(pg_catalog.=)`), and where orAny holds, also
// `a = any(b)`. Nil for any other node.
func equality(node any, orAny bool) [][2]any {
	expr := asMap(asMap(node)["A_Expr"])
	kind, _ := expr["kind"].(string)
	if expr == nil || (kind != "" && kind != "AEXPR_OP" && (!orAny || kind != "AEXPR_OP_ANY")) {
		return nil
	}
	if name := nodeNames(expr["name"]); !slices.Equal(name, []string{"="}) && !slices.Equal(name, []string{"pg_catalog", "="}) {
		return nil
	}
	return [][2]any{{expr["lexpr"], expr["rexpr"]}, {expr["rexpr"], expr["lexpr"]}}
}

// callsWhere is whether node, an expression of one query level, calls a function test answers true
// of: a subquery inside it is a level of its own, and its calls are not looked at.
func callsWhere(node any, test func(call map[string]any) bool) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return callsWhere(item, test) })
	case map[string]any:
		if typed["SubLink"] != nil {
			return false
		}
		if call := asMap(typed["FuncCall"]); call != nil && test(call) {
			return true
		}
		for _, value := range typed {
			if callsWhere(value, test) {
				return true
			}
		}
	}
	return false
}

// aggregate is whether call is an aggregate's: `count(*)`, or a function the database holds as an
// aggregate (schema.aggregates), called with no OVER, which would make it a window function.
func (lv *level) aggregate(call map[string]any) bool {
	return call["over"] == nil && (call["agg_star"] == true || lv.sc.s.aggregates[lastName(call["funcname"])])
}

// conjuncts is the arguments of node's AND, and of the ANDs inside them, or node itself.
func conjuncts(node any) []any {
	boolean := asMap(asMap(node)["BoolExpr"])
	if boolean == nil {
		return []any{node}
	}
	if op := boolean["boolop"]; op != nil && op != "AND_EXPR" {
		return nil
	}
	var parts []any
	for _, arg := range asList(boolean["args"]) {
		parts = append(parts, conjuncts(arg)...)
	}
	return parts
}

// oneBoundOutput is whether a judged query answers one output, a bound value.
func oneBoundOutput(j judged) bool {
	if j.star {
		return j.bounded && j.starBound && len(j.columns) == 0
	}
	return len(j.bound) == 1 && j.bound[0]
}

// keyOf reports whether a relation's column identifies one issue/tree or part of a pull request.
func (r *relation) keyOf(column string) statementKeys {
	switch r.table {
	case "core_subjects", "core_events", "core_effects":
		// An event key or effect id is only unique within a subject, not across issues.
		return statementKeys{column: column == "subject"}
	}
	switch {
	case slices.Contains(keyColumns, column):
		return statementKeys{column: true}
	case column == "repo":
		return statementKeys{repo: true}
	case column == "number" || column == "branch":
		return statementKeys{repoPart: true}
	}
	return statementKeys{}
}

// column is the relation of this level that node, a column reference through casts and lower(),
// names, and the column, where targets holds that relation: by its name, or as the one relation of
// the level that holds a column of that name. A parameter names none.
func (lv *level) column(node any, targets []*relation) (*relation, string) {
	for {
		typed := asMap(node)
		if cast := asMap(typed["TypeCast"]); cast != nil {
			node = cast["arg"]
			continue
		}
		if call := asMap(typed["FuncCall"]); call != nil && lastName(call["funcname"]) == "lower" && len(asList(call["args"])) == 1 {
			node = asList(call["args"])[0]
			continue
		}
		break
	}
	ref := asMap(asMap(node)["ColumnRef"])
	if ref == nil || isStar(ref) || isParameter(node, lv.sc.params) {
		return nil, ""
	}
	fields := nodeNames(ref["fields"])
	var r *relation
	if len(fields) >= 2 {
		r = named(fields[len(fields)-2], lv.relations)
	} else if len(fields) == 1 {
		r = owner(fields[0], lv.relations)
	}
	if r == nil || !slices.Contains(targets, r) {
		return nil, ""
	}
	return r, fields[len(fields)-1]
}

// reference is the relation a column reference names, in this level or, innermost first, a level
// that holds it, and the column (empty for `t.*`).
func (lv *level) reference(ref map[string]any) (*relation, string) {
	fields := nodeNames(ref["fields"])
	if len(fields) == 0 {
		return nil, ""
	}
	for _, relations := range append([][]*relation{lv.relations}, lv.sc.outer...) {
		switch {
		case isStar(ref):
			if r := named(fields[len(fields)-1], relations); r != nil {
				return r, ""
			}
		case len(fields) >= 2:
			if r := named(fields[len(fields)-2], relations); r != nil {
				return r, fields[len(fields)-1]
			}
		default:
			if r := owner(fields[0], relations); r != nil {
				return r, fields[0]
			}
		}
	}
	return nil, ""
}

// named is the relation of relations that goes by name.
func named(name string, relations []*relation) *relation {
	for _, r := range relations {
		if r.name == name {
			return r
		}
	}
	return nil
}

// owner is the one relation of relations that holds column, or the one whose columns are not known
// where none of the others holds it; nil where it is none, or more than one.
func owner(column string, relations []*relation) *relation {
	var holders, unknown []*relation
	for _, r := range relations {
		if r.columns[column] {
			holders = append(holders, r)
		} else if !r.known {
			unknown = append(unknown, r)
		}
	}
	switch {
	case len(holders) == 1:
		return holders[0]
	case len(holders) == 0 && len(unknown) == 1:
		return unknown[0]
	}
	return nil
}

// isStar is whether a column reference is `*` or `t.*`.
func isStar(ref map[string]any) bool {
	fields := asList(ref["fields"])
	return len(fields) != 0 && asMap(fields[len(fields)-1])["A_Star"] != nil
}

// boundValue is whether node, an expression of the level, is a bound value: it reads a parameter,
// a bound column (of a keyed relation of this level or of one that holds it, or a bound output of a
// query's rows), or a subquery whose one output is a bound value, and nothing else: no column of an
// unkeyed relation, and no value of a function of the database's own whose rows are not values of
// its arguments (function.argumentRows). A constant alone binds nothing, as a key compared to a
// constant binds nothing; an EXISTS, which answers true or false, neither binds nor unbinds.
func (lv *level) boundValue(node any) bool {
	reads, unbound := false, false
	var walk func(any)
	walk = func(item any) {
		switch typed := item.(type) {
		case []any:
			for _, each := range typed {
				walk(each)
			}
		case map[string]any:
			if _, ok := typed["ParamRef"]; ok {
				reads, unbound = reads || isParameter(typed, lv.sc.params), unbound || !isParameter(typed, lv.sc.params)
				return
			}
			if ref := asMap(typed["ColumnRef"]); ref != nil {
				own := isParameter(typed, lv.sc.params)
				if r, column := lv.reference(ref); !own && r != nil {
					own = (isStar(ref) && r.keyed) || (!isStar(ref) && r.boundColumn(column))
				}
				reads, unbound = reads || own, unbound || !own
				return
			}
			if link := asMap(typed["SubLink"]); link != nil {
				switch link["subLinkType"] {
				case "EXPR_SUBLINK", "ARRAY_SUBLINK":
					j, err := judgeStatement(asMap(link["subselect"]), lv.inner(), false)
					own := err == nil && !j.read && oneBoundOutput(j)
					reads, unbound = reads || own, unbound || !own
				}
				return
			}
			if call := asMap(typed["FuncCall"]); call != nil {
				if held, ours := lv.sc.s.functions[lastName(call["funcname"])]; ours && !held.argumentRows {
					unbound = true
					return
				}
			}
			for _, value := range typed {
				walk(value)
			}
		}
	}
	walk(node)
	return reads && !unbound
}

// pushedValue is the name a pushed-down equality reads its bound value by (pushedDown).
const pushedValue = "\x00pushed"

// pushedDown is query, a subquery of the FROM whose output names are names (outputColumns), with
// its WHERE also requiring each of columns, outputs the level outside compares to a bound value, to
// equal a bound value, as PostgreSQL pushes such an equality down: only an output that is a plain
// column, of a subquery with no LIMIT, OFFSET, DISTINCT or window function (a WINDOW clause, or an
// OVER in its targets, which reads across its partition), and where it groups, a column it groups
// by. `(select issue, array_agg(repo) from cleared_pull_requests group by issue) cl on cl.issue =
// i.key` reads the cleared pull requests of i's issue alone. False where no equality can be pushed.
func pushedDown(query map[string]any, names, columns []string) (map[string]any, bool) {
	if query == nil || isSetOperation(query) || query["limitCount"] != nil || query["limitOffset"] != nil ||
		query["distinctClause"] != nil || query["windowClause"] != nil ||
		callsWhere(query["targetList"], func(call map[string]any) bool { return call["over"] != nil }) {
		return nil, false
	}
	var targets []any
	for _, target := range asList(query["targetList"]) {
		if ref := asMap(asMap(asMap(asMap(target)["ResTarget"])["val"])["ColumnRef"]); ref == nil || !isStar(ref) {
			targets = append(targets, target)
		}
	}
	var equalities []any
	for _, column := range columns {
		i := slices.Index(names, column)
		if i < 0 || i >= len(targets) {
			continue
		}
		value := asMap(asMap(asMap(targets[i])["ResTarget"])["val"])
		ref := asMap(value["ColumnRef"])
		if ref == nil {
			continue
		}
		if group := asList(query["groupClause"]); len(group) != 0 && !slices.ContainsFunc(group, func(item any) bool {
			return slices.Equal(nodeNames(asMap(asMap(item)["ColumnRef"])["fields"]), nodeNames(ref["fields"]))
		}) {
			continue
		}
		equalities = append(equalities, map[string]any{"A_Expr": map[string]any{
			"kind": "AEXPR_OP", "name": []any{map[string]any{"String": map[string]any{"sval": "="}}}, "lexpr": value,
			"rexpr": map[string]any{"ColumnRef": map[string]any{"fields": []any{map[string]any{"String": map[string]any{"sval": pushedValue}}}}},
		}})
	}
	if len(equalities) == 0 {
		return nil, false
	}
	if where := query["whereClause"]; where != nil {
		equalities = append(equalities, where)
	}
	pushed := maps.Clone(query)
	pushed["whereClause"] = map[string]any{"BoolExpr": map[string]any{"boolop": "AND_EXPR", "args": equalities}}
	return pushed, true
}
