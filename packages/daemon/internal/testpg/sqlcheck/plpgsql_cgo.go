//go:build cgo

package sqlcheck

import (
	"encoding/json"
	"fmt"
	"regexp"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/libpgquery"
)

// plpgsqlQueries is the queries of one PL/pgSQL function's body, read from the parse tree
// PostgreSQL's own PL/pgSQL parser gives (ParsePlPgSqlToJSON), one call of libpg_query at a time
// with every other package's (libpgquery.Lock). definition is the function's whole definition
// (pg_get_functiondef), so the parser knows its arguments, its result and whether it returns a
// set, as the database does. Each query is the text of a statement or of an expression
// (PLpgSQL_expr); classify parses it, and reads an expression as the body of a SELECT, which is
// how PL/pgSQL runs one. An assignment's query names its target first (`resolved := f(…)`), so
// the target is left out and the value read (assignmentTarget).
func plpgsqlQueries(definition string) ([]string, error) {
	libpgquery.Lock.Lock()
	tree, err := pg_query.ParsePlPgSqlToJSON(definition)
	libpgquery.Lock.Unlock()
	if err != nil {
		return nil, fmt.Errorf("read the body with PostgreSQL's PL/pgSQL parser: %w", err)
	}
	var parsed any
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
		return nil, fmt.Errorf("read the parse tree of the body: %w", err)
	}
	return expressions(parsed), nil
}

// assignmentTarget is the target and the operator that begin an assignment's query: a variable, a
// field of one or an element of an array, then := or =.
var assignmentTarget = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_$."\[\]]*\s*:?=\s*`)

// expressions is the query of each PLpgSQL_expr of node, innermost first, an assignment's without
// its target.
func expressions(node any) []string {
	var queries []string
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			queries = append(queries, expressions(item)...)
		}
	case map[string]any:
		for key, value := range typed {
			if assign, ok := value.(map[string]any); ok && key == "PLpgSQL_stmt_assign" {
				for _, query := range expressions(assign) {
					queries = append(queries, assignmentTarget.ReplaceAllString(query, ""))
				}
				continue
			}
			if expr, ok := value.(map[string]any); ok && key == "PLpgSQL_expr" {
				if query, ok := expr["query"].(string); ok && query != "" {
					queries = append(queries, query)
				}
			}
			queries = append(queries, expressions(value)...)
		}
	}
	return queries
}
