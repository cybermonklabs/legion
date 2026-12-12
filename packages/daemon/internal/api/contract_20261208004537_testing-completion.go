package api

// 20261208004537 testing-completion: a phase completion carries no verdict. A tester's
// completion names the test record, and Dispatch's check states decide the move. A tester
// below this contract may still submit its verdict. The daemon ignores it. Production
// check reports still carry a verdict.
// While the issue stands in testing, the daemon refuses a tester's completion that names no
// commit with 400 TESTED_HEAD_REQUIRED. It records nothing, regardless of the plugin contract.
// The HANDOFF_STALE_ENTRY instruction names a new handoff record, never the refused one, and keeps
// a pushed commit that already does the new task's work; it names no commit or verdict to avoid.
//
// This entry's fresh id places the pre-merge cutover after the branch's other pending entries
// when they are ordered by id. Release builds use main's merge order.
const testingCompletionContract = 20261208004537

func init() {
	registerEntry(contractEntry{id: testingCompletionContract, slug: "testing-completion"})
}
