//go:build !testhooks

package githubrate

type counterHooks struct{}

func (*counterHooks) runAfterSettled() {}
