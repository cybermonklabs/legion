// Package checknames holds the GitHub check names that Dispatch and Legion share.
package checknames

const (
	DispatchVerificationCheck = "Dispatch verification"
	LegionVerificationCheck   = "Legion verification"
	LegionVerdictCheck        = "legion-verdict"
	MergeOrderCheck           = "Legion merge order"
	MergeWindowCheck          = "merge-window"
	MergeBotCheck             = "merge-bot"
)

// DispatchWritten reports whether name is reserved for a check run that Dispatch writes.
// It compares names exactly and does not identify the GitHub App that posted a check.
func DispatchWritten(name string) bool {
	switch name {
	case DispatchVerificationCheck, LegionVerificationCheck, LegionVerdictCheck, MergeOrderCheck, MergeWindowCheck, MergeBotCheck:
		return true
	default:
		return false
	}
}
