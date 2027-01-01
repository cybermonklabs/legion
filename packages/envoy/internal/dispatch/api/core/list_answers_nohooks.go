//go:build !testhooks

package core

type listAnswersTestHooks struct{}

func (*listAnswersTestHooks) afterKeptAnswer() {}

type ListReadBegun struct{}

type listReadsTestHooks struct{}

func (*listReadsTestHooks) BeginListRead() ListReadBegun { return ListReadBegun{} }

func (*listReadsTestHooks) AroundListKeep(_ ListReadBegun, keep func()) { keep() }
