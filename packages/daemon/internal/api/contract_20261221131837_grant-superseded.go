package api

// 20261221131837 grant-superseded: `POST /legion/v1/handoff/complete` refuses a completion whose
// grant is of earlier work of a keyed claim, a claim whose agent a step key names and which can work
// a later step of its task: `409 HANDOFF_GRANT_SUPERSEDED`, before any fact, so nothing is recorded
// and no task is queued. A grant carries its claim's work revision at its mint, which moves each
// time the claim is given a task of a phase or a step and each time its work is taken back, as at a
// lost process or a pod's update round, and the route compares it with the claim's. Before this
// entry the old turn's request, or a retry of it, was taken as a completion of the later step the
// same agent works. The refusal's words name the issue and the role and end with
// GrantSupersededInstruction, which the `legion` tool's description carries after the code
// (`grant-superseded.json`): the worker ends its turn without completing, sends that report for no
// later work, and completes a step only from the turn of its own task, whose call mints a fresh
// grant. An unkeyed claim's grant is not compared. `HANDOFF_STALE_ENTRY` keeps its meaning: that
// refusal still queues the current entry's task.
//
// The same release lets a role of the deployment or of the issue's plan, of the type
// implementation, be a task's last implementation step, whose agent does the task's retro. Its
// completion of the retro phase, which a run that started before the retro moved beside the merge
// still has, carries a commit and no verdict, as the implementer's does, and a verdict there is
// refused `VERDICT_ROLE_FORBIDDEN`; every other completion of such a role still reports pass or
// fail. Its report of the retro beside the merge or after the close is read against the retro's
// entry under its own role. No request or answer shape changes, and no value table widens.
const grantSupersededContract = 20261221131837

func init() {
	registerEntry(contractEntry{id: grantSupersededContract, slug: "grant-superseded"})
}
