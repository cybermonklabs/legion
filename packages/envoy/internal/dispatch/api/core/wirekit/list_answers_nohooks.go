//go:build !testhooks

package wirekit

type listAnswersTestHooks struct{}

func (*listAnswersTestHooks) afterKeptAnswer() {}

type ListReadBegun struct{}

type ListReadsTestHooks struct{}

func (*ListReadsTestHooks) BeginListRead() ListReadBegun { return ListReadBegun{} }

func (*ListReadsTestHooks) AroundListKeep(_ ListReadBegun, keep func()) { keep() }
