package api

// 20261129114541 complete-step: the owner of an issue, its own architect, reports a step of its
// own, a step whose key is owner, with a new route, `POST /legion/v1/steps/complete`, the
// architect's `complete_step`. Its request carries `grantId`, `issue`, `step`, `task`, `run` and
// `summary`, each required, and, as a completion of that place carries them, `verdict`, `commit`,
// `handoffId`, `handoffVersion`, `returnTo`, `planRating` and `planReason`. `step` names the step
// by its place in the task, 1 for its first, and 0 for the retro; `task` and `run` name the run
// the report answers as the step's `owner-step` notice names it, its task and its count of starts
// (0 for a run the upgrade opened with no count), since a stopped task can be replaced by a task
// of another id at the same place. A request that lacks `step`, `task` or `run` answers `400
// MISSING_FIELD` and records nothing; `step` and `run` are told present from absent, so `0` names
// the retro and the uncounted run. It answers the empty object every fact route answers, so the
// entry adds the route to that answer's row (answerRoutes). It refuses a grant that is not an
// architect's `403 ARCHITECT_REQUIRED`, and an architect's grant of any claim but the issue's own
// architect `403 NOT_THE_OWNER`, a step that does not run now or whose agent is not the owner, and
// a run that is not the step's open run, `409 OWNER_STEP_NOT_RUNNING`, a step or a run below 0 `400
// INVALID_STEP` and `400 INVALID_RUN`, a `commit` that is not 40 lower-case hexadecimal characters,
// as GitHub spells a head, `400 INVALID_COMMIT`, and otherwise as the completion route refuses a
// report of that place: a review step the owner does reports the verdict `pass` or `fail` with the
// commit it read (`400 STEP_VERDICT_REQUIRED`, `400 MISSING_FIELD`), since no review on GitHub
// decides it. The owner's acceptance `acceptance:owner`, of a run with plan rows and of a run with
// none (whose step is 5, the place of the default steps' acceptance), passes as its sign-off and
// fails as a move back, naming the run the report named. Every other report is the completion of
// the place's role, keyed by the run it names and what it reports, so the same report sent again
// once the daemon took it answers, where its run stays open, `409 HANDOFF_ALREADY_RECORDED` and
// records nothing, as a worker's completion sent again does; where the report ended its run, the
// repeat names a run that is not open and is refused `409 OWNER_STEP_NOT_RUNNING`. Why: a step whose key is owner, whatever its role, is done by the
// owner, so no worker's completion ends it, and the notice that tells it names the run, so the
// report of a run that ended changes nothing; the daemon records the commit and compares it, as
// spelled, with the heads a merge forward names, so a commit of another spelling would pass a
// comparison it should fail. No plugin below this entry calls the route: the plugin's
// `complete_step` ships with it. No other route, request or answer moves.
//
// completeStepContract is this entry's id, never a contract number: each build numbers the entry
// by its place in main's merge order (entryNumber).
const completeStepContract = 20261129114541

func init() {
	registerEntry(contractEntry{
		id: completeStepContract, slug: "complete-step",
		answerRoutes: []answerRoutes{{answer: AnswerEmptyObject, routes: []string{"POST /legion/v1/steps/complete"}}},
	})
}
