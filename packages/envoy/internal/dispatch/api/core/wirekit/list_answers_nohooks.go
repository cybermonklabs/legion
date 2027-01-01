//go:build !testhooks

package wirekit

type listAnswersTestHooks struct{}

func (*listAnswersTestHooks) afterKeptAnswer() {}
