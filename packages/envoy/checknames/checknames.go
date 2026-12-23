// Package checknames holds the GitHub check names that Dispatch and Legion share.
package checknames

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

// DispatchWritten reports whether name belongs to the reserved check set for the review round
// or merge. This includes Legion's verdict name. It matches names exactly and does not identify
// the GitHub App that posted a run.
func DispatchWritten(name string) bool {
	switch name {
	case DispatchVerificationCheck, LegionVerificationCheck, LegionVerdictCheck, MergeOrderCheck, MergeWindowCheck, MergeBotCheck:
		return true
	default:
		return false
	}
}
