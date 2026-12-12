package api

// 20261211010704 deployment-role-completion: ports the deployment-role completion rule to
// POST /legion/v1/handoff/complete. A deployment role completes its step with the verdict pass
// or fail and the commit it read, and no handoff record. A missing commit is 400 MISSING_FIELD;
// a missing or other verdict is 400 STEP_VERDICT_REQUIRED. Naming a handoff record is
// 409 HANDOFF_RECORD_MISMATCH. A fail may name returnTo, the earlier step its task returns to,
// under the existing return rule.
//
// The daemon chooses the completing claim's latest open run, or its latest run if none is open,
// within the issue's current generation. Its immutable role decides these rules when nonempty;
// otherwise the grant's role applies, including when no run exists. So a keyed claim's builtin
// grant may report a deployment role's run, but its deployment-role grant cannot report a verdict
// for a builtin reviewer or implementer run. Builtin roles other than tester remain refused
// 400 VERDICT_ROLE_FORBIDDEN; its message reads "only a tester or a role of the deployment
// reports a verdict". The tester's pass-or-fail requirement is unchanged.
//
// The workflow already advances a deployment role's step on pass and returns its work on fail;
// this route must admit that report for the step to finish. The run, generation, entry, worker
// and attestation fences, including late-report handling, are unchanged. No route, request or
// answer shape or enumerated field changes, so the entry adds no table row.
//
// A daemon without this rule refuses a deployment role's verdict with 400 VERDICT_ROLE_FORBIDDEN
// without completing the step. Upgrade the daemon before relying on this path. Before a downgrade,
// finish compatible outstanding steps, or stop and replan them. There is no wire shape migration.
const deploymentRoleCompletionContract = 20261211010704

func init() {
	registerEntry(contractEntry{id: deploymentRoleCompletionContract, slug: "deployment-role-completion"})
}
