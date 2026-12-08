package api

// 20261206223543 second-agent: register_plan also takes a role at repeated steps
// of distinct agents: implementer reviewer implementer gives step 3 implementer-2,
// on its own claim and session. Two distinct keys also give two agents. The old
// roleTwice refusal is removed; every other base plan refusal stays. No request,
// response, route or enumerated field changes, so this entry adds no table row.
// Rollback first settles each repeated-role plan (docs/kubernetes.md).
const secondAgentContract = 20261206223543

func init() {
	registerEntry(contractEntry{id: secondAgentContract, slug: "second-agent"})
}
