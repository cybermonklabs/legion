package cistore

import (
	"slices"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
)

// ownMark says which check of Dispatch's own a run is, as its record keeps it (Check.MergeWindow,
// Check.MergeBot, Check.Verification). A run of none of them is markNone.
type ownMark uint8

const (
	markNone ownMark = iota
	markWindow
	markBot
	markVerification
)

// rearms says whether a marked run re-arms a settled head, so the listener settles it again and a
// merger that waits on the head wakes: the window's run and Dispatch verification do, the merge
// bot's run does not, since it passes only after the head's group passed.
func (m ownMark) rearms() bool {
	return m == markWindow || m == markVerification
}

// grouped says whether the summary groups a marked run by its conclusion (SummaryOf). Dispatch
// verification is no CI evidence (spec R32, R25b): the summary keeps it in CheckRuns, with its
// conclusion, and out of every group, so it never holds, reddens or passes a settlement. The
// window's hold stays in the failed group, as the daemon reads it.
func (m ownMark) grouped() bool {
	return m != markVerification
}

// markedLine is the line Record logs when a delivery first marks the record's newest run of the
// check, so an operator can see which runs no settlement waits on; the window's mark logs none.
func (m ownMark) markedLine() string {
	switch m {
	case markBot:
		return mergeBotRunMarked
	case markVerification:
		return verificationRunMarked
	default:
		return ""
	}
}

const verificationRunMarked = "dispatch verification run marked"

// own is the mark the check holds.
func (c Check) own() ownMark {
	switch {
	case c.MergeWindow:
		return markWindow
	case c.MergeBot:
		return markBot
	case c.Verification:
		return markVerification
	default:
		return markNone
	}
}

func (c *Check) setOwn(m ownMark) {
	c.MergeWindow, c.MergeBot, c.Verification = m == markWindow, m == markBot, m == markVerification
}

// ownCheck is the one rule for each check that Dispatch posts itself: a run named one of names is
// the check's own when one of apps posted it. A store first-marks such a run where firstMarks
// says so: the listener's store marks all three checks, and Dispatch's CI reconcile writer marks
// only Dispatch verification, since only the listener first-marks the window's and the bot's runs.
// Where dropsOthers is set and apps names an App, a run of those names from any other App is
// dropped and never stored, so it neither holds, reddens nor proves anything.
type ownCheck struct {
	mark        ownMark
	names       []string
	apps        []string
	firstMarks  bool
	dropsOthers bool
}

// ownChecks builds the rules of a store: windowApp posts merge-window and Legion merge order (spec
// R40 step 1), botApp posts merge-bot, and verifyApps post Dispatch verification. The window's and
// the bot's runs are first-marked only where marksWindowAndBot is set, by the listener.
func ownChecks(windowApp, botApp string, verifyApps []string, marksWindowAndBot bool) []ownCheck {
	return []ownCheck{
		{mark: markWindow, names: []string{checknames.MergeWindowCheck, checknames.MergeOrderCheck}, apps: someApp(windowApp), firstMarks: marksWindowAndBot},
		{mark: markBot, names: []string{checknames.MergeBotCheck}, apps: someApp(botApp), firstMarks: marksWindowAndBot},
		{mark: markVerification, names: []string{checknames.DispatchVerificationCheck}, apps: slices.Clone(verifyApps), firstMarks: true, dropsOthers: true},
	}
}

// ownCheckName says whether name is the name of a check that Dispatch posts itself, whatever App a
// store names for it.
func ownCheckName(name string) bool {
	return slices.ContainsFunc(ownChecks("", "", nil, false), func(rule ownCheck) bool { return slices.Contains(rule.names, name) })
}

func someApp(app string) []string {
	if app == "" {
		return nil
	}
	return []string{app}
}

// ownCheckOf answers the rule whose names hold name.
func (s *Store) ownCheckOf(name string) (ownCheck, bool) {
	for _, rule := range s.own {
		if slices.Contains(rule.names, name) {
			return rule, true
		}
	}
	return ownCheck{}, false
}

// firstMark is the mark a run the record does not hold yet takes.
func (s *Store) firstMark(observation contracts.CIObservation) ownMark {
	rule, found := s.ownCheckOf(observation.CheckName)
	if !found || !rule.firstMarks || !slices.Contains(rule.apps, observation.AppID) {
		return markNone
	}
	return rule.mark
}

// dropsRun says whether the store drops observation, a run of a check whose rule drops the runs of
// every App it does not name.
func (s *Store) dropsRun(observation contracts.CIObservation) bool {
	rule, found := s.ownCheckOf(observation.CheckName)
	return found && rule.dropsOthers && len(rule.apps) > 0 && !slices.Contains(rule.apps, observation.AppID)
}
