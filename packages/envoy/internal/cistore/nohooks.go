//go:build !testhooks

package cistore

type storeTestHooks struct{}

func (*storeTestHooks) beforeSwap(string) {}

func (*storeTestHooks) queueChanged(string) {}

func (*storeTestHooks) summaryScheduled(string, uint64, scheduleReason) {}

func (*storeTestHooks) summaryPassEnded() {}

func (*storeTestHooks) recordLimit() int { return maxRecordBytes }

type revisionsTestHooks struct{}

func (*revisionsTestHooks) beforeAttach() {}

func (*revisionsTestHooks) beforeWatch(uint64) {}

func (*revisionsTestHooks) afterWatch(error) {}
