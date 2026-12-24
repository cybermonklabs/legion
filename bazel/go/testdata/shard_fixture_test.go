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
	if path := os.Getenv("SHARD_EXECUTED"); path != "" {
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.WriteString(t.Name() + "\n")
		closeErr := f.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("record shard execution: write: %v; close: %v", writeErr, closeErr)
		}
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
