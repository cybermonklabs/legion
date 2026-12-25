package api

// 20261225092137 task-form-plans-no-design-gate: `POST /legion/v1/plans/register` (`register_plan`)
// takes the plan's task form in its request and reads no Dispatch document. The request gains
// `tasks`, at least one, each task's `id`, `role` and `needs` and, where the plan's block names
// them, its `type`, `agent`, `model`, `attests`, `workspace`, `merges` and `pullRequest`, and
// `roles`, each role a `plan_role` block of the plan defines with its `name`, `type`, `model` and
// `prompt`; a request without tasks is `400 INVALID_TASKS`. The daemon resolves each task's type
// and model and selects the task form in Dispatch with the document's id and version, and Dispatch
// refuses a task that differs from the same task's block in its copy of that version, naming the
// task, the field, both values and the version, which register_plan answers `409 PLAN_REFUSED`.
// Each task of the answer carries `role`, `agent` and `model`, and no longer `steps` or `running`.
// A caller below this entry is served each task with `steps` holding its role and without `role`,
// `agent` and `model`, and, at or above running-step, a task whose attempt Dispatch shows running
// with `running` naming step 1 and its role (shaping.go's AnswerPlanRegister case, `withStepForm`),
// the shape its reader requires; placedByPod places that caller by its pod. `POST /legion/v1/gates/register`
// (`register_gate`) is removed and answers `410 ROUTE_REMOVED`, and the daemon serves no
// design-gate state:
//   - `GET /legion/v1/state` and the issue record serve no `designGate` and no `gatedSteps` of an
//     issue, its `closeWait` no `unapproved` and its `waitingOn` no `gateVersion` or `artifactId`;
//   - `waitingOn.kind` is never `gate`, `waitingOn.answeredBy` never `approved`,
//     `changes_requested` or `version`, an `admission.held` reason never `design_gate` and an
//     `architectStalls` entry never `slow-before-gate`;
//   - `settings` serves no `gates`, and the loader refuses a legion.yaml that sets `gates`;
//   - the controller secret serves no `designGateSteps`.
//
// No stand-in serves `designGate`, `gatedSteps`, `unapproved`, `gateVersion` or `artifactId` to a
// caller below the entry. Each was omitted where it was empty, and a deployment whose gate held no
// step served every one of them absent to every reader at every contract below the entry, so no
// reader requires them; a stand-in would have to invent a gate's document and versions, and the
// reader refuses an empty `artifactId` or a version of 0. No live answer has the `gate` wait kind,
// so nothing carries `waitingOn.gateVersion` or `waitingOn.artifactId`. The entry's test rows name
// these key paths (leftKeyPaths), so the shape gate reads their absence below the entry as this
// removal. `settings.gates` and `designGateSteps` were always served, and neither gets a stand-in:
// no plugin reads `settings.gates`, and only the same build's `legion controller start` read
// `designGateSteps`. The enumerated rows keep the values no answer carries now: an entry adds rows
// and values and removes none, and a reader is never served a value it does not know.
//
// taskFormPlansNoDesignGateContract is the entry's id: a caller whose contract is below the entry's
// number (entryNumber) is served register_plan's answer with each task's role as its one step.
const taskFormPlansNoDesignGateContract = 20261225092137

func init() {
	registerEntry(contractEntry{
		id: taskFormPlansNoDesignGateContract, slug: "task-form-plans-no-design-gate",
		removedRoutes: map[string]int{"POST /legion/v1/gates/register": taskFormPlansNoDesignGateContract},
	})
}
