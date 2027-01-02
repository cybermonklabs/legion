package api

// 20270102103412 task-send-keys-removed: the daemon sends no task to an agent and counts no failed sends and
// no turns that ended in a provider error, so a claim in the state loses `pendingTask`,
// `providerErrorRun` and the counts `promptFailures` and `promptRetires` of its failure record, an
// operator's claim loses `pending` and the same two counts, and `settings` loses
// `prompt_failure_limit` and `prompt_retire_limit`. legion.yaml may still hold the two settings: the
// daemon warns once that each changes nothing.
const taskSendKeysRemovedContract = 20270102103412

func init() {
	registerEntry(contractEntry{id: taskSendKeysRemovedContract, slug: "task-send-keys-removed"})
}
