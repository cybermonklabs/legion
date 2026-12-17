package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkStackFixture replays a recorded github-stack run with the flags its name records: a
// control- record was made with --last-group-differs and a no-wait- record with --no-wait.
func checkStackFixture(t *testing.T, tc fixtureCase) {
	t.Helper()
	args := []string{"github-stack", "--from-file", filepath.Join("testdata", "github-stack", tc.name+".json")}
	if strings.HasPrefix(tc.name, "control-") {
		args = append(args, "--last-group-differs")
	}
	if strings.HasPrefix(tc.name, "no-wait-") {
		args = append(args, "--no-wait")
	}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	text := stdout.String() + stderr.String()
	if code != tc.code {
		t.Fatalf("exit = %d, want %d: %s", code, tc.code, text)
	}
	if tc.fault != "" && !strings.Contains(text, tc.fault) {
		t.Errorf("output does not name %q: %s", tc.fault, text)
	}
	if (tc.code == 0) != strings.Contains(text, "PASS") {
		t.Errorf("exit %d and PASS disagree: %s", tc.code, text)
	}
}

func TestGithubStackFromFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []fixtureCase{
		{"pass", 0, ""},
		{"top-layer-only", 1, "not the whole stack"},
		{"out-of-order", 1, "out of stack order"},
		{"last-entry-6m", 1, "from the last entry"},
		{"no-wait-plain-ahead", 1, "ahead of layer"},
		{"no-merge-async", 3, "merge-async"},
		{"layer-without-stack", 3, "stack object"},
		{"squash-out-of-order", 1, "squash commits"},
		{"pushed-layer-merged", 1, "pushed after its tests"},
		{"control-nothing-merged", 0, ""},
		{"control-layer-merged", 1, "merged despite"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkStackFixture(t, tc)
		})
	}
}

func TestGithubStackRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"github-stack", "--from-file", "testdata/github-stack/pass.json", "--record", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit=%d: %s", code, &stderr)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"merge_async"`, `"queue_reads"`, `"pushed"`, `"merge_commits"`} {
		if !bytes.Contains(b, []byte(key)) {
			t.Errorf("recording lacks %s", key)
		}
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(t.Context(), []string{"github-stack", "--from-file", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("replay of the recording: exit=%d: %s", code, &stderr)
	}
}

func TestGithubStackHelpDescribesEvidenceBeforeFlags(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run(t.Context(), []string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stderr.String(), "github-stack") {
		t.Fatalf("top-level help: exit=%d: %s", code, &stderr)
	}
	stderr.Reset()
	code := run(t.Context(), []string{"github-stack", "--help"}, &stdout, &stderr)
	text := stderr.String()
	evidence, flags := strings.Index(text, "Evidence:"), strings.Index(text, "Flags:")
	if code != 0 || evidence < 0 || flags < evidence {
		t.Fatalf("exit=%d, description does not precede flags: %s", code, text)
	}
	for _, flag := range []string{"-layers", "-last-group-differs", "-no-wait", "-from-file", "-record"} {
		if !strings.Contains(text[flags:], flag) {
			t.Errorf("help omits %s: %s", flag, text)
		}
	}
}

// The live run writes pull requests, a stack and queue entries, so it refuses
// cybermonklabs/legion and a repository left to the default, as github-groups does.
func TestGithubStackRefusesTheProductionRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--repo", "cybermonklabs/legion"}, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "CyberMonkLabs/Legion"}, "github-stack requires --repo naming a scratch repository"},
		{nil, "github-stack requires --repo naming a scratch repository"},
		{[]string{"--repo", "acme/spike", "--layers", "2"}, "--layers must be from 3 through 49"},
		{[]string{"--repo", "acme/spike", "--layers", "50"}, "--layers must be from 3 through 49"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), append([]string{"github-stack"}, tc.args...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit=%d, want 2 naming %q: %s%s", code, tc.want, &stdout, &stderr)
			}
		})
	}
}
