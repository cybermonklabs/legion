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
// resolves a name against them: a table's or a view's (schema.relationColumns), a WITH query's or
// a subquery's output names (outputNames), and the columns of a function's rows (its column list
// or alias names, its output arguments or composite type (schema.functionColumns), and the name of
// a one-column result: its alias or the function's); the name each relation goes by; and whether
// every relation's columns are known. The table an INSERT, UPDATE or DELETE writes is its
// relation, which the parse tree holds without a RangeVar.
func columnsRead(statement any, s *schema) (columns, relations map[string]bool, known bool) {
	columns, relations, known = map[string]bool{}, map[string]bool{}, true
	add := func(names ...string) {
		for _, name := range names {
			columns[name] = true
		}
	}
	queries := map[string][]string{}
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
					queries[name] = append(nodeNames(common["aliascolnames"]), outputNames(common["ctequery"])...)
				}
			}
			for _, value := range typed {
				withQueries(value)
			}
		}
	}
	withQueries(statement)
	readRelation := func(relation map[string]any) {
		name, _ := relation["relname"].(string)
		alias, renamed := aliasNames(relation["alias"])
		relations[cmp.Or(alias, name)] = true
		add(renamed...)
		if query, ok := queries[name]; ok && relation["schemaname"] == nil {
			add(query...)
		} else if table, ok := s.relationColumns[name]; ok {
			add(table...)
		} else {
			known = false
		}
	}
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			if relation, ok := typed["RangeVar"].(map[string]any); ok {
				readRelation(relation)
			}
			if relation, ok := typed["relation"].(map[string]any); ok && relation["relname"] != nil {
				readRelation(relation)
			}
			if subquery, ok := typed["RangeSubselect"].(map[string]any); ok {
				alias, renamed := aliasNames(subquery["alias"])
				relations[alias] = true
				add(renamed...)
				add(outputNames(subquery["subquery"])...)
			}
			if rows, ok := typed["RangeFunction"].(map[string]any); ok {
				alias, renamed := aliasNames(rows["alias"])
				add(alias)
				add(renamed...)
				for _, definition := range asList(rows["coldeflist"]) {
					if column, ok := asMap(definition)["ColumnDef"].(map[string]any); ok {
						if name, ok := column["colname"].(string); ok {
							add(name)
						}
					}
				}
				calls, _ := rows["functions"].([]any)
				for _, pair := range calls {
					list := asMap(asMap(pair)["List"])
					for _, item := range asList(list["items"]) {
						call, ok := asMap(item)["FuncCall"].(map[string]any)
						if !ok {
							continue
						}
						name := lastName(call["funcname"])
						relations[cmp.Or(alias, name)] = true
						add(name)
						if output, ok := s.functionColumns[name]; ok {
							add(output...)
						} else {
							known = false
						}
					}
				}
			}
			if join, ok := typed["JoinExpr"].(map[string]any); ok {
				alias, renamed := aliasNames(join["alias"])
				relations[alias] = true
				add(renamed...)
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

// outputNames is the names of the columns a query, a WITH query or a subquery, answers, from the
// first part of a set operation: each output's own name, else the column or the function it reads.
// A `*` adds none: the columns it stands for are those of relations the query reads, which
// columnsRead adds as it reads them.
func outputNames(node any) []string {
	typed, _ := node.(map[string]any)
	if inner, ok := typed["SelectStmt"].(map[string]any); ok {
		typed = inner
	}
	if isSetOperation(typed) {
		return outputNames(typed["larg"])
	}
	var names []string
	for _, target := range asList(typed["targetList"]) {
		result := asMap(asMap(target)["ResTarget"])
		if name, ok := result["name"].(string); ok && name != "" {
			names = append(names, name)
			continue
		}
		value, _ := result["val"].(map[string]any)
		if cast, ok := value["TypeCast"].(map[string]any); ok {
			value, _ = cast["arg"].(map[string]any)
		}
		if column, ok := value["ColumnRef"].(map[string]any); ok {
			if fields := nodeNames(column["fields"]); len(fields) != 0 {
				names = append(names, fields[len(fields)-1])
			}
		}
		if call, ok := value["FuncCall"].(map[string]any); ok {
			names = append(names, lastName(call["funcname"]))
		}
	}
	return names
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
