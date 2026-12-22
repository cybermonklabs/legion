package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fixtureCase struct {
	name  string
	code  int
	fault string
}

func checkFixture(t *testing.T, sub string, tc fixtureCase) {
	t.Helper()
	args := []string{sub, "--from-file", filepath.Join("testdata", sub, tc.name+".json")}
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), args, &stdout, &stderr)
	checkResult(t, tc, code, stdout.String()+stderr.String())
}

func checkResult(t *testing.T, tc fixtureCase, code int, text string) {
	t.Helper()
	if code != tc.code {
		t.Fatalf("exit = %d, want %d: %s", code, tc.code, text)
	}
	if tc.fault != "" && !strings.Contains(text, tc.fault) {
		t.Errorf("output does not name %q: %s", tc.fault, text)
	}
	if tc.code == 0 && !strings.Contains(text, "PASS") {
		t.Errorf("pass not reported: %s", text)
	}
	if tc.code != 0 && strings.Contains(text, "PASS") {
		t.Errorf("non-pass prints PASS: %s", text)
	}
}

func TestEveryLiveReadThatFindsNothingIsUnknown(t *testing.T) {
	t.Parallel()
	for _, sub := range []string{"staging", "writer", "required-set"} {
		t.Run(sub, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{sub, "--from-file", filepath.Join("testdata", sub, "empty.json")}, &stdout, &stderr)
			if code != 3 || !strings.Contains(stderr.String(), "UNKNOWN") || strings.Contains(stdout.String(), "PASS") {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
			}
		})
	}
}

func TestRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	for _, sub := range []string{"staging", "required-set", "writer", "goal"} {
		t.Run(sub, func(t *testing.T) {
			names := map[string]string{"staging": "synthetic-pass", "required-set": "cutover", "writer": "day-pass", "goal": "week"}
			path := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{sub, "--from-file", filepath.Join("testdata", sub, names[sub]+".json"), "--record", path}, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit=%d: %s", code, &stderr)
			}
			if data, err := os.ReadFile(path); err != nil || len(data) == 0 {
				t.Fatalf("no recording: %s %v", data, err)
			}
		})
	}
}

func TestTopLevelHelpListsEverySubcommand(t *testing.T) {
	t.Parallel()
	for _, helpFlag := range []string{"--help", "-h"} {
		t.Run(helpFlag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{helpFlag}, &stdout, &stderr)
			text := stdout.String() + stderr.String()
			if code != 0 {
				t.Fatalf("exit=%d, want 0: %s", code, text)
			}
			for _, want := range []string{"usage:", "staging", "github-stack", "required-set", "writer", "goal"} {
				if !strings.Contains(text, want) {
					t.Errorf("help omits %q: %s", want, text)
				}
			}
			if strings.Contains(text, "unknown subcommand") {
				t.Errorf("help is treated as an unknown command: %s", text)
			}
		})
	}
}

func TestSubcommandHelpDescribesChecksAndEvidenceBeforeFlags(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		facts []string
	}{
		{"staging", []string{"staging", "SHA", ".github/workflows/ci.yaml", "actor", "jobs", "cache", "native", "invocation"}},
		{"required-set", []string{"ruleset", "pr-title", "merge-bot", "Dispatch verification", "App", "5341305", "ci-ok", "ci.yaml", "merge_group", "bypass", "RepositoryRole 5", "pull_request", "merge_queue", "workflows", "classic branch protection", "git blob"}},
		{"writer", []string{"first-parent history", "journal", "legion-implementer[bot]", "merge-bot", "App 5341240", "found done", "day's end", "bypass", "RepositoryRole 5", "check runs"}},
		{"goal", []string{"top-ranked 10%", "2 hours", "4 hours", "merges a day", "cancelled", "failed test", "cutover", "RFC 3339", "main record", "job-minutes"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, helpFlag := range []string{"--help", "-h"} {
				var stdout, stderr bytes.Buffer
				code := run(t.Context(), []string{tc.name, helpFlag}, &stdout, &stderr)
				text := stdout.String() + stderr.String()
				if code != 0 {
					t.Fatalf("%s exit=%d: %s", helpFlag, code, text)
				}
				evidence, flags := strings.Index(text, "Evidence:"), strings.Index(text, "Flags:")
				if evidence < 0 || flags < evidence {
					t.Errorf("description does not precede flags: %s", text)
				}
				if tc.name == "required-set" && strings.Contains(text, "Legion verification") {
					t.Errorf("%s still advertises Legion verification: %s", helpFlag, text)
				}
				for _, want := range append(tc.facts, "0 PASS", "1 FAIL", "3 UNKNOWN", "from-file", "record") {
					if !strings.Contains(text, want) {
						t.Errorf("%s omits %q: %s", helpFlag, want, text)
					}
				}
			}
		})
	}
}

func TestUnknownSubcommandRemainsAUsageError(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	code := run(t.Context(), []string{"not-a-command"}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "unknown subcommand") {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, &stdout, &stderr)
	}
}
