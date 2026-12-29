// Package checknames holds the names of the checks that Dispatch's or Legion's own processes post.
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

// dispatchWritten is every check that Dispatch's or Legion's own processes post, in the order a
// sentence names them. Such a check is no CI evidence of any check (spec R32).
var dispatchWritten = [...]string{
	DispatchVerificationCheck, LegionVerificationCheck, LegionVerdictCheck,
	MergeOrderCheck, MergeWindowCheck, MergeBotCheck,
}

// DispatchWritten reports whether name is a check that Dispatch's or Legion's own processes post.
func DispatchWritten(name string) bool {
	return slices.Contains(dispatchWritten[:], name)
}

// DispatchWrittenList names every check DispatchWritten holds, as one phrase: "A, B, ... or F".
func DispatchWrittenList() string {
	last := len(dispatchWritten) - 1
	return strings.Join(dispatchWritten[:last], ", ") + " or " + dispatchWritten[last]
}
