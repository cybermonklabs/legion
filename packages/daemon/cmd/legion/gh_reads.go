package main

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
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

func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, []string{"api", "rate_limit"})
}

func ghVersionRead(argv []string) bool {
	return slices.Equal(argv, []string{"--version"})
}
