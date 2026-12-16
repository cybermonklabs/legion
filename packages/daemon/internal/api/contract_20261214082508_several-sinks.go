package api

// 20261214082508 several-sinks: register_plan takes a plan of several tasks that no task needs,
// each of which merges by itself, and refuses `merges` on a task another task needs with the
// reason `task <id> says merges, and task <id> needs it.`. For an issue whose plan has several
// tasks that merge, `mergeWait` is the wait of the task of its last merge: the one unfinished task
// that merges, the last in id order of several. Each merge ends its own task, and the issue moves
// to `verifying` after the last.
const severalSinksContract = 20261214082508

func init() {
	registerEntry(contractEntry{id: severalSinksContract, slug: "several-sinks"})
}
