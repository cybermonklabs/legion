//go:build !testhooks

package statekit

type QuestionsTestHooks struct{}

func (*QuestionsTestHooks) RunAfterReferencesViewer() {}

func (*QuestionsTestHooks) BeforePersonPageRows() {}
