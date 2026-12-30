//go:build cgo

package main

import (
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

func TestDebugFunctionDeparse(t *testing.T) {
	for _, text := range []string{
		"create function public.erase_claim() returns void language plpgsql as $$ begin delete from public.claims where token = 1; end $$; select public.erase_claim()",
		"create procedure public.erase_claims() language plpgsql as $$ begin truncate public.claims cascade; end $$",
	} {
		parsed, err := pgquery.Parse(text)
		if err != nil {
			t.Logf("DEBUG parse %q: %v", text, err)
			continue
		}
		create := parsed.GetStmts()[0].GetStmt().GetCreateFunctionStmt()
		definition, err := pgquery.Deparse(&pgquery.ParseResult{Stmts: []*pgquery.RawStmt{
			{Stmt: &pgquery.Node{Node: &pgquery.Node_CreateFunctionStmt{CreateFunctionStmt: create}}},
		}})
		t.Logf("DEBUG deparse %q err %v", definition, err)
		json, err := pgquery.ParsePlPgSqlToJSON(definition)
		t.Logf("DEBUG plpgsql(deparsed) err %v json %.200s", err, json)
		json, err = pgquery.ParsePlPgSqlToJSON(text)
		t.Logf("DEBUG plpgsql(original) err %v json %.200s", err, json)
		_, err = plpgsqlFunctions(definition)
		t.Logf("DEBUG plpgsqlFunctions(deparsed) err %v", err)
	}
}
