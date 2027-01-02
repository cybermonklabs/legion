//go:build !testhooks

package core

type readWorkersTestHooks struct{}

func (*readWorkersTestHooks) aroundReadWorker(work func(), start func(func()) bool) bool {
	return start(work)
}
