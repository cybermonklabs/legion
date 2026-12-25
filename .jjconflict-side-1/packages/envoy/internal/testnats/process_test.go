//go:build unix

package testnats

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const shardHelperEnv = "TESTNATS_SHARD_HELPER"

var shardVariables = []string{"TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "TEST_SHARD_STATUS_FILE"}

func TestShardHelperProcess(t *testing.T) {
	if os.Getenv(shardHelperEnv) == "" {
		return
	}
	var seen []string
	for _, key := range shardVariables {
		if value, ok := os.LookupEnv(key); ok {
			seen = append(seen, key+"="+value)
		}
	}
	fmt.Println(ProcessReady + strings.Join(seen, " "))
	AwaitStop()
}

// A helper process that a sharded test starts gets none of the variables that hand rules_go's
// test main its shard, so it runs its named test whichever shard holds it, while the test that
// started it keeps them.
func TestAHelperProcessRunsOutsideItsParentsShard(t *testing.T) {
	parent := map[string]string{
		"TEST_TOTAL_SHARDS":      "2",
		"TEST_SHARD_INDEX":       "1",
		"TEST_SHARD_STATUS_FILE": filepath.Join(t.TempDir(), "shard-status"),
	}
	for key, value := range parent {
		t.Setenv(key, value)
	}
	_, ready := StartProcess(t, os.Args[0], "TestShardHelperProcess", shardHelperEnv+"=1")
	if ready != "" {
		t.Fatalf("the helper process got its parent's shard: %s", ready)
	}
	for _, key := range shardVariables {
		if got := os.Getenv(key); got != parent[key] {
			t.Errorf("the parent's %s = %q after it started the helper, want %q", key, got, parent[key])
		}
	}
}
