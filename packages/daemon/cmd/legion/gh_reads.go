package main

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// leakguardCurl is the curl the leak guard's curl reads run in this binary, the one every guard
// it builds for a visibility read is handed (leakguard.Options.Curl): `legion gh`'s answer to the
// shared check's own visibility read (answerVisibilityRead), and the credential helper's fork read
// (readForkUpstream). It is empty in the binary, where the guard then runs /usr/bin/curl; only
// tests set it (TestMain).
var leakguardCurl string

// ghRoleStateBase is the role state volume base directory `legion gh` keeps its copies of gh's
// help under (newGhHelpKeep): leakguard.RoleStateBase in the binary, and a temporary directory in
// this package's tests (TestMain). No code of the `legion` binary reads an environment variable
// for it.
var ghRoleStateBase = leakguard.RoleStateBase

// ghRateLimitRead is the exact `gh api rate_limit`, a GitHub API call with no repository content,
// which reaches gh before its command is read: it reads no help and no git remote, so a working
// directory whose remotes name two owners does not refuse it. Any option changes the request's
// method or shape and is read as every other call is.
func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, []string{"api", "rate_limit"})
}
