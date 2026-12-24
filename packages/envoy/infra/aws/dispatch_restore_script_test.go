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
  *) printf 'select 1;\n' ;;
esac`,
	"psql": `case " $* " in
  *" --file=- "*) cat > /dev/null ;;
esac
printf 'psql %s\n' "$*" >> "$RESTORE_TEST_LOG"
case " $* " in
  *"--tuples-only"*) printf '0\n' ;;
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

// TestTheRestoreEndsByMarkingEveryIssue runs the restore task's script with stand-ins for what it
// calls: pg_restore loads every table's rows before it makes the triggers, so no row it loads
// marks the issue backlink count, and the script's next psql, after the one the restore pipes
// into, marks every issue for counting again, where the restored schema holds the function. A
// failing mark fails the script.
//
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
		case strings.HasPrefix(call, "psql ") && strings.Contains(call,
			"IF to_regprocedure(''public.issue_backlink_mark_every_issue(text)'') IS NOT NULL THEN PERFORM public.issue_backlink_mark_every_issue(''restore'')"):
			marked = i
		}
	}
	if restored < 0 || piped < 0 || marked != max(restored, piped)+1 {
		t.Errorf("the restore's calls hold its pg_restore at %d, the psql that pg_restore pipes into at %d and the mark of every issue at %d, want the mark right after both:\n%s",
			piped, restored, marked, strings.Join(calls, "\n"))
	}
	if _, err := runRestore(t, "RESTORE_TEST_FAIL_MARK=1"); err == nil {
		t.Error("the restore exited 0 with a mark of every issue that failed, want it to fail")
	}
}
