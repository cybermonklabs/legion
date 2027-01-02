package shardpartition

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWrapperShard(t *testing.T) {
	binary := filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("SHARD_FIXTURE"))
	outputs := t.TempDir()
	t.Setenv("GO_TEST_WRAP", "0")
	t.Setenv("TEST_TOTAL_SHARDS", "0")
	t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
	t.Setenv("TEST_TMPDIR", outputs)
	t.Setenv("LEGION_CASE_CAPS", "default")
	t.Setenv("LEGION_CASE_CAP_TARGET", "//bazel/go:shard_fixture_test")
	t.Setenv("LEGION_CASE_CAP_CHECK", os.Getenv("SHARD_CASE_CHECKER"))
	t.Setenv("LEGION_GO_TESTSELECT", os.Getenv("SHARD_SELECTOR"))
	t.Setenv("LEGION_GO_TARGET_ARG_COUNT", "0")
	t.Setenv("XML_OUTPUT_FILE", filepath.Join(outputs, "inner.xml"))
	t.Setenv("SHARD_EXECUTED", filepath.Join(outputs, "ran"))
	const raceOptions = "halt_on_error=1 atexit_sleep_ms=40"
	t.Setenv("GORACE", raceOptions)
	t.Setenv("SHARD_BINARY", binary)
	t.Setenv("SHARD_RACE_LOG", filepath.Join(outputs, "race"))
	traced := filepath.Join(outputs, "traced")
	if err := os.WriteFile(traced, []byte(`#!/usr/bin/env bash
set -eu
printf '%s\n' "$GORACE" >> "$SHARD_RACE_LOG"
exec "$SHARD_BINARY" "$@"
`), 0700); err != nil {
		t.Fatal(err)
	}
	check := filepath.Join(outputs, "check")
	if err := os.WriteFile(check, []byte(`#!/usr/bin/env bash
set -eu
cmp "$GO_TEST_SHARD_TESTS" "$TEST_TMPDIR/shard-tests.txt"
cmp "$GO_TEST_DECLARED_TESTS" "$TEST_TMPDIR/declared-tests.txt"
[[ $# = 2 && $2 = -test.v ]]
`), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./wrapper.sh", "--shard", "1", "3", "--check", check, traced, "-test.v")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run shard: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(outputs, "wrapper-shard-status")); err != nil {
		t.Fatalf("the real Go binary did not write its shard status: %v", err)
	}
	for name, want := range map[string][]string{
		"declared-tests.txt": {"TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG"},
		"shard-tests.txt":    {"TestB", "TestE"},
		"ran":                {"TestB", "TestE"},
	} {
		data, err := os.ReadFile(filepath.Join(outputs, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Fields(string(data)); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	options, err := os.ReadFile(filepath.Join(outputs, "race"))
	if err != nil {
		t.Fatal(err)
	}
	if want := raceOptions + " atexit_sleep_ms=0\n" + raceOptions + "\n"; string(options) != want {
		t.Errorf("race options by invocation = %q, want one inventory probe and one execution: %q", options, want)
	}

	failedProbe := filepath.Join(outputs, "failed-probe")
	if err := os.WriteFile(failedProbe, []byte(`#!/usr/bin/env bash
[[ -z ${LEGION_GO_TEST_INVENTORY:-} ]] || exit 7
touch "$SHARD_EXECUTED"
`), 0700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, index, count, bazelShards, binary string
		args                                    []string
		wantExit                                int
	}{
		{name: "index out of range", index: "2", count: "2", bazelShards: "0", binary: binary, wantExit: 2},
		{name: "one shard", index: "0", count: "1", bazelShards: "0", binary: binary, wantExit: 2},
		{name: "already sharded", index: "1", count: "3", bazelShards: "2", binary: binary, wantExit: 2},
		{name: "inventory probe fails", index: "1", count: "3", bazelShards: "0", binary: failedProbe, args: []string{"-test.run", "^TestB$"}, wantExit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outputs := t.TempDir()
			path := filepath.Join(outputs, "ran")
			t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
			t.Setenv("TEST_TMPDIR", outputs)
			t.Setenv("XML_OUTPUT_FILE", filepath.Join(outputs, "inner.xml"))
			t.Setenv("SHARD_EXECUTED", path)
			t.Setenv("TEST_TOTAL_SHARDS", tc.bazelShards)
			args := append([]string{"--shard", tc.index, tc.count, tc.binary}, tc.args...)
			cmd := exec.Command("./wrapper.sh", args...)
			out, err := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != tc.wantExit {
				t.Errorf("invalid shard exit = %d, want %d: %v\n%s", got, tc.wantExit, err, out)
			}
			if len(tc.args) != 0 && !strings.Contains(string(out), "test inventory probe failed") {
				t.Errorf("failed inventory probe did not reach discovery:\n%s", out)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("invalid shard ran the test: stat %s: %v", path, err)
			}
		})
	}
}
