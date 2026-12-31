package api

// 20261231055512 stopped-root-person-todo: a stopped workflow root resumes on a
// person's direct move of that issue to Todo in Dispatch. Approval of its primary
// spec satisfies the review gate and leaves the root stopped until that move.
const stoppedRootPersonTodoContract = 20261231055512

func init() {
	registerEntry(contractEntry{id: stoppedRootPersonTodoContract, slug: "stopped-root-person-todo"})
}
