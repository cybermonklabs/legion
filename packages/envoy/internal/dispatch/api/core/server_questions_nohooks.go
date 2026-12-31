//go:build !testhooks

package core

type questionsTestHooks struct{}

func (*questionsTestHooks) RunAfterReferencesViewer() {}

func (*questionsTestHooks) beforePersonPageRows() {}
