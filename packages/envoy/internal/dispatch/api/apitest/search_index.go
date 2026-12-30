//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func StatementLiterals(t *testing.T, connection *pgxpool.Conn, statement string, arguments []any) (types, literals []string) {
	t.Helper()
	ctx := context.Background()
	types = statementTypes(t, connection, statement)
	if len(types) != len(arguments) {
		t.Fatalf("the statement takes %d parameters and %d arguments were given", len(types), len(arguments))
	}
	if len(types) == 0 {
		return types, nil
	}
	var query strings.Builder
	query.WriteString("select array[")
	for index, typeName := range types {
		if index > 0 {
			query.WriteByte(',')
		}
		fmt.Fprintf(&query, "quote_nullable(($%d::%s)::text)", index+1, typeName)
	}
	query.WriteByte(']')
	if err := connection.QueryRow(ctx, query.String(), arguments...).Scan(&literals); err != nil {
		t.Fatalf("quote the statement's parameters as %v: %v", types, err)
	}
	for index, name := range types {
		literals[index] += "::" + name
	}
	return types, literals
}

func statementTypes(t *testing.T, connection *pgxpool.Conn, statement string) []string {
	t.Helper()
	ctx := context.Background()
	description, err := connection.Conn().PgConn().Prepare(ctx, "", statement, nil)
	if err != nil {
		t.Fatalf("describe the statement's parameters: %v", err)
	}
	var types []string
	if err := connection.QueryRow(ctx, `
		select array(select format_type(oid, null)
		from unnest($1::oid[]) with ordinality as parameters(oid, n) order by n)`, description.ParamOIDs).Scan(&types); err != nil {
		t.Fatalf("name the statement's parameter types: %v", err)
	}
	return types
}
