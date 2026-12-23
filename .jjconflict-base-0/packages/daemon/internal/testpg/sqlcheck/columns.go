package sqlcheck

import (
	"cmp"
	"strings"
)

// unhidden is arguments less each one a column hides in statement, a statement of the body of the
// SQL function name. There a name resolves to a column of a relation the statement reads before it
// resolves to an argument, so `where i.tree = key`, in a function of an argument key, compares two
// columns: a bare argument whose name a column of such a relation shares is no parameter, and
// neither is one qualified by the function's name where a relation goes by that name. A relation
// whose columns this package does not know hides every argument (columnsRead). $n names an argument
// wherever it stands. PL/pgSQL refuses such a name at run time (variable_conflict = error), so only
// an SQL body needs this.
func unhidden(statement any, arguments parameters, name string, s *schema) parameters {
	columns, relations, known := columnsRead(statement, s)
	kept := parameters{}
	for argument := range arguments {
		switch {
		case strings.HasPrefix(argument, positional):
		case !known, columns[argument]:
			continue
		case strings.HasPrefix(argument, name+"."):
			if relations[name] {
				continue
			}
		}
		kept[argument] = true
	}
	return kept
}

// columnsRead is the column names of every relation statement reads or writes, as PostgreSQL
// resolves a name against them (fromColumns); the name each relation goes by; and whether every
// relation's columns are known. The table an INSERT, UPDATE or DELETE writes is its relation, which
// the parse tree holds without a RangeVar.
func columnsRead(statement any, s *schema) (columns, relations map[string]bool, known bool) {
	columns, relations, known = map[string]bool{}, map[string]bool{}, true
	type output struct {
		columns []string
		known   bool
	}
	queries := map[string]output{}
	var withQueries func(any)
	withQueries = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				withQueries(item)
			}
		case map[string]any:
			if common, ok := typed["CommonTableExpr"].(map[string]any); ok {
				if name, ok := common["ctename"].(string); ok {
					names, all := outputColumns(common["ctequery"])
					queries[name] = output{renamed(names, nodeNames(common["aliascolnames"])), all}
				}
			}
			for _, value := range typed {
				withQueries(value)
			}
		}
	}
	withQueries(statement)
	query := func(name string) ([]string, bool, bool) {
		found, ok := queries[name]
		return found.columns, found.known, ok
	}
	take := func(item map[string]any) {
		name, names, all := fromColumns(item, s, query)
		relations[name] = true
		for _, column := range names {
			columns[column] = true
		}
		known = known && all
	}
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			if typed["RangeVar"] != nil || typed["RangeSubselect"] != nil || typed["RangeFunction"] != nil {
				take(typed)
			}
			if relation, ok := typed["relation"].(map[string]any); ok && relation["relname"] != nil {
				take(map[string]any{"RangeVar": relation})
			}
			if join, ok := typed["JoinExpr"].(map[string]any); ok {
				alias, names := aliasNames(join["alias"])
				relations[alias] = true
				for _, column := range names {
					columns[column] = true
				}
			}
			for _, value := range typed {
				walk(value)
			}
		}
	}
	walk(statement)
	delete(relations, "")
	delete(columns, "")
	return columns, relations, known
}

