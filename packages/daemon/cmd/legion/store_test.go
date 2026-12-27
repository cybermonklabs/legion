package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestStorePrecheckRefusesMalformedArgumentsWithoutRepeatingThem(t *testing.T) {
	t.Parallel()
	const value = "postgres://fixture-login:fixture%40password@fixture-host.example/fixture-db"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"positional", []string{"--project", "PROOF", "--postgres-dsn-file", "unused", value}},
		{"unknown flag", []string{"--project", "PROOF", "--secret=" + value}},
		{"invalid bool", []string{"--project", "PROOF", "--through-local-proxy=" + value}},
		{"invalid project", []string{"--project", value, "--postgres-dsn-file", "unused"}},
		{"missing flag", []string{"--project", "PROOF"}},
		{"bad input with help", []string{value, "--help"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			args := append([]string{"legion", "store", "precheck"}, tc.args...)
			if code := run(context.Background(), args, &out, &stderr); code != 1 || out.Len() != 0 {
				t.Fatalf("invocation returned %d with %d stdout bytes; want exit 1 and empty stdout", code, out.Len())
			}
			for _, part := range []string{value, "fixture-login", "fixture@password", "fixture%40password", "fixture-host"} {
				if strings.Contains(stderr.String(), part) {
					t.Fatal("usage echoed part of the connection string")
				}
			}
			if !strings.Contains(stderr.String(), "legion store precheck") {
				t.Fatal("usage did not name the command")
			}
		})
	}
}

func TestStorePrecheckMissingFileReportsAJSONFailure(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	args := []string{"legion", "store", "precheck", "--postgres-dsn-file", filepath.Join(t.TempDir(), "missing"), "--project", "PROOF"}
	if code := run(context.Background(), args, &out, &stderr); code != 3 || stderr.Len() != 0 {
		t.Fatalf("missing file returned %d with %d stderr bytes; want exit 3 and empty stderr", code, stderr.Len())
	}
	var result struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatalf("stdout is not one JSON object: %v", err)
	}
	if result.Status != "unknown" || result.Error != "dsn_file" || bytes.Count(out.Bytes(), []byte{'\n'}) != 1 || !strings.HasSuffix(out.String(), "\n") {
		t.Fatalf("missing file status=%q error=%q; want unknown with dsn_file and one final LF", result.Status, result.Error)
	}
}

func TestStorePrecheckHelpNeedsNoConfiguration(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	if code := run(context.Background(), []string{"legion", "store", "precheck", "--help"}, &out, &stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("help returned %d with %d stderr bytes; want exit 0 and empty stderr", code, stderr.Len())
	}
	for _, flag := range []string{"--postgres-dsn-file", "--through-local-proxy", "--project"} {
		if !strings.Contains(out.String(), flag) {
			t.Errorf("help did not describe %s", flag)
		}
	}
}
