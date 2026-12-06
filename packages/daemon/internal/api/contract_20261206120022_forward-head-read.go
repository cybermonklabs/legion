package api

// 20261206120022 forward-head-read: every new pull-request head in merging gets
// a durable Git decision. Only an exact automatic merge of the previous head
// and a commit held by the default branch needs no new read. Other heads need
// the review App's exact-head approval from the reviewer's registered session.
// The read runs without a phase or review round, including a task with no review
// step. Reports and repository writers cannot replace that approval.
// No HTTP shape changes and no table served by the API gains a row. Earlier
// clients keep reading the existing phase and step records. The new optional
// pull_requests.merge_forward.read JSON member is internal durable state.
const forwardHeadReadContract = 20261206120022

func init() {
	registerEntry(contractEntry{id: forwardHeadReadContract, slug: "forward-head-read"})
}
