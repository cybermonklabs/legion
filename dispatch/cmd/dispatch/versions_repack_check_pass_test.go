package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	dispatchversions "github.com/cybermonklabs/legion/dispatch/internal/versions"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog/dispatchlogtest"
)

func TestTheRepackCheckLogsADocumentItsPassCannotRepackInTheCloudForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	var artifact string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, is_primary, created_by)
		values ('CORE', 'handbook', 'handbook.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&artifact); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	for number := 1; number <= 5; number++ {
		statement, args, err := dispatchversions.Insert(dispatchversions.InsertParams{
			Columns:       "artifact_id, number, authors",
			Values:        `$1::uuid, $2, '[{"kind":"user","id":"alice"}]'`,
			Args:          []any{artifact, number},
			Markdown:      fmt.Sprintf("# Handbook\n\nVersion %d of the handbook.\n", number),
			SchemaVersion: 1,
		})
		if err != nil {
			t.Fatalf("versions.Insert: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write version %d: %v", number, err)
		}
	}
	storetest.MakeVersionWords(t, database)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_version_rewrite() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses this rewrite'; end $$;
		create trigger refuse_version_rewrite before update on artifact_versions
			for each row execute function refuse_version_rewrite()`); err != nil {
		t.Fatalf("refuse the pass's rewrites: %v", err)
	}

	var errOut strings.Builder
	report, err := repackPass(database.Pool, &errOut)(ctx)
	if err != nil || !slices.Equal(report.FailedArtifacts, []string{artifact}) {
		t.Fatalf("the pass reported %+v, %v; want it to fail on the document %s alone", report, err, artifact)
	}
	lines := dispatchlogtest.CloudLines(t, errOut.String())
	if len(lines) != 1 || dispatchlog.MemberText(lines[0]["severity"]) != "ERROR" || dispatchlog.MemberText(lines[0]["artifact"]) != artifact {
		t.Errorf("the pass logged\n%s\nwant one ERROR line that names the document %s", errOut.String(), artifact)
	}
}
