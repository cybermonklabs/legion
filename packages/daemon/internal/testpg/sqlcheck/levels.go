package sqlcheck

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

var statementKinds = []string{"SelectStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt"}

type scope struct {
	s        *schema
	params   parameters
	outer    [][]*relation
	ctes     map[string]judged
	expanded []string
}

type relation struct {
	name         string
	table        string
	columns      map[string]bool
	known        bool
	tree         bool
	keyed        bool
	boundColumns map[string]bool
	starBound    bool
	rows         func() bool
	read         bool
	push         func(columns []string) bool
}

func (r *relation) boundColumn(column string) bool {
	return r.keyed || r.boundColumns[column] || (r.starBound && !r.columns[column])
}

type judged struct {
	read      bool
	bounded   bool
	columns   []string
	bound     []bool
	star      bool
	starBound bool
}

func (left judged) union(right judged) judged {
	j := judged{bounded: left.bounded && right.bounded, columns: left.columns, star: left.star || right.star}
	j.starBound = (!left.star || left.starBound) && (!right.star || right.starBound)
	for i := range left.columns {
		j.bound = append(j.bound, !j.star && left.bound[i] && i < len(right.bound) && right.bound[i])
	}
	return j
}

func judgeStatement(node map[string]any, sc *scope, readTarget bool) (judged, error) {
	for kind, value := range node {
		inner := asMap(value)
		switch kind {
		case "SelectStmt":
			return judgeQuery(inner, sc)
		case "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt":
			return judgeWrite(kind, inner, sc, readTarget)
		}
	}
	read, err := (&level{sc: sc}).walk(node)
	return judged{read: read}, err
}

func withQueries(node map[string]any, sc *scope, readTarget bool) (*scope, bool, error) {
	with := asMap(node["withClause"])
	if with == nil {
		return sc, false, nil
	}
	if with["recursive"] == true && namesTable(with, sc.s.tables) {
		return sc, true, nil
	}
	inner := *sc
	inner.ctes = maps.Clone(sc.ctes)
	if inner.ctes == nil {
		inner.ctes = map[string]judged{}
	}
	for _, query := range asList(with["ctes"]) {
		common := asMap(asMap(query)["CommonTableExpr"])
		j, err := judgeStatement(asMap(common["ctequery"]), &inner, readTarget)
		if err != nil || j.read {
			return sc, j.read, err
		}
		j.columns = renamed(j.columns, nodeNames(common["aliascolnames"]))
		name, _ := common["ctename"].(string)
		inner.ctes[name] = j
	}
	return &inner, false, nil
}

