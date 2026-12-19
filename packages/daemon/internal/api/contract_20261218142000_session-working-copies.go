package api

// 20261218142000 session-working-copies: each agent session works in a working copy of its own. The
// daemon tells every issue role LEGION_AGENT, the name its claim token ends in, and opens every
// phase task with `legion working-copy --branch <branch>`, the issue's own branch included, which
// makes that session's copy, `<key>[.<part>].agent.<agent>` beside the issue's workspace; every
// task of a next change carries `--base` and `--merged-head`. The worker image must carry a
// `legion` and plugins of this entry or above, which read LEGION_AGENT, and a pod made below it
// tells no role its agent: a start of a phase task waits for the pod's update round
// (sandbox.Contracts.BelowWorkingCopy).
// The task-dirs fixture names its agent. No route, key or table row moves.
const sessionWorkingCopiesContract = 20261218142000

// DaemonAPISessionWorkingCopies is the number this build gives the session-working-copies entry:
// the first contract whose issue pods tell each role its agent session and whose `legion` makes
// that session's own working copies. Each issue pod records the contract of the daemon that made it
// (`internal/runtime/sandbox`'s `contractAnnotation`), and every start of a phase task waits for a
// live pod recorded below this number, or recording none (`sandbox.Contracts.BelowWorkingCopy`).
func DaemonAPISessionWorkingCopies() int { return entryNumber(sessionWorkingCopiesContract) }

func init() {
	registerEntry(contractEntry{id: sessionWorkingCopiesContract, slug: "session-working-copies"})
}
