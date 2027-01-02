package api

// 20270102070300 project-move: the operator's routes carry the project's move off the Agent Sandbox
// runtime onto actors. `POST /legion/v1/operator/project/release` takes `move` in its body
// (api.ProjectReleaseRequest): after the release stops an issue pod's claims, and before it deletes
// the pod, the daemon pushes or rescues the work GitHub lacks from the running pod's disk and keeps a
// sandbox_moves record of it; a pod whose save fails, or whose disk holds a saved report with no
// answer, is left with its reason on its line, whose `outcome` and `reason` keep their words. A dry
// run with `move` reads no disk and answers as one without it. A daemon that cannot move (no Agent
// Sandbox runtime) answers 409 and starts nothing. `GET /legion/v1/operator/project/move` answers
// api.ProjectMoveResponse: `records` (each old Sandbox's `name`, `uid`, `kind`, `issue`, `phase`,
// `held`, `outcome`, `session` and the whole `record`), `listed` (each Sandbox of the project the old
// cluster still lists: `name`, `uid`, `kind`, `issue`), `faults` and `depends`; 409 on a daemon that
// runs neither the Agent Sandbox runtime nor the actor runtime with `runtime.actors.move_from`. Both
// routes answer the `legion` command, which is built from the daemon's own commit (`legion project
// release --move` and `legion project move`), so neither body is a row of answers.go's Answers, as
// the release's are none. No plugin route, answer key or enumerated value moves.
const projectMoveContract = 20270102070300

func init() {
	registerEntry(contractEntry{id: projectMoveContract, slug: "project-move"})
}
