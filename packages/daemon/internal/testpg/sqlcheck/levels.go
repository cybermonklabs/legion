package sqlcheck

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// statementKinds are the parse tree's names of a statement that is a query level of its own.
var statementKinds = []string{"SelectStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt"}

// scope is what a query level sees from around it: the names it reads a bound value by beside $n
// (parameters), the relations of the levels that hold it, innermost level first, which a
// correlated reference reads, the WITH queries in scope, the functions whose bodies hold the
// statement (expanded, so a function that calls itself ends), and whether an unkeyed read of tree
// state counts (reads): it does under a top-level SELECT, and not under a write, which the write
// fence holds.
type scope struct {
	s        *schema
	params   parameters
	outer    [][]*relation
	ctes     map[string]judged
	expanded []string
	reads    bool
}

// relation is one relation a query level reads: a table, a WITH query, a subquery or the rows of a
// function, by the name it goes by, with the columns it is known to hold (known: every one).
type relation struct {
	name    string
	columns map[string]bool
	known   bool
	// tree is whether it is a table of tree state, which the level reads project-wide unless the
	// relation is keyed.
	tree bool
	// keyed is whether every row it gives is bound: by a key compared to a bound value (keysIn),
	// or as the rows of a query or a function over bound values.
	keyed bool
	// boundColumns are the columns that are bound values though the relation is not keyed (a
	// query's outputs), and starBound whether the columns of a query's `*` are.
	boundColumns map[string]bool
	starBound    bool
	// rows is, for a relation whose rows depend on the others of its level (a function's or a
	// lateral subquery's), whether they are bound now; nil for the others.
	rows func() bool
	// read is whether the relation's query (a subquery of the FROM) reads tree state
	// project-wide, as its last judgment found, and push judges it again with the level's
	// equalities on the outputs named pushed down into it (pushedDown), answering whether that
	// cleared the read.
	read bool
	push func(columns []string) bool
}

// boundColumn is whether the relation's column is a bound value.
func (r *relation) boundColumn(column string) bool {
	return r.keyed || r.boundColumns[column] || (r.starBound && !r.columns[column])
}

// judged is what judging one query found: whether it reads tree state project-wide, or calls a
// function whose body does (read); whether every relation it reads is keyed (bounded); and its
// outputs, by name, each with whether it is a bound value. An output `*` names no columns (star),
// and starBound is whether the columns it stands for are bound.
type judged struct {
	read      bool
	bounded   bool
	columns   []string
	bound     []bool
	star      bool
	starBound bool
}

// union is the outputs of a set operation of left and right: by position, each bound where it is
// bound in both parts.
func (left judged) union(right judged) judged {
	j := judged{bounded: left.bounded && right.bounded, columns: left.columns, star: left.star || right.star}
	j.starBound = (!left.star || left.starBound) && (!right.star || right.starBound)
	for i := range left.columns {
		j.bound = append(j.bound, !j.star && left.bound[i] && i < len(right.bound) && right.bound[i])
	}
	return j
}

// judgeStatement judges node, a statement as the parse tree wraps it, in sc: a SELECT, an INSERT,
// an UPDATE or a DELETE as a query level, and any other statement for the functions it calls.
func judgeStatement(node map[string]any, sc *scope) (judged, error) {
	for kind, value := range node {
		inner := asMap(value)
		switch kind {
		case "SelectStmt":
			return judgeQuery(inner, sc)
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			return judgeWrite(kind, inner, sc)
		}
	}
	read, err := (&level{sc: sc}).walk(node)
	return judged{read: read}, err
}

