//go:build !testhooks

package workkit

// rosterCacheHooks is empty: the production build counts no waiting read.
type rosterCacheHooks struct{}

func (*rosterCacheHooks) BeforeWait() (afterWait func()) { return func() {} }
