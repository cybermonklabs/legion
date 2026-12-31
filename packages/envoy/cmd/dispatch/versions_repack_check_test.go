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
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	dispatchversions "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testtmp"
)

var repackCheckCounts = regexp.MustCompile(`(?m)^versions-repack-check: documents=(\d+) versions=(\d+) old_form_before=(\d+) old_form_after=(\d+) changed=(\d+) longest_equal_run=(\d+)$`)

var repackSourceLine = regexp.MustCompile(`(?m)^versions-repack-check: source_statements=(\d+) longest_source_statement=(\S+) scratch_writes=(\S+)$`)

func repackPgBin(t *testing.T) string {
	t.Helper()
	pgConfig, err := exec.LookPath("pg_config")
	if err != nil {
		testdb.SkipOutsideCI(t, "no pg_config on the PATH names PostgreSQL's binaries for the repack check's cluster: %v", err)
	}
	bindir, err := exec.Command(pgConfig, "--bindir").Output()
	if err != nil {
		t.Fatalf("pg_config --bindir: %v", err)
	}
	return strings.TrimSpace(string(bindir))
}

func TestTheRepackCheckRepacksACopyAndPrintsNoText(t *testing.T) {
	t.Parallel()
	pgBin := repackPgBin(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	source := storetest.Open(t)
	ctx := context.Background()
	if _, err := source.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V')`); err != nil {
		t.Fatalf("seed the source's project and issues: %v", err)
	}
	for _, document := range []struct {
		issue    *string
		slug     string
		asBefore func(n int) bool
	}{
		{issue: new("CORE-1"), slug: "spec", asBefore: func(int) bool { return false }},
		{slug: "handbook", asBefore: func(n int) bool { return n >= 11 && n <= 14 }},
		{issue: new("CORE-2"), slug: "notes", asBefore: func(n int) bool { return n >= 31 && n <= 32 }},
	} {
		var artifact string
		if err := source.Pool.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, 'CORE', $2, $2 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
			returning id::text`, document.issue, document.slug).Scan(&artifact); err != nil {
			t.Fatalf("seed the document %s: %v", document.slug, err)
		}
		var text string
		for n := 1; n <= 40; n++ {
			if !document.asBefore(n) {
				text = fmt.Sprintf("# The %s, zanzibar %d\n\nzanzibar holds line %d of %s, and its words change with %x.\n", document.slug, n, n, document.slug, n*7919)
			}
			statement, args, err := dispatchversions.Insert(dispatchversions.InsertParams{
				Columns:       "artifact_id, number, authors",
				Values:        `$1::uuid, $2, '[{"kind":"user","id":"alice"}]'`,
				Args:          []any{artifact, n},
				Markdown:      text,
				SchemaVersion: 1,
			})
			if err != nil {
				t.Fatalf("versions.Insert: %v", err)
			}
			if _, err := source.Pool.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("write version %d of the document %s: %v", n, document.slug, err)
			}
		}
	}
	urlFile := filepath.Join(t.TempDir(), "source-url")
	if err := os.WriteFile(urlFile, []byte(source.Pool.Config().ConnString()+"\n"), 0o600); err != nil {
		t.Fatalf("write the source's URL file: %v", err)
	}
	tmp := testtmp.Dir(t, "versions-repack-check-0123456789/socket/.s.PGSQL.5432")
	home := t.TempDir()

	command := exec.Command(binary, "versions-repack-check", "--source-url-file", urlFile,
		"--pg-bin", pgBin, "--min-versions", "100")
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
	counts := repackCheckCounts.FindStringSubmatch(out)
	if counts == nil {
		t.Fatalf("versions-repack-check printed no line of counts")
	}
	number := func(i int) int {
		n, _ := strconv.Atoi(counts[i])
		return n
	}
	if number(1) != 3 || number(2) != 120 {
		t.Errorf("versions-repack-check copied %d documents of %d versions, want 3 of 120", number(1), number(2))
	}
	if number(3) == 0 || number(4) != 0 || number(5) != number(3) {
		t.Errorf("versions-repack-check found %d rows in the old form before, %d after, and changed %d; want some before, every one changed and none after",
			number(3), number(4), number(5))
	}
	if number(6) != 5 {
		t.Errorf("versions-repack-check found a longest run of %d equal versions, want 5", number(6))
	}
	if !regexp.MustCompile(`(?m)^versions-repack-check: candidates=3 copied=3 left_out_for_size=0 max_text_bytes=\d+$`).MatchString(out) {
		t.Errorf("versions-repack-check did not print that it read 3 candidates and left none out for size")
	}
	left, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatalf("read the TMPDIR versions-repack-check ran with: %v", err)
	}
	for _, entry := range left {
		t.Errorf("versions-repack-check left %s in its TMPDIR", entry.Name())
	}
}

//nolint:paralleltest // The subtests change the process working directory and environment with t.Chdir and t.Setenv.
func TestTheClusterOfARelativeTMPDIRServesAndLeavesNoDirectory(t *testing.T) {
	pgBin := repackPgBin(t)
	short := testtmp.WithoutAccepting(t, "@scratch/versions-repack-check-0123456789/socket/.s.PGSQL.5432", `,"`, func(dir string) error {
		physical, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return err
		}
		if strings.ContainsAny(physical, `,"`) {
			return errors.New("the physical directory holds a socket-list separator or quote")
		}
		if len(filepath.Join(physical, "@scratch", "versions-repack-check-0123456789", "socket", repackSocketName)) > repackSocketPathMax {
			return errors.New("the physical directory leaves no room for the cluster's socket")
		}
		return nil
	})
	short, err := filepath.EvalSymlinks(short)
	if err != nil {
		t.Fatal(err)
	}
	relative := filepath.Join(short, "@scratch")
	if err := os.Mkdir(relative, 0o700); err != nil {
		t.Fatal(err)
	}
	near, far := repackLinkedTemporaryDirectories(t)
	for _, row := range []struct {
		name, cwd, temporary, base string
		shortSocket                bool
	}{
		{"relative @scratch", short, "@scratch", relative, false},
		{"relative link then parent", near, "link/..", far, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Chdir(row.cwd)
			t.Setenv("TMPDIR", row.temporary)
			base, err := repackTemporaryDirectory()
			if err != nil {
				t.Fatal(err)
			}
			var said strings.Builder
			cluster, err := startRepackCluster(t.Context(), pgBin, base)
			var stop func()
			if cluster != nil {
				stop = sync.OnceFunc(func() { cluster.stop(&said) })
				t.Cleanup(stop)
			}
			if err != nil {
				t.Fatalf("start a cluster under TMPDIR=%s: %v\n%s", row.temporary, err, said.String())
			}
			if filepath.Dir(cluster.dir) != row.base {
				t.Errorf("the cluster directory is %s, want it directly under %s", cluster.dir, row.base)
			}
			if row.shortSocket {
				if filepath.Dir(cluster.socket) != repackSocketBase {
					t.Errorf("the cluster's socket is %s, want it under %s", cluster.socket, repackSocketBase)
				}
			} else if want := filepath.Join(cluster.dir, "socket"); cluster.socket != want {
				t.Errorf("the cluster's socket is %s, want %s", cluster.socket, want)
			}
			databaseURL, err := cluster.createDatabase(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.Connect(t.Context(), databaseURL)
			if err != nil {
				t.Fatalf("connect to the scratch database: %v", err)
			}
			var database string
			err = conn.QueryRow(t.Context(), "select current_database()").Scan(&database)
			_ = conn.Close(t.Context())
			if err != nil || database != "repack_check" {
				t.Errorf("the cluster answered current_database() with %q (%v), want repack_check", database, err)
			}
			if err := os.WriteFile(filepath.Join(cluster.dir, "copied-document"), []byte("a copied document\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			stop()
			for _, path := range []string{cluster.dir, cluster.socket} {
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Errorf("%s is still there after the cluster stopped (%v), want it deleted", path, err)
				}
			}
			if row.shortSocket {
				repackDirectoryEntries(t, near, "link")
				repackDirectoryEntries(t, far, "target")
			} else {
				repackDirectoryEntries(t, relative)
			}
			if said.Len() != 0 {
				t.Errorf("the cluster did not stop cleanly:\n%s", said.String())
			}
			repackProcessUnchanged(t, row.temporary, row.cwd)
		})
	}
}

func TestTheRepackCheckReadsAReadOnlySourceInOneStatementForEachBatch(t *testing.T) {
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

	sourceURL := repackReaderURL(t, source, map[string]string{"default_transaction_read_only": "on"})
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
	for _, took := range line[2:] {
		if _, err := time.ParseDuration(took); err != nil {
			t.Errorf("versions-repack-check printed %q in its line of source statements, want a duration: %v", took, err)
		}
	}
}
