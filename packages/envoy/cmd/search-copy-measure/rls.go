package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

var securedTables = []string{"issues", "artifacts", "comments", "asks", "messages"}

const requestRole = "dispatch_app"

type catalogState struct {
	roles, policies, secured, functions, others int
}

const catalogStateSQL = `select
  (select count(*) from pg_catalog.pg_roles where rolname = '` + requestRole + `')::int,
  (select count(*) from pg_catalog.pg_policies where schemaname = 'public' and tablename = any($1::text[]))::int,
  (select count(*) from pg_catalog.pg_class c
    where c.relnamespace = 'public'::regnamespace and c.relname = any($1::text[]) and (c.relrowsecurity or c.relforcerowsecurity))::int,
  (select count(*) from pg_catalog.pg_proc p where p.pronamespace = 'public'::regnamespace and p.proname = any($2::text[]))::int,
  (select count(*) from pg_catalog.pg_stat_activity a where a.application_name = $3 and a.pid <> pg_catalog.pg_backend_pid())::int`

func (s catalogState) String() string {
	return fmt.Sprintf("role=%d policies=%d tables_with_row_security=%d functions=%d other_connections_of_this_program=%d", s.roles, s.policies, s.secured, s.functions, s.others)
}

func readCatalogState(ctx context.Context, address string, c config) (catalogState, error) {
	conn, err := connect(ctx, address, c)
	if err != nil {
		return catalogState{}, err
	}
	defer closeConn(ctx, conn)
	var state catalogState
	err = conn.QueryRow(ctx, catalogStateSQL, rowSecurityTables(), rowSecurityFunctions(), applicationName).Scan(&state.roles, &state.policies, &state.secured, &state.functions, &state.others)
	return state, err
}

func rowSecurityFunctions() []string {
	var names []string
	for _, statement := range rowSecurityStatements {
		if name, ok := strings.CutPrefix(statement.label, "function-"); ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func rowSecurityTables() []string {
	tables := append(slices.Clip(touchedTables), securedTables...)
	slices.Sort(tables)
	return slices.Compact(tables)
}

type rowSecurityStatement struct {
	label, file, text string
}

var rowSecurityStatements = func() []rowSecurityStatement {
	entries, err := rowSecuritySQL.ReadDir("sql/rls")
	if err != nil {
		panic(err)
	}
	var statements []rowSecurityStatement
	for _, entry := range entries {
		name := entry.Name()
		if path.Ext(name) != ".sql" {
			continue
		}
		text, err := rowSecuritySQL.ReadFile("sql/rls/" + name)
		if err != nil {
			panic(err)
		}
		label := strings.TrimSuffix(name, ".sql")
		if at := strings.IndexByte(label, '-'); at >= 0 {
			label = label[at+1:]
		}
		statements = append(statements, rowSecurityStatement{label: label, file: name, text: string(text)})
	}
	sort.Slice(statements, func(i, j int) bool { return statements[i].file < statements[j].file })
	return statements
}()

type setupCounts struct {
	made, present int
}

func installRowSecurity(ctx context.Context, tx pgx.Tx, c config) (setupCounts, error) {
	var counts setupCounts
	settings := []string{
		fmt.Sprintf("set local lock_timeout = %d", c.lockTimeout.Milliseconds()),
		fmt.Sprintf("set local statement_timeout = %d", c.statementTimeout.Milliseconds()),
		"set local check_function_bodies = off",
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return counts, stepError("row security: settings", err)
		}
	}
	steps := []struct{ label, text string }{
		{"create role", "create role " + requestRole + " nologin"},
		{"grant role", "grant " + requestRole + " to current_user"},
		{"grant schema", "grant usage on schema public to " + requestRole},
	}
	steps = append(steps,
		struct{ label, text string }{"grant select", "grant select on all tables in schema public to " + requestRole},
		struct{ label, text string }{"grant execute", "grant execute on all functions in schema public to " + requestRole})
	for _, statement := range rowSecurityStatements {
		steps = append(steps, struct{ label, text string }{statement.label, statement.text})
	}
	for _, step := range steps {
		made, err := execInSavepoint(ctx, tx, step.text)
		if err != nil {
			return counts, stepError("row security: "+step.label, err)
		}
		if made {
			counts.made++
		} else {
			counts.present++
		}
	}
	return counts, nil
}

func execInSavepoint(ctx context.Context, tx pgx.Tx, statement string) (bool, error) {
	if _, err := tx.Exec(ctx, "savepoint row_security_step"); err != nil {
		return false, err
	}
	_, err := tx.Exec(ctx, statement)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42710" || pgErr.Code == "42723") {
		if _, err := tx.Exec(ctx, "rollback to savepoint row_security_step"); err != nil {
			return false, err
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	_, err = tx.Exec(ctx, "release savepoint row_security_step")
	return true, err
}
