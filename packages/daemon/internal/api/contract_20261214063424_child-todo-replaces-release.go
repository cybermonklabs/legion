package api

// 20261214063424 child-todo-replaces-release: an architect sets one child of its tree todo with
// `POST /legion/v1/children/todo` (the `legion` tool's `set_child_todo`), which takes
// `api.ChildRequest` (`grantId`, `issue`) and answers `api.ChildTodoResponse`: `issue`, `status`
// (the child's Dispatch status once the call is done), `running` (whether it runs a phase now)
// and, where it does not run, `why` (`{state, reason}`), the record route's own answer for the
// child, so `read_record` says the same. The route takes an architect's grant (`403
// ARCHITECT_REQUIRED`), refuses an issue of another project (`403 ISSUE_OF_ANOTHER_PROJECT`), one
// whose Dispatch chain does not reach the grant's tree (`403 ISSUE_OUTSIDE_TREE`), one not under a
// sub-architect's own issue (`403 ISSUE_NOT_OWNED`), the tree root (`403 CHILD_REQUIRED`), a done
// child (`409 CHILD_DONE`, naming `rerun_child`), a child under a closed ancestor (`409
// PARENT_CLOSED`), one whose parent the daemon has not recorded in the tree (`409
// PARENT_NOT_RECORDED`), a child of another tree that cannot be adopted (`409 CHILD_IN_OTHER_TREE`)
// and a child of a parked tree (`409 TREE_LEFT_WORKFLOW`), writing nothing. A triage, backlog or
// icebox child is written todo at the request's reading; a child already todo or running is written
// nothing.
// `POST /legion/v1/waves/release` (`release_children`) is removed: it reads no body and answers
// every call `410 ROUTE_REMOVED`, naming set_child_todo, so its request record leaves at this
// entry, and its answer, `wave-release`, retires with it. `rerun_child` refuses a child under a
// closed ancestor, the tree's root among them, with `409 PARENT_CLOSED`, where it refused a child
// of a closed root with `409 TREE_LINGERING` until that tree was re-admitted, and neither it nor any route
// refuses `CHILD_UNDER_ACCEPTED_PARENT` any more.
// Why: a wave let an architect start children past the tree's own rules, and a closed parent's
// children ran on; the architect now asks for one child at a time, and the daemon decides from
// the child's own state and says why it cannot start. A plugin below this entry calls no
// set_child_todo, and its release_children is answered with the refusal, which every plugin parses.
const childTodoReplacesReleaseContract = 20261214063424

func init() {
	registerEntry(contractEntry{
		id: childTodoReplacesReleaseContract, slug: "child-todo-replaces-release",
		answers: []Answer{
			{ID: AnswerChildTodo, Routes: []string{"POST /legion/v1/children/todo"}, Since: childTodoReplacesReleaseContract},
		},
		identityAnswers: []AnswerID{AnswerChildTodo},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerChildTodo, KeyPath: "why.state",
				Values: valuesFrom(childTodoReplacesReleaseContract, WhyClaimStopped, WhyWaiting, WhyBlocked, WhyUnlisted)},
		},
		removedRoutes:  map[string]int{"POST /legion/v1/waves/release": childTodoReplacesReleaseContract},
		retiredAnswers: []AnswerID{"wave-release"},
	})
}
