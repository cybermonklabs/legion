package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStateContractCommandWritesAndChecksThreeArtifacts(t *testing.T) {
	out := filepath.Join(t.TempDir(), "schemas")
	var stderr bytes.Buffer
	if err := run([]string{"--out", out}, &stderr); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	before := map[string][]byte{}
	for _, entry := range entries {
		names = append(names, entry.Name())
		before[entry.Name()], err = os.ReadFile(filepath.Join(out, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"observed-state.schema.json", "state-message.schema.json", "state.schema.json"}
	if !slices.Equal(names, want) {
		t.Fatalf("exported artifacts = %v, want %v", names, want)
	}
	if err := run([]string{"--out", out, "--check"}, &stderr); err != nil {
		t.Fatalf("check freshly exported artifacts: %v", err)
	}
	if err := run([]string{"--out", out}, &stderr); err != nil {
		t.Fatal(err)
	}
	for _, name := range want {
		after, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before[name], after) {
			t.Errorf("%s differs between two exports", name)
		}
	}
	path := filepath.Join(out, "state.schema.json")
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--out", out, "--check"}, &stderr); err == nil || !strings.Contains(err.Error(), "state.schema.json") {
		t.Fatalf("check changed schema = %v, want the changed artifact's path", err)
	}
	unchanged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(unchanged) != "{}\n" {
		t.Fatalf("--check rewrote the changed artifact: %s", unchanged)
	}
}

func TestStateContractCommandRefusesMissingOutputAndUnknownArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"--check"}, {"--out", t.TempDir(), "extra"}, {"--unknown"}} {
		var stderr bytes.Buffer
		if err := run(args, &stderr); err == nil {
			t.Errorf("arguments %q succeeded, want refusal", args)
		}
	}
}
