package main

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

const ghCheckedOnlyVisibility = "checked-only"

const ghNoRulesVisibility = "no-rules"

var ghProvenCheckSHA256 = ghroute.ReadsProvenCheckSHA256

var leakguardCurl string

var leakguardLsRemoteOrigin string

func leakguardOptions(options leakguard.Options) leakguard.Options {
	options.Curl, options.LsRemoteOrigin = leakguardCurl, leakguardLsRemoteOrigin
	return options
}

var ghRoleStateBase = leakguard.RoleStateBase

func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, []string{"api", "rate_limit"})
}
