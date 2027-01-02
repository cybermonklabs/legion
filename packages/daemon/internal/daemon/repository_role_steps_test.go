package daemon

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

const (
	repoChecker       claim.Role = "checker"
	repoUnmodelled    claim.Role = "linter"
	repoCheckerPrompt            = "# Checker\n\nRun the issue's acceptance checks against the pull request's head and report pass or fail."
)