func judgeQuery(node map[string]any, sc *scope) (judged, error) {
	sc, read, err := withQueries(node, sc, true)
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

func judgeWrite(kind string, node map[string]any, sc *scope, readTarget bool) (judged, error) {
	sc, read, err := withQueries(node, sc, readTarget)
	if err != nil || read {
		return judged{read: read}, err
	}
	lv := &level{sc: sc.withParams(levelParameters(node, sc.params, sc.s.functions))}
	var quals []qual
	if kind != "InsertStmt" {
		if target := asMap(node["relation"]); target != nil {
			relation := lv.table(target)
			relation.tree = readTarget && len(asList(node["returningList"])) != 0 && relation.tree
			lv.relations = append(lv.relations, relation)
		}
		quals = append(lv.collect(node["fromClause"]), lv.collect(node["usingClause"])...)
		quals = append(quals, lv.collect(node["sourceRelation"])...)
		quals = append(quals, qual{expr: node["whereClause"], targets: slices.Clone(lv.relations)})
	}
	return lv.judge(node, quals, node["returningList"], nil)
}

func (sc *scope) withParams(params parameters) *scope {
	with := *sc
	with.params = params
	return &with
}

type level struct {
	sc        *scope
	relations []*relation
}

func (lv *level) inner() *scope {
	inner := *lv.sc
	inner.outer = append([][]*relation{lv.relations}, lv.sc.outer...)
	return &inner
}

func (lv *level) judge(node map[string]any, quals []qual, targets, values any) (judged, error) {
	lv.key(quals)
	if slices.ContainsFunc(lv.relations, func(r *relation) bool { return r.read }) {
		return judged{read: true}, nil
	}
	j := judged{bounded: true}
	for _, r := range lv.relations {
		if !r.keyed {
			j.bounded = false
			if r.tree {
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

type qual struct {
	expr        any
	using       []string
	left, right []*relation
	targets     []*relation
}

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

func (lv *level) withQuery(name string) ([]string, bool, bool) {
	query, ok := lv.sc.ctes[name]
	return query.columns, !query.star, ok
}

func (lv *level) table(table map[string]any) *relation {
	relname, _ := table["relname"].(string)
	name, columns, known := fromColumns(map[string]any{"RangeVar": table}, lv.sc.s, lv.withQuery)
	if query, ok := lv.sc.ctes[relname]; ok && table["schemaname"] == nil {
		return queryRelation(name, columns, known, query)
	}
	r := &relation{name: name, table: relname, columns: map[string]bool{}, known: known, tree: lv.sc.s.tables[relname]}
	for _, column := range columns {
		r.columns[column] = true
	}
	return r
}

func (lv *level) subquery(sub map[string]any) *relation {
	name, columns, known := fromColumns(map[string]any{"RangeSubselect": sub}, lv.sc.s, lv.withQuery)
	judge := func(sc *scope, query map[string]any) *relation {
		j, err := judgeStatement(query, sc, false)
		r := queryRelation(name, columns, known, j)
		if r.read = j.read || err != nil; r.read {
			r.known = false
		}
		return r
	}
	if sub["lateral"] != true {
		r := judge(lv.sc, asMap(sub["subquery"]))
		if r.read {
			query := asMap(asMap(sub["subquery"])["SelectStmt"])
			r.push = func(pushedColumns []string) bool {
				pushed, ok := pushedDown(query, columns, pushedColumns)
				if !ok {
					return false
				}
				params := maps.Clone(lv.sc.params)
				if params == nil {
					params = parameters{}
				}
				params[pushedValue] = true
				fresh := judge(lv.sc.withParams(params), map[string]any{"SelectStmt": pushed})
				if fresh.read {
					return false
				}
				*r = *fresh
				return true
			}
		}
		return r
	}
	r := judge(lv.inner(), asMap(sub["subquery"]))
	r.rows = func() bool {
		fresh := judge(lv.inner(), asMap(sub["subquery"]))
		r.columns, r.known, r.boundColumns, r.starBound, r.read = fresh.columns, fresh.known, fresh.boundColumns, fresh.starBound, fresh.read
		return fresh.keyed
	}
	return r
}

func queryRelation(name string, columns []string, known bool, j judged) *relation {
	r := &relation{name: name, columns: map[string]bool{}, known: known, boundColumns: map[string]bool{}, starBound: j.star && j.starBound}
	keyed := j.bounded && (!j.star || j.starBound) && (len(columns) != 0 || j.star)
	for i, column := range columns {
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

func (lv *level) functionRows(rows map[string]any) *relation {
	name, columns, known := fromColumns(map[string]any{"RangeFunction": rows}, lv.sc.s, lv.withQuery)
	r := &relation{name: name, columns: map[string]bool{}, known: known}
	for _, column := range columns {
		r.columns[column] = true
	}
	var calls []map[string]any
	for _, pair := range asList(rows["functions"]) {
		if items := asList(asMap(asMap(pair)["List"])["items"]); len(items) != 0 {
			if call := asMap(asMap(items[0])["FuncCall"]); call != nil {
				calls = append(calls, call)
			}
		}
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
				if j, err := judgeStatement(map[string]any{key: inner}, lv.inner(), false); j.read || err != nil {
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

func renamed(columns, names []string) []string {
	if len(names) == 0 {
		return columns
	}
	return slices.Concat(names, columns[min(len(names), len(columns)):])
}

func isSetOperation(node map[string]any) bool {
	op, _ := node["op"].(string)
	return strings.HasPrefix(op, "SETOP_") && op != "SETOP_NONE"
}
