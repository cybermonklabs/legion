package sessions

// StatusOf is the Status an issue_facts carries for an issue Dispatch shows in dispatch: an issue is
// in the workflow from todo until it closes, not started work waits in backlog, and done is closed.
// ok is false for a status outside Dispatch's list: the adapter refuses it with a logged reason and
// builds no issue_facts, rather than read it as in the workflow.
func StatusOf(dispatch string) (status Status, ok bool) {
	switch dispatch {
	case "todo", "in_progress", "testing", "needs_review", "retro":
		return Workflow, true
	case "triage", "backlog", "icebox":
		return Backlog, true
	case "done":
		return Closed, true
	}
	return "", false
}
