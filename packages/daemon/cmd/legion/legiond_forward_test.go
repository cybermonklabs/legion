package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

func legionForForwardTest(t *testing.T) string {
	t.Helper()
	binary := buildLegion(t)
	dir := t.TempDir()
	copy := filepath.Join(dir, "legion")
	if err := os.Link(binary, copy); err != nil {
		data, err := os.ReadFile(binary)
		if err != nil {
			t.Fatal(err)
		}
		if err := execfile.Write(copy, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return copy
}

func TestEachForwardedCommandExecsLegiondWithItsOwnArguments(t *testing.T) {
	t.Parallel()
	binary := legionForForwardTest(t)
	dir := filepath.Dir(binary)
	argsFile := filepath.Join(dir, "args")
	daemon := filepath.Join(dir, "legiond")
	if err := execfile.Write(daemon, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$FORWARD_ARGS\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"start", "--config", "/a path/legion.yaml"},
		{"config", "check", "--config", "/another path/legion.yaml"},
	} {
		cmd := exec.Command(binary, args...)
		cmd.Env = append(os.Environ(), "FORWARD_ARGS="+argsFile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("legion %v: %v\n%s", args, err, out)
		}
		data, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatalf("legion %v did not execute legiond: %v", args, err)
		}
		got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
		if !slices.Equal(got, args) {
			t.Fatalf("legiond argv = %q, want %q", got, args)
		}
	}
}

func TestLegionStartWithoutLegiondNamesWhereItLooked(t *testing.T) {
	t.Parallel()
	binary := legionForForwardTest(t)
	cmd := exec.Command(binary, "start", "--config", filepath.Join(t.TempDir(), "missing.yaml"))
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(binary))
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("start without legiond succeeded: %s", out)
	}
	if !strings.Contains(string(out), filepath.Join(filepath.Dir(binary), "legiond")) || !strings.Contains(string(out), "PATH") {
		t.Fatalf("refusal does not name the sibling and PATH: %s", out)
	}
	control := exec.Command(binary, "version")
	control.Env = cmd.Env
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("legion version without legiond: %v\n%s", err, out)
	}
}

func TestForwardedCommandsKeepLegionUsageErrors(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	for _, args := range [][]string{{"start", "broken.yaml"}, {"config", "check", "broken.yaml"}} {
		cmd := exec.Command(binary, args...)
		out, err := cmd.CombinedOutput()
		exit, ok := err.(*exec.ExitError)
		want := "legion " + strings.Join(args[:len(args)-1], " ") + `: unexpected argument "broken.yaml"; name the configuration with --config <file>`
		if !ok || exit.ExitCode() != 2 || !strings.Contains(string(out), want) {
			t.Fatalf("legion %q: %v, %q; want exit 2 and %q", args, err, out, want)
		}
	}
}
