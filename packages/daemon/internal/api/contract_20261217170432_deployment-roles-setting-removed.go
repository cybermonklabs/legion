package api

// 20261217170432 deployment-roles-setting-removed: `GET /legion/v1/state` serves `settings` with
// no `roles` key, since the daemon reads no `roles` setting: a role comes from the plan of an
// issue (its plan_role blocks) and a repository's role files (.legion/roles/<role>.md), and the
// loader refuses a legion.yaml that still sets `roles`, naming what replaced it. The key was
// absent already for every deployment that defined no role of its own, so a reader of any
// contract reads its absence as it always has, and no band restores it. The same release tells
// an owner's launch Legion's five roles of a step and each role its repository's role files
// define in its addressing (daemon.DeploymentRolesFragment), and no role of the deployment, and
// every launch's role identities (runtime.RoleIdentitiesVariable) name Legion's six alone. No pod
// made by an earlier daemon breaks under this one, so DaemonAPIFloor does not move.
//
// The answers that named a role of the deployment change their words, and none changes its code
// or status. `POST /legion/v1/operator/claims` refuses every role but Legion's six with `role "X"
// is not one the operator spawns (architect, planner, implementer, tester, reviewer, merger)`,
// where it refused a name outside the role grammar with `role "X" is not one of …` and a role no
// deployment defined with `role "X" is not a spawnable role; deployment-defined roles: …`. The
// `INVALID_ROLE` refusal of the controller's agent actions lists the roles ending `, or a role of
// the issue's plan`, where it ended `, or a role of this deployment`. `VERDICT_ROLE_FORBIDDEN`
// reads `only a tester or a role of the issue's plan reports a verdict`, where it read `only a
// tester, a role of the deployment or a role of the issue's plan reports a verdict`. The
// `lastError` of a start that waits on its pod and the controller's `pod-wait-held` notice say
// the pod was made or built `before the issue's plan named <role>`, where they said `before the
// deployment defined <role>`. `POST /legion/v1/claims/compact` and
// `POST /legion/v1/operator/claims/{token}/compact` no longer answer 500 `RECORD_UNAVAILABLE` for
// a read of the harness a claim's role runs on: that harness is the configuration's alone, and
// nothing is read for it.
//
// `POST /legion/v1/plans/register` (register_plan) judges a plan's own causes before it reads any
// role file, and takes a step whose role neither Legion nor the plan defines where the issue's
// repository defines it in a role file, `.legion/roles/<role>.md`, listed once and read at one
// commit of its default branch, and records that role with the plan as a role the plan defines; a
// file that defines no role, such as one of more than 64 KiB, one that is not UTF-8 text with no
// NUL byte or one whose front matter's type is missing, empty or outside the role grammar, is a
// `409 PLAN_REFUSED`
// reason naming the file, the commit and what is wrong, answered with the plan's other reasons and
// bounded as they are (`Legion leaves out <n> more of the role files of the issue's repository that
// define no role: this answer names the first 20.`), a read of the file that fails is
// `502 REPOSITORY_READ_FAILED`, and the reason for a step whose role nobody defines reads `step <n>
// of task <id> names the role <role>, which neither Legion, the plan nor the repository's
// .legion/roles defines.`, where it read `… which neither the deployment nor the plan defines.`. A
// later version keeps the definition the plan in force records for a role a file defined, and
// reads the file again only for a version whose plan in force holds no role of that name from a role file. A
// role's type is a label: a block's or a file's is refused only outside the record's form, as
// before. A project's `default_steps` naming a role none of Legion's is refused at load with `…
// which is none of the roles of Legion's a project's default steps may name (planner, implementer,
// tester, reviewer, acceptance).`.
const deploymentRolesSettingRemovedContract = 20261217170432

func init() {
	registerEntry(contractEntry{id: deploymentRolesSettingRemovedContract, slug: "deployment-roles-setting-removed"})
}
