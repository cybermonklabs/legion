package main

import "os"

func init() {
	os.Unsetenv("TEST_SHARD_INDEX")
	os.Unsetenv("TEST_TOTAL_SHARDS")
}
