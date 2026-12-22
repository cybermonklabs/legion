package api

// 20261222003224 retro-rating-optional: `POST /legion/v1/handoff/complete` refuses no completion
// for a missing or misplaced rating of the plan. The completion that ends a retro in the retro
// phase, and the report of a retro of no phase, after a close or beside the merge, are taken with
// `planRating` and `planReason` or without them: a rated one records its one rating as before, and
// an unrated one ends the retro, passed, with no rating. Every other completion, and a production
// check's report, that carries a rating of the right form is taken as it would be without one, and
// the rating is dropped. The report of a retro after a close takes and ignores a commit, as the
// report of the retro beside the merge already did: the Legion plugin attaches the commit its
// workspace stands on to a completion with no rating (its step path), and the agent cannot take
// that commit away. So three codes no longer occur: `400 PLAN_RATING_REQUIRED`, `400
// PLAN_RATING_UNEXPECTED` and `400 RETRO_COMMIT_UNEXPECTED`. The contract a claim's plugin declared
// decides nothing of the rating any more: 168's rule that a plugin at 168 or later must rate, and
// its constant `api.PlanRatingContract`, are gone. Why: each refusal guarded a case nobody had
// seen, and it cost a retro its completion (dispatch://INFRA-3570, cd-retro-rating). A rating of the
// wrong form is still refused `400 PLAN_RATING_INPUT` on every route before anything is recorded,
// the first rating still stands on a retry (`409 HANDOFF_ALREADY_RECORDED`), and a retro's task
// still asks for a rating with its reason.
//
// No shape moves, so the entry adds no row to a table the daemon serves from: the request and the
// answer keep their schemas, and the codes are values of a refusal's `code`, which no reader
// enumerates. The number moves for the skew. A plugin at this contract or later posts a retro's
// completion with no rating, and a root architect's retro report with no rating, which a daemon
// below it refuses `PLAN_RATING_REQUIRED`, so the boot gate holds the daemon and the plugin to one
// number.
const retroRatingOptionalContract = 20261222003224

func init() {
	registerEntry(contractEntry{id: retroRatingOptionalContract, slug: "retro-rating-optional"})
}
