//go:build cgo

package sqlcheck

import (
	"encoding/json"
	"fmt"

	pg_query "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/libpgquery"
)

// plpgsqlQueries is the queries of one PL/pgSQL function's body, read from the parse tree
// PostgreSQL's own PL/pgSQL parser gives (ParsePlPgSqlToJSON), one call of libpg_query at a time
// with every other package's (libpgquery.Lock). Each query is the text of a statement or of an
// expression (PLpgSQL_expr); classify parses it, and reads an expression as the body of a SELECT,
// which is how PL/pgSQL runs one. source is the function's source alone, which that parser takes
// with the header of a function of no arguments and no result.
func plpgsqlQueries(source string) ([]string, error) {
	libpgquery.Lock.Lock()
	tree, err := pg_query.ParsePlPgSqlToJSON("create function f() returns void language plpgsql as $sqlcheck$" + source + "$sqlcheck$;")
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

// expressions is the query of each PLpgSQL_expr of node, innermost first.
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
					queries = append(queries, query)
				}
			}
			queries = append(queries, expressions(value)...)
		}
	}
	return queries
}
