package api

// 20261220030155 child-routes-removed: no daemon route sets the status of a child, since Dispatch
// alone holds the writer rights on a child. `POST /legion/v1/waves/release` (`release_children`)
// and `POST /legion/v1/children/rerun` (`rerun_child`) are removed, and so is `POST
// /legion/v1/children/todo` (`set_child_todo`), which no released contract served. Each reads no
// body and answers every call `410 ROUTE_REMOVED` with what the architect does instead. The
// refusal of release_children and of set_child_todo says to write todo on the child in Dispatch,
// which Dispatch takes from the child's managing architect only while the child has not started
// and no person or the controller paused it. The refusal of rerun_child says that only a person
// or the controller reopens a closed child, and that the architect adds a task to its plan for the
// new work or asks a person to file a new child. The request records of release_children and
// rerun_child leave at this entry. release_children's answer, `wave-release`, retires with its
// route; the empty object rerun_child answered stays the answer of its other routes.
// Why: a route that wrote a child's status as the daemon passed over Dispatch's rights on the
// child, so set_child_todo started a child that a person had paused, and rerun_child reopened a
// closed child, which Dispatch refuses to an agent. A plugin below this entry that calls
// release_children or rerun_child is answered with the refusal, which every plugin parses.
const childRoutesRemovedContract = 20261220030155

func init() {
	registerEntry(contractEntry{
		id: childRoutesRemovedContract, slug: "child-routes-removed",
		removedRoutes: map[string]int{
			"POST /legion/v1/waves/release":  childRoutesRemovedContract,
			"POST /legion/v1/children/todo":  childRoutesRemovedContract,
			"POST /legion/v1/children/rerun": childRoutesRemovedContract,
		},
		retiredAnswers: []AnswerID{"wave-release"},
	})
}
