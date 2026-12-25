package api

// 20261221120732 warm-pool-adoption: warm pods of a virtual workspace's shape, which a new issue
// adopts (`runtime.kubernetes.sandbox.virtual.warm_pool`, sandbox's warmpool.go). A warm pod's
// launcher runs `legion launcher --pool` in the roles-dir form with no role's token: it says hello
// with the pod's own pool token and `pool: true` and no role (`shimwire.LauncherHello.Pool`), and
// waits for the daemon's `launcher_adopt` (`shimwire.LauncherAdopt`), which names the issue, its
// repository, default branch and workspace, the `workspace-init provision` command and environment
// the launcher runs as its child, the git cache's token and CA, and each role's launcher token and
// gh files. The launcher writes them where an issue pod's Secret volumes would project them, runs
// the provision once, then serves each role's connection as before, and answers
// `launcher_adopt_result` (`shimwire.LauncherAdoptResult`). The daemon sends the adoption again on
// the same connection whenever the issue's secrets change, and the launcher refuses an adoption of
// another issue, writing nothing. A warm pod carries `legion.dev/pool: guest` and no tree or issue
// label until its adoption, which patches `legion.dev/issue` alone onto its Sandbox, its pod
// template and its pod.
//
// The floor does not rise: a deployment that names no warm pool makes no warm pod, and every other
// pod's command lines, frames and environment are unchanged. An older launcher refuses `--pool`,
// so a daemon of this release must never render a warm pod into an image that predates it: the
// image probe pairs a daemon with an image by their daemon API contract (`runtime/sandbox/probe.go`).
// An older daemon refuses a pool hello (it carries no role) and closes the connection on
// `launcher_adopt_result`, so a warm pod made by this release waits unadopted under an older
// daemon until it is deleted; it holds no issue's data. No shape the plugin parses moves.
const warmPoolAdoptionContract = 20261221120732

func init() {
	registerEntry(contractEntry{id: warmPoolAdoptionContract, slug: "warm-pool-adoption"})
}
