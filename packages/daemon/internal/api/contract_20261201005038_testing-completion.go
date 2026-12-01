package api

// 20261201005038 testing-completion: a phase completion carries no verdict. A tester's
// completion names the test record, and Dispatch's check states decide the move. A tester
// below this contract may still submit its verdict. The daemon ignores it. Production
// check reports still carry a verdict.
const testingCompletionContract = 20261201005038

func init() {
	registerEntry(contractEntry{id: testingCompletionContract, slug: "testing-completion"})
}
