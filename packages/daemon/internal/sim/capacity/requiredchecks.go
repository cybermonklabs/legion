package capacity

import "time"

// RequiredCheckCourse is the course of the required status checks of a repository's base branch
// that a capacity run reads: where it was read from and the SHA-256 of what was read (the run
// header's required_check_manifest_digest), and each version in the order it came into force. A
// run that holds none (nil) has a course that was not collected, which is no known empty set: the
// run plays on, resolves no group by its checks and is incomplete with
// RequiredChecksNotCollected. A version with no context is a known empty set, under which a group's
// checks are complete at its creation.
type RequiredCheckCourse struct {
	Repository string
	Branch     string
	Source     string
	Digest     string
	Versions   []RequiredCheckVersion
}

// RequiredCheckVersion is one version of a required-check course: its identity (the ruleset or
// branch rule it is of, at its revision), the moment it came into force, how precisely that moment
// is known (exact, interval, window_assumed or unknown), and its required contexts.
type RequiredCheckVersion struct {
	Version       string
	From          time.Time
	TimingQuality string
	Checks        []RequiredContext
}

// RequiredContext is one required status check: its context, as a check run's name renders it,
// and the App the check must come from (the rule's integration_id), 0 where any App's will do.
type RequiredContext struct {
	Context string
	AppID   int64
}

// RequiredChecksNotCollected is the reason a capacity run with no required-check course gives for
// its incomplete result.
const RequiredChecksNotCollected = "required_checks_not_collected"

// InForce is the version of the course in force at at: the last that came into force at or before
// at, and false where none had.
func (c RequiredCheckCourse) InForce(at time.Time) (RequiredCheckVersion, bool) {
	var version RequiredCheckVersion
	held := false
	for _, each := range c.Versions {
		if each.From.After(at) {
			break
		}
		version, held = each, true
	}
	return version, held
}
