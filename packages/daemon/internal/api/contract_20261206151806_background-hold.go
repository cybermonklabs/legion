package api

// 20261206151806 background-hold: the pending task of each claim view of `GET /legion/v1/state`
// and of `GET /legion/v1/issues/{key}/record`, the architect's and each worker's, gains
// `backgroundHold`, `{role?, kinds?, since}` (`api.BackgroundHoldView`, read from
// supervise.Delivery.BackgroundHold): the running background work a claim of the issue reported,
// the held claim's own work among them, which holds the task's send until that work finishes or
// stops and the holder's turn ends. `role` is the holder's agent name, the name its claim
// token ends in (claim.Token.Cut), such as `implementer-2`, not the role of the step that agent
// runs now, since an agent surface names a claim by that name under the issue and never by its
// token; `kinds` is the sorted set of the known kinds the holder's report named, absent where
// it named none; and `since` is the time of the report that opened the hold. The key is absent
// for a task no such work holds, so it leaves the task when the hold ends, though the task stays
// pending for another reason; the short wait for a turn's missing activity report records no hold
// and carries none. The holder's launch generation, the episode's identity and whether the
// holder's notice is queued are on no agent surface. Why: the daemon logged such a hold once and
// served it nowhere a role reads, so a held claim, and the architect reading its record, could not
// tell a task waiting on reported background work from one waiting on anything else, and
// `read_record` and `read_state` hand on only what the route serves. A caller whose contract (the
// one it states, else its pod's) is below this entry is served every claim view's pending task
// without `backgroundHold` on both routes, each other field of the task as the source holds it
// (the entry's band, withoutBackgroundHold), since a reader of an older contract parses the claim
// view with a strict schema and would refuse the whole body for a key it does not name. The entry
// adds one enumerated field, the hold's `kinds`, at the architect's and at each worker's claim
// view (`issues.*.architect.pendingTask.backgroundHold.kinds.*` and
// `issues.*.workers.*.claim.pendingTask.backgroundHold.kinds.*` of the state, and the record's
// two, which withIssueRecordRows takes from them), its three words recorded whole at this entry,
// so no value of it is served down. `packages/contracts/src/legion-api.ts` mirrors the key on
// `legionPendingTaskView`, optional, each member optional and `kinds` a list of a `z.enum` of the
// three words. The operator routes' pending task (`api.DeliveryView`) carries the same three facts
// and the episode (`api.DeliveryBackgroundHoldView`); no plugin calls those routes, so no band
// serves them down. No route, no request and no other key or value of any answer moves.
//
// backgroundHoldContract is this entry's id, never a contract number: each build numbers the
// entry by its place in main's merge order (entryNumber), and every row below names the entry by
// this constant, so no line moves when another entry merges before it.
const backgroundHoldContract = 20261206151806

func init() {
	registerEntry(contractEntry{
		id: backgroundHoldContract, slug: "background-hold",
		bands: []stateNarrowing{
			{contract: backgroundHoldContract, issue: withoutBackgroundHold,
				dropped: "the claim views' pendingTask.backgroundHold"},
		},
		enumeratedFields: []EnumeratedField{
			// `kinds` of a held task's backgroundHold (BackgroundHoldView.Kinds,
			// supervise.BackgroundHold.Kinds), at the architect's view and at each worker's, as the
			// rows of `pendingTask.phase` stand (answers.go). It arrived with the key, which is
			// served down whole below this entry (withoutBackgroundHold), so no value of it is held
			// back.
			{Answer: AnswerState, KeyPath: issueKeyPath + "architect.pendingTask.backgroundHold.kinds.*", Values: backgroundHoldKinds},
			{Answer: AnswerState, KeyPath: issueKeyPath + "workers.*.claim.pendingTask.backgroundHold.kinds.*", Values: backgroundHoldKinds},
		},
	})
}

// backgroundHoldKinds is every value of a held task's `backgroundHold.kinds`, the three known
// kinds of a session's background work that the store keeps of an activity report
// (claim.KnownBackgroundWorkKind), recorded at backgroundHoldContract, the entry the field arrived
// at whole, sorted by value. It stays a literal: the claim package spells the three words only in
// that function's switch, and TestAnOlderContractSeesNoBackgroundHold holds each word to it.
var backgroundHoldKinds = valuesFrom(backgroundHoldContract, "async-job", "claude-background-task", "subagent")

// withoutBackgroundHold is the issue with no claim view's pending task carrying `backgroundHold`,
// the key this entry added, and every other field of each task as the source holds it. A view
// whose task carries the key has its task copied before the key is cleared, and the architect's
// view and the worker map are copied where a view moves (withEachClaimView), so neither the state
// the source answered nor another answer shaped from it changes. The key is an `omitempty`
// pointer, so the band reports a move only for an issue a view of which carried it.
func withoutBackgroundHold(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		if view.PendingTask == nil || view.PendingTask.BackgroundHold == nil {
			return view
		}
		pending := *view.PendingTask
		pending.BackgroundHold = nil
		view.PendingTask = &pending
		return view
	})
}
