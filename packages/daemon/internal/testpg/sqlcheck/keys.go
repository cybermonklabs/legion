package sqlcheck

import (
	"maps"
	"slices"
)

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
		if r, column := lv.column(side[0], targets); r != nil && r.keyOf(column) != (statementKeys{}) && lv.boundValue(side[1]) {
			keys[r] = keys[r].and(r.keyOf(column))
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

func (lv *level) aggregate(call map[string]any) bool {
	return call["over"] == nil && (call["agg_star"] == true || lv.sc.s.aggregates[lastName(call["funcname"])])
}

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

func oneBoundOutput(j judged) bool {
	if j.star {
		return j.bounded && j.starBound && len(j.columns) == 0
	}
	return len(j.bound) == 1 && j.bound[0]
}

func (r *relation) keyOf(column string) statementKeys {
	switch r.table {
	case "core_subjects", "core_events", "core_effects":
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

func named(name string, relations []*relation) *relation {
	for _, r := range relations {
		if r.name == name {
			return r
		}
	}
	return nil
}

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

func isStar(ref map[string]any) bool {
	fields := asList(ref["fields"])
	return len(fields) != 0 && asMap(fields[len(fields)-1])["A_Star"] != nil
}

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

const pushedValue = "\x00pushed"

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
