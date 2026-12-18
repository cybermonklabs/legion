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

// commits names the commits of the merge lister's family (Listing) beside the entry-base family's,
// each once: a base and a head only the listing names, and a commit both families name.
func TestCommitsNamesBothFamilies(t *testing.T) {
	t.Parallel()

	shaBase := strings.Repeat("b", 40)
	shaHead := strings.Repeat("2", 40)
	shaProt := strings.Repeat("3", 40)
	shaParent := strings.Repeat("4", 40)
	shaSquash := strings.Repeat("5", 40)
	shaListed := strings.Repeat("6", 40)
	listed := conflicts.Question{Head: shaListed, Protected: shaListed}
	questionsPath := writeQuestionsPlain(t, neededSet{
		Repo:  "o/r",
		Bases: []neededBase{{Base: shaBase, Questions: []conflicts.Question{{Head: shaHead, Protected: shaProt}}}},
		Listing: []neededBase{
			{Base: shaParent, Questions: []conflicts.Question{listed, {Head: shaHead, Protected: shaHead}}},
			{Base: shaSquash, Questions: []conflicts.Question{listed}},
		},
	})
	outPath := filepath.Join(t.TempDir(), "mwr-commits")

	var stdout, stderr bytes.Buffer
	log := slog.New(logging.NewCloudHandler(&stderr))
	if err := run(t.Context(), []string{"commits", "--questions", questionsPath, "--out", outPath}, log, &stdout); err != nil {
		t.Fatalf("commits with a listing failed: %v", err)
	}
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read commits output: %v", err)
	}
	want := strings.Join([]string{shaHead, shaProt, shaParent, shaSquash, shaListed, shaBase}, "\n") + "\n"
	if string(gotBytes) != want {
		t.Fatalf("commits output = %q, want %q", string(gotBytes), want)
	}
	var logEntry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(stderr.Bytes()), &logEntry); err != nil {
		t.Fatalf("unmarshal commits log entry %q: %v", stderr.String(), err)
	}
	for key, want := range map[string]float64{"questions": 1, "listing_bases": 2, "listing_questions": 3, "commits": 6} {
		if got := logEntry[key]; got != want {
			t.Errorf("log %s = %v, want %v", key, got, want)
		}
	}
	assertNoSensitiveLeaks(t, "commits stderr", stderr.String())

	badPath := writeQuestionsPlain(t, neededSet{
		Repo:    "o/r",
		Bases:   []neededBase{{Base: shaBase, Questions: []conflicts.Question{{Head: shaHead, Protected: shaProt}}}},
		Listing: []neededBase{{Base: "abc", Questions: []conflicts.Question{listed}}},
	})
	err = run(t.Context(), []string{"commits", "--questions", badPath, "--out", filepath.Join(t.TempDir(), "out")}, log, &stdout)
	if err == nil || !strings.Contains(err.Error(), "listing[0].base is not a 40-char lowercase hex commit SHA") {
		t.Fatalf("a listing with a short base was not refused: %v", err)
	}
}

// A questions file that holds only the merge lister's family (Listing) is one commits takes, and
// one sample and bound, which read the last of its Bases, refuse before they open any clone. A file
// of neither family is refused by all three.
func TestAListingOnlyFileIsTakenByCommitsAndRefusedBySampleAndBound(t *testing.T) {
	t.Parallel()

	shaParent, shaSquash, shaHead := strings.Repeat("4", 40), strings.Repeat("5", 40), strings.Repeat("6", 40)
	listed := conflicts.Question{Head: shaHead, Protected: shaHead}
	listingOnly := writeQuestionsPlain(t, neededSet{
		Repo:    "o/r",
		Listing: []neededBase{{Base: shaParent, Questions: []conflicts.Question{listed}}, {Base: shaSquash, Questions: []conflicts.Question{listed}}},
	})
	outPath := filepath.Join(t.TempDir(), "mwr-commits")
	var stdout, stderr bytes.Buffer
	log := slog.New(logging.NewCloudHandler(&stderr))
	if err := run(t.Context(), []string{"commits", "--questions", listingOnly, "--out", outPath}, log, &stdout); err != nil {
		t.Fatalf("commits refused a file that holds only listing questions: %v", err)
	}
	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read commits output: %v", err)
	}
	if want := shaParent + "\n" + shaSquash + "\n" + shaHead + "\n"; string(gotBytes) != want {
		t.Fatalf("commits output = %q, want %q", string(gotBytes), want)
	}

	empty := writeQuestionsPlain(t, neededSet{Repo: "o/r"})
	dir := t.TempDir()
	for _, row := range []struct {
		questions, says string
	}{
		{listingOnly, "holds no Bases"},
		{empty, "contains no bases"},
	} {
		for _, mode := range []string{"sample", "bound"} {
			args := []string{mode, "--git", dir, "--questions", row.questions, "--out", filepath.Join(dir, mode+".json")}
			if err := run(t.Context(), args, log, &stdout); err == nil || !strings.Contains(err.Error(), row.says) {
				t.Errorf("%s over %s: %v; want a refusal saying %q", mode, row.questions, err, row.says)
			}
		}
	}
	err = run(t.Context(), []string{"commits", "--questions", empty, "--out", filepath.Join(dir, "commits")}, log, &stdout)
	if err == nil || !strings.Contains(err.Error(), "contains no bases") {
		t.Errorf("commits over a file of no question: %v; want a refusal", err)
	}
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
