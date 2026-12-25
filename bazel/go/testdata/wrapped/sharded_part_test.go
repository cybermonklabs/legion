package wrapped

import (
	"os"
	"testing"
)

func partShare(t *testing.T, index string) {
	t.Helper()
	if got := os.Getenv("WRAPPER_PART_ENV"); got != "part" {
		t.Fatalf("WRAPPER_PART_ENV = %q, want the part's own, part", got)
	}
	if got := os.Getenv("TEST_TOTAL_SHARDS"); got != "2" {
		t.Fatalf("running with %q total shards, want the part's 2", got)
	}
	if got := os.Getenv("TEST_SHARD_INDEX"); got != index {
		t.Fatalf("ran in shard %q, want %q", got, index)
	}
}

func TestShardedPartBase(t *testing.T) {
	if got := os.Getenv("WRAPPER_PART_ENV"); got != "base" {
		t.Fatalf("WRAPPER_PART_ENV = %q, want the base's own, base", got)
	}
	if got := os.Getenv("TEST_TOTAL_SHARDS"); got != "" {
		t.Fatalf("the base runs with %q total shards, want none", got)
	}
}

func TestShardedPartSecondShard(t *testing.T) { partShare(t, "1") }

func TestShardedPartFirstShard(t *testing.T) { partShare(t, "0") }
