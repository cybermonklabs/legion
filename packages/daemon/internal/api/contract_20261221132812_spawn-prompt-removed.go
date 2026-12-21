package api

// 20261221132812 spawn-prompt-removed: `POST /legion/v1/operator/claims` takes no `prompt`. A body
// that carries one is refused `400` (`invalid request body: json: unknown field "prompt"`), and the
// request stores no claim and launches nothing. Why: the daemon composes every claim's role prompt
// at its launch, from Legion's role parts, the issue's plan and the repository's `.legion/roles`,
// and a whole-prompt override of the caller's own is a second source of that prompt that no
// workflow uses. `legion claims spawn` has no `--prompt-file`, and refuses it as a usage error that
// names the composed prompt. No answer and no other route moves, and the API floor does not change:
// no issue pod sends this request.
const spawnPromptRemovedContract = 20261221132812

func init() {
	registerEntry(contractEntry{id: spawnPromptRemovedContract, slug: "spawn-prompt-removed"})
}
