package api

// 20261222070037 several-merges: a plan may hold several tasks that each merge by themselves (each
// task no task needs, and each task that says it merges), and `POST /legion/v1/plans/register` no
// longer refuses a plan for the number of such tasks. Each such task merges its own pull request,
// with its own retro and merger, and serves its own wait as `tasks[].mergeWait`. The issue's
// `mergeWait` is the wait of its plan's one task that merges by itself, chosen by that task's
// identity and read on that task's own pull request, and is absent where the plan holds several
// such tasks, whose waits are each served on their task (entry 20261204155717 said the one task no
// task needs). A version of the plan that changes whether a task merges is taken whatever the
// task's standing: a task that had passed its steps and is made to merge has its merge owed, and a
// started task keeps the base its pull request started on. No request or answer shape changes, and
// no value table widens.
const severalMergesContract = 20261222070037

func init() {
	registerEntry(contractEntry{id: severalMergesContract, slug: "several-merges"})
}
