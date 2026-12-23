package main

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedParentsShareLine is the share line `census --store --sizing` prints for the moved parents,
// whose replay counts the versions it read and the ones that did not parse.
var movedParentsShareLine = regexp.MustCompile(`(?m)^census: sizing share kind=block_parent_moved moved_by=\S+ writes_in_window=\d+ share_of_tuples=\S+ versions_read=(\d+) versions_unreadable=(\d+)`)

// subcommandOf runs the subcommand args of binary over databaseURL, in a home of its own and with
// nothing of the test's environment, and answers its exit code and its whole output.
func subcommandOf(t *testing.T, binary, databaseURL string, args ...string) (int, string) {
	t.Helper()
	home := t.TempDir()
	command := exec.Command(binary, args...)
	command.Dir = home
	command.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "DATABASE_URL=" + databaseURL, "DISPATCH_NATS_DISABLED=1"}
	out, err := command.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	case err != nil:
		t.Fatalf("run %v: %v\n%s", args, err, out)
	}
	return 0, string(out)
}

// The sizing census replays the versions the block index indexed in its window, parsing each one:
// a version that declares a schema version this build does not read is admitted by that
// declaration before its parse (pmdoc.AdmitDeclared), and counted unreadable, as a version holding
// an element this build does not know is. Each row is a database holding one document of two
// indexed versions, the second of which holds known elements alone or beside an element this build
// does not know, and declares nothing, this build's schema version or the one after it, written by
// SQL in its form row; the database gains the table of the versions' forms where it lacks it. The
// real binary runs `census --store --sizing` over it, and its growth pass ends `census: sizing ok`:
// the replay reads both versions, and counts the second unreadable where it declares a newer
// version or holds the unknown element. The store census beside it refuses a store that holds no
// row of most kinds, which is this database's, and says nothing of the replay, so the command's
// exit is held only to having taken the census (not 2).
func TestTheSizingCensusCountsADeclaredNewerVersionUnreadable(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	reads := pmdoc.SchemaVersion()
	for _, row := range []struct {
		name       string
		unknown    bool
		declares   int
		unreadable int
	}{
		{name: "known elements declaring nothing"},
		{name: "known elements declaring the schema version this build reads", declares: reads},
		{name: "known elements declaring a newer schema version", declares: reads + 1, unreadable: 1},
		{name: "an unknown element declaring nothing", unknown: true, unreadable: 1},
		{name: "an unknown element declaring the schema version this build reads", unknown: true, declares: reads, unreadable: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `
				create table if not exists artifact_version_forms (
				  version_id uuid primary key,
				  text_form smallint,
				  delta_base integer,
				  delta jsonb,
				  text_sha256 bytea,
				  text_length integer,
				  schema_version integer
				);
				insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank) values
					('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
			`); err != nil {
				t.Fatalf("seed issue CORE-1: %v", err)
			}
			var document string
			if err := database.Pool.QueryRow(ctx, `
				insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
				returning id::text
			`).Scan(&document); err != nil {
				t.Fatalf("create the document: %v", err)
			}
			second := "Intro.\n\nThe second paragraph.\n"
			if row.unknown {
				second += "\n:::test_newer_block{#newer-1}\nWritten by a newer build.\n:::\n"
			}
			var declared *int
			if row.declares > 0 {
				declared = &row.declares
			}
			for number, markdown := range []string{"Intro.\n\nThe first paragraph.\n", second} {
				if _, err := database.Pool.Exec(ctx, `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1::uuid, $2, $3, '[{"kind":"user","id":"alice"}]')
				`, document, number+1, markdown); err != nil {
					t.Fatalf("write version %d of the document: %v", number+1, err)
				}
				if _, err := database.Pool.Exec(ctx, `
					insert into document_indexed_versions (artifact_id, version) values ($1::uuid, $2)
				`, document, number+1); err != nil {
					t.Fatalf("record version %d indexed: %v", number+1, err)
				}
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into artifact_version_forms (version_id, schema_version)
				select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 2`,
				document, declared); err != nil {
				t.Fatalf("declare version 2's schema version: %v", err)
			}

			code, out := subcommandOf(t, binary, database.Pool.Config().ConnString(), "census", "--store", "--sizing")
			if code == 2 || !strings.Contains(out, "\ncensus: sizing ok\n") {
				t.Fatalf("census --store --sizing exited %d without its growth pass's `census: sizing ok`, want the census taken:\n%s", code, out)
			}
			match := movedParentsShareLine.FindStringSubmatch(out)
			if match == nil {
				t.Fatalf("census --store --sizing printed no share line of the moved parents:\n%s", out)
			}
			read, _ := strconv.Atoi(match[1])
			unreadable, _ := strconv.Atoi(match[2])
			if read != 2 || unreadable != row.unreadable {
				t.Errorf("the sizing's replay read %d versions, %d of them unreadable; want the document's 2, %d of them unreadable:\n%s",
					read, unreadable, row.unreadable, match[0])
			}
		})
	}
}
