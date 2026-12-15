package sqlcheck

import (
	"maps"
	"slices"
	"strconv"
	"strings"
)

// callSite is one call of one of the database's own functions: its name, the call, the query level
// that holds it (a SELECT, INSERT, UPDATE or DELETE, or a part of a set operation; nil outside one)
// and the parameters in scope there.
type callSite struct {
	name   string
	call   map[string]any
	level  map[string]any
	params parameters
}

// classifyCalls is whether the body of a function node calls, or of one those bodies call, reads
// tree state project-wide, each body with the arguments its call binds (bindArguments): a body read
// keyed by an argument the call passes a column of every row of an unkeyed table, or an unkeyed
// subquery, reads every key those rows hold. A function the database holds under a name the
// statement calls and whose body this package could not read answers the error that says so: a read
// inside it would be seen as none.
func classifyCalls(node any, params parameters, s *schema, expanded []string) (bool, error) {
	var sites []callSite
	callSitesIn(node, nil, params, s.functions, &sites)
	for _, site := range sites {
		if slices.Contains(expanded, site.name) {
			continue
		}
		called := s.functions[site.name]
		if called.err != nil {
			return false, called.err
		}
		for _, held := range called.bodies {
			arguments := bindArguments(site, held, s.functions)
			sqlFunction := ""
			if held.sql {
				sqlFunction = site.name
			}
			for _, statement := range held.statements {
				read, err := classify(statement, arguments, sqlFunction, s, append(slices.Clip(expanded), site.name))
				if read || err != nil {
					return read, err
				}
			}
		}
	}
	return false, nil
}

// statementKinds are the parse tree's names of a query level's statement.
var statementKinds = []string{"SelectStmt", "InsertStmt", "UpdateStmt", "DeleteStmt", "MergeStmt"}

// callSitesIn adds to sites each call node holds of a function of functions, innermost ones
// included, where level is the query level that holds node and params the parameters in scope there.
func callSitesIn(node any, level map[string]any, params parameters, functions map[string]function, sites *[]callSite) {
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			callSitesIn(item, level, params, functions, sites)
		}
	case map[string]any:
		for key, value := range typed {
			inner, isMap := value.(map[string]any)
			if isMap && (slices.Contains(statementKinds, key) || (isSetOperation(typed) && (key == "larg" || key == "rarg"))) {
				callSitesOfLevel(inner, params, functions, sites)
				continue
			}
			if isMap && key == "FuncCall" {
				if name := lastName(inner["funcname"]); name != "" {
					if _, ours := functions[name]; ours {
						*sites = append(*sites, callSite{name: name, call: inner, level: level, params: params})
					}
				}
			}
			callSitesIn(value, level, params, functions, sites)
		}
	}
}

// callSitesOfLevel adds to sites the calls of one query level, outer being the parameters in scope
// around it: its WITH queries see outer's, and the rest the rows its FROM reads too
// (levelParameters). Each part of a set operation is a level of its own.
func callSitesOfLevel(level map[string]any, outer parameters, functions map[string]function, sites *[]callSite) {
	params := levelParameters(level, outer, functions)
	for key, value := range level {
		if inner, ok := value.(map[string]any); ok && isSetOperation(level) && (key == "larg" || key == "rarg") {
			callSitesOfLevel(inner, outer, functions, sites)
			continue
		}
		within := params
		if key == "withClause" {
			within = outer
		}
		callSitesIn(value, level, within, functions, sites)
	}
}

// isSetOperation is whether node, a SELECT, is a UNION, INTERSECT or EXCEPT of two parts.
func isSetOperation(node map[string]any) bool {
	op, _ := node["op"].(string)
	return strings.HasPrefix(op, "SETOP_") && op != "SETOP_NONE"
}

// bindArguments is the parameters of held, a body of the function site calls: each input argument
// the call binds (boundArgument) and the body does not write (body.written), by its name, bare and
// qualified by the function's name, and as $n. An argument passed by name binds the input of that
// name, and the values a VARIADIC input collects bind it only where each of them is bound. An
// argument the call leaves to its default binds nothing.
func bindArguments(site callSite, held body, functions map[string]function) parameters {
	bound := parameters{positional: true}
	mark := func(index int) {
		name := held.inputs[index]
		if name != "" && slices.Contains(held.written, name) {
			return
		}
		bound["$"+strconv.Itoa(index+1)] = true
		if name != "" {
			bound[name], bound[site.name+"."+name] = true, true
		}
	}
	collects := -1
	if held.variadic && site.call["func_variadic"] != true {
		collects = len(held.inputs) - 1
	}
	collected, collectedBound := false, true
	args, _ := site.call["args"].([]any)
	for i, arg := range args {
		value, index := arg, i
		if named, ok := asMap(arg)["NamedArgExpr"].(map[string]any); ok {
			name, _ := named["name"].(string)
			value, index = named["arg"], slices.Index(held.inputs, name)
		}
		switch {
		case index < 0 || (index >= len(held.inputs) && collects < 0):
		case collects >= 0 && index >= collects:
			collected, collectedBound = true, collectedBound && boundArgument(value, site, functions)
		case boundArgument(value, site, functions):
			mark(index)
		}
	}
	if collected && collectedBound {
		mark(collects)
	}
	return bound
}

// boundArgument is whether value, an argument of the call at site, is a value the caller binds: it
// reads a parameter, a column of a row its query level's own keys bind (statementKeysWithin, its
// subqueries left out), or a subquery keyed at its own level, and nothing else: no column of a level
// no key binds (`thermo_claims_of(d.key) from dispatch_issues d where d.project = $1`), no unkeyed
// subquery (`array(select key from dispatch_issues where project = $1)`), and no value of a function
// of the database's own whose rows are not values of its arguments (function.argumentRows). A
// constant alone binds nothing, as a key compared to a constant is none.
func boundArgument(value any, site callSite, functions map[string]function) bool {
	keyed := site.level != nil && statementKeysWithin(withoutSubqueries(site.level), nil, site.params, functions).bound()
	reads, unbound := false, false
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			if _, ok := typed["ParamRef"]; ok {
				reads, unbound = reads || isParameter(typed, site.params), unbound || !isParameter(typed, site.params)
				return
			}
			if _, ok := typed["ColumnRef"]; ok {
				own := keyed || isParameter(typed, site.params)
				reads, unbound = reads || own, unbound || !own
				return
			}
			if link, ok := typed["SubLink"].(map[string]any); ok {
				own := statementKeysWithin(withoutSubqueries(link["subselect"]), nil, site.params, functions).bound()
				reads, unbound = reads || own, unbound || !own
				return
			}
			if call, ok := typed["FuncCall"].(map[string]any); ok {
				if held, ours := functions[lastName(call["funcname"])]; ours && !held.argumentRows {
					unbound = true
					return
				}
			}
			for _, item := range typed {
				walk(item)
			}
		}
	}
	walk(value)
	return reads && !unbound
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
