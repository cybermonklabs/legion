//go:build twobuild || taskprogressroll

package main

import "testing"

func (b *twoBuilds) startPrevious(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	waitTwoBuildHealthy(t, b.launchPrevious(t, env))
	return b.a
}

func (b *twoBuilds) launchPrevious(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	options := b.options(env)
	options.WebDist = b.build.path("web")
	b.a = b.build.executable().start(t, b.databaseURL(t), options)
	return b.a
}