// withQueries is sc with the WITH queries of node's WITH clause, each judged on its own as a query
// level in the scope of the ones before it, and whether one of them reads tree state
// project-wide. A recursive WITH that reads a table of tree state reads it project-wide.
func withQueries(node map[string]any, sc *scope) (*scope, bool, error) {
	with := asMap(node["withClause"])
	if with == nil {
		return sc, false, nil
	}
	if with["recursive"] == true && sc.reads && readsTable(node, sc.s.tables) {
		return sc, true, nil
	}
	inner := *sc
	inner.ctes = maps.Clone(sc.ctes)
	if inner.ctes == nil {
		inner.ctes = map[string]judged{}
	}
	for _, query := range asList(with["ctes"]) {
		common := asMap(asMap(query)["CommonTableExpr"])
		j, err := judgeStatement(asMap(common["ctequery"]), &inner)
		if err != nil || j.read {
			return sc, j.read, err
		}
		j.columns = renamed(j.columns, nodeNames(common["aliascolnames"]))
		name, _ := common["ctename"].(string)
		inner.ctes[name] = j
	}
	return &inner, false, nil
}

// judgeQuery judges node, a SELECT: each part of a set operation on its own, and otherwise one
// query level, whose relations each must be keyed.
func judgeQuery(node map[string]any, sc *scope) (judged, error) {
	sc, read, err := withQueries(node, sc)
	if err != nil || read {
		return judged{read: read}, err
	}
	if isSetOperation(node) {
		left, err := judgeQuery(asMap(node["larg"]), sc)
		if err != nil || left.read {
			return left, err
		}
		right, err := judgeQuery(asMap(node["rarg"]), sc)
		if err != nil || right.read {
			return right, err
		}
		return left.union(right), nil
	}
	lv := &level{sc: sc.withParams(levelParameters(node, sc.params, sc.s.functions))}
	quals := lv.collect(node["fromClause"])
	quals = append(quals, qual{expr: node["whereClause"], targets: slices.Clone(lv.relations)})
	return lv.judge(node, quals, node["targetList"], node["valuesLists"])
}

// judgeWrite judges node, an INSERT, an UPDATE, a DELETE or a MERGE (kind): an UPDATE's or a
// DELETE's table is a relation of the level, with the relations of its FROM or USING, keyed by its
// WHERE; an INSERT reads no row of its table, and its SELECT is a query level of its own.
func judgeWrite(kind string, node map[string]any, sc *scope) (judged, error) {
	sc, read, err := withQueries(node, sc)
	if err != nil || read {
		return judged{read: read}, err
	}
	lv := &level{sc: sc.withParams(levelParameters(node, sc.params, sc.s.functions))}
	var quals []qual
	if kind == "UpdateStmt" || kind == "DeleteStmt" {
		if target := asMap(node["relation"]); target != nil {
			lv.relations = append(lv.relations, lv.table(target))
		}
		quals = append(lv.collect(node["fromClause"]), lv.collect(node["usingClause"])...)
		quals = append(quals, qual{expr: node["whereClause"], targets: slices.Clone(lv.relations)})
	}
	return lv.judge(node, quals, node["returningList"], nil)
}

// withParams is sc with params.
func (sc *scope) withParams(params parameters) *scope {
	with := *sc
	with.params = params
	return &with
}

// level is one query level being judged: its scope and its relations.
type level struct {
	sc        *scope
	relations []*relation
}

// inner is the scope of a query level inside this one, which reads this level's relations as the
// innermost outer ones.
func (lv *level) inner() *scope {
	inner := *lv.sc
	inner.outer = append([][]*relation{lv.relations}, lv.sc.outer...)
	return &inner
}

// judge is the verdict of the level once quals key its relations: a read where a table of tree
// state stays unkeyed (and reads count), where a query inside the level reads, or where a function
// it calls reads; and otherwise its outputs, the expressions of targets or the rows of values.
func (lv *level) judge(node map[string]any, quals []qual, targets, values any) (judged, error) {
	lv.key(quals)
	if slices.ContainsFunc(lv.relations, func(r *relation) bool { return r.read }) {
		return judged{read: true}, nil
	}
	j := judged{bounded: true}
	for _, r := range lv.relations {
		if !r.keyed {
			j.bounded = false
			if r.tree && lv.sc.reads {
				return judged{read: true}, nil
			}
		}
	}
	if read, err := lv.walk(node); read || err != nil {
		return judged{read: read}, err
	}
	lv.outputs(&j, targets, values)
	return j, nil
}

