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
	if sub == "staging" {
		args = append(args, "--actions-config", "testdata/staging/actions.json", "--forbid-job", "pr-title")
	}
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

// An explicit --repo= is a reader naming a repository, badly, not a reader who named none. A
// replay that reads it as an omission judges one repository's evidence while the reader believes
// another was checked, so the flag must be valid wherever it is supplied.
func TestExplicitlyEmptyRepoIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sub, fixture string
		extra        []string
	}{
		{sub: "writer", fixture: "day-pass"},
		{sub: "build-run", fixture: "pass"},
		{sub: "staging", fixture: "synthetic-pass", extra: []string{"--actions-config", "testdata/staging/actions.json", "--forbid-job", "pr-title"}},
	} {
		t.Run(tc.sub, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join("testdata", tc.sub, tc.fixture+".json")
			if _, err := os.Stat(file); err != nil {
				t.Fatalf("UNKNOWN: this control read no fixture: %v", err)
			}
			args := append([]string{tc.sub, "--from-file", file}, tc.extra...)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), args, &stdout, &stderr)
			if code != 0 {
				t.Fatalf("UNKNOWN: the fixture does not pass without the flag: exit %d %s%s", code, &stdout, &stderr)
			}
			stdout.Reset()
			stderr.Reset()
			code = run(t.Context(), append(args, "--repo", ""), &stdout, &stderr)
			if code != 2 || !strings.Contains(stderr.String(), "--repo must name owner/repository") {
				t.Fatalf("--repo= exit %d, want 2 naming the flag\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
			}
		})
	}
}

// A live-only flag supplied empty is still supplied. Reading it as an omission let a replay pass
// while its reader believed a live input had been given.
func TestExplicitlyEmptyLiveOnlyFlagIsRefused(t *testing.T) {
	t.Parallel()
	file := filepath.Join("testdata", "verdict-time", "pass.json")
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("UNKNOWN: this control read no fixture: %v", err)
	}
	var stdout, stderr bytes.Buffer
	plain := run(t.Context(), []string{"verdict-time", "--from-file", file}, &stdout, &stderr)
	if plain == 2 {
		t.Fatalf("UNKNOWN: this control cannot see the flag, because the record is refused without it: %s%s", &stdout, &stderr)
	}
	stdout.Reset()
	stderr.Reset()
	code := run(t.Context(), []string{"verdict-time", "--from-file", file, "--source-manifest="}, &stdout, &stderr)
	if code != 2 || !strings.Contains(stderr.String(), "--source-manifest applies to a live run") {
		t.Fatalf("--source-manifest= exit %d, want 2 naming the flag; without it the record exits %d\nstdout: %s\nstderr: %s", code, plain, &stdout, &stderr)
	}
}

func TestRecordedInputCanBeRecordedAgain(t *testing.T) {
	t.Parallel()
	for _, sub := range []string{"staging", "required-set", "writer", "goal"} {
		t.Run(sub, func(t *testing.T) {
			names := map[string]string{"staging": "synthetic-pass", "required-set": "cutover", "writer": "day-pass", "goal": "week"}
			path := filepath.Join(t.TempDir(), "record.json")
			var stdout, stderr bytes.Buffer
			args := []string{sub, "--from-file", filepath.Join("testdata", sub, names[sub]+".json"), "--record", path}
			if sub == "required-set" {
				args = append(args, legionRequiredSetFlags()...)
			}
			if sub == "staging" {
				args = append(args, "--actions-config", "testdata/staging/actions.json")
			}
			if sub == "goal" {
				args = append(args, "--actions-config", "testdata/staging/actions.json", "--main-record-workflow", ".github/workflows/ci-main-record.yaml")
			}
			// The goal week's one group GitHub tested, so outcome (a) fails: Dispatch records no run
			// of main for it. The record and its replay give that same FAIL.
			want, verdict := 0, "PASS: "+sub
			if sub == "goal" {
				want, verdict = 1, "FAIL: after staging 019b0234-1234-7000-8000-000000000001's last merge, commit landed-c, no full run tested the new main"
			}
			code := run(t.Context(), args, &stdout, &stderr)
			if code != want {
				t.Fatalf("exit=%d, want %d: %s", code, want, &stderr)
			}
			if data, err := os.ReadFile(path); err != nil || len(data) == 0 {
				t.Fatalf("no recording: %s %v", data, err)
			}
			if sub == "staging" || sub == "goal" {
				recordedOutput := stdout.String() + stderr.String()
				stdout.Reset()
				stderr.Reset()
				if code := run(t.Context(), []string{sub, "--from-file", path}, &stdout, &stderr); code != want || stdout.String()+stderr.String() != recordedOutput || !strings.Contains(recordedOutput, verdict) {
					t.Fatalf("new record: exit=%d %s%s; replay must give the same verdict as %q", code, &stdout, &stderr, recordedOutput)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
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
			for _, want := range []string{"usage:", "staging", "github-stack", "required-set", "writer", "goal", "verdict-time", "build-shadow"} {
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

func TestSubcommandHelpSucceeds(t *testing.T) {
	t.Parallel()
	for _, sub := range []string{"staging", "required-set", "writer", "goal", "github-stack", "verdict-time", "build-shadow"} {
		t.Run(sub, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), []string{sub, "--help"}, &stdout, &stderr); code != 0 {
				t.Fatalf("help exit = %d, want 0: %s%s", code, &stdout, &stderr)
			}
			if stdout.Len() == 0 && stderr.Len() == 0 {
				t.Fatal("help printed nothing")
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

func TestRunArgumentErrorOrder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "layers before recorded fault refusal",
			args: []string{"github-stack", "--layers", "1", "--from-file", "record.json", "--moved-layer"},
			want: "--layers must be from 2 through 30: a stack has two layers or more, and the merge window walks at most 30 (mergewindow.maxChain)\n",
		},
		{
			name: "cutover time before main ref",
			args: []string{"goal", "--repo", "acme/widgets", "--main-ref=-bad"},
			want: "--from must be the time the window starts, RFC 3339 (2026-01-02T15:04:05Z)\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), tt.args, &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || stderr.String() != tt.want {
				t.Fatalf("exit=%d stdout=%q stderr=%q, want exit=2 and stderr=%q", code, stdout.String(), stderr.String(), tt.want)
			}
		})
	}
}
