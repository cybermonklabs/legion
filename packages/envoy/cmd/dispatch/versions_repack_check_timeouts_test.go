//go:build versionmeasure

package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testtmp"
)

var repackSourceTimeouts = map[string]string{
	"statement_timeout":                   "1s",
	"idle_in_transaction_session_timeout": "2s",
	"idle_session_timeout":                "10s",
	"default_transaction_read_only":       "on",
}

var repackSourceLine = regexp.MustCompile(`(?m)^versions-repack-check: source_statements=(\d+) longest_source_statement=(\S+) scratch_writes=(\S+)$`)

// TestTheRepackCheckReadsTheSourceWithinItsLoginsTimeouts runs the real binary's
// versions-repack-check against a source login that is a member of dispatch_reader, on a database
// that keeps the migrations' grants, as production's read login is: storetest.Open's template
// revokes them. The login's statement, idle-in-transaction and idle timeouts are production's
// divided by 30. The source holds one document of 96 versions of about 1 MiB each, which the
// default --batch-bytes reads in several batches. Its text is a few words in random order, which
// PostgreSQL compresses slowly, so writing that document into the command's own cluster takes
// longer than the login's statement timeout, and a read that stayed open while the copy was
// written would be cancelled. The command exits 0 with `versions-repack-check: ok`, prints none
// of the text, copies the 96 versions in more than one batch, and prints a longest source
// statement shorter than the login's statement timeout and scratch writes that took longer.
func TestTheRepackCheckReadsTheSourceWithinItsLoginsTimeouts(t *testing.T) {
	t.Parallel()
	pgBin := repackPgBin(t)
	build := cmdtest.Command{Name: "envoy-dispatch", Flags: []string{"-tags", serverTag}}
	t.Cleanup(cmdtest.StartBuild(build))
	ctx := context.Background()
	source := storetest.OpenWithReadRole(t)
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
	words := strings.Fields("the long document holds zanzibar words of a copy that is written while source login reads its own rows and closes each statement before next batch")
	random := rand.New(rand.NewPCG(1, 0))
	var body strings.Builder
	for word := 1; body.Len() < 1<<20; word++ {
		body.WriteString(words[random.IntN(len(words))])
		if word%100 == 0 {
			body.WriteByte('\n')
		} else {
			body.WriteByte(' ')
		}
	}
	const versions = 96
	began := time.Now()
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
	t.Logf("writing the source's %d versions took %v", versions, time.Since(began).Round(time.Millisecond))

	sourceURL := repackReaderURL(t, source, repackSourceTimeouts)
	if _, err := source.Pool.Exec(ctx, "grant dispatch_reader to "+sourceURL.User.Username()); err != nil {
		t.Fatalf("make the source's login a member of dispatch_reader: %v", err)
	}
	urlFile := filepath.Join(t.TempDir(), "source-url")
	if err := os.WriteFile(urlFile, []byte(sourceURL.String()+"\n"), 0o600); err != nil {
		t.Fatalf("write the source's URL file: %v", err)
	}
	tmp := testtmp.Dir(t, "versions-repack-check-0123456789/socket/.s.PGSQL.5432")
	home := t.TempDir()

	command := exec.Command(cmdtest.BuildCommand(t, build), "versions-repack-check", "--source-url-file", urlFile,
		"--pg-bin", pgBin, "--documents", "1", "--min-versions", fmt.Sprint(versions))
	command.Dir = home
	command.Env = []string{"HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home, "TMPDIR=" + tmp}
	began = time.Now()
	output, err := command.CombinedOutput()
	out := string(output)
	t.Logf("versions-repack-check took %v and printed:\n%s", time.Since(began).Round(time.Millisecond), out)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		t.Fatalf("versions-repack-check exited %d, want 0", exit.ExitCode())
	} else if err != nil {
		t.Fatalf("run versions-repack-check: %v", err)
	}
	if strings.Contains(strings.ToLower(out), "zanzibar") {
		t.Errorf("versions-repack-check printed a version's text")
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
	const besideBatches = 7
	if statements, err := strconv.Atoi(line[1]); err != nil || statements < besideBatches+2 {
		t.Errorf("versions-repack-check sent %s source statements, want at least %d: %d for one document beside its batches, and 2 batches", line[1], besideBatches+2, besideBatches)
	}
	timeout, err := time.ParseDuration(repackSourceTimeouts["statement_timeout"])
	if err != nil {
		t.Fatal(err)
	}
	longest, err := time.ParseDuration(line[2])
	if err != nil {
		t.Fatalf("read longest_source_statement %q: %v", line[2], err)
	}
	if longest >= timeout {
		t.Errorf("the longest source statement took %v, not less than the login's statement timeout of %v", longest, timeout)
	}
	writes, err := time.ParseDuration(line[3])
	if err != nil {
		t.Fatalf("read scratch_writes %q: %v", line[3], err)
	}
	if writes <= timeout {
		t.Errorf("the copy's scratch writes took %v, not longer than the login's statement timeout of %v, so this run shows nothing about a read held open across them", writes, timeout)
	}
}
