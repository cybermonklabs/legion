//go:build cgo

package sqlcheck

import (
	"encoding/json"
	"fmt"
	"regexp"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func plpgsqlQueries(definition string) (queries, writes []string, err error) {
	parseMu.Lock()
	tree, err := pg_query.ParsePlPgSqlToJSON(definition)
	parseMu.Unlock()
	if err != nil {
		return nil, nil, fmt.Errorf("read the body with PostgreSQL's PL/pgSQL parser: %w", err)
	}
	var parsed []map[string]any
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
		return nil, nil, fmt.Errorf("read the parse tree of the body: %w", err)
	}
	for _, function := range parsed {
		body, _ := function["PLpgSQL_function"].(map[string]any)
		queries = append(queries, expressions(body)...)
		writes = append(writes, written(body)...)
	}
	return queries, writes, nil
}

var assignmentTarget = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_$."\[\]]*\s*:?=\s*`)

const (
	rawParsePlpgsqlExpr   = 2
	rawParsePlpgsqlAssign = 3
)

func expressions(node any) []string {
	var queries []string
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			queries = append(queries, expressions(item)...)
		}
	case map[string]any:
		for key, value := range typed {
			if expr, ok := value.(map[string]any); ok && key == "PLpgSQL_expr" {
				if query, ok := expr["query"].(string); ok && query != "" {
					queries = append(queries, statement(query, expr["parseMode"]))
				}
			}
			queries = append(queries, expressions(value)...)
		}
	}
	return queries
}

func statement(query string, mode any) string {
	number, _ := mode.(float64)
	switch {
	case number == rawParsePlpgsqlExpr:
		return "select " + query
	case number >= rawParsePlpgsqlAssign && number <= rawParsePlpgsqlAssign+2:
		return "select " + assignmentTarget.ReplaceAllString(query, "")
	}
	return query
}

func written(function map[string]any) []string {
	datums, _ := function["datums"].([]any)
	datum := func(number any) []string {
		index, _ := number.(float64)
		if int(index) < 0 || int(index) >= len(datums) {
			return nil
		}
		return variableNames(datums[int(index)])
	}
	var names []string
	var walk func(any)
	walk = func(node any) {
		switch typed := node.(type) {
		case []any:
			for _, item := range typed {
				walk(item)
			}
		case map[string]any:
			for key, value := range typed {
				inner, _ := value.(map[string]any)
				switch key {
				case "PLpgSQL_stmt_assign", "PLpgSQL_stmt_foreach_a":
					names = append(names, datum(inner["varno"])...)
				case "PLpgSQL_diag_item":
					names = append(names, datum(inner["target"])...)
				case "PLpgSQL_stmt_open":
					names = append(names, datum(inner["curvar"])...)
				case "target", "var":
					names = append(names, variableNames(inner)...)
				}
				walk(value)
			}
		}
	}
	walk(function["action"])
	return names
}

func variableNames(node any) []string {
	typed, _ := node.(map[string]any)
	var names []string
	for kind, value := range typed {
		inner, _ := value.(map[string]any)
		switch kind {
		case "PLpgSQL_var", "PLpgSQL_rec":
			if name, ok := inner["refname"].(string); ok {
				names = append(names, name)
			}
		case "PLpgSQL_row":
			fields, _ := inner["fields"].([]any)
			for _, field := range fields {
				if name, ok := asMap(field)["name"].(string); ok {
					names = append(names, name)
				}
			}
		}
	}
	return names
}
