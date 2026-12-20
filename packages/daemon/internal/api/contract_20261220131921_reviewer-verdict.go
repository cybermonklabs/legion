package api

// 20261220131921 reviewer-verdict: `POST /legion/v1/handoff/complete` takes the verdict `pass` or
// `fail` from the reviewer, on any task, as it takes one from the tester: a reviewer's completion
// may name either, or none. A client before this entry sends none and is taken as before. Any
// other verdict of a reviewer, a check report's `pending` among them, is refused
// `400 VERDICT_ROLE_FORBIDDEN`, the code that refused every reviewer's verdict before this entry,
// and that refusal's words, `only a tester, a role of the deployment or a role of the issue's plan
// reports a verdict` since the entry 20261205154217 plan-roles, now read `only a tester, a
// reviewer, a role of the deployment or a role of the issue's plan reports a verdict, pass or
// fail`. A reviewer's completion whose verdict is `pass` and that names `failedTasks` contradicts
// itself and is refused `409 FAILED_TASKS_NEED_FAILURE`, as a tester's is; it needs a verdict, which
// no client before this entry sends, so no call taken before this entry is refused. A reviewer's
// completion that names `returnTo` is refused `400 RETURN_TO_NEEDS_FAIL` in the same words with the
// verdict `fail` as with none, since the workflow core returns no reviewed task to a step a report
// names.
//
// The workflow core reads the reviewer's verdict today only where GitHub does not decide the round:
// the task's own work is already on main, or every input the step attests is. There the report of
// the step's agent alone decides the round (INFRA-3570 spec v135, "Work on main"): a pass records
// nothing and the task moves on, and a fail records one defect of the issue naming each failed task,
// which the issue's next change carries, and the task moves on with the reviewer's run ended
// failed. On every other task the round stays GitHub's for now, and the reviewer's verdict is
// recorded with its report and changes nothing; INFRA-3570 plan task p-mc-review-pass widens the
// core's read on this same contract. A started worker's task names a reviewer's verdict
// `Reviewer's verdict: <verdict>.`, no longer the tester's. No answer shape changes, and no value
// table widens.
const reviewerVerdictContract = 20261220131921

func init() {
	registerEntry(contractEntry{id: reviewerVerdictContract, slug: "reviewer-verdict"})
}
