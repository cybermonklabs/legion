package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// approvalsEntries is the file of scrubbed real grant-log entries the binary counts
// (testdata/README.md): a wait of two names, a session's wait, its own revoke and its next wait,
// written out of order, a line whose message is not the grant log's, and the pair of lines the
// branch's dev broker wrote for a request that expired undecided.
const approvalsEntries = "testdata/approvals-entries.json"

// approvalsReport is what the binary prints for approvalsEntries over 2026-11-24 to 2026-12-06:
// four waits, three of them on legacy lines; the second wait of EXAMPLE_KEY_C's session after its
// own revoke, which the file writes after that wait; and no count of the line whose message is
// not the grant log's, which would be a fifth wait of EXAMPLE_KEY_A and EXAMPLE_KEY_B.
const approvalsReport = `period: 2026-11-24 to 2026-12-06 UTC, [2026-11-24T00:00:00Z, 2026-12-07T00:00:00Z)
total: 4 waits, 3 person decisions
waits without recorded scope metadata: 3
person decisions on no wait of the period: 0
by class (scope-unverified: keyed by enrollment and names alone, since the request.created line records no target or GitHub narrowing):
  first ask: 3 waits, 2 person decisions; scope-unverified 2 waits, 2 person decisions
  after expiry: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
  after the session's own revoke: 1 waits, 1 person decisions; scope-unverified 1 waits, 1 person decisions
  after another end: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
  after a cancel: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
  after a denial: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
  beside a live grant that does not cover: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
  beside a covering live grant: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
  unclassified: 0 waits, 0 person decisions; scope-unverified 0 waits, 0 person decisions
by name (a wait of several names under each of them): 5 waits, 4 person decisions
  DEMO_API_KEY: 1 waits, 0 person decisions
  EXAMPLE_KEY_A: 1 waits, 1 person decisions
  EXAMPLE_KEY_B: 1 waits, 1 person decisions
  EXAMPLE_KEY_C: 2 waits, 2 person decisions
`

// TestApprovalsCountPrintsDecisionsAndWaitsBySecretAndClass is c-approval-command: the built
// binary, in an empty environment, so with no configuration, no database and no listener, counts
// approvalsEntries and prints the totals, the classes with their scope-unverified parts, the
// waits without recorded scope metadata and the names, exactly approvalsReport.
//
// The named reverts: read every entry whatever its message, and the line that is not the grant
// log's is a fifth wait; order the lines as the file holds them, and the wait after the session's
// own revoke is read beside the grant the revoke has not yet ended.
func TestApprovalsCountPrintsDecisionsAndWaitsBySecretAndClass(t *testing.T) {
	t.Parallel()
	binPath := buildBroker(t)
	cmd := exec.Command(binPath, approvalsCommand, approvalsCountCommand, "--from", "2026-11-24", "--to", "2026-12-06", approvalsEntries)
	cmd.Env = []string{}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("broker %s: %v\nstderr: %s", strings.Join(cmd.Args[1:], " "), err, stderr.String())
	}
	if stdout.String() != approvalsReport {
		t.Fatalf("broker %s printed:\n%s\nwant:\n%s", strings.Join(cmd.Args[1:], " "), stdout.String(), approvalsReport)
	}
	if stderr.Len() != 0 {
		t.Fatalf("broker %s wrote on stderr: %s", strings.Join(cmd.Args[1:], " "), stderr.String())
	}
}

// TestApprovalsCountRefusesABadPeriodAndInputItCannotRead: a day that is no date, a --to before
// --from, a missing or second file and a missing second word are usage errors, exit 2 with the
// usage line; a file that cannot be read, or is no JSON array of log entries, is exit 1 naming
// why; and none of them prints a report.
func TestApprovalsCountRefusesABadPeriodAndInputItCannotRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	malformed := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformed, []byte(`[{"timestamp": "2026-11-25T10:00:00Z", "jsonPayload": `), 0o600); err != nil {
		t.Fatal(err)
	}
	object := filepath.Join(dir, "object.json")
	if err := os.WriteFile(object, []byte(`{"entries": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		args []string
		exit int
		says string
	}{
		{"a day that is no date", []string{"--from", "2026-11-31", "--to", "2026-12-01", approvalsEntries}, 2, `from "2026-11-31" is no date`},
		{"a --to before --from", []string{"--from", "2026-11-30", "--to", "2026-11-24", approvalsEntries}, 2, "to 2026-11-24 is before from 2026-11-30"},
		{"no --to", []string{"--from", "2026-11-24", approvalsEntries}, 2, `to "" is no date`},
		{"no file", []string{"--from", "2026-11-24", "--to", "2026-11-30"}, 2, approvalsCountUsage},
		{"two files", []string{"--from", "2026-11-24", "--to", "2026-11-30", approvalsEntries, approvalsEntries}, 2, approvalsCountUsage},
		{"a file that is not there", []string{"--from", "2026-11-24", "--to", "2026-11-30", filepath.Join(dir, "absent.json")}, 1, "no such file"},
		{"malformed JSON", []string{"--from", "2026-11-24", "--to", "2026-11-30", malformed}, 1, "is no JSON array of log entries"},
		{"a JSON object", []string{"--from", "2026-11-24", "--to", "2026-11-30", object}, 1, "is no JSON array of log entries"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			args := append([]string{approvalsCommand, approvalsCountCommand}, row.args...)
			if exit := runSubcommand(t.Context(), args, &stdout, &stderr); exit != row.exit || !strings.Contains(stderr.String(), row.says) || stdout.Len() != 0 {
				t.Fatalf("broker %s = exit %d, stdout %q, stderr %q; want exit %d saying %q and no report", strings.Join(args, " "), exit, stdout.String(), stderr.String(), row.exit, row.says)
			}
			if row.exit == 2 && !strings.Contains(stderr.String(), approvalsCountUsage) {
				t.Fatalf("the usage error printed no usage line: %q", stderr.String())
			}
		})
	}
	var stderr bytes.Buffer
	if exit := runSubcommand(t.Context(), []string{approvalsCommand}, &bytes.Buffer{}, &stderr); exit != 2 || !strings.Contains(stderr.String(), approvalsCountUsage) {
		t.Fatalf("broker %s = exit %d, %q; want exit 2 and the usage line", approvalsCommand, exit, stderr.String())
	}
}
