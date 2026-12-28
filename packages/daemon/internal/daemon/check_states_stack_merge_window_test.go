//go:build e2e

package daemon

const statesMergeWindowStack = "merge-window"
const statesWindowCIJob = "ci"

func init() {
	registerStatesStack(statesMergeWindowStack, startStatesMergeWindow)
}

func startStatesMergeWindow(r *statesProof) {
	legion := &rankWindow{t: r.t, repo: "acme/legion"}
	legion.origin()
	infra := &rankWindow{t: r.t, repo: "acme/infra", server: legion.server}
	infra.origin()
	legion.github = newRankWindowGitHub(r.t, legion.repo, legion.base)
	infra.github = newRankWindowGitHub(r.t, infra.repo, infra.base)
	infra.github.repoID = 2
	legion.github.requiredCheck = statesWindowCIJob
	infra.github.requiredCheck = statesWindowCIJob
	legion.github.others = []*rankWindowGitHub{infra.github}
	r.github.window = legion.github
	worker := legion.startWorker()
	r.windows = map[string]*rankWindow{"acme/legion": legion, "acme/infra": infra}
	r.dispatchEnv = append(r.dispatchEnv,
		"DISPATCH_APP_ID=1",
		"DISPATCH_MERGE_WINDOW_REPOS=acme/legion,acme/infra",
		"DISPATCH_MERGE_WINDOW_WORKER_URL="+worker,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=1s",
		"DISPATCH_MERGE_BOT_MODES=acme/legion=print,acme/infra=print",
		"DISPATCH_MERGE_BOT_GROUP_SIZES=acme/legion=4,acme/infra=4",
		"DISPATCH_TEST_MERGE_BOT_FAST=1",
	)
}

func legionPlanted60() {
	x := 60
	x = x // planted 60
	_ = x
}
