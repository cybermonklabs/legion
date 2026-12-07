package main

import (
	"bytes"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/judge"
)

// TestPromptDigestPrintsTheJudgesPromptDigest: cipher-judge prompt-digest prints the digest serve
// holds an admitted key to (judge.PromptDigest), in the admitted-keys file's form, alone on one
// line, reads no setting and exits 0; the subcommand with an argument after it is a usage error.
func TestPromptDigestPrintsTheJudgesPromptDigest(t *testing.T) {
	read := false
	getenv := func(string) string { read = true; return "" }

	var stdout, stderr bytes.Buffer
	code := run([]string{"prompt-digest"}, getenv, &stdout, &stderr)
	if code != exitPassed || stdout.String() != judge.PromptDigest()+"\n" || stderr.Len() != 0 || read {
		t.Errorf("cipher-judge prompt-digest exited %d, printed %q and %q, read a setting: %v; want 0, %q alone, nothing on stderr and no setting read",
			code, stdout.String(), stderr.String(), read, judge.PromptDigest()+"\n")
	}
	if !regexp.MustCompile(`^sha256:[0-9a-f]{64}\n$`).MatchString(stdout.String()) {
		t.Errorf("cipher-judge prompt-digest printed %q; want sha256: and 64 lowercase hex digits", stdout.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"prompt-digest", "extra"}, getenv, &stdout, &stderr); code != exitUsage || stdout.Len() != 0 {
		t.Errorf("cipher-judge prompt-digest extra exited %d, printing %q; want %d and nothing on stdout", code, stdout.String(), exitUsage)
	}
}
