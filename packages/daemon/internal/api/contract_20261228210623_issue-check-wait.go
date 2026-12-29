package api

// 20261228210623 issue-check-wait: An issue architect can declare a wait for
// an exact protected merge's pending check with check and head. Dispatch retains the wait.
const issueCheckWaitContract = 20261228210623

func init() {
	registerEntry(contractEntry{id: issueCheckWaitContract, slug: "issue-check-wait"})
}
