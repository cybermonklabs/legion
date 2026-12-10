package api

// 20261206233948 key-roles: the steps of one key run on its stored agent's one claim and
// session across roles, in a plan of one task or several. Each start gives that claim its
// step's role, prompt and GitHub App after the credential wait. A return resumes the same
// claim's session; an unkeyed step keeps its own agent. Existing runs keep their recorded
// workers. register_plan and default_steps already admit cross-role keys on this base;
// this entry records their execution change, not a removed refusal. No route, request,
// answer shape or enumerated field changes, so the entry adds no table row.
const keyRolesContract = 20261206233948

func init() {
	registerEntry(contractEntry{id: keyRolesContract, slug: "key-roles"})
}
