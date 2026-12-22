package api

// 20261222001353 unverified-task-refs: register_plan takes a version that re-adds a task even if
// GitHub cannot verify its previous ref. The answer names each such ref on the task in
// `unverifiedRefs` until the branch preparation verifies retention. A client below this entry
// receives the plan without that key. A registration that finds unkept work still refuses it.
const unverifiedTaskRefsContract = 20261222001353

func init() {
	registerEntry(contractEntry{id: unverifiedTaskRefsContract, slug: "unverified-task-refs"})
}
