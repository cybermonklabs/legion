package api

// 20261218082829 declared-wait-line: a phase worker's declared wait gives its issue's admission
// slot back, and the issue then stands in the waiting line with the kind `waiting_on_issue`. Each
// issue's `waitingLine` gains `waitingOn`, the text the worker declared, on such a member alone,
// so a program tells a worker's wait from a wait on an issue. Older callers receive no
// `waitingOn`. No existing field or value is removed.
const declaredWaitLineContract = 20261218082829

func init() {
	registerEntry(contractEntry{
		id: declaredWaitLineContract, slug: "declared-wait-line",
		bands: []stateNarrowing{{contract: declaredWaitLineContract, issue: withoutLineWaitingOn,
			dropped: "the waiting line member's declared wait"}},
	})
}

func withoutLineWaitingOn(issue Issue) (Issue, bool) {
	line := issue.WaitingLine
	if line == nil || line.WaitingOn == "" {
		return issue, false
	}
	member := *line
	member.WaitingOn = ""
	issue.WaitingLine = &member
	return issue, true
}
