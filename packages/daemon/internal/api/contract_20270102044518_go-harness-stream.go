package api

// 20270102044518 go-harness-stream: the worker stream's lines of the Go harness, which is its own
// launcher and holds one connection to the daemon for each claim that it serves. Its
// `launcher_hello` names the claim (`claim`), offers all four of `harnessRegister`, `harnessState`,
// `workspaceRelease` and `executorRetire`, runs only the agent program `go-harness`, and carries
// no token, pod UID, sandbox or role (`shimwire.LauncherHello.ValidateEnrolled`, which reads an empty
// value as none; the encoder writes none of those keys). Before its ack
// the daemon sends `launcher_harness_challenge{proofURL}`, the broker's enrolment route for the
// claim and a nonce from the connection's TLS exporter, and the harness answers
// `launcher_harness_proof{proof}`. `launcher_hello_ack` carries `agentRuns:true` and gains the same
// four switches. On such a
// link: `launcher_register{id, generation, session, pluginContract}` is answered with
// `launcher_register_answer`, the register answer of `POST /legion/v1/claims/register` with no
// boot token: a worker's carries the claim token, tree, issue, role, generation, secret and a
// promptAgents array, and a controller's, as on that route, names no tree, issue or promptAgents;
// `launcher_harness_state` (the whole `sessions` array, never absent or null, of
// the sessions that keep their identity or hold a workspace, each with its session and a required
// `keepIdentity`, and optionally its parent and its workspace) with `launcher_harness_state_answer`;
// `launcher_workspace_release` (opId
// `launch-stop:<run>:<launch>`) with `launcher_workspace_release_answer`; and
// `launcher_executor_retire` (opId `executor-end:<incarnation>`) with
// `launcher_executor_retire_answer`, each answer with an opId of its own kind and, as part 8's table
// says, an optional `workspaceRevision` (release) and `reason`. A `launcher_start`
// to the harness carries no secret and no command: no argv, env, GitHub credential, provider env
// directory, tool servers, resume session ID, executable, beside commands, plugin directories or
// skill installer, and of files only the role text, `system-prompt.md`
// (`shimwire.LauncherStart.ValidateEnrolledHarness`). The agent order gains
// `executor{podUid, hostRef}`, the issue pod whose executor runs the session's tools, which only
// a `go-harness` order may carry.
//
// The floor does not rise: no daemon of this release takes an enrolled hello or starts a
// `go-harness` order (the worker backend `legion` is refused at load), and a pod launcher's
// hello, frames and environment are unchanged. A pod launcher's hello that names a claim or one
// of the four offers, and a pod launcher's start order for `go-harness`, are refused. No HTTP
// shape moves.
const goHarnessStreamContract = 20270102044518

func init() {
	registerEntry(contractEntry{id: goHarnessStreamContract, slug: "go-harness-stream"})
}
