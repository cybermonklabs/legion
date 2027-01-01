//go:build testhooks

package inbox

var AgentStatesSQLForTest = []string{everyAgentState, markedAgentStates, seenAgentStates}

func MessageMarksSQLForTest() []string {
	stored := pagedMarksOf["message"]
	named := stored.from + ` and ` + stored.id + ` = any($4::` + stored.idType + `[])`
	return []string{stored.pageOf(stored.from, stored.id), stored.pageOfSeen(stored.from, "$4"), stored.pageOf(named, stored.id), stored.pageOfSeen(named, "$5")}
}
