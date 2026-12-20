package contracts

import (
	"strings"
	"time"
)

// ciOKCheck is the name of the verdict job of cybermonklabs/legion's .github/workflows/ci.yaml,
// which needs every other job of its run and judges them (mergebot.CIOKCheck, the check the merge
// bot requires).
const ciOKCheck = "ci-ok"

// NamesCIOK reports whether name, a check run's name or a `ci_check` trimmed as the rules read it,
// names the ci-ok job's check run: `ci-ok`, or `ci-ok (<why>)`, the name the job posts a verdict
// under where its run tested nothing or is a dispatch, such as `ci-ok (dispatch)`. ci-ok proves no
// one check: it judges every job of its run, and its run can test nothing at all.
func NamesCIOK(name string) bool {
	return name == ciOKCheck || strings.HasPrefix(name, ciOKCheck+" (")
}

// CIOKEvidenceEnd is the instant from which a pull request's run of .github/workflows/ci.yaml runs
// no test job: an approved pull request is tested once, in the merge queue or a merge-bot train,
// and never on its own head (dispatch://INFRA-6469/ask/b2cd254b-6b29-4fc0-a624-058720bb4d12).
// Dispatch reads CI for a check at pull-request heads alone, so a ci-ok check run (NamesCIOK) that
// started at or after it proves no check, and one that started before it proves what it always
// did: Dispatch's selection of a check's runs (internal/dispatch/cichecks), which its results
// read, its check states settler and its merge gate share, drops the first and decides among the
// second, whatever later ci-ok runs that head holds. The CI record keeps every run of a name
// (cistore's State.Runs), so a later run does not hide one from before the instant.
//
// The start is the check run's own, GitHub's started_at: a check run has no creation time, and
// Dispatch reads no workflow run. ci-ok needs every other job of its run, so its check run starts
// once they end: a run of ci.yaml that began before the instant and tested, or a re-run of one,
// posts a ci-ok that started after it, and that ci-ok proves no check either. The rule loses those
// verdicts and never reads a run that tested nothing as a pass.
//
// It is code, not a setting: an unset setting reads as no end, and a deployment that left it unset
// would read untested runs as passes. It is earlier than the first pull_request run of the change
// that stops those runs testing, since such a run executes the gate of its own merge commit: that
// change's own pull request, and every pull request built on it, posts a plain ci-ok that tested
// nothing before the change merges.
var CIOKEvidenceEnd = time.Date(2026, time.December, 19, 2, 0, 0, 0, time.UTC)

// CIOKRunProves reports whether a run of ci-ok's that started at started (zero where the read holds
// no start) can prove a check: one that started before CIOKEvidenceEnd. A run with no start never
// does, since nothing shows it started before the end.
func CIOKRunProves(started time.Time) bool {
	return !started.IsZero() && started.Before(CIOKEvidenceEnd)
}
