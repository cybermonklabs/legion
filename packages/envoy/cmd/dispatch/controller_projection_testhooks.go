//go:build testhooks

package main

import "sync"

var (
	controllerProjectionHooks         sync.Mutex
	afterControllerCensusKeys         = func() {}
	beforeControllerProjectionReplace = func() {}
	betweenCutoverVerifyAndRelease    = func() {}
)

func runAfterControllerCensusKeys() { controllerProjectionHook(&afterControllerCensusKeys)() }

func runBeforeControllerProjectionReplace() {
	controllerProjectionHook(&beforeControllerProjectionReplace)()
}

func runBetweenCutoverVerifyAndRelease() { controllerProjectionHook(&betweenCutoverVerifyAndRelease)() }

func controllerProjectionHook(hook *func()) func() {
	controllerProjectionHooks.Lock()
	defer controllerProjectionHooks.Unlock()
	return *hook
}

func setControllerProjectionHook(hook *func(), run func()) (restore func()) {
	controllerProjectionHooks.Lock()
	defer controllerProjectionHooks.Unlock()
	previous := *hook
	*hook = run
	return func() {
		controllerProjectionHooks.Lock()
		defer controllerProjectionHooks.Unlock()
		*hook = previous
	}
}