// qual is a condition that keys relations of the level: a WHERE's or a join's (expr), or a join's
// USING columns (using, between the relations of its two sides, left and right), each keying only
// targets: every relation of an inner join, only the nullable side of an outer one, and none of a
// full join.
type qual struct {
	expr        any
	using       []string
	left, right []*relation
	targets     []*relation
}

// collect adds to the level the relations of node, a FROM list or one of its items, and answers the
// conditions of its joins.
func (lv *level) collect(node any) []qual {
	var quals []qual
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			quals = append(quals, lv.collect(item)...)
		}
	case map[string]any:
		switch {
		case typed["RangeVar"] != nil:
			lv.relations = append(lv.relations, lv.table(asMap(typed["RangeVar"])))
		case typed["RangeSubselect"] != nil:
			lv.relations = append(lv.relations, lv.subquery(asMap(typed["RangeSubselect"])))
		case typed["RangeFunction"] != nil:
			lv.relations = append(lv.relations, lv.functionRows(asMap(typed["RangeFunction"])))
		case typed["JoinExpr"] != nil:
			join := asMap(typed["JoinExpr"])
			start := len(lv.relations)
			quals = append(quals, lv.collect(join["larg"])...)
			middle := len(lv.relations)
			quals = append(quals, lv.collect(join["rarg"])...)
			left, right := slices.Clone(lv.relations[start:middle]), slices.Clone(lv.relations[middle:])
			var targets []*relation
			switch join["jointype"] {
			case nil, "JOIN_INNER":
				targets = append(slices.Clone(left), right...)
			case "JOIN_LEFT":
				targets = right
			case "JOIN_RIGHT":
				targets = left
			}
			if join["isNatural"] == true {
				targets = nil
			}
			quals = append(quals, qual{expr: join["quals"], using: nodeNames(join["usingClause"]), left: left, right: right, targets: targets})
		}
	}
	return quals
}

// table is the relation of a RangeVar: a WITH query in scope by its name, or a table, of tree
// state where Load read it as one.
func (lv *level) table(table map[string]any) *relation {
	name, _ := table["relname"].(string)
	alias, renamedColumns := aliasNames(table["alias"])
	if query, ok := lv.sc.ctes[name]; ok && table["schemaname"] == nil {
		return queryRelation(cmp.Or(alias, name), query, renamedColumns)
	}
	r := &relation{name: cmp.Or(alias, name), columns: map[string]bool{}, tree: lv.sc.s.tables[name]}
	columns, known := lv.sc.s.relationColumns[name]
	for _, column := range columns {
		r.columns[column] = true
	}
	r.known = known && len(renamedColumns) == 0
	return r
}

// subquery is the relation of a subquery of the FROM, judged as a query level of its own: in the
// scope around this level, or, LATERAL, with this level's relations read beside it, again each time
// more of them are keyed, so its last judgment says whether it reads tree state project-wide. A
// subquery that reads tree state project-wide on its own may still be keyed by the level's
// equalities on its outputs (pushedDown).
func (lv *level) subquery(sub map[string]any) *relation {
	alias, renamedColumns := aliasNames(sub["alias"])
	judge := func(sc *scope, query map[string]any) (*relation, []string) {
		j, err := judgeStatement(query, sc)
		r := queryRelation(alias, j, renamedColumns)
		r.read = j.read || err != nil
		names := renamed(outputNames(query), renamedColumns)
		if r.read {
			r.known = false
			for _, name := range names {
				r.columns[name] = true
			}
		}
		return r, names
	}
	if sub["lateral"] != true {
		r, names := judge(lv.sc, asMap(sub["subquery"]))
		if r.read {
			query := asMap(asMap(sub["subquery"])["SelectStmt"])
			r.push = func(columns []string) bool {
				pushed, ok := pushedDown(query, names, columns)
				if !ok {
					return false
				}
				params := maps.Clone(lv.sc.params)
				if params == nil {
					params = parameters{}
				}
				params[pushedValue] = true
				fresh, _ := judge(lv.sc.withParams(params), map[string]any{"SelectStmt": pushed})
				if fresh.read {
					return false
				}
				fresh.name = r.name
				*r = *fresh
				return true
			}
		}
		return r
	}
	r, _ := judge(lv.inner(), asMap(sub["subquery"]))
	r.rows = func() bool {
		fresh, _ := judge(lv.inner(), asMap(sub["subquery"]))
		r.columns, r.known, r.boundColumns, r.starBound, r.read = fresh.columns, fresh.known, fresh.boundColumns, fresh.starBound, fresh.read
		return fresh.keyed
	}
	return r
}

