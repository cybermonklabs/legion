package api

// 20261210135905 rerun-ended: on a run that selects task attestation, a task that implements and
// whose last step passed has passed its own steps while a step of it runs again for a pass a later
// commit of its work made stale: each task that needs it starts then, beside that rerun, joins the
// heads its last step passed at, and its steps' reports of it are taken, while it is not done and
// does not merge before each stale step passed again. A failure of it by a step of another task
// that attests it returns it as it returns a task that passed, to its last implementation step with
// that step's report, and that return ends each run of its steps that runs again for a stale pass
// and has not reported, whether its agent started it or its start still waits at its claim, as a
// stop ends a step: the run's step record ends stopped, returning nowhere; its agent keeps its
// process and its session and is told, on its role topic, that the run ended and why; a start of
// the run still queued at its claim is dropped unsent; and the step keeps the pass it had, so it
// runs again at the head that holds the rework: in its place once the rework passes the
// implementation step before it, where the return lands before the step, and once the task's last
// step passed again, where it lands after the step, as the agent's message and the refusal say.
// `POST /legion/v1/handoff/complete` of such an ended run is refused `409 RERUN_ENDED`, whatever
// step its task stands at, recording nothing and moving nothing; the handoff record it names counts
// as used, so the step's next run writes a handoff of its own. No request or response field, table
// or value set changes, and every client that reads a refusal's code reads this one.
const rerunEndedContract = 20261210135905

func init() {
	registerEntry(contractEntry{id: rerunEndedContract, slug: "rerun-ended"})
}
