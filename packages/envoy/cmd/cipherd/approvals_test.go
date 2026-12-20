package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// approvalsEntries is the file of scrubbed real grant-log entries the binary counts
// (testdata/README.md): a wait of two names, a session's wait, its own revoke and its next wait,
// written out of order, a line whose message is not the grant log's, and the pair of lines the
// dev broker wrote for a request that expired undecided.
const approvalsEntries = "testdata/approvals-entries.json"

// TestApprovalsCountPrintsDecisionsAndWaitsBySecretAndClass: the built binary, in an empty
// environment, so with no configuration, no database and no listener, counts approvalsEntries and
// prints the totals, the classes with their scope-unverified parts, the waits without recorded
// scope metadata and the names, in class and name order.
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
	output := stdout.String()
	requireApprovalsNumbers(t, output, "total:", 4, 3)
	requireApprovalsNumbers(t, output, "waits without recorded scope metadata:", 3)
	requireApprovalsNumbers(t, output, "person decisions on no wait of the period:", 0)
	requireApprovalsNumbers(t, output, "by name", 5, 4)

	type row struct {
		name    string
		numbers []int
	}
	var got []row
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, "  ") {
			continue
		}
		name, values, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			t.Fatalf("report row has no label: %q", line)
		}
		got = append(got, row{name, approvalsNumbers(t, values)})
	}
	want := []row{
		{"first ask", []int{3, 2, 2, 2}},
		{"after expiry", []int{0, 0, 0, 0}},
		{"after the session's own revoke", []int{1, 1, 1, 1}},
		{"after another end", []int{0, 0, 0, 0}},
		{"after a cancel", []int{0, 0, 0, 0}},
		{"after a denial", []int{0, 0, 0, 0}},
		{"beside a live grant that does not cover", []int{0, 0, 0, 0}},
		{"beside a covering live grant", []int{0, 0, 0, 0}},
		{"unclassified", []int{0, 0, 0, 0}},
		{"DEMO_API_KEY", []int{1, 0}},
		{"EXAMPLE_KEY_A", []int{1, 1}},
		{"EXAMPLE_KEY_B", []int{1, 1}},
		{"EXAMPLE_KEY_C", []int{2, 2}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("class and name rows = %v; want %v\nreport:\n%s", got, want, output)
	}
	if stderr.Len() != 0 {
		t.Fatalf("broker %s wrote on stderr: %s", strings.Join(cmd.Args[1:], " "), stderr.String())
	}
}

var approvalsNumber = regexp.MustCompile(`-?[0-9]+`)

// approvalsNumbers reads only a row's numeric values, not its explanatory prose.
func approvalsNumbers(t *testing.T, values string) []int {
	t.Helper()
	var numbers []int
	for _, field := range approvalsNumber.FindAllString(values, -1) {
		n, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal(err)
		}
		numbers = append(numbers, n)
	}
	return numbers
}

func requireApprovalsNumbers(t *testing.T, output, prefix string, want ...int) {
	t.Helper()
	var matches int
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		matches++
		_, values, ok := strings.Cut(line, ":")
		if !ok {
			t.Fatalf("report row has no label: %q", line)
		}
		if got := approvalsNumbers(t, values); !reflect.DeepEqual(got, want) {
			t.Errorf("%s numbers = %v; want %v", prefix, got, want)
		}
	}
	if matches != 1 {
		t.Errorf("report has %d rows starting with %q; want one\n%s", matches, prefix, output)
	}
}

func TestApprovalsCountAcceptsAnEmptyArray(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "empty.json")
	if err := os.WriteFile(file, []byte(`[]`), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(buildBroker(t), approvalsCommand, approvalsCountCommand, "--from", "2026-11-24", "--to", "2026-11-30", file)
	cmd.Env = []string{}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("empty array: %v\nstderr: %s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("empty array wrote on stderr: %s", stderr.String())
	}
	output := stdout.String()
	requireApprovalsNumbers(t, output, "total:", 0, 0)
	requireApprovalsNumbers(t, output, "waits without recorded scope metadata:", 0)
	requireApprovalsNumbers(t, output, "person decisions on no wait of the period:", 0)
	requireApprovalsNumbers(t, output, "by name", 0, 0)
}

// TestApprovalsCountRefusesABadPeriodAndInputItCannotRead: a day that is no date, a --to before
// --from, a missing or second file and a missing second word are usage errors, exit 2 with the
// usage line; a file that cannot be read, is no JSON array of log entries, or holds a grant-log
// line whose payload does not decode, outside the period as well as inside it, is exit 1 naming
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
	null := filepath.Join(dir, "null.json")
	if err := os.WriteFile(null, []byte(`null`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A grant-log line of a day after the period whose lifetime is a string, not a number.
	outside := filepath.Join(dir, "outside.json")
	if err := os.WriteFile(outside, []byte(`[{"timestamp": "2026-12-05T10:00:00Z", "jsonPayload": {"message": "broker: grant log", "kind": "request.created",
		"request_id": "00000000-0000-4000-8000-000000000001", "lifetime_seconds": "900"}}]`), 0o600); err != nil {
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
		{"JSON null", []string{"--from", "2026-11-24", "--to", "2026-11-30", null}, 1, "is no JSON array of log entries"},
		{"a malformed grant-log line outside the period", []string{"--from", "2026-11-24", "--to", "2026-11-30", outside}, 1, "entry 0: "},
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
