//go:build cgo

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// plpgsqlMu serialises PostgreSQL's PL/pgSQL compiler, as internal/testpg/sqlcheck does.
var plpgsqlMu sync.Mutex

// plpgsqlFunctions parses a CREATE FUNCTION or DO statement in PL/pgSQL with PostgreSQL's own
// compiler, and returns each function's tree.
func plpgsqlFunctions(definition string) ([]map[string]any, error) {
	plpgsqlMu.Lock()
	tree, err := pgquery.ParsePlPgSqlToJSON(definition)
	plpgsqlMu.Unlock()
	if err != nil {
		return nil, err
	}
	var parsed []map[string]any
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
		return nil, err
	}
	functions := make([]map[string]any, 0, len(parsed))
	for _, item := range parsed {
		function, ok := item["PLpgSQL_function"].(map[string]any)
		if !ok {
			return nil, errors.New("the PL/pgSQL parser returned no function")
		}
		functions = append(functions, function)
	}
	return functions, nil
}

// walkJSON visits each key and value of each object in a parsed JSON tree, in key order.
func walkJSON(node any, visit func(key string, value any)) {
	switch typed := node.(type) {
	case []any:
		for _, item := range typed {
			walkJSON(item, visit)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(typed)) {
			visit(key, typed[key])
			walkJSON(typed[key], visit)
		}
	}
}

func asMap(node any) map[string]any {
	typed, _ := node.(map[string]any)
	return typed
}

// number reads an integer field of the PL/pgSQL tree, which leaves out each field that is 0.
func number(node any) int {
	value, _ := node.(float64)
	return int(value)
}

// The parse modes of PostgreSQL's raw parser for a PL/pgSQL expression (parser.h).
const (
	rawParseTypeName      = 1
	rawParsePlpgsqlExpr   = 2
	rawParsePlpgsqlAssign = 3
)

var assignmentTarget = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_$."\[\]]*\s*:?=\s*`)

// expressionStatement is the SQL statement PostgreSQL runs for a PL/pgSQL expression, or false for
// a type name, which runs nothing.
func expressionStatement(expr map[string]any) (string, bool) {
	query, _ := expr["query"].(string)
	switch mode := number(expr["parseMode"]); {
	case query == "", mode == rawParseTypeName:
		return "", false
	case mode == rawParsePlpgsqlExpr:
		return "select " + query, true
	case mode >= rawParsePlpgsqlAssign && mode <= rawParsePlpgsqlAssign+2:
		if target := assignmentTarget.FindString(query); target != "" {
			return "select " + query[len(target):], true
		}
		if i := strings.Index(query, ":="); i >= 0 {
			return "select " + query[i+2:], true
		}
		return query, true
	}
	return query, true
}

// plpgsql reads each statement of a PL/pgSQL function or DO block. Dynamic SQL, and a body or a
// statement the parser cannot read, become writes the check cannot read.
func (reader *sqlReader) plpgsql(definition, at string) {
	functions, err := plpgsqlFunctions(definition)
	if err != nil || len(functions) == 0 {
		reader.unknown("PL/pgSQL the check cannot parse", at)
		return
	}
	for _, function := range functions {
		walkJSON(function, func(key string, value any) {
			inner := asMap(value)
			switch key {
			case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
				reader.unknown(dynamicSQL, at)
			case "PLpgSQL_stmt_return_query", "PLpgSQL_stmt_open":
				if inner["dynquery"] != nil {
					reader.unknown(dynamicSQL, at)
				}
			case "PLpgSQL_expr":
				query, ok := expressionStatement(inner)
				if !ok {
					return
				}
				parsed, err := pgquery.Parse(query)
				if err != nil {
					reader.unknown("a statement the check cannot parse", at)
					return
				}
				for _, statement := range parsed.GetStmts() {
					reader.statement(statement.GetStmt().ProtoReflect(), at)
				}
			}
		})
	}
}

