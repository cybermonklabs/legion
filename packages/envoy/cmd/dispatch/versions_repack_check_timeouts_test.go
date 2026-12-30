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
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testtmp"
)

var repackSourceTimeouts = map[string]string{
	"statement_timeout":                   "30s",
	"idle_in_transaction_session_timeout": "30s",
	"idle_session_timeout":                "60s",
	"default_transaction_read_only":       "on",
}

var repackSourceLine = regexp.MustCompile(`(?m)^versions-repack-check: source_statements=(\d+) longest_source_statement=\S+ scratch_writes=\S+$`)

func TestTheRepackCheckReadsTheSourceWithinItsLoginsTimeouts(t *testing.T) {
	t.Parallel()
	pgBin := repackPgBin(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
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
		values ('CORE-1', 'CORE', 'notes', 'notes.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&artifact); err != nil {
		t.Fatalf("seed the document: %v", err)
	}
	const versions = 3
	for n := 1; n <= versions; n++ {
		statement, args, err := dispatchversions.Insert(dispatchversions.InsertParams{
			Columns:       "artifact_id, number, authors",
			Values:        `$1::uuid, $2, '[{"kind":"user","id":"alice"}]'`,
			Args:          []any{artifact, n},
			Markdown:      fmt.Sprintf("# The notes, version %d\n\nThe zanzibar words of version %d.\n", n, n),
			SchemaVersion: 1,
		})
		if err != nil {
			t.Fatalf("versions.Insert: %v", err)
		}
		if _, err := source.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write version %d of the document: %v", n, err)
		}
	}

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

	command := exec.Command(binary, "versions-repack-check", "--source-url-file", urlFile,
		"--pg-bin", pgBin, "--documents", "1", "--min-versions", fmt.Sprint(versions), "--batch-bytes", "1")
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
	if statements, err := strconv.Atoi(line[1]); err != nil || statements != besideBatches+versions {
		t.Errorf("versions-repack-check sent %s source statements, want %d: %d for one document beside its batches, and a batch for each of %d versions, none of which fits --batch-bytes",
			line[1], besideBatches+versions, besideBatches, versions)
	}
}
