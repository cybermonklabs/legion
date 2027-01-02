package main

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLinkFactsDeletesOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	storetest.PastTheTriggers(t, database, "plant the facts", `delete from graph_tuples`, `
		insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select seq, 'block', 'ONE-1/spec#a', kind, to_kind, to_id, '2026-12-01 12:00:00+00', '{"kind":"user","id":"alice"}', 0
		from (values
			(1, 'mentions', 'issue', 'ONE-2'),
			(2, 'in_document', 'artifact', 'ONE-1/spec'),
			(3, 'needs', 'block', 'ONE-1/spec#b')
		) fact (seq, kind, to_kind, to_id)`)
	unreachable := url.URL{Scheme: "postgres", User: url.UserPassword("operator", "hidden-word"), Host: "127.0.0.1:1", Path: "/none", RawQuery: "sslmode=disable&connect_timeout=1"}

	for _, step := range []struct {
		name, databaseURL string
		args              []string
		before            string
		code              int
		out, errOut       string
		left              int
	}{
		{name: "an argument", databaseURL: databaseURL, args: []string{"now"}, code: 2, errOut: `unexpected argument "now"`, left: 3},
		{name: "no database", code: 2, errOut: "DATABASE_URL is required", left: 3},
		{name: "a database that does not answer", databaseURL: unreachable.String(), code: 2, errOut: "link-facts: connect", left: 3},
		{name: "the count", databaseURL: databaseURL, code: 0, out: "link-facts: 2 facts that repeat a link of a text would be deleted, up to seq 3 of 3\n", left: 3},
		{
			name: "a deletion beside the key fill", databaseURL: databaseURL, args: []string{"--delete"}, code: 1, left: 3,
			before: `insert into key_fills (table_name, started_at) values ('graph_tuples', now())
				on conflict (table_name) do update set started_at = excluded.started_at, done_at = null`,
			out: "link-facts: 0 facts that repeat a link of a text deleted, up to seq 0 of 3\n", errOut: "the key fill of graph_tuples has begun and not ended",
		},
		{
			name: "the deletion", databaseURL: databaseURL, args: []string{"--delete"}, code: 0, left: 1,
			before: `update key_fills set done_at = now() where table_name = 'graph_tuples'`,
			out:    "link-facts: 2 facts that repeat a link of a text deleted, up to seq 3 of 3\nlink-facts: graph_tuples is vacuumed\n",
		},
	} {
		if step.before != "" {
			migrateSQL(t, database, step.before)
		}
		var out, errOut bytes.Buffer
		code := runSubcommand(context.Background(), append([]string{"link-facts"}, step.args...), envGetter(map[string]string{"DATABASE_URL": step.databaseURL}), &out, &errOut)
		if code != step.code || out.String() != step.out || !strings.Contains(errOut.String(), step.errOut) || (step.errOut == "" && errOut.Len() > 0) {
			t.Errorf("%s: link-facts %v exits %d with stdout %q and stderr %q, want %d, %q and %q", step.name, step.args, code, out.String(), errOut.String(), step.code, step.out, step.errOut)
		}
		if strings.Contains(out.String()+errOut.String(), "hidden-word") {
			t.Errorf("%s: link-facts prints the password of its database", step.name)
		}
		var left int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples`).Scan(&left); err != nil || left != step.left {
			t.Errorf("%s: %d facts are left (%v), want %d", step.name, left, err, step.left)
		}
	}
}