// keyChange says how a PL/pgSQL BEFORE UPDATE trigger function can change one of keys in the row
// PostgreSQL writes, or returns "" when it cannot: it assigns no key of NEW or OLD and never NEW or
// OLD whole, runs no CALL, declares no variable of its own named new or old, and returns only NEW,
// OLD or NULL. Returning OLD writes OLD, and PostgreSQL resolves a CALL's INOUT targets only when
// it runs the CALL, so the check cannot read which variables a CALL assigns.
func keyChange(definition string, keys []string) (string, error) {
	functions, err := plpgsqlFunctions(definition)
	if err != nil {
		return "", err
	}
	if len(functions) != 1 {
		return "", fmt.Errorf("the PL/pgSQL parser returned %d functions", len(functions))
	}
	function := functions[0]
	// The parser builds OLD's row right after NEW's for a trigger function, so a function with NEW
	// has OLD too.
	if _, ok := function["new_varno"]; !ok {
		return "", errors.New("the function has no NEW row")
	}
	newRow, oldRow := number(function["new_varno"]), number(function["old_varno"])
	row := func(index int) string {
		switch index {
		case newRow:
			return "NEW"
		case oldRow:
			return "OLD"
		}
		return ""
	}
	datums, _ := function["datums"].([]any)
	var changes []string
	change := func(text string) {
		if !slices.Contains(changes, text) {
			changes = append(changes, text)
		}
	}
	var datum func(index int)
	datum = func(index int) {
		if index < 0 || index >= len(datums) {
			change(fmt.Sprintf("which assigns variable %d, which the check cannot find", index))
			return
		}
		for kind, value := range asMap(datums[index]) {
			inner := asMap(value)
			switch kind {
			case "PLpgSQL_rec":
				if name := row(index); name != "" {
					change("which assigns " + name + " whole")
				}
			case "PLpgSQL_recfield":
				field, _ := inner["fieldname"].(string)
				if name := row(number(inner["recparentno"])); name != "" && slices.Contains(keys, field) {
					change("which assigns " + name + "." + field)
				}
			case "PLpgSQL_row":
				fields, _ := inner["fields"].([]any)
				for _, field := range fields {
					if field != nil {
						datum(number(asMap(field)["varno"]))
					}
				}
			}
		}
	}
	variable := func(node any) {
		for kind, value := range asMap(node) {
			inner := asMap(value)
			switch kind {
			case "PLpgSQL_rec":
				datum(number(inner["dno"]))
			case "PLpgSQL_row":
				fields, _ := inner["fields"].([]any)
				for _, field := range fields {
					if field != nil {
						datum(number(asMap(field)["varno"]))
					}
				}
			}
		}
	}
	walkJSON(function["action"], func(key string, value any) {
		inner := asMap(value)
		switch key {
		case "PLpgSQL_stmt_assign", "PLpgSQL_stmt_foreach_a":
			datum(number(inner["varno"]))
		case "PLpgSQL_diag_item":
			datum(number(inner["target"]))
		case "PLpgSQL_stmt_execsql", "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_fetch":
			variable(inner["target"])
		case "PLpgSQL_stmt_call":
			change("which runs a CALL, whose INOUT arguments the check cannot read")
		case "PLpgSQL_stmt_fors", "PLpgSQL_stmt_forc", "PLpgSQL_stmt_dynfors":
			variable(inner["var"])
		case "PLpgSQL_stmt_return":
			query, _ := asMap(asMap(inner["expr"])["PLpgSQL_expr"])["query"].(string)
			if query = strings.TrimSpace(query); query != "" && !slices.Contains([]string{"new", "old", "null"}, strings.ToLower(query)) {
				change(fmt.Sprintf("which returns %s, not NEW, OLD or NULL", query))
			}
		}
	})
	for index, item := range datums {
		for _, value := range asMap(item) {
			name, _ := asMap(value)["refname"].(string)
			if (strings.EqualFold(name, "new") || strings.EqualFold(name, "old")) && index != newRow && index != oldRow {
				change("which declares its own variable " + name)
			}
		}
	}
	return strings.Join(changes, " and "), nil
}
