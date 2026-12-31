//go:build !testhooks

package core

// TestHooks is empty: the production build has no test hooks to switch on (Deps.TestHooks).
type TestHooks struct{}

func (TestHooks) skipsStoredRoster() bool { return false }

type ServerHooks struct{}

func (s *Server) newIssueOverride() (NewIssueSettings, bool) {
	return NewIssueSettings{}, false
}
