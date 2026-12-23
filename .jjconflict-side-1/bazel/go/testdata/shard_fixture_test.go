// Check the real rules_go partition at execution and supply its listing to the Bash harness.
package shardfixture

import (
	"os"
	"testing"
)

func requireShard(t *testing.T, want string) {
	t.Helper()
	if got := os.Getenv("TEST_TOTAL_SHARDS"); got != "3" {
		t.Fatalf("running with %q total shards, want 3", got)
	}
	if got := os.Getenv("TEST_SHARD_INDEX"); got != want {
		t.Fatalf("ran in shard %q, want %q", got, want)
	}
}

func TestA(t *testing.T) { requireShard(t, "0") }
func TestB(t *testing.T) { requireShard(t, "1") }
func TestC(t *testing.T) { requireShard(t, "2") }
func TestD(t *testing.T) { requireShard(t, "0") }
func TestE(t *testing.T) { requireShard(t, "1") }
func TestF(t *testing.T) { requireShard(t, "2") }
func TestG(t *testing.T) { requireShard(t, "0") }

func BenchmarkListing(*testing.B) {}
