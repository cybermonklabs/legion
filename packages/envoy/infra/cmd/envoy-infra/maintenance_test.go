package main

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"testing"
)

func TestMaintenanceSchemaCLIIsOfflineAndStrict(t *testing.T) {
	binary := buildCLI(t, "envoy-infra")
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(binary, "maintenance", "--list-report-keys")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("schema command: %v; stderr %s", err, stderr.String())
	}
	var keys []json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &keys); err != nil {
		t.Fatal(err)
	}
	if stderr.Len() != 0 {
		t.Fatal(stderr.String())
	}
	stdout.Reset()
	stderr.Reset()
	cmd = exec.Command(binary, "maintenance", "--list-report-keys", "--inputs", "/unread")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 2 || stdout.Len() != 0 {
		t.Fatal(err, stdout.String(), stderr.String())
	}
}
