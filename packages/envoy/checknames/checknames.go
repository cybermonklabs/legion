package checknames

const (
	DispatchVerificationCheck = "Dispatch verification"
	LegionVerificationCheck   = "Legion verification"
	LegionVerdictCheck        = "legion-verdict"
	MergeOrderCheck           = "Legion merge order"
	MergeWindowCheck          = "merge-window"
	MergeBotCheck             = "merge-bot"
	WeeklyRedCheck            = "weekly-red"
)

func DispatchWritten(name string) bool {
	switch name {
	case DispatchVerificationCheck, LegionVerificationCheck, LegionVerdictCheck, MergeOrderCheck, MergeWindowCheck, MergeBotCheck, WeeklyRedCheck:
		return true
	default:
		return false
	}
}

func MergeAdmissionCheck(name string) bool {
	return name == MergeBotCheck || name == WeeklyRedCheck
}
