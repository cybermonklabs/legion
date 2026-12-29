package main

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
)

const ghCheckedOnlyVisibility = "checked-only"

const ghNoRulesVisibility = "no-rules"

var ghProvenCheckSHA256 = ghroute.ReadsProvenCheckSHA256

var leakguardCurl string

var leakguardLsRemoteOrigin string

var leakguardClock leakguard.Clock

func leakguardOptions(options leakguard.Options) leakguard.Options {
	options.Curl, options.LsRemoteOrigin, options.Clock = leakguardCurl, leakguardLsRemoteOrigin, leakguardClock
	return options
}

var ghRoleStateBase = leakguard.RoleStateBase

func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, []string{"api", "rate_limit"})
}

func ghVersionRead(argv []string) bool {
	return slices.Equal(argv, []string{"--version"})
}
