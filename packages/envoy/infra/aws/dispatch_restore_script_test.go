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
	"psql": `printf 'psql %s\n' "$*" >> "$RESTORE_TEST_LOG"
case " $* " in
  *" --file=- "*) cat > /dev/null; [ -z "${RESTORE_TEST_FAIL_CONSUMER:-}" ] || exit 1 ;;
  *"--tuples-only"*) [ -z "${RESTORE_TEST_FAIL_COUNT:-}" ] || exit 1; printf '0\n' ;;
  *issue_backlink_mark_every_issue*) [ -z "${RESTORE_TEST_FAIL_MARK:-}" ] || exit 1 ;;
esac`,
}

func runRestore(t *testing.T, env ...string) ([]string, error) {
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
	return strings.Split(strings.TrimSpace(string(text)), "\n"), runErr
}

//nolint:paralleltest // it writes the stand-ins it runs with os.WriteFile, safe from a fork beside the write (ETXTBSY) only in a package whose tests run one at a time (testexec.Unguarded).
func TestTheRestoreEndsByMarkingEveryIssue(t *testing.T) {
	calls, err := runRestore(t)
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
}

//nolint:paralleltest // it writes executable stand-ins, as TestTheRestoreEndsByMarkingEveryIssue does.
func TestTheRestoreStopsWhenADatabaseStageFails(t *testing.T) {
	for _, stage := range []string{"COUNT", "PRODUCER", "CONSUMER", "MARK"} {
		t.Run(stage, func(t *testing.T) {
			calls, err := runRestore(t, "RESTORE_TEST_FAIL_"+stage+"=1")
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
