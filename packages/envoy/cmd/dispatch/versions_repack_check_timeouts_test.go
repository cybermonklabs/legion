//go:build versionmeasure

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
)

var repackSourceTimeouts = map[string]string{
	"statement_timeout":                   "1s",
	"idle_in_transaction_session_timeout": "2s",
	"idle_session_timeout":                "10s",
	"default_transaction_read_only":       "on",
}

var repackSourceLine = regexp.MustCompile(`(?m)^versions-repack-check: source_statements=(\d+) longest_source_statement=\S+ scratch_writes=(\S+)$`)

// TestTheRepackCheckReadsTheSourceWithinItsLoginsTimeouts runs the real binary's
// versions-repack-check against a source login that is a member of dispatch_reader, on a database
// that keeps the migrations' grants, as production's read login is: storetest.Open's template
// revokes them. The login's statement, idle-in-transaction and idle timeouts are production's
// divided by 30. The source holds one document of 192 versions of about 1 MiB each, which the
// default --batch-bytes reads in several batches. Writing that document
// into the command's own cluster takes longer than the login's statement timeout, so a read that
// stayed open while the copy was written would be cancelled. The command exits 0 with
// `versions-repack-check: ok`, copies the 192 versions, and prints scratch writes that took longer
// than the login's statement timeout.
func TestTheRepackCheckReadsTheSourceWithinItsLoginsTimeouts(t *testing.T) {
	t.Parallel()
	pgConfig, err := exec.LookPath("pg_config")
	if err != nil {
		testdb.SkipOutsideCI(t, "no pg_config on the PATH names PostgreSQL's binaries for the repack check's cluster: %v", err)
	}
	bindir, err := exec.Command(pgConfig, "--bindir").Output()
	if err != nil {
		t.Fatalf("pg_config --bindir: %v", err)
	}
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	ctx := context.Background()
	source := storetest.OpenFrom(t, "this tree's runner with the read role's grants kept (TestTheRepackCheckReadsTheSourceWithinItsLoginsTimeouts)", func(databaseURL string) error {
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		storetest.WithBuildDeadline(database)
		defer database.Pool.Close()
		return database.Migrate(ctx)
	})
	if _, err := source.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatalf("seed the source's project and issue: %v", err)
	}
	var artifact string
	if err := source.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'long', 'long.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&artifact); err != nil {
		t.Fatalf("seed the long document: %v", err)
	}
	var body strings.Builder
	for line := 0; body.Len() < 1<<20; line++ {
		fmt.Fprintf(&body, "Line %d of the long document, zanzibar, holds the words %x and %x.\n", line, line*7919, line*104729)
	}
	const versions = 192
	for n := 1; n <= versions; n++ {
		statement, args, err := dispatchversions.Insert(dispatchversions.InsertParams{
			Columns:       "artifact_id, number, authors",
			Values:        `$1::uuid, $2, '[{"kind":"user","id":"alice"}]'`,
			Args:          []any{artifact, n},
			Markdown:      fmt.Sprintf("# The long document, version %d\n\n%s", n, body.String()),
			SchemaVersion: 1,
		})
		if err != nil {
			t.Fatalf("versions.Insert: %v", err)
		}
		if _, err := source.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write version %d of the long document: %v", n, err)
		}
	}

	sourceURL := repackReaderURL(t, source, repackSourceTimeouts)
	urlFile := filepath.Join(t.TempDir(), "source-url")
	if err := os.WriteFile(urlFile, []byte(sourceURL.String()+"\n"), 0o600); err != nil {
		t.Fatalf("write the source's URL file: %v", err)
	}
	tmp := testtmp.Dir(t, "versions-repack-check-0123456789/socket/.s.PGSQL.5432")
	home := t.TempDir()

	command := exec.Command(binary, "versions-repack-check", "--source-url-file", urlFile,
		"--pg-bin", strings.TrimSpace(string(bindir)), "--documents", "1", "--min-versions", fmt.Sprint(versions))
	command.Dir = home
	command.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "TMPDIR=" + tmp}
	output, err := command.CombinedOutput()
	out := string(output)
	t.Logf("versions-repack-check printed:\n%s", out)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		t.Fatalf("versions-repack-check exited %d, want 0", exit.ExitCode())
	} else if err != nil {
		t.Fatalf("run versions-repack-check: %v", err)
	}
	if !strings.Contains(out, "\nversions-repack-check: ok\n") {
		t.Errorf("versions-repack-check did not print `versions-repack-check: ok`")
	}
	if counts := repackCheckCounts.FindStringSubmatch(out); counts == nil || counts[1] != "1" || counts[2] != fmt.Sprint(versions) {
		t.Errorf("versions-repack-check printed counts %q, want 1 document of %d versions", counts, versions)
	}
	line := repackSourceLine.FindStringSubmatch(out)
	if line == nil {
		t.Fatalf("versions-repack-check printed no line of its source statements")
	}
	timeout, err := time.ParseDuration(repackSourceTimeouts["statement_timeout"])
	if err != nil {
		t.Fatal(err)
	}
	writes, err := time.ParseDuration(line[2])
	if err != nil {
		t.Fatalf("read scratch_writes %q: %v", line[2], err)
	}
	if writes <= timeout {
		t.Errorf("the copy's scratch writes took %v, not longer than the login's statement timeout of %v, so this run shows nothing about a read held open across them", writes, timeout)
	}
}
