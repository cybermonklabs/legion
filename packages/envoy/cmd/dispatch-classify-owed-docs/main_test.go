package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifierCLIWithholdsSecretsAndArbitraryErrors(t *testing.T) {
	secretToken := strings.Join([]string{"SYNTH", "DSN", "PASS", "XYZ987"}, "_")
	fakeDSN := "postgres://admin:" + secretToken + "@127.0.0.1:1/nonexistent?sslmode=disable"
	remoteDSN := "postgres://admin:" + secretToken + "@10.0.0.5:5432/dispatch?sslmode=disable"

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"--unknown-flag=" + secretToken}, "", &stdout, &stderr)
	if code == 0 || stdout.Len() != 0 {
		t.Fatalf("bad flag: want nonzero and empty stdout, got code=%d stdout=%q", code, stdout.String())
	}
	if strings.Contains(stderr.String(), secretToken) {
		t.Fatalf("secret leaked in bad-flag stderr")
	}
	var frame fixedErrorFrame
	if err := json.Unmarshal(stderr.Bytes(), &frame); err != nil || frame.Status != "invalid_arguments" || frame.StderrDetail != "withheld-by-policy" {
		t.Fatalf("unexpected bad-flag stderr frame: %q", stderr.String())
	}

	// Non-loopback host must be refused before any network connection attempt.
	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), nil, remoteDSN, &stdout, &stderr)
	if code == 0 || stdout.Len() != 0 {
		t.Fatalf("remote host must fail: code=%d", code)
	}
	if strings.Contains(stderr.String(), secretToken) || strings.Contains(stderr.String(), "10.0.0.5") {
		t.Fatalf("remote host or secret leaked in stderr")
	}
	if err := json.Unmarshal(stderr.Bytes(), &frame); err != nil || frame.Status != "disallowed_database_host" || frame.StderrDetail != "withheld-by-policy" {
		t.Fatalf("unexpected remote-host stderr frame: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	code = run(context.Background(), nil, fakeDSN, &stdout, &stderr)
	if code == 0 || stdout.Len() != 0 {
		t.Fatalf("unreachable dsn: want nonzero and empty stdout, got code=%d", code)
	}
	if strings.Contains(stderr.String(), secretToken) || strings.Contains(stderr.String(), "127.0.0.1") {
		t.Fatalf("DSN or secret leaked in connect-error stderr")
	}
	if err := json.Unmarshal(stderr.Bytes(), &frame); err != nil || frame.Status != "db_connect_failed" || frame.StderrDetail != "withheld-by-policy" {
		t.Fatalf("unexpected connect-error stderr frame: %q", stderr.String())
	}

	// Exercise the external jq allowlist filter over mixed valid/unexpected/secret lines.
	filterPath := filepath.Join("..", "..", "loadtest", "jobs", "classify-output-allowlist.jq")
	mixedInput := strings.Join([]string{
		strings.TrimSpace(stderr.String()),
		"arbitrary unexpected log line with " + secretToken,
		`{"record":"owed-document-classifier-error","status":"unexpected_raw_error: ` + secretToken + `","stderr_detail":"withheld-by-policy"}`,
	}, "\n") + "\n"

	cmd := exec.Command("jq", "-Rc", "-f", filterPath)
	cmd.Stdin = strings.NewReader(mixedInput)
	filtered, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("jq allowlist filter failed: %v (%s)", err, string(filtered))
	}
	if strings.Contains(string(filtered), secretToken) {
		t.Fatalf("secret escaped jq allowlist filter")
	}
	lines := strings.Split(strings.TrimSpace(string(filtered)), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 output lines, got %d", len(lines))
	}
	var r0, r1, r2 map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &r0)
	_ = json.Unmarshal([]byte(lines[1]), &r1)
	_ = json.Unmarshal([]byte(lines[2]), &r2)
	if r0["record_withheld"] != false {
		t.Fatalf("expected valid error frame kept, got %v", r0)
	}
	if r1["record_withheld"] != true || r1["reason"] != "unexpected-output-withheld" {
		t.Fatalf("expected unstructured line withheld, got %v", r1)
	}
	if r2["record_withheld"] != true || r2["reason"] != "unexpected-output-withheld" {
		t.Fatalf("expected invalid enum frame withheld, got %v", r2)
	}
}
