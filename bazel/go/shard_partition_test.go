package shardpartition

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func shardTestBinary(t *testing.T) string {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GO_TEST_WRAP", "0")
	t.Setenv("TEST_TOTAL_SHARDS", "0")
	t.Setenv("TEST_SHARD_INDEX", "0")
	t.Setenv("TEST_SHARD_STATUS_FILE", filepath.Join(t.TempDir(), "status"))
	return binary
}

func TestShardPartition(t *testing.T) {
	if os.Getenv("SHARD_EXECUTED") != "" {
		t.Fatal("the selected shard ran the wrong test")
	}
	binary := shardTestBinary(t)
	t.Setenv("SHARD_BINARY", binary)
	for _, tc := range []struct {
		name, override string
		wantExit       int
	}{
		{name: "complete"},
		{name: "drops one shard", override: `if [[ ${TEST_SHARD_INDEX:-} = 1 ]]; then set -- -test.list '^$'; fi`, wantExit: 1},
		{name: "lists one shard twice", override: `if [[ ${TEST_SHARD_INDEX:-} = 1 ]]; then export TEST_SHARD_INDEX=0; fi`, wantExit: 1},
		{name: "ignores sharding", override: `unset TEST_TOTAL_SHARDS TEST_SHARD_INDEX`, wantExit: 1},
		{name: "lists no tests", override: `set -- -test.list '^$'`, wantExit: 1},
		{name: "listing fails", override: `if [[ ${TEST_SHARD_INDEX:-} = 1 ]]; then exit 7; fi`, wantExit: 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := binary
			if tc.override != "" {
				input = filepath.Join(t.TempDir(), "fault")
				if err := os.WriteFile(input, []byte("#!/usr/bin/env bash\n"+tc.override+"\nexec \"$SHARD_BINARY\" \"$@\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command("./shard-partition-check.sh", input, "2")
			out, err := cmd.CombinedOutput()
			if got := cmd.ProcessState.ExitCode(); got != tc.wantExit {
				t.Fatalf("partition check exit = %d, want %d: %v\n%s", got, tc.wantExit, err, out)
			}
		})
	}
}

func TestWrapperShard(t *testing.T) {
	if path := os.Getenv("SHARD_EXECUTED"); path != "" {
		if err := os.WriteFile(path, []byte(os.Getenv("TEST_SHARD_INDEX")), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	binary := shardTestBinary(t)
	outputs := t.TempDir()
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
	cmd := exec.Command("./wrapper.sh", "--shard", "1", "2", "--check", check, binary, "-test.v")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run shard: %v\n%s", err, out)
	}
	for name, want := range map[string][]string{
		"declared-tests.txt": {"TestShardPartition", "TestWrapperShard"},
		"shard-tests.txt":    {"TestWrapperShard"},
		"ran":                {"1"},
	} {
		data, err := os.ReadFile(filepath.Join(outputs, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Fields(string(data)); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	for _, tc := range []struct {
		name, index, count, bazelShards string
	}{
		{name: "index out of range", index: "2", count: "2", bazelShards: "0"},
		{name: "one shard", index: "0", count: "1", bazelShards: "0"},
		{name: "already sharded", index: "0", count: "2", bazelShards: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "ran")
			t.Setenv("SHARD_EXECUTED", path)
			t.Setenv("TEST_TOTAL_SHARDS", tc.bazelShards)
			cmd := exec.Command("./wrapper.sh", "--shard", tc.index, tc.count, binary)
			out, err := cmd.CombinedOutput()
			if cmd.ProcessState.ExitCode() != 2 {
				t.Errorf("invalid shard was not refused with exit 2: %v\n%s", err, out)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("invalid shard ran the test: stat %s: %v", path, err)
			}
		})
	}
}
