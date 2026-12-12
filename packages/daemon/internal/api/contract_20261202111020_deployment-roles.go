package api

// 20261202111020 deployment-roles: the state names the role a deployment defines that works an
// issue's running step. An issue whose running step is of such a role stands at a new phase,
// `step`, of `GET /legion/v1/state`'s `phase`, `heldFrom` and a claim view's `pendingTask.phase`,
// and names that role in a new key, `issues.<key>.stepRole`; a stranded claim, a waiting wake and
// a pause stop may name such a role. `GET /legion/v1/issues/{key}/record` serves the same issue
// record with the same two changes. The observed view of the route, `GET
// /legion/v1/state?view=observed` (api.ObservedIssue), carries `issues.<key>.stepRole` too: the
// whole state's value, for an issue at such a role's step or held from one, and absent at every
// other phase. A state event (`notifications.legion.<token>.state`) names the step role as a
// change of the field `stepRole` (stateevent.FieldStepRole), its `old` and `new` the role or null.
// So a move from one step of the deployment to another, which moves no phase, publishes an event
// that names `stepRole` and no phase (record.IssueObservation, which reads the role before the
// write from `issues.observed_step_role`, the column the migration 20261130141611_observed_step_role
// adds). A caller whose contract is below this entry's number is served an issue at step as at
// work, at `implementing`, its hold from step as one from `implementing`, a pending task at step as
// one at `implementing`, no `stepRole` (a plugin before memoryContract reads an issue as a strict
// object and would refuse the whole state over it), and no stranded claim, waiting wake, pause stop
// or worker of a role outside Legion's six (the entry's one band; a plugin before memoryContract
// reads `workers` with a key enumeration of the six), and the daemon logs one line for each claim
// it leaves out, naming the list it left (`leftAClaimOut`); the issue stays in `issues` and in
// `admission.active`. The observed view is read from the state that band shaped (shaping.go's
// observedFor), so such a caller reads an issue at step there as at `implementing` and no
// `stepRole` either. A claim of such a role that registers from a plugin below this entry's number,
// where no relaunch can move the process onto a newer plugin, is answered `409` before its machine
// records the registration, with a refusal that names both numbers and the remedy (claims.go's
// refusedDeploymentRole).
//
// It is one band, which follows strip, though it takes values as well as keys, where a value strip
// follows restore (fieldArrivals.heldBack). The two numbers are one below the entry's number: a
// caller that states its contract is served at that number on both sides, and a pod's reckoning
// for every answer but the agent actions' counts only claims below shapedAnswersContract
// (podContractsFor), so every caller whose strip is below the entry has its restore below it too,
// and no reader that refuses step or a role of the deployment is served one.
const deploymentRolesContract = 20261202111020

func init() {
	registerEntry(contractEntry{
		id: deploymentRolesContract, slug: "deployment-roles",
		bands: []stateNarrowing{
			{contract: deploymentRolesContract, state: withoutDeploymentRoleClaims, issue: withoutDeploymentRoles,
				left: leftDeploymentRoles,
				dropped: "the phase step (served as implementing), the issues' stepRole, and the " +
					"stranded claims, waiting wakes, pause stops and workers of a deployment's roles"},
		},
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "issues.*.phase", values: valuesFrom(deploymentRolesContract, "step")},
			{answer: AnswerState, keyPath: "issues.*.heldFrom", values: valuesFrom(deploymentRolesContract, "step")},
			{answer: AnswerState, keyPath: "issues.*.architect.pendingTask.phase", values: valuesFrom(deploymentRolesContract, "step")},
			{answer: AnswerState, keyPath: "issues.*.workers.*.claim.pendingTask.phase", values: valuesFrom(deploymentRolesContract, "step")},
		},
		openedFields: []openedField{
			{answer: AnswerState, keyPath: "strandedClaims.*.role"},
			{answer: AnswerState, keyPath: "wakesWaiting.*.role"},
			{answer: AnswerState, keyPath: "paused.waitsOn.*.role"},
			{answer: AnswerRegister, keyPath: "role"},
		},
	})
}
