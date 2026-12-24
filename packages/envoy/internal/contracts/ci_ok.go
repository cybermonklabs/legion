package contracts

import (
	"strings"
	"time"
)

const (
	// CIOKJob is the roll-up job in a split CI workflow, not a result for any individual check.
	CIOKJob = "ci-ok"
	// CIJob is the merge verdict in the one-job CI workflow.
	CIJob = "ci"
)

// CIVerdictJob chooses the whole-run verdict. onlyCI means the job list consists of ci alone.
func CIVerdictJob(hasCIOK, onlyCI bool) string {
	switch {
	case hasCIOK:
		return CIOKJob
	case onlyCI:
		return CIJob
	default:
		return ""
	}
}

// NamesCIOK reports whether name, a check run's name or a `ci_check` trimmed as the rules read it,
// names the ci-ok job's check run: `ci-ok`, or `ci-ok (<why>)`, the name the job posts a verdict
// under where its run tested nothing or is a dispatch, such as `ci-ok (dispatch)`. ci-ok proves no
// one check: it judges every job of its run, and its run can test nothing at all.
func NamesCIOK(name string) bool {
	return name == CIOKJob || strings.HasPrefix(name, CIOKJob+" (")
}

// CIOKEvidenceEnd is the instant from which a ci-ok check run (NamesCIOK) proves no check: a
// Verification check names the job or the test target that proves it, and ci-ok, which judges
// every job of its run, names neither. A ci-ok check run that started at or after it proves no
// check, and one that started before it proves what it always did: Dispatch's selection of a
// check's runs (internal/dispatch/cichecks), which its results read, its check states settler and
// its merge gate share, drops the first and decides among the second, whatever later ci-ok runs
// that head holds. The CI record keeps every run of a name (cistore's State.Runs), so a later run
// does not hide one from before the instant.
//
// The start is the check run's own, GitHub's started_at: a check run has no creation time, and
// Dispatch reads no workflow run. ci-ok needs every other job of its run, so its check run starts
// once they end: a run of ci.yaml that began before the instant, or a re-run of one, posts a ci-ok
// that started after it, and that ci-ok proves no check either. The rule loses those verdicts.
//
// It is code, not a setting: an unset setting reads as no end, and a deployment that left it unset
// would derive results from ci-ok runs again. A check whose ci_check named ci-ok before the instant
// keeps that ci_check (the docs package's ciCheckRuleCIOK), and its ci-ok runs from before the
// instant still decide it.
var CIOKEvidenceEnd = time.Date(2026, time.December, 19, 2, 0, 0, 0, time.UTC)

// CIOKRunProves reports whether a run of ci-ok's that started at started (zero where the read holds
// no start) can prove a check: one that started before CIOKEvidenceEnd. A run with no start never
// does, since nothing shows it started before the end.
func CIOKRunProves(started time.Time) bool {
	return !started.IsZero() && started.Before(CIOKEvidenceEnd)
}