// fromColumns is the name a FROM item (a RangeVar, a RangeSubselect or a RangeFunction, as the
// parse tree wraps it) goes by, the names of its columns in order, and whether those are all of
// them, as PostgreSQL names them: a table's or a view's columns (schema.relationColumns), or a
// WITH query's outputs, which query answers for a name in scope; a subquery's outputs
// (outputColumns); and a function's rows. A function's columns are those of its column definition
// list, else, for a function of one result, one column named by the item's alias where the
// function is the item's only one and by the function's name otherwise, and its output arguments
// or the columns of the composite type it returns (schema.functionColumns) for one of several.
// So `unnest($1) k` gives k, `unnest($1)` gives unnest, `rows from (f(), g()) r` gives f and g, and
// an unnest of several arrays gives one column named unnest for each. Overloads of both kinds give
// both, the one result first: unnest(anyarray) answers one column and unnest(tsvector) three, and
// which one a call names takes its argument's type. WITH ORDINALITY adds ordinality. An alias's
// column list renames the first of them.
func fromColumns(item map[string]any, s *schema, query func(name string) (columns []string, known, ok bool)) (string, []string, bool) {
	var name string
	var alias any
	var columns []string
	known := true
	switch {
	case item["RangeVar"] != nil:
		table := asMap(item["RangeVar"])
		name, _ = table["relname"].(string)
		alias = table["alias"]
		if found, all, ok := query(name); ok && table["schemaname"] == nil {
			columns, known = found, all
		} else if found, ok := s.relationColumns[name]; ok {
			columns = found
		} else {
			known = false
		}
	case item["RangeSubselect"] != nil:
		sub := asMap(item["RangeSubselect"])
		alias = sub["alias"]
		columns, known = outputColumns(sub["subquery"])
	case item["RangeFunction"] != nil:
		rows := asMap(item["RangeFunction"])
		alias = rows["alias"]
		aliasName, _ := aliasNames(alias)
		functions := asList(rows["functions"])
		for _, pair := range functions {
			items := asList(asMap(asMap(pair)["List"])["items"])
			var call map[string]any
			if len(items) != 0 {
				call = asMap(asMap(items[0])["FuncCall"])
			}
			if call == nil {
				known = false
				continue
			}
			function := lastName(call["funcname"])
			name = cmp.Or(name, function)
			var defined []string
			if len(items) > 1 {
				defined = definedColumns(asMap(asMap(items[1])["List"])["items"])
			}
			if len(defined) != 0 {
				columns = append(columns, defined...)
				continue
			}
			output, ok := s.functionColumns[function]
			arguments := len(asList(call["args"]))
			one := function
			if len(functions) == 1 && aliasName != "" {
				one = aliasName
			}
			switch {
			case function == "unnest" && arguments > 1:
				for range arguments {
					columns = append(columns, "unnest")
				}
			case !ok:
				columns, known = append(columns, one), false
			default:
				if len(output) == 0 || s.scalarFunctions[function] {
					columns = append(columns, one)
				}
				columns = append(columns, output...)
			}
		}
		if defined := definedColumns(rows["coldeflist"]); len(defined) != 0 {
			columns = defined
		}
		if rows["ordinality"] == true {
			columns = append(columns, "ordinality")
		}
	}
	aliasName, renamedColumns := aliasNames(alias)
	return cmp.Or(aliasName, name), renamed(columns, renamedColumns), known
}

// definedColumns is the names of a column definition list's columns.
func definedColumns(node any) []string {
	var names []string
	for _, definition := range asList(node) {
		if name, ok := asMap(asMap(definition)["ColumnDef"])["colname"].(string); ok {
			names = append(names, name)
		}
	}
	return names
}

// outputColumns is the names of the columns a query, a WITH query or a subquery, answers, from the
// first part of a set operation, and whether those are all of them: each output's name
// (outputName), from a SELECT's targets or the RETURNING list of an INSERT, an UPDATE or a DELETE.
// A `*` names none, and its columns are not known.
func outputColumns(node any) ([]string, bool) {
	typed := asMap(node)
	var targets []any
	switch {
	case typed["SelectStmt"] != nil:
		query := asMap(typed["SelectStmt"])
		for isSetOperation(query) {
			query = asMap(query["larg"])
		}
		targets = asList(query["targetList"])
	case typed["InsertStmt"] != nil, typed["UpdateStmt"] != nil, typed["DeleteStmt"] != nil:
		for _, statement := range typed {
			targets = asList(asMap(statement)["returningList"])
		}
	default:
		return nil, false
	}
	var names []string
	known := true
	for _, target := range targets {
		result := asMap(asMap(target)["ResTarget"])
		if ref := asMap(asMap(result["val"])["ColumnRef"]); ref != nil && isStar(ref) {
			known = false
			continue
		}
		names = append(names, outputName(result))
	}
	return names, known
}

// asList is node as a list, nil where it is none.
func asList(node any) []any {
	items, _ := node.([]any)
	return items
}

// aliasNames is the name an Alias gives a relation and the names it gives its columns.
func aliasNames(node any) (string, []string) {
	alias := asMap(node)
	name, _ := alias["aliasname"].(string)
	return name, nodeNames(alias["colnames"])
}
