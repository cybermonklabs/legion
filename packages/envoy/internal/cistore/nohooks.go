//go:build !testhooks

package cistore

type storeTestHooks struct{}

func (*storeTestHooks) beforeSwap(string) {}

func (*storeTestHooks) queueChanged(string) {}

func (*storeTestHooks) waitsForGap(string) {}

func (*storeTestHooks) summaryScheduled(string, uint64, scheduleReason) {}

func (*storeTestHooks) summaryPassEnded() {}

type revisionsTestHooks struct{}

func (*revisionsTestHooks) beforeAttach() {}

func (*revisionsTestHooks) beforeWatch(uint64) {}

func (*revisionsTestHooks) afterWatch(error) {}

type searchLooks struct{}

func (*searchLooks) look() {}
