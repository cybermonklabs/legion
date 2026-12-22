package sqlcheck

import (
	"maps"
	"slices"
	"strconv"
)

// bindArguments is the parameters of held, a body of the function name the call calls at this
// level: each input argument the call binds (boundValue: a parameter, a column of a keyed relation,
// a subquery whose one output is a bound value; not `thermo_claims_of(d.key) from dispatch_issues
// d where d.project = $1`, nor `array(select key from dispatch_issues where project = $1)`) and
// the body does not write (body.written), by its name, bare and qualified by the function's name,
// and as $n. An argument passed by name binds the input of that name, and the values a VARIADIC
// input collects bind it only where each of them is bound. An argument the call leaves to its
// default binds nothing.
func (lv *level) bindArguments(name string, call map[string]any, held body) parameters {
	bound := parameters{positional: true}
	mark := func(index int) {
		input := held.inputs[index]
		if input != "" && slices.Contains(held.written, input) {
			return
		}
		bound["$"+strconv.Itoa(index+1)] = true
		if input != "" {
			bound[input], bound[name+"."+input] = true, true
		}
	}
	collects := -1
	if held.variadic && call["func_variadic"] != true {
		collects = len(held.inputs) - 1
	}
	collected, collectedBound := false, true
	for i, arg := range asList(call["args"]) {
		value, index := arg, i
		if named, ok := asMap(arg)["NamedArgExpr"].(map[string]any); ok {
			input, _ := named["name"].(string)
			value, index = named["arg"], slices.Index(held.inputs, input)
		}
		switch {
		case index < 0 || (index >= len(held.inputs) && collects < 0):
		case collects >= 0 && index >= collects:
			collected, collectedBound = true, collectedBound && lv.boundValue(value)
		case lv.boundValue(value):
			mark(index)
		}
	}
	if collected && collectedBound {
		mark(collects)
	}
	return bound
}

// levelParameters is params with the rows node, a query level, reads in its FROM (a DELETE's USING)
// of a function over values of parameters (rowsOfParameters), a set the caller binds: by its alias,
// bare and as "<alias>.*" (`unnest($1) k`, `unnest(p_repos, p_numbers) pr(repo, number)`), or by the
// function's name where it has none. A row of a function over anything else (a column, a subquery)
// is no parameter, and a row a subquery's FROM reads is a parameter only in that subquery and the
// ones inside it. A node that is no query level answers params.
func levelParameters(node map[string]any, params parameters, functions map[string]function) parameters {
	var found []string
	var walk func(any)
	walk = func(item any) {
		switch typed := item.(type) {
		case []any:
			for _, each := range typed {
				walk(each)
			}
		case map[string]any:
			if rows, ok := typed["RangeFunction"].(map[string]any); ok {
				if name := rowsOfParameters(rows, params, functions); name != "" {
					found = append(found, name)
				}
			}
			if join, ok := typed["JoinExpr"].(map[string]any); ok {
				walk(join["larg"])
				walk(join["rarg"])
			}
		}
	}
	walk(node["fromClause"])
	walk(node["usingClause"])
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

// rowsOfParameters is the name a RangeFunction's rows go by (its alias, or the name of its first
// function) where they are values of parameters: each function it calls is one the database holds
// no body of (unnest, jsonb_to_recordset) or one whose rows are values of its arguments
// (function.argumentRows), with every argument a value of parameters (valueOfParameters); "" where
// they are not.
func rowsOfParameters(rows map[string]any, params parameters, functions map[string]function) string {
	calls, _ := rows["functions"].([]any)
	first := ""
	for _, pair := range calls {
		list := asMap(asMap(pair)["List"])
		items, _ := list["items"].([]any)
		if len(items) == 0 {
			return ""
		}
		call, ok := asMap(items[0])["FuncCall"].(map[string]any)
		if !ok {
			return ""
		}
		name := lastName(call["funcname"])
		if held, ours := functions[name]; name == "" || (ours && !held.argumentRows) {
			return ""
		}
		args, _ := call["args"].([]any)
		if len(args) == 0 || slices.ContainsFunc(args, func(arg any) bool { return !valueOfParameters(arg, params, functions) }) {
			return ""
		}
		if first == "" {
			first = name
		}
	}
	alias, _ := rows["alias"].(map[string]any)
	if name, _ := alias["aliasname"].(string); name != "" && first != "" {
		return name
	}
	return first
}

// valueOfParameters is whether node, an expression, is a value of parameters: it reads a parameter
// (isParameter), and every other column it reads is one params names, with no subquery and no call
// of one of the database's own functions whose rows are not values of its arguments.
func valueOfParameters(node any, params parameters, functions map[string]function) bool {
	reads, other := false, false
	var walk func(any)
	walk = func(item any) {
		switch typed := item.(type) {
		case []any:
			for _, each := range typed {
				walk(each)
			}
		case map[string]any:
			_, ref := typed["ParamRef"]
			_, column := typed["ColumnRef"]
			_, link := typed["SubLink"]
			switch {
			case ref || column:
				reads, other = reads || isParameter(typed, params), other || !isParameter(typed, params)
				return
			case link:
				other = true
				return
			}
			if call, ok := typed["FuncCall"].(map[string]any); ok {
				if held, ours := functions[lastName(call["funcname"])]; ours && !held.argumentRows {
					other = true
					return
				}
			}
			for _, value := range typed {
				walk(value)
			}
		}
	}
	walk(node)
	return reads && !other
}

// callsOutsideWhere is whether node, a parse tree, calls one of functions anywhere but in a WHERE:
// a call there only filters the rows a statement reads, and one elsewhere gives them values.
func callsOutsideWhere(node any, functions map[string]function) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return callsOutsideWhere(item, functions) })
	case map[string]any:
		if call, ok := typed["FuncCall"].(map[string]any); ok {
			if _, ours := functions[lastName(call["funcname"])]; ours {
				return true
			}
		}
		for key, value := range typed {
			if key != "whereClause" && callsOutsideWhere(value, functions) {
				return true
			}
		}
	}
	return false
}
