package api

// 20261210161507 returns-together: on a run that selects task attestation, a testing or review step
// of a task that implements none reports at the head it read. `POST /legion/v1/handoff/complete` of
// such a step, once its task joined its inputs, is no longer refused `409 ATTESTATION_INPUT_RUNNING`
// or `409 ATTESTATION_OLD_HEAD` because an input it read returned or passed again since: the report
// is taken at the heads that join read, and a pass there covers those heads alone, so the step
// reads again on what changed; a person's request for changes on such a review step returns each
// input its report failed there, even where that input passed its last implementation step at a
// new head since. A failure of an input whose earlier return's rework stands at or before its last
// implementation step starts no second return and counts none: the agent of the step doing that
// rework is told the report on its role topic, once. A failure of an input whose rework passed its
// last implementation step again since, while the input runs a later step, returns the input again
// to that step with the report, and counts one more return; a run of that later step whose own
// pass of the input went stale, as a pass of the head the rework replaced did, ends at that return
// as a run again for a stale pass ends, and its later report is refused `409 RERUN_ENDED`. Where a
// step of a failed input runs again for a stale pass at the head the failure read, and its agent
// has started that run, the input's return waits for that run's report: a failure of that run
// returns the input once, to the last implementation step before that step, with every report, and
// a pass of it returns the input to its last implementation step with the held report; a run its
// agent has not started, or one at another head, holds nothing and ends at the return as before,
// and where a return at another head ends a run that held failures, each of them shares that
// return's rework, its report told once on the role topic of the rework's agent. A merge forward
// that lands on the head such a run reads up to while it holds failures returns the input first,
// once, with every held report. An owner's stop of the input ends such a run and withdraws none of
// the failures it held: the start of the input's first step, when it starts again, carries each
// with its report, once. The agent of a run a return ends, and the `409 RERUN_ENDED` refusal of its
// later report, say when the step runs again: in its place once the rework passes the
// implementation step before it, where the return lands before the step, and once the task's last
// step passes again, where it lands after the step. No request or response field, table or value
// set changes.
const returnsTogetherContract = 20261210161507

func init() {
	registerEntry(contractEntry{id: returnsTogetherContract, slug: "returns-together"})
}
