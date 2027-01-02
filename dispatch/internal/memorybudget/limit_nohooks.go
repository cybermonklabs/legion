//go:build !testhooks

package memorybudget

func limitForTest() (int64, bool) { return 0, false }
