// Package api holds the PATCH's write core, whose plan R24's check judges, and the writers of an
// issue's status, labels or parent beside it.
package api

// writeIssue checks its plan, then writes the status.
func writeIssue(status string) error {
	if _, err := parentStatusConflictOf("writer", "plan"); err != nil { // allowed: the judged writer calls the plan's check
		return err
	}
	set := func(column string, value any) {}
	set("status", status) // allowed: the judged writer's write, which issuecolumns.Writers names
	return nil
}
