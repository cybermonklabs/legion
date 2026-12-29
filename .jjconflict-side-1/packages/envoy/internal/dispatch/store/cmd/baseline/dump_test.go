package main

import (
	"strings"
	"testing"
)

func TestTheDumpCleanupPreservesSQLContent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, kept string
	}{
		{"a multiline literal", "insert into t values ('first\nSET lock_timeout = 5;\nSELECT pg_catalog.set_config(''search_path'', '''', false);\n-- Dumped by pg_dump version kept\n\\restrict dispatchtest\nlast');\n"},
		{"an escaped literal", "insert into t values (E'it\\'s\nSET lock_timeout = 5;\nlast');\n"},
		{"a continued literal", "insert into t values ('first'\n'SET lock_timeout = 5;\nlast');\n"},
		{"a dollar quoted body", "create function f() returns void language plpgsql as $body$\nbegin\nSET lock_timeout = 5;\n-- Dumped by pg_dump version kept\n\\unrestrict dispatchtest\nend\n$body$;\n"},
		{"a quoted identifier", "create table \"first\nSET lock_timeout = 5;\n-- Dumped by pg_dump version kept\nlast\" (id integer);\n"},
		{"a nested block comment", "/* outer\nSET lock_timeout = 5;\n/* inner */\n-- Dumped from database version kept\n\\restrict dispatchtest\n*/\nselect 1;\n"},
		{"line comments", "-- Keep this comment.\n-- SET lock_timeout = 5;\nselect 1; -- Keep this too.\n"},
		{"a function setting", "create function f() returns integer\n    language sql\n    SET lock_timeout = '5s'\n    as $$select 1$$;\n"},
		{"a SQL standard body", "create function f() returns text language sql\nBEGIN ATOMIC\nSELECT CASE WHEN true THEN CASE WHEN false THEN 'no' ELSE 'yes' END ELSE 'no' END;\nSELECT pg_catalog.set_config('search_path', '', false);\nEND;\n"},
		{"a rule action", "create rule r as on delete to t do also (\nselect 1;\nSELECT pg_catalog.set_config('search_path', '', false);\n);\n"},
		{"a statement with an internal comment", "SET lock_timeout = /* Keep this comment. */ 5;\n"},
		{"a statement with a trailing comment", "select 1; -- Dumped by pg_dump version kept\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			dump := "-- Dumped from database version 18.7\n\\restrict dispatchtest\nSET lock_timeout = 0;\n" + row.kept + "SET lock_timeout = 0;\n\\unrestrict dispatchtest\n"
			got, err := withoutSessionLines(dump)
			if err != nil {
				t.Fatal(err)
			}
			if got != row.kept {
				t.Errorf("cleanup writes %q; want the unchanged SQL %q", got, row.kept)
			}
		})
	}
}

func TestTheDumpCleanupRemovesOnlyDumpSessionLines(t *testing.T) {
	t.Parallel()
	const sql = "-- PostgreSQL database dump\n\ncreate table t (id integer);\n\n-- PostgreSQL database dump complete\n"
	for _, line := range []string{
		"SET statement_timeout = 0;",
		"SET lock_timeout = 0;",
		"SET idle_in_transaction_session_timeout = 0;",
		"SET transaction_timeout = 0;",
		"SET client_encoding = 'UTF8';",
		"SET standard_conforming_strings = on;",
		"SELECT pg_catalog.set_config('search_path', '', false);",
		"SET check_function_bodies = false;",
		"SET xmloption = content;",
		"SET client_min_messages = warning;",
		"SET row_security = off;",
		"SET default_tablespace = '';",
		"SET default_table_access_method = heap;",
		"-- Dumped from database version 18.7",
		"-- Dumped by pg_dump version 18.7",
		"\\restrict dispatchtest",
		"\\unrestrict dispatchtest",
	} {
		t.Run(line, func(t *testing.T) {
			for _, dump := range []string{line + "\n" + sql, sql + line} {
				got, err := withoutSessionLines(dump)
				if err != nil {
					t.Fatal(err)
				}
				if got != sql {
					t.Errorf("cleanup writes %q; want %q", got, sql)
				}
			}
		})
	}
	for _, dump := range []string{"", sql, "SET LOCAL lock_timeout = '5s';\n", "SET search_path = public;\n"} {
		got, err := withoutSessionLines(dump)
		if err != nil || got != dump {
			t.Errorf("cleanup of %q writes %q, %v; want unchanged text", dump, got, err)
		}
	}
}

func TestTheDumpCleanupRefusesAnUnterminatedLiteral(t *testing.T) {
	t.Parallel()
	got, err := withoutSessionLines("SET lock_timeout = 0;\ninsert into t values ('unterminated\nSET lock_timeout = 5;\n")
	if err == nil || got != "" || !strings.Contains(err.Error(), "scan the dump's SQL") {
		t.Errorf("cleanup writes %q, %v; want a scan error and no SQL", got, err)
	}
}
