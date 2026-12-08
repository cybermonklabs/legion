package api

// 20261203065507 role-at-two-steps: register_plan takes a task that names a role at
// two steps of one key, such as implementer:a reviewer implementer:a. Both steps
// run as one agent in one claim and session. Each keeps its own phases row and report;
// later tasks name each earlier report. Completion keys include the repeated role's
// step place, and the entry fence refuses another step's turn HANDOFF_STALE_ENTRY.
// No response shape changes and this entry adds no table row. A rollback must settle
// repeated-role plans and self-pair hook prompts first (docs/kubernetes.md).
const roleAtTwoStepsContract = 20261203065507

func init() {
	registerEntry(contractEntry{id: roleAtTwoStepsContract, slug: "role-at-two-steps"})
}
