//go:build cgo

package sqlcheck

import (
	"encoding/json"
	"fmt"
	"regexp"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/libpgquery"
)

// plpgsqlQueries is the queries of one PL/pgSQL function's body and the variables the body writes,
// read from the parse tree PostgreSQL's own PL/pgSQL parser gives (ParsePlPgSqlToJSON), one call
// of libpg_query at a time with every other package's (libpgquery.Lock). definition is the
// function's whole definition (pg_get_functiondef), so the parser knows its arguments, its result
// and whether it returns a set, as the database does. Each query is a statement PostgreSQL's
// statement parser reads (statement); an argument the body writes holds what the body put there,
// not what the caller bound (written).
func plpgsqlQueries(definition string) (queries, writes []string, err error) {
	libpgquery.Lock.Lock()
	tree, err := pg_query.ParsePlPgSqlToJSON(definition)
	libpgquery.Lock.Unlock()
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

// assignmentTarget is the target and the operator that begin an assignment's query: a variable, a
// field of one or an element of an array, then := or =.
var assignmentTarget = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_$."\[\]]*\s*:?=\s*`)

// PostgreSQL's RawParseMode (src/include/parser/parser.h), which pg_query_go writes as a
// PLpgSQL_expr's parseMode, 0 where it leaves the field out.
const (
	rawParseDefault       = 0
	rawParsePlpgsqlExpr   = 2
	rawParsePlpgsqlAssign = 3 // to 5: RAW_PARSE_PLPGSQL_ASSIGN1 to 3, by the target's number of names
)

// expressions is the statement of each PLpgSQL_expr of node, innermost first (statement).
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

// statement is query as PostgreSQL's statement parser reads it, by how PL/pgSQL parsed it (mode,
// the expression's parseMode): a statement as it stands; an expression as the body of a SELECT,
// which is how PL/pgSQL runs one (`design_news_recipient(a, b, c)`); and an assignment's value the
// same way, without its target (`resolved := legion_tree_scope(…)`). A query of another mode is
// left as it stands, so a parse that refuses it is reported.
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

// written is the name of each variable function, a PLpgSQL_function, writes: the target of an
// assignment, of FOREACH and of GET DIAGNOSTICS (each a datum by its number, varno or target, 0
// where pg_query_go leaves the field out), the row or variable an INTO, a FOR loop, FETCH or CALL
// writes (target and var), and the cursor an OPEN opens.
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

// variableNames is the names one datum of a PL/pgSQL body stands for: a variable's or a record's
// own, and each field of a row.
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
