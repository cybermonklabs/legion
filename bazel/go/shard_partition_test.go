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
	t.Setenv("SHARD_EXECUTED", filepath.Join(outputs, "ran"))
	check := filepath.Join(outputs, "check")
	if err := os.WriteFile(check, []byte(`#!/usr/bin/env bash
set -eu
cmp "$GO_TEST_SHARD_TESTS" "$TEST_TMPDIR/shard-tests.txt"
cmp "$GO_TEST_DECLARED_TESTS" "$TEST_TMPDIR/declared-tests.txt"
[[ $# = 2 && $2 = -test.v ]]
`), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("./wrapper.sh", "--shard", "1", "3", "--check", check, binary, "-test.v")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run shard: %v\n%s", err, out)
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

	nonlister := filepath.Join(outputs, "no-list")
	if err := os.WriteFile(nonlister, []byte(`#!/usr/bin/env bash
[ "$1" != -test.list ] || exit 7
touch "$SHARD_EXECUTED"
`), 0700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, index, count, bazelShards, binary string
		wantExit                                int
	}{
		{name: "index out of range", index: "2", count: "2", bazelShards: "0", binary: binary, wantExit: 2},
		{name: "one shard", index: "0", count: "1", bazelShards: "0", binary: binary, wantExit: 2},
		{name: "already sharded", index: "1", count: "3", bazelShards: "2", binary: binary, wantExit: 2},
		{name: "listing fails", index: "1", count: "3", bazelShards: "0", binary: nonlister, wantExit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ran")
			t.Setenv("SHARD_EXECUTED", path)
			t.Setenv("TEST_TOTAL_SHARDS", tc.bazelShards)
			cmd := exec.Command("./wrapper.sh", "--shard", tc.index, tc.count, tc.binary)
			out, err := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != tc.wantExit {
				t.Errorf("invalid shard exit = %d, want %d: %v\n%s", got, tc.wantExit, err, out)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("invalid shard ran the test: stat %s: %v", path, err)
			}
		})
	}
}
