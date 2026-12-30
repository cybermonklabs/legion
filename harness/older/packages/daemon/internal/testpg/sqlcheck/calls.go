package sqlcheck

import (
	"maps"
	"slices"
	"strconv"
)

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
