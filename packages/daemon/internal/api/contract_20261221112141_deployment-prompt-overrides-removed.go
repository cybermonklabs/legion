package api

// 20261221112141 deployment-prompt-overrides-removed: `GET /legion/v1/state` (both full and
// observed views) and new state stream boot events omit `settings.role_prompt_files`. The loader
// reads no value from that setting and warns of it; repository role files and plan role blocks
// supply the role text instead.
// The key was already optional, so no older contract restores it and the API floor does not
// change. Stored boot events are not rewritten.
const deploymentPromptOverridesRemovedContract = 20261221112141

func init() {
	registerEntry(contractEntry{id: deploymentPromptOverridesRemovedContract, slug: "deployment-prompt-overrides-removed"})
}
