package aws

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var restoreStandIns = map[string]string{
	"apk": `exit 0`,
	"aws": `printf 'aws %s\n' "$*" >> "$RESTORE_TEST_LOG"; printf 'a dump\n' > "$4"`,
	"pg_restore": `printf 'pg_restore %s\n' "$*" >> "$RESTORE_TEST_LOG"
case " $* " in
  *" --list "*) printf '3; 2615 2200 TABLE DATA public issues postgres\n' ;;
  *) printf 'select 1;\n'; [ -z "${RESTORE_TEST_FAIL_PRODUCER:-}" ] || exit 1 ;;
esac`,
	"psql": `for arg do
  case "$arg" in
    *not-a-secret*) printf 'psql unsafe-argv\n' >> "$RESTORE_TEST_LOG"; echo "a database password reached client argv" >&2; exit 1 ;;
  esac
done
if [ -n "${RESTORE_TEST_URL:-}" ]; then
  [ "$1" = "$RESTORE_TEST_URL" ] || { echo "the client connection URL changed" >&2; exit 1; }
  [ "${PGPASSWORD-}" = "$RESTORE_TEST_PASSWORD" ] || { echo "the client password changed" >&2; exit 1; }
fi
printf 'psql %s\n' "$*" >> "$RESTORE_TEST_LOG"
case " $* " in
  *" --file=- "*) cat > /dev/null; [ -z "${RESTORE_TEST_FAIL_CONSUMER:-}" ] || exit 1 ;;
  *"--tuples-only"*) [ -z "${RESTORE_TEST_FAIL_COUNT:-}" ] || exit 1; printf '0\n' ;;
  *issue_backlink_mark_every_issue*) [ -z "${RESTORE_TEST_FAIL_MARK:-}" ] || exit 1 ;;
esac`,
}

func runRestore(t *testing.T, env ...string) ([]string, string, error) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range restoreStandIns {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	log := filepath.Join(dir, "calls.log")
	if err := os.WriteFile(log, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("the restore script runs under bash here, which is not on PATH: %v", err)
	}
	command := exec.Command(shell, "-ec", strings.ReplaceAll(restoreScript, "/tmp/", dir+"/"))
	command.Env = append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "RESTORE_TEST_LOG=" + log,
		"RESTORE_S3_URI=s3://example-bucket/dispatch.dump", "DATABASE_URL=postgres://dispatch@db.example.invalid/dispatch"}, env...)
	output, runErr := command.CombinedOutput()
	text, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("read the call log: %v\n%s", err, output)
	}
	return strings.Split(strings.TrimSpace(string(text)), "\n"), string(output), runErr
}

//nolint:paralleltest // it writes the stand-ins it runs with os.WriteFile, safe from a fork beside the write (ETXTBSY) only in a package whose tests run one at a time (testexec.Unguarded).
func TestTheRestoreEndsByMarkingEveryIssue(t *testing.T) {
	calls, _, err := runRestore(t)
	if err != nil {
		t.Fatalf("the restore failed: %v\n%s", err, strings.Join(calls, "\n"))
	}
	restored, piped, marked := -1, -1, -1
	for i, call := range calls {
		switch {
		case strings.HasPrefix(call, "psql ") && strings.Contains(call, "--command=DROP OWNED BY CURRENT_USER --file=-"):
			restored = i
		case strings.HasPrefix(call, "pg_restore ") && strings.Contains(call, " --file=- "):
			piped = i
		case strings.HasPrefix(call, "psql ") && strings.Contains(call, "issue_backlink_mark_every_issue"):
			marked = i
		}
	}
	if restored < 0 || piped < 0 || marked != max(restored, piped)+1 {
		t.Errorf("the restore's calls hold its pg_restore at %d, the psql that pg_restore pipes into at %d and the mark of every issue at %d, want the mark right after both:\n%s",
			piped, restored, marked, strings.Join(calls, "\n"))
	}
	if _, _, err := runRestore(t, "RESTORE_TEST_FAIL_MARK=1"); err == nil {
		t.Error("the restore exited 0 with a mark of every issue that failed, want it to fail")
	}
}

