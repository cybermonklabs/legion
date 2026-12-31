package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
)

// Ruling 145: main prints a failed command's error to the pod's stderr. When the engine failed,
// that line names the size and SHA-256 of the engine's stderr and holds none of its text.
func TestFailureReportWithholdsEngineStderr(t *testing.T) {
	t.Parallel()
	planted := []byte("planted-private-path/src/secret-file.ts: unexpected token\n")
	failure := &builder.EngineFailure{Verb: "update", Err: errors.New("exit status 1"), Diagnostic: planted}
	err := errors.Join(fmt.Errorf("update phase: %w", failure), errors.New("save run result: fixture refusal"))
	var stderr bytes.Buffer
	if code := reportFailure(err, &stderr); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	printed := stderr.String()
	for _, private := range []string{"planted-private-path", "secret-file.ts", "unexpected token"} {
		if strings.Contains(printed, private) {
			t.Errorf("the pod's stderr holds the engine's stderr text %q:\n%s", private, printed)
		}
	}
	size := strconv.Itoa(len(planted)) + " bytes"
	digest := fmt.Sprintf("%x", sha256.Sum256(planted))
	for _, want := range []string{"codegraph base update: exit status 1", size, "sha256 " + digest, "save run result: fixture refusal"} {
		if !strings.Contains(printed, want) {
			t.Errorf("the pod's stderr lacks %q:\n%s", want, printed)
		}
	}
}

func TestFailureReportKeepsTheExitCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		code    int
		printed bool
	}{
		{"success", nil, 0, false},
		{"help", fmt.Errorf("parse: %w", flag.ErrHelp), 0, false},
		{"disk low", fmt.Errorf("disk: %w", codegraphbases.ErrDiskLow), 4, true},
		{"base missing", fmt.Errorf("fetch: %w", codegraphbases.ErrBaseMissing), 3, true},
		{"other", errors.New("fixture failure"), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			code := reportFailure(tc.err, &stderr)
			want := ""
			if tc.printed {
				want = tc.err.Error() + "\n"
			}
			if code != tc.code || stderr.String() != want {
				t.Fatalf("reportFailure(%v) = %d, printed %q; want %d, printed %q", tc.err, code, &stderr, tc.code, want)
			}
		})
	}
}
