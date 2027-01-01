package main

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestGraphCopiesDeletesOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	databaseURL := database.Pool.Config().ConnString()
	run := func(databaseURL string, args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runSubcommand(context.Background(), append([]string{"graph-copies"}, args...), envGetter(map[string]string{"DATABASE_URL": databaseURL}), &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	require := func(what, databaseURL string, args []string, wantCode int, wantOut, wantErr string) {
		t.Helper()
		code, stdout, stderr := run(databaseURL, args...)
		if code != wantCode || !strings.Contains(stdout, wantOut) || !strings.Contains(stderr, wantErr) || (wantErr == "" && stderr != "") {
			t.Errorf("%s: graph-copies %v exits %d with stdout %q and stderr %q, want %d, %q and %q", what, args, code, stdout, stderr, wantCode, wantOut, wantErr)
		}
	}
	copies := func() (left int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'block' and kind in ('project', 'visibility')`).Scan(&left); err != nil {
			t.Fatalf("count the copies: %v", err)
		}
		return left
	}

	execV1(t, database, "write a document, two of its blocks and one of no document", `
		with node as (
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select kind, id, kind, 'project', 'live', '{}', '2026-12-01 12:00:00+00', '{"kind":"user","id":"alice"}', 0, 'COP'
			from (values ('artifact', 'COP-1/spec'), ('block', 'COP-1/spec#a'), ('block', 'COP-1/spec#b'), ('block', 'COP-1/gone#c')) node (kind, id)
			returning kind, id, made_at, made_by
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select node.kind, node.id, stated.kind, 'value', stated.value, node.made_at, node.made_by, 0
		from node cross join (values ('project', 'COP'), ('visibility', 'project')) stated (kind, value)`)

	secret := url.URL{Scheme: "postgres", User: url.UserPassword("operator", "hidden-word"), Host: "127.0.0.1:1", Path: "/none", RawQuery: "sslmode=disable&connect_timeout=1"}
	require("an argument", databaseURL, []string{"now"}, 2, "", `unexpected argument "now"`)
	require("no database", "", nil, 2, "", "DATABASE_URL is required")
	require("a database that does not answer", secret.String(), nil, 2, "", "graph-copies: connect")
	if _, stdout, stderr := run(secret.String()); strings.Contains(stdout+stderr, "hidden-word") {
		t.Errorf("graph-copies prints the password of its database: %q", stdout+stderr)
	}

	const goes, kept = "2 project rows and 2 visibility rows ", "kept, no_document: 1 project rows and 1 visibility rows, such as those of COP-1/gone#c\n"
	readAgain := func(leftOut int) string {
		return fmt.Sprintf("%sdeleted, batches: 1\ngraph-copies: %sgraph-copies: 1 documents read again, %d of them left out because they had changed\n", goes, kept, leftOut)
	}
	require("the report", databaseURL, nil, 0, "graph-copies: "+goes+"would be deleted, batches: 1\ngraph-copies: "+kept, "")
	if left := copies(); left != 6 {
		t.Fatalf("after the report, %d copies are left, want all 6", left)
	}
	require("a deletion that the key fill could meet", databaseURL, []string{"--delete"}, 1, "graph-copies: 0 project rows and 0 visibility rows deleted, batches: 0\n", "graph-copies: the key fill of graph_tuples holds the run back: ")
	if left := copies(); left != 6 {
		t.Fatalf("after the deletion that the key fill held back, %d copies are left, want all 6", left)
	}
	execV1(t, database, "pause the key fill", `update key_fill_control set paused = true`)
	require("the deletion", databaseURL, []string{"--delete"}, 0, readAgain(0)+"graph-copies: the store is as the first start kept it", "")
	if left := copies(); left != 2 {
		t.Fatalf("after the deletion, %d copies are left, want the 2 of no document", left)
	}
	require("a report after the deletion", databaseURL, nil, 0, " alone\ngraph-copies: 0 project rows and 0 visibility rows would be deleted, batches: 1\ngraph-copies: "+kept, "")
	execV1(t, database, "let another person read the project", `
		insert into projects (key, name, default_assignee) values ('COP', 'Copies', 'alice');
		insert into project_access (project_key, principal_kind, principal, added_by) values ('COP', 'person', 'bob', '{"kind":"user","id":"alice"}')`)
	require("a comparison that must leave out the one document", databaseURL, []string{"--delete"}, 1, readAgain(1), "graph-copies: the run compared no document: each of the 1 documents of its sample has changed")
	execV1(t, database, "lose a row that the run kept", `delete from graph_tuples where from_id = 'COP-1/gone#c' and kind = 'project'`)
	require("a later comparison", databaseURL, []string{"--delete"}, 1, readAgain(1), "graph-copies: the run found a difference after its last batch: ")
	execV1(t, database, "take the run's record out", `drop table graph_copies_run`)
	for _, args := range [][]string{nil, {"--delete"}} {
		require("a database without this build's migrations", databaseURL, args, 2, "", "apply this build's migrations first")
		if _, stdout, _ := run(databaseURL, args...); stdout != "" {
			t.Errorf("graph-copies %v prints %q where it could not read the record, want no counts", args, stdout)
		}
	}
}