//nolint:paralleltest // it writes executable stand-ins, as TestTheRestoreEndsByMarkingEveryIssue does.
func TestTheRestoreKeepsPasswordsOutOfClientArgv(t *testing.T) {
	for _, tc := range []struct {
		name, url, bare, password string
	}{
		{
			"userinfo",
			"postgres://dis%70atch:not-a-secret%27%22%5C%40%2F%25%26%3D%20%0A@db.example.invalid/dispatch?options=-c%20statement_timeout%3D170000&sslmode=verify-full&sslrootcert=%2Ftmp%2Froot.pem",
			"postgres://dis%70atch@db.example.invalid/dispatch?options=-c%20statement_timeout%3D170000&sslmode=verify-full&sslrootcert=%2Ftmp%2Froot.pem",
			"not-a-secret'\"\\@/%&= \n",
		},
		{
			"query_overrides_userinfo",
			"postgresql://dispatch:not-a-secret-user@[::1]:5432,db.example.invalid:5433/dis%70atch?pass%77ord=not-a-secret-first&sslmode=require&password=not-a-secret%26last&application_name=restore%3Dcount",
			"postgresql://dispatch@[::1]:5432,db.example.invalid:5433/dis%70atch?sslmode=require&application_name=restore%3Dcount",
			"not-a-secret&last",
		},
		{
			"query_without_database_path",
			"postgres://[::1]:5432,db.example.invalid?password=not-a-secret-query&dbname=dis%70atch&user=dis%70atch&sslmode=require",
			"postgres://[::1]:5432,db.example.invalid?dbname=dis%70atch&user=dis%70atch&sslmode=require",
			"not-a-secret-query",
		},
		{
			"empty_query_overrides_userinfo",
			"postgres://dispatch:not-a-secret-user@db.example.invalid/dispatch?password=&sslpass%77ord=&sslmode=require",
			"postgres://dispatch@db.example.invalid/dispatch?sslpass%77ord=&sslmode=require",
			"",
		},
		{
			"no_password_inherits_environment",
			"postgres://dispatch@db.example.invalid/dispatch?sslpassword=&sslmode=require",
			"postgres://dispatch@db.example.invalid/dispatch?sslpassword=&sslmode=require",
			"not-a-secret-inherited",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, output, err := runRestore(t, "DATABASE_URL="+tc.url, "PGPASSWORD=not-a-secret-inherited",
				"RESTORE_TEST_URL="+tc.bare, "RESTORE_TEST_PASSWORD="+tc.password)
			if err != nil {
				t.Fatal("restore failed its client argv or connection credential check")
			}
			clients := 0
			for _, call := range calls {
				if strings.HasPrefix(call, "psql ") {
					clients++
				}
			}
			if clients != 3 {
				t.Errorf("restore ran %d database clients, want connection check, restore and mark", clients)
			}
			if strings.Contains(output, "not-a-secret") || strings.Contains(strings.Join(calls, "\n"), "not-a-secret") {
				t.Error("restore output exposes a database credential")
			}
		})
	}
}

//nolint:paralleltest // it writes executable stand-ins, as TestTheRestoreEndsByMarkingEveryIssue does.
func TestTheRestoreRefusesUnsafeConnectionURLsBeforeStartingAClient(t *testing.T) {
	for _, at := range []string{
		"postgres://dispatch:not-a-secret@db.example.invalid/dispatch?sslpassword=not-a-secret",
		"postgres://dispatch@db.example.invalid/dispatch?sslpass%77ord=not-a-secret%27%5C",
		"postgres://dispatch:not-a-secret%00@db.example.invalid/dispatch",
		"postgres://dispatch:not-a-secret%zz@db.example.invalid/dispatch",
		"postgres://dispatch@db.example.invalid/dispatch?password=not-a-secret%2",
		"postgres://dispatch:not-a-secret/raw@db.example.invalid/dispatch",
		"postgres://dispatch:not-a-secret@extra@db.example.invalid/dispatch",
		"host=db.example.invalid password=not-a-secret",
	} {
		calls, output, err := runRestore(t, "DATABASE_URL="+at)
		if err == nil {
			t.Error("restore accepted an unsafe connection URL")
		}
		for _, call := range calls {
			if strings.HasPrefix(call, "psql ") {
				t.Error("restore started a database client for an unsafe connection URL")
			}
		}
		if strings.Contains(output, "not-a-secret") || strings.Contains(strings.Join(calls, "\n"), "not-a-secret") {
			t.Error("restore refusal exposes a database credential")
		}
	}
}

//nolint:paralleltest // it writes executable stand-ins, as TestTheRestoreEndsByMarkingEveryIssue does.
func TestTheRestoreStopsWhenADatabaseStageFails(t *testing.T) {
	for _, stage := range []string{"COUNT", "PRODUCER", "CONSUMER", "MARK"} {
		t.Run(stage, func(t *testing.T) {
			calls, _, err := runRestore(t, "RESTORE_TEST_FAIL_"+stage+"=1")
			if err == nil {
				t.Error("restore exited zero after a database stage failed")
			}
			if stage != "MARK" {
				for _, call := range calls {
					if strings.Contains(call, "issue_backlink_mark_every_issue") {
						t.Error("restore marked issues after a database stage failed")
					}
				}
			}
		})
	}
}
