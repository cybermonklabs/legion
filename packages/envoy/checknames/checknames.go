// Package checknames holds the GitHub check names that Dispatch and Legion share.
package checknames

import (
	"slices"
	"strings"
)

const (
	DispatchVerificationCheck = "Dispatch verification"
	// LegionVerificationCheck carries the design gate when the base ruleset requires this check.
	// Until then, the merge bot reads the gate's published verdict directly.
	LegionVerificationCheck = "Legion verification"
	LegionVerdictCheck      = "legion-verdict"
	// MergeOrderCheck is the merge window's other check name.
	MergeOrderCheck  = "Legion merge order"
	MergeWindowCheck = "merge-window"
	MergeBotCheck    = "merge-bot"
)

var dispatchWrittenNames = [...]string{
	DispatchVerificationCheck,
	LegionVerificationCheck,
	LegionVerdictCheck,
	MergeOrderCheck,
	MergeWindowCheck,
	MergeBotCheck,
}

var dispatchWrittenList = func() string {
	last := len(dispatchWrittenNames) - 1
	parts := make([]string, 0, 2*len(dispatchWrittenNames)-1)
	parts = append(parts, dispatchWrittenNames[0])
	for _, name := range dispatchWrittenNames[1:last] {
		parts = append(parts, ", ", name)
	}
	return strings.Join(append(parts, " or ", dispatchWrittenNames[last]), "")
}()

// DispatchWrittenList gives the reserved check names as an ordered list for descriptions and refusals.
func DispatchWrittenList() string {
	return dispatchWrittenList
}

// DispatchWritten reports whether name belongs to the reserved check set for the review round
// or merge. This includes Legion's verdict name. It matches names exactly and does not identify
// the GitHub App that posted a run.
func DispatchWritten(name string) bool {
	return slices.Contains(dispatchWrittenNames[:], name)
}
