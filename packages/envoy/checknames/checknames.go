package checknames

import (
	"slices"
	"strings"
)

const (
	DispatchVerificationCheck = "Dispatch verification"
	LegionVerificationCheck   = "Legion verification"
	LegionVerdictCheck        = "legion-verdict"
	MergeOrderCheck           = "Legion merge order"
	MergeWindowCheck          = "merge-window"
	MergeBotCheck             = "merge-bot"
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

func DispatchWritten(name string) bool {
	return slices.Contains(dispatchWrittenNames[:], name)
}
