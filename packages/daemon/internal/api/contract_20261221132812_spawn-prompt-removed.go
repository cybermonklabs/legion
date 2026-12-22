package api

// 20261221132812 spawn-prompt-removed: `POST /legion/v1/operator/claims` reads nothing from a
// `prompt`. The claim launches on the role prompt the daemon composes, from Legion's role parts,
// the issue's plan and the repository's `.legion/roles`, never on the request's text. A body that
// carries one, as a client before this entry sends, spawns as any other does: its answer's body is
// the one a spawn without `prompt` gets, since that client decodes it strictly, and its header
// `Legion-Prompt-Not-Read` says the daemon read nothing from the member; no other answer carries
// that header. Why: a whole-prompt override of the caller's own was a second source of that prompt
// that no workflow uses. `legion claims spawn` has no `--prompt-file`, and refuses it as a usage
// error that names the composed prompt. No body shape and no other route moves, and the API floor
// does not change: no issue pod sends this request.
const spawnPromptRemovedContract = 20261221132812

func init() {
	registerEntry(contractEntry{id: spawnPromptRemovedContract, slug: "spawn-prompt-removed"})
}
