package api

// 20261224011706 lazy-plugin-relaunch: a new release does not restart a running agent process.
// The daemon serves the process's calls, and sends it ordinary tasks, on the plugin contract the
// process registered.
//
// A task can carry a minimum plugin contract; a production look's task carries one. A process
// registered at or above that minimum takes the task as any other. A process registered below it
// never receives the task: the daemon relaunches the process once onto the current plugin, and
// the new process receives the task. The daemon waits for a running turn to end before it
// relaunches. Where the daemon cannot install a plugin at the minimum, the process keeps running
// and the task waits unsent.
//
// The daemon accepts a registration below a task's minimum, the registration of a process it has
// just launched included, and records the contract that registration states. If the relaunched
// process still registers below the minimum, the daemon does not relaunch it again for that task,
// and the task waits unsent. A process that registers again is not relaunched for that.
//
// `claimsToRefresh` in `GET /legion/v1/state` counts the claims that hold such a task, among
// claims whose process has reported ready (the claim is ready, idle or in a turn). It leaves out a
// claim in a pod update round and a claim whose launch installs no plugin (a Claude Code role in
// a pod). No request or answer changes shape, and DaemonAPIFloor does not move.
const lazyPluginRelaunchContract = 20261224011706

func init() {
	registerEntry(contractEntry{id: lazyPluginRelaunchContract, slug: "lazy-plugin-relaunch"})
}
