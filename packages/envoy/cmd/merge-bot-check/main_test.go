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
	text := stdout.String() + stderr.String()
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
	for _, sub := range []string{"staging", "github-groups", "required-set", "writer", "goal"} {
		t.Run(sub, func(t *testing.T) {
			names := map[string]string{"staging": "synthetic-pass", "github-groups": "pass", "required-set": "cutover", "writer": "day-pass", "goal": "week"}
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
			for _, want := range []string{"usage:", "staging", "github-groups", "handover", "required-set", "writer", "goal", "success-window"} {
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
		{"staging", []string{"staging", "SHA", "jobs", "cache", "native", "invocation"}},
		{"github-groups", []string{"staging ref", "ci-ok", "scratch", "reads main", "squash", "App 5341240", "one parent", "staging tree", "no merge group", "5 minutes", "staging run's pass", "workflow-run list", "UNKNOWN", "other-app-success", "untested-order", "a merge of the planted head reads UNKNOWN", "current_user_can_bypass", "the rules GitHub applies to main"}},
		{"handover", []string{"cutover", "rollback", "one ruleset write", "merge_queue", "merge-bot from App 5341240", "ci-ok and pr-title", "merge-async", "standing", "captured", "no workflow file changes", "recording client", "workflow-run listing is UNKNOWN", "scratch", "GH_RULESET_TOKEN", "GH_AGENT_TOKEN", "entry-left", "early-merge", "keep-success", "no-queue-return", "wrong-parameters", "early-revoke", "role-in-flight"}},
		{"required-set", []string{"ruleset", "pr-title", "merge-bot", "Legion verification", "App", "ci-ok", "ci.yaml", "merge_group", "bypass", "RepositoryRole 5", "pull_request", "merge_queue", "workflows", "classic branch protection", "git blob"}},
		{"writer", []string{"queue", "journal", "bypass", "RepositoryRole 5", "timelines"}},
		{"goal", []string{"top-ranked 10%", "2 hours", "4 hours", "merges a day", "cancelled", "failed test", "cutover", "RFC 3339", "main record", "job-minutes"}},
		{"success-window", []string{"agent's token", "GH_TOKEN", "GH_AGENT_TOKEN", "App 5341240", "checks write", "known limit", "found done", "merge-async", "new head", "time from each post to each merge", "scratch", "UNKNOWN", "--keep-success", "--old-head", "current_user_can_bypass", "the rules GitHub applies to main"}},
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
