package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"slices"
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
	if code := reportFailure(err, &stderr); slices.Contains(jobFailureExemptExitCodes(t), code) {
		t.Errorf("exit code %d, which the rendered Job's pod failure policy does not count as a failure", code)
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

// The rendered builder Job's pod failure policy is the reader of main's exit code, and main's stderr
// is the pod's. A failed command must fail the Job and print its error; success and help do neither.
// No caller reads any other property of the code, so the test checks no code value.
func TestFailureReportFailsTheJobOnlyOnFailure(t *testing.T) {
	t.Parallel()
	exempt := jobFailureExemptExitCodes(t)
	for _, tc := range []struct {
		name   string
		err    error
		failed bool
	}{
		{"success", nil, false},
		{"help", fmt.Errorf("parse: %w", flag.ErrHelp), false},
		{"disk low", fmt.Errorf("disk: %w", codegraphbases.ErrDiskLow), true},
		{"base missing", fmt.Errorf("fetch: %w", codegraphbases.ErrBaseMissing), true},
		{"other", errors.New("fixture failure"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stderr bytes.Buffer
			code := reportFailure(tc.err, &stderr)
			want := ""
			if tc.failed {
				want = tc.err.Error() + "\n"
			}
			if slices.Contains(exempt, code) == tc.failed || stderr.String() != want {
				t.Fatalf("reportFailure(%v) = %d, printed %q, with the Job's exempt exit codes %v; want failed %t, printed %q",
					tc.err, code, &stderr, exempt, tc.failed, want)
			}
		})
	}
}

// jobFailureExemptExitCodes renders a builder Job and returns the exit codes of its FailJob rule's
// NotIn list: every other exit code of the builder fails the Job.
func jobFailureExemptExitCodes(t *testing.T) []int {
	t.Helper()
	request := `{"repo":"github.com/example/input","repositoryId":1234,"attempt":1,"test":true,` +
		`"engine":{"hash":"` + strings.Repeat("1", 64) + `","release":"v1.6.7","settings":{}},` +
		`"sources":{"revision":1,"sources":[{"repo":"github.com/example/input","repositoryId":1234,"defaultBranch":"main"}]},` +
		`"buckets":{"west":"west-test","central":"central-test"},` +
		`"testBuckets":{"west":"west-test","central":"central-test"},` +
		`"productionBuckets":{"west":"west-prod","central":"central-prod"}}`
	var manifest, stderr bytes.Buffer
	err := run(t.Context(), []string{
		"build", "render", "--kind", "bucket-gc", "--request", request, "--job-name", "example-exit-codes",
		"--namespace", "builds", "--image", "example.test/builder@sha256:" + strings.Repeat("0", 64),
		"--disk-profile", writeDiskProfile(t, "bucket-gc", "fixture-class"),
		"--service-account", "example-builder", "--chain", "fixture",
		"--spot-class", "fixture-class", "--on-demand-class", "fixture-class",
	}, &manifest, &stderr)
	if err != nil {
		t.Fatalf("render a builder Job: %v (%s)", err, &stderr)
	}
	var job struct {
		Spec struct {
			PodFailurePolicy struct {
				Rules []struct {
					Action      string
					OnExitCodes *struct {
						Operator string
						Values   []int
					}
				}
			}
		}
	}
	if err := json.Unmarshal(manifest.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	for _, rule := range job.Spec.PodFailurePolicy.Rules {
		if rule.Action == "FailJob" && rule.OnExitCodes != nil && rule.OnExitCodes.Operator == "NotIn" {
			return rule.OnExitCodes.Values
		}
	}
	t.Fatalf("the rendered Job has no FailJob rule on exit codes outside a list: %s", &manifest)
	return nil
}
