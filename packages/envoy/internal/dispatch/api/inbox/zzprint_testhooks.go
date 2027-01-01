//go:build testhooks

package inbox

func MarksSQLForTest() map[string]string {
	statements := map[string]string{"agent-every": everyAgentState, "agent-own": markedAgentStates, "agent-known": seenAgentStates}
	for kind, stored := range pagedMarksOf {
		named := stored.from + ` and ` + stored.id + ` = any($4::` + stored.idType + `[])`
		statements[kind+"-every"] = stored.pageOf(stored.from, stored.id)
		statements[kind+"-seen"] = stored.pageOfSeen(stored.from, "$4")
		statements[kind+"-named-every"] = stored.pageOf(named, stored.id)
		statements[kind+"-named-seen"] = stored.pageOfSeen(named, "$5")
	}
	return statements
}
