//go:build !testhooks

package core

type listAnswersTestHooks struct{}

func (*listAnswersTestHooks) afterKeptAnswer() {}