// queryRelation is the relation of a judged query, named name, its outputs renamed by the names
// given: keyed where the query is bounded and every output is a bound value.
func queryRelation(name string, j judged, renamedColumns []string) *relation {
	r := &relation{name: name, columns: map[string]bool{}, known: !j.star, boundColumns: map[string]bool{}, starBound: j.star && j.starBound}
	keyed := j.bounded && (!j.star || j.starBound) && (len(j.columns) != 0 || j.star)
	for i, column := range renamed(j.columns, renamedColumns) {
		r.columns[column] = true
		if i < len(j.bound) && j.bound[i] {
			r.boundColumns[column] = true
		} else {
			keyed = false
		}
	}
	r.keyed = keyed
	return r
}

// functionRows is the relation of the rows of a FROM's functions: keyed where they are values of
// parameters (rowsOfParameters), or where every argument of every function is a bound value.
func (lv *level) functionRows(rows map[string]any) *relation {
	alias, renamedColumns := aliasNames(rows["alias"])
	r := &relation{columns: map[string]bool{}, known: true}
	var calls []map[string]any
	for _, pair := range asList(rows["functions"]) {
		items := asList(asMap(asMap(pair)["List"])["items"])
		if len(items) == 0 || asMap(asMap(items[0])["FuncCall"]) == nil {
			r.known = false
			continue
		}
		call := asMap(asMap(items[0])["FuncCall"])
		calls = append(calls, call)
		name := lastName(call["funcname"])
		r.name = cmp.Or(r.name, name)
		if output := lv.sc.s.functionColumns[name]; len(output) != 0 && len(renamedColumns) == 0 {
			for _, column := range output {
				r.columns[column] = true
			}
		}
	}
	for _, definition := range asList(rows["coldeflist"]) {
		if name, ok := asMap(asMap(definition)["ColumnDef"])["colname"].(string); ok {
			r.columns[name] = true
		}
	}
	r.name = cmp.Or(alias, r.name)
	for _, column := range renamedColumns {
		r.columns[column] = true
	}
	if len(r.columns) == 0 {
		r.columns[r.name] = true
	}
	r.rows = func() bool {
		if rowsOfParameters(rows, lv.sc.params, lv.sc.s.functions) != "" {
			return true
		}
		arguments := 0
		for _, call := range calls {
			for _, argument := range asList(call["args"]) {
				if !lv.boundValue(argument) {
					return false
				}
				arguments++
			}
		}
		return arguments != 0
	}
	return r
}

// walk judges what node, a part of the level, holds: each query inside it, as a level inside this
// one, and each call of one of the database's own functions. A WITH clause and a subquery of the
// FROM were judged with the level's relations.
func (lv *level) walk(node any) (bool, error) {
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			if read, err := lv.walk(item); read || err != nil {
				return read, err
			}
		}
	case map[string]any:
		for key, value := range typed {
			inner := asMap(value)
			switch {
			case key == "withClause" || key == "RangeSubselect":
				continue
			case inner != nil && slices.Contains(statementKinds, key):
				if j, err := judgeStatement(map[string]any{key: inner}, lv.inner()); j.read || err != nil {
					return j.read, err
				}
				continue
			case inner != nil && key == "FuncCall":
				if read, err := lv.call(inner); read || err != nil {
					return read, err
				}
			}
			if read, err := lv.walk(value); read || err != nil {
				return read, err
			}
		}
	}
	return false, nil
}

