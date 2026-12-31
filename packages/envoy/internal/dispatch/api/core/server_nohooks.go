//go:build !testhooks

package core

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

// On reports whether the server serves its test hooks, which no server of the production build does.
func (TestHooks) On() bool { return false }

func (TestHooks) skipsStoredRoster() bool { return false }

type ServerHooks struct{}
