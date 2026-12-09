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
	if strings.HasPrefix(tc.name, "control-") {
		args = append(args, "--last-group-differs")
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
			names := map[string]string{"staging": "drill-pass", "github-groups": "all-merge", "required-set": "cutover", "writer": "day-pass", "goal": "week-pass"}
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