// call is whether the body of the function call calls reads tree state project-wide, each body
// with the arguments the call binds (bindArguments): a body read keyed by an argument the call
// passes a column of an unkeyed relation, or of an unkeyed subquery, reads every key those rows
// hold. A function the database holds under the name the statement calls and whose body this
// package could not read answers the error that says so: a read inside it would be seen as none.
func (lv *level) call(call map[string]any) (bool, error) {
	name := lastName(call["funcname"])
	called, ours := lv.sc.s.functions[name]
	if !ours || slices.Contains(lv.sc.expanded, name) {
		return false, nil
	}
	if called.err != nil {
		return false, called.err
	}
	for _, held := range called.bodies {
		arguments := lv.bindArguments(name, call, held)
		sqlFunction := ""
		if held.sql {
			sqlFunction = name
		}
		for _, statement := range held.statements {
			read, err := classify(statement, arguments, sqlFunction, lv.sc.s, append(slices.Clip(lv.sc.expanded), name))
			if read || err != nil {
				return read, err
			}
		}
	}
	return false, nil
}

// outputs sets on j the level's outputs: the expressions of targets, a target list, or the columns
// of values, a VALUES list's rows, each with whether it is a bound value.
func (lv *level) outputs(j *judged, targets, values any) {
	for _, target := range asList(targets) {
		result := asMap(asMap(target)["ResTarget"])
		value := asMap(result["val"])
		if ref := asMap(value["ColumnRef"]); ref != nil && isStar(ref) {
			bound := j.bounded
			if r, _ := lv.reference(ref); r != nil {
				bound = r.keyed
			}
			j.starBound = (!j.star || j.starBound) && bound
			j.star = true
			continue
		}
		j.columns = append(j.columns, outputName(result))
		j.bound = append(j.bound, lv.boundValue(value))
	}
	for _, row := range asList(values) {
		for i, value := range asList(asMap(asMap(row)["List"])["items"]) {
			if i == len(j.columns) {
				j.columns, j.bound = append(j.columns, "column"+strconv.Itoa(i+1)), append(j.bound, true)
			}
			j.bound[i] = j.bound[i] && lv.boundValue(value)
		}
	}
}

// outputName is the name of a target list's output: its own, else the column or the function it
// reads.
func outputName(result map[string]any) string {
	if name, ok := result["name"].(string); ok && name != "" {
		return name
	}
	value := asMap(result["val"])
	if cast := asMap(value["TypeCast"]); cast != nil {
		value = asMap(cast["arg"])
	}
	if ref := asMap(value["ColumnRef"]); ref != nil {
		if fields := nodeNames(ref["fields"]); len(fields) != 0 {
			return fields[len(fields)-1]
		}
	}
	if call := asMap(value["FuncCall"]); call != nil {
		return lastName(call["funcname"])
	}
	return ""
}

// renamed is columns with the first of them renamed by names, as an alias's column list renames
// them.
func renamed(columns, names []string) []string {
	if len(names) == 0 {
		return columns
	}
	out := slices.Clone(columns)
	for i, name := range names {
		if i < len(out) {
			out[i] = name
		} else {
			out = append(out, name)
		}
	}
	return out
}

// isSetOperation is whether node, a SELECT, is a UNION, INTERSECT or EXCEPT of two parts.
func isSetOperation(node map[string]any) bool {
	op, _ := node["op"].(string)
	return strings.HasPrefix(op, "SETOP_") && op != "SETOP_NONE"
}
