package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestCommitsModeGzipped(t *testing.T) {
	t.Parallel()

	shaShared := strings.Repeat("5", 40)
	shaBase2 := strings.Repeat("f", 40)
	shaHead1 := strings.Repeat("a", 40)
	shaHead2 := strings.Repeat("1", 40)
	shaProt := strings.Repeat("c", 40)
	shaBelow := strings.Repeat("0", 40)

	needed := neededSet{
		Repo: "o/r",
		Bases: []neededBase{
			{
				Base: shaShared,
				Questions: []conflicts.Question{
					{Below: "", Head: shaHead1, Protected: shaShared},
					{Below: shaBelow, Head: shaShared, Protected: shaProt},
				},
			},
			{
				Base: shaBase2,
				Questions: []conflicts.Question{
					{Below: shaShared, Head: shaHead2, Protected: shaProt},
					{Below: "", Head: shaHead1, Protected: shaBase2},
				},
			},
		},
	}

	questionsPath := writeQuestionsGzip(t, needed)
	outPath := filepath.Join(t.TempDir(), "nested", "mwr-commits")

	var stdout bytes.Buffer
	var stderr byteLog
	log := slog.New(logging.NewCloudHandler(&stderr))
	err := run(t.Context(), []string{
		"commits",
		"--questions", questionsPath,
		"--out", outPath,
	}, log, &stdout)
	if err != nil {
		t.Fatalf("commits failed: %v\nstderr=%s", err, stderr.String())
	}

	wantLines := []string{
		shaBelow,
		shaHead2,
		shaShared,
		shaHead1,
		shaProt,
		shaBase2,
	}
	wantContent := strings.Join(wantLines, "\n") + "\n"

	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read commits output: %v", err)
	}
	if string(gotBytes) != wantContent {
		t.Fatalf("commits output =\n%q\nwant:\n%q", string(gotBytes), wantContent)
	}

	if stdout.Len() != 0 {
		t.Fatalf("commits wrote unexpected bytes to stdout: %q", stdout.String())
	}

	assertNoSensitiveLeaks(t, "commits stderr", stderr.String())
	if strings.Contains(stderr.String(), questionsPath) {
		t.Errorf("commits stderr leaked questions path %q: %s", questionsPath, stderr.String())
	}

	var logEntry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(stderr.Bytes()), &logEntry); err != nil {
		t.Fatalf("unmarshal commits log entry %q: %v", stderr.String(), err)
	}
	if got := logEntry["bases"]; got != float64(2) {
		t.Errorf("log bases = %v, want 2", got)
	}
	if got := logEntry["questions"]; got != float64(4) {
		t.Errorf("log questions = %v, want 4", got)
	}
	if got := logEntry["commits"]; got != float64(len(wantLines)) {
		t.Errorf("log commits = %v, want %d", got, len(wantLines))
	}
}

func TestCommitsModePlain(t *testing.T) {
	t.Parallel()

	shaA := strings.Repeat("b", 40)
	shaB := strings.Repeat("2", 40)
	questionsPath := writeQuestionsPlain(t, neededSet{
		Repo: "o/r",
		Bases: []neededBase{{
			Base:      shaA,
			Questions: []conflicts.Question{{Below: "", Head: shaB, Protected: shaA}},
		}},
	})
	outPath := filepath.Join(t.TempDir(), "mwr-commits")

	var stdout bytes.Buffer
	var stderr logtest.Buffer
	log := slog.New(logging.NewCloudHandler(&stderr))
	if err := run(t.Context(), []string{
		"commits",
		"--questions", questionsPath,
		"--out", outPath,
	}, log, &stdout); err != nil {
		t.Fatalf("commits plain failed: %v", err)
	}

	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read commits output: %v", err)
	}
	want := shaB + "\n" + shaA + "\n"
	if string(gotBytes) != want {
		t.Fatalf("commits output = %q, want %q", string(gotBytes), want)
	}
	if stdout.Len() != 0 {
		t.Fatalf("commits wrote unexpected bytes to stdout: %q", stdout.String())
	}
	assertNoSensitiveLeaks(t, "commits stderr", stderr.String())
}

