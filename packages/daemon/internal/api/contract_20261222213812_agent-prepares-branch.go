package api

// 20261222213812 agent-prepares-branch: the daemon no longer creates or resets an issue branch.
// A branch creation or reset failure belongs to the agent's command, not the issue record, so
// GET /legion/v1/state and GET /legion/v1/issues/{key}/record omit the optional branchRefused
// field. Historical state fixtures retain the field for their original contract. The handoff
// route no longer refuses a pull request based on a branch chosen by the daemon.
const agentPreparesBranchContract = 20261222213812

func init() {
	registerEntry(contractEntry{
		id: agentPreparesBranchContract, slug: "agent-prepares-branch",
		standIns: []standIn{{contract: agentPreparesBranchContract, issue: withLegacyBranchRefusal}},
	})
}

func withLegacyBranchRefusal(issue Issue) Issue {
	issue.branchRefusedForCaller = true
	return issue
}
