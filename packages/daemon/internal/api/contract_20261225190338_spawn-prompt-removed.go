package api

// 20261225190338 spawn-prompt-removed: `POST /legion/v1/operator/claims` reads nothing from a
// `prompt`. The claim launches on the role prompt the daemon composes, from Legion's role parts,
// the issue's plan and the repository's `.legion/roles`, never on the request's text. A body that
// carries a non-empty one, as a client before this entry sends, spawns as any other does: its answer's body is
// the one a spawn without `prompt` gets, since that client decodes it strictly, and its header
// `Legion-Prompt-Not-Read` says the daemon read nothing from the member; a body whose `prompt` is
// empty carries no header, as a body without the key does, and no other answer carries it. Why: a whole-prompt override of the caller's own was a second source of that prompt
// that no workflow uses. `legion claims spawn` has no `--prompt-file`. No body shape and no other
// route moves, and the API floor does not change: no issue pod sends this request.
const spawnPromptRemovedContract = 20261225190338

func init() {
	registerEntry(contractEntry{id: spawnPromptRemovedContract, slug: "spawn-prompt-removed"})
}
