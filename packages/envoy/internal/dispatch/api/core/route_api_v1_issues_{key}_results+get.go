package core

import (
	"github.com/sjawhar/envoy/checknames"
)

var SelfPostedCICheckText = "A ci_check may not name a check that Dispatch's or Legion's own processes post (" +
	checknames.DispatchWrittenList() + "): a write that would introduce such a ci_check is refused with " +
	"400 INVALID_CI_CHECK, settlement removes one from a browser's write, and Dispatch applies no version of a " +
	"repository's .dispatch/ci-checks.yaml that names one as a mapped name, an apps name or a workflows name. "

var DispatchWrittenRunsText = "In event mode a run Dispatch writes itself is never CI evidence: a run of one of those " +
	"checks, whichever App posted it, and a run of the merge window's approval check by its App where the server names " +
	"both. "
