package main

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// ghCheckedOnlyVisibility is the call log's visibility for a call the shared check alone read
// (leakguard.GhReadCheckedOnly): a call that writes nothing, under the check the rule was
// proven against, for which nothing read its repository's visibility. It is neither `github` nor
// `kept`, and not the empty value of a call the guard read no visibility for because it named no
// repository.
const ghCheckedOnlyVisibility = "checked-only"

// ghNoRulesVisibility is the call log's visibility for a call that skipped the private-name step
// because the deployment names no rule file (leakguard.GhReadNoRules): the shared check read it,
// where one runs, and nothing read its repository's visibility, since without a rule there is
// nothing the visibility would decide. It is neither checked-only, which is a read the shared
// check alone clears whatever rules are named, nor the empty value of a call that named no
// repository.
const ghNoRulesVisibility = "no-rules"

// ghProvenCheckSHA256 is the sha256 runGh names to the guard as the shared check its read rule
// (ghroute.Target.WritesNothing) was proven against (leakguard.GhRequest.ProvenCheck): the
// pinned check's, ghroute.ReadsProvenCheckSHA256, which this package's test binary, run as
// `legion`, replaces with its stand-in check's (TestMain, testProvenCheckEnv).
var ghProvenCheckSHA256 = ghroute.ReadsProvenCheckSHA256

// leakguardCurl is the curl of the leak guard's curl reads in the guards that `legion gh`, `legion
// leak-check` and `legion git-credential` build (leakguard.Options.Curl): `legion gh`'s, that
// command's answer to the shared check's own visibility read (answerVisibilityRead), `legion
// leak-check`'s, and the credential helper's fork read (readForkUpstream). It is empty in the
// binary, where the guard then runs /usr/bin/curl; only tests set it, as they set
// ghProvenCheckSHA256 (TestMain).
var leakguardCurl string

// leakguardLsRemoteOrigin is the origin of the reads with no credential in those same guards
// (leakguard.Options.LsRemoteOrigin): the visibility read with ls-remote and the fork parent's
// reads of a push. Each of those guards takes it with leakguardCurl from leakguardOptions; the
// credential helper's fork read is a read through curl alone, so it reads no origin. The tmux
// runtime's guard only resolves the shared check (resolveLeakCheck) and reads nothing over the
// network, so it takes neither. It is empty in the binary, where those reads ask github.com. Only
// tests set it: TestMain, and the -X of leakguardtest.NoNetworkLinked in a `legion` they build.
// Then a read that no stand-in git answers reaches no network.
var leakguardLsRemoteOrigin string

var leakguardClock leakguard.Clock

// leakguardOptions is options with the guard's curl and the origin of its reads with no
// credential, as tests set them (leakguardCurl, leakguardLsRemoteOrigin). Every guard of `legion
// gh`, `legion leak-check` and `legion git-credential` is built from it, so none misses either.
func leakguardOptions(options leakguard.Options) leakguard.Options {
	options.Curl, options.LsRemoteOrigin, options.Clock = leakguardCurl, leakguardLsRemoteOrigin, leakguardClock
	return options
}

// ghRoleStateBase is the role state volume base directory every leakguard of `legion gh` and
// `legion leak-check` keeps private and internal visibility answers under (leakguard.Options.RoleState),
// and `legion gh` its copies of gh's help (newGhHelpKeep): leakguard.RoleStateBase in the binary,
// and a temporary directory in this package's tests (TestMain). No code of the `legion` binary
// reads an environment variable for it.
var ghRoleStateBase = leakguard.RoleStateBase

// ghRateLimitRead is the exact `gh api rate_limit`, a GitHub API call with no repository content,
// which reaches gh before its command is read: it reads no help and no git remote, so a working
// directory whose remotes name two owners does not refuse it. Any option changes the request's
// method or shape and is read as every other call is.
func ghRateLimitRead(argv []string) bool {
	return slices.Equal(argv, []string{"api", "rate_limit"})
}
