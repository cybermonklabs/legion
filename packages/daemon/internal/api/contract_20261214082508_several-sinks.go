package api

// 20261214082508 several-sinks: register_plan takes a plan of several tasks that merge by
// themselves: each task that no task needs, and each task that says `merges`, whether or not
// another task needs it. A task that needs a task that merges by itself starts once that merge is
// on the default branch. For an issue whose plan has several tasks that merge, `mergeWait` is the
// wait of the task of its last merge: the one unfinished task that merges, the last in id order of
// several. Each merge ends its own task, and the issue moves to `verifying` after the last.
const severalSinksContract = 20261214082508

func init() {
	registerEntry(contractEntry{id: severalSinksContract, slug: "several-sinks"})
}