func TestCommitsHelp(t *testing.T) {
	t.Parallel()

	for _, flagArg := range []string{"-h", "--help"} {
		t.Run(flagArg, func(t *testing.T) {
			t.Parallel()
			var stdout bytes.Buffer
			var stderr logtest.Buffer
			log := slog.New(logging.NewCloudHandler(&stderr))
			if err := run(t.Context(), []string{"commits", flagArg}, log, &stdout); err != nil {
				t.Fatalf("commits %s returned error: %v", flagArg, err)
			}
			if !strings.Contains(stdout.String(), "usage:") {
				t.Errorf("commits %s stdout = %q, want usage text", flagArg, stdout.String())
			}
			if stderr.Len() != 0 {
				t.Errorf("commits %s wrote unexpected stderr: %q", flagArg, stderr.String())
			}
		})
	}
}

func TestCommitsErrors(t *testing.T) {
	t.Parallel()

	sha := strings.Repeat("a", 40)
	questionsPath := writeQuestionsGzip(t, neededSet{
		Repo: "o/r",
		Bases: []neededBase{{
			Base:      sha,
			Questions: []conflicts.Question{{Head: sha, Protected: sha}},
		}},
	})
	badSHAPath := writeQuestionsPlain(t, neededSet{
		Repo: "o/r",
		Bases: []neededBase{{
			Base:      "not-a-sha",
			Questions: []conflicts.Question{{Head: sha, Protected: sha}},
		}},
	})
	missingQuestionsPath := filepath.Join(t.TempDir(), "does-not-exist.json.gz")

	t.Run("missing out", func(t *testing.T) {
		t.Parallel()
		var stdout bytes.Buffer
		var stderr logtest.Buffer
		log := slog.New(logging.NewCloudHandler(&stderr))
		err := run(t.Context(), []string{"commits", "--questions", questionsPath}, log, &stdout)
		if err == nil {
			t.Fatal("expected error for missing --out, got nil")
		}
		if !strings.Contains(err.Error(), "--out is required") {
			t.Fatalf("error = %q, want substring %q", err.Error(), "--out is required")
		}
		if stdout.Len() != 0 {
			t.Errorf("unexpected stdout on error: %q", stdout.String())
		}
		assertNoSensitiveLeaks(t, "error message", err.Error())
	})

	cases := []struct {
		name    string
		args    func(outPath string) []string
		wantSub string
	}{
		{
			name: "missing questions",
			args: func(outPath string) []string {
				return []string{"commits", "--out", outPath}
			},
			wantSub: "--questions is required",
		},
		{
			name: "positional arg",
			args: func(outPath string) []string {
				return []string{"commits", "--questions", questionsPath, "--out", outPath, "extra"}
			},
			wantSub: "takes no positional arguments",
		},
		{
			name: "unknown flag",
			args: func(outPath string) []string {
				return []string{"commits", "--questions", questionsPath, "--out", outPath, "--repo", "o/r"}
			},
			wantSub: "parse commits flags",
		},
		{
			name: "unreadable questions file",
			args: func(outPath string) []string {
				return []string{"commits", "--questions", missingQuestionsPath, "--out", outPath}
			},
			wantSub: "open questions file",
		},
		{
			name: "bad sha in questions file",
			args: func(outPath string) []string {
				return []string{"commits", "--questions", badSHAPath, "--out", outPath}
			},
			wantSub: "not a 40-char lowercase hex commit SHA",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outPath := filepath.Join(t.TempDir(), "should-not-exist")
			var stdout bytes.Buffer
			var stderr logtest.Buffer
			log := slog.New(logging.NewCloudHandler(&stderr))
			err := run(t.Context(), tc.args(outPath), log, &stdout)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.wantSub)
			}
			if _, statErr := os.Stat(outPath); !os.IsNotExist(statErr) {
				t.Fatalf("expected no out file to be written, stat err = %v", statErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("unexpected stdout on error: %q", stdout.String())
			}
			assertNoSensitiveLeaks(t, "error message", err.Error())
		})
	}
}

// A replay's commits are whole commit ids of the repository's object format: 40 lowercase hex
// digits for SHA-1, 64 for SHA-256. Any other length, a capital or another character is not one.
func TestAFullSHAIsAWholeCommitIdOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	for _, sha := range []string{strings.Repeat("ab", 20), strings.Repeat("ab", 32)} {
		if !isFullSHA(sha) {
			t.Errorf("isFullSHA of %d digits = false, want a commit", len(sha))
		}
	}
	for _, sha := range []string{"", strings.Repeat("a", 39), strings.Repeat("a", 63), strings.Repeat("a", 65), strings.Repeat("A", 64), strings.Repeat("a", 63) + "g"} {
		if isFullSHA(sha) {
			t.Errorf("isFullSHA(%q) = true, want no commit", sha)
		}
	}
}
