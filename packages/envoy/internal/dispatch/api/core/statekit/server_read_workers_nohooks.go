//go:build !testhooks

package statekit

type ReadWorkersTestHooks struct{}

func (*ReadWorkersTestHooks) AroundReadWorker(work func(), start func(func()) bool) bool {
	return start(work)
}
