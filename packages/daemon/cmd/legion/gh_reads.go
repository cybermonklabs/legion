package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

var leakguardCurl string

var leakguardLsRemoteOrigin string

var leakguardClock leakguard.Clock

var leakguardPrivateCopyBase string

func leakguardOptions(options leakguard.Options) leakguard.Options {
	options.Curl, options.LsRemoteOrigin, options.Clock = leakguardCurl, leakguardLsRemoteOrigin, leakguardClock
	options.PrivateCopyBase = leakguardPrivateCopyBase
	return options
}

var ghRoleStateBase = leakguard.RoleStateBase

var ghRateLimitArgv = []string{"api", "rate_limit"}

func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, ghRateLimitArgv)
}

const ghLegionHelpCommand = "legion-help"

func ghLegionHelp() string {
	return "Legion help for legion gh, the gh first on a Legion pane's or pod's PATH.\n" +
		"The rate-limit read is this exact call, with nothing added:\n" +
		"  gh " + strings.Join(ghRateLimitArgv, " ") + "\n" +
		"legion gh runs no shared leak check and no owner routing for it.\n" +
		"Any other form is an ordinary call, for example a form with an added option, header or path prefix.\n" +
		"legion gh checks and routes an ordinary call, and the budget rules for ordinary calls apply to it.\n" +
		"Run legion gh wait-ci --help to wait for CI through Envoy.\n"
}

func ghVersionRead(argv []string) bool {
	return slices.Equal(argv, []string{"--version"})
}
