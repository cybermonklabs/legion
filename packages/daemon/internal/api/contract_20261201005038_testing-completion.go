package api

// 20261201005038 testing-completion: a phase completion carries no verdict. A tester's
// completion names the test record, and Dispatch's check states decide the move. A tester
// below this contract may still submit its verdict. The daemon ignores it. Production
// check reports still carry a verdict.
// A tester's completion of testing that names no commit is refused 400 TESTED_HEAD_REQUIRED
// before anything is recorded, from a plugin of any contract.
const testingCompletionContract = 20261201005038

func init() {
	registerEntry(contractEntry{id: testingCompletionContract, slug: "testing-completion"})
}
