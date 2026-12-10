package api

import "github.com/sjawhar/legion/daemon/internal/phase"

// 20261207105549 completion-phase: `GET /legion/v1/issues/{key}/record?claim=<token>` adds optional
// completion metadata for a stored claim of that issue in this daemon's project, including retired
// claims. The stored role, project and issue identify the claim, never its token's role suffix.
// The claim, issue, phases rows, plan, the run that claim runs or last ran at the issue's
// generation (record.Store.RunOfClaim) and NewestRetroAfterClose share the record's repeatable-read
// snapshot (recordState); completionStanding owns those reads for both routes. The completion
// route reads the same inputs in its own snapshot and recomputes the selection. GET and POST agree
// for the same stored state, not across a state change between requests. One rule,
// selectCompletion, supplies both selections:
//
//   - completionPhase is the phase of the stored run the claim runs, or last ran, at the issue's
//     generation (record.Run.Phase, the phase of that run's stored place and role). An architect
//     claim that runs no such run, as at admitted, reads the phase its task stands in, the one
//     standing fallback. Any other claim that runs no such run, and a claim whose completion is of
//     no task of the plan, reads none: no phase is guessed from the role, the task or the issue.
//     completionStanding scopes a plan to the task of that run, else the task that merges. No plan
//     retains the issue's standing.
//   - completionRetroReport is true exactly when servedRetroRun identifies a no-phase retro for
//     this claim: its served marker, or the retained turn's generation, entry and agent on an open
//     retro. Without a served marker, that retained-turn fallback becomes false when the retro
//     closes. A valid claim serving none reads false. Absence is not a proven false. A retained
//     marker can stay true after the report, so a rated replay still describes a retro report.
//     An unrated completion after that report follows the phase/refusal route
//     (retroReportRecorded). The boolean never changes completionPhase to retro or exposes the
//     run number. This is not owedBy's narrower open-retro predicate.
//
// These fields describe the completion and grant no authority to complete or report. The existing
// grant, worker, generation and entry fences still apply. Explicit checks retain their own route.
// Unknown, foreign, no-issue and invalid-role claims add neither field, as do unclaimed records
// and every issue of the global state. A missing durable issue adds neither field. A valid claim
// of no task of its plan has no completionPhase, but still reads the retro-report descriptor.
// No request body changes. The `legion` tool's handoff_complete reads both fields
// (packages/pi-shared/src/legion-phase-ops.ts, packages/pi-shared/src/handoff-record.ts).
//
// Older strict readers receive neither key: this entry's issue band (withoutCompletionMetadata)
// removes both fields, following the caller's stated contract, else the existing pod placement.
// completionPhase is the one enumerated field, at issues.*.completionPhase of the state and at
// completionPhase of the record (withIssueRecordRows). Its fourteen stored-daemon phase values
// arrive with the key, so the entire key is removed below the entry. The optional boolean has no
// string enumeration. Both keys use the existing answer rows and shaping convention.
// packages/contracts/src/legion-api.ts mirrors the optional enum and boolean by hand.
//
// completionPhaseContract is this entry's id, not an ordinal. Each build resolves it through the
// canonical registry and main's merge order (entryNumber).
const completionPhaseContract = 20261207105549

func init() {
	registerEntry(contractEntry{
		id: completionPhaseContract, slug: "completion-phase",
		bands: []stateNarrowing{
			{contract: completionPhaseContract, issue: withoutCompletionMetadata, dropped: "the issues' completionPhase and completionRetroReport"},
		},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: issueKeyPath + "completionPhase", Values: completionPhases},
		},
	})
}

// completionPhases names the field's fourteen values at its arrival. It deliberately does not
// read phase.All: a phase a later release adds must arrive at its own entry.
var completionPhases = valuesFrom(completionPhaseContract,
	phase.Admitted, phase.AwaitingPerson, phase.AwaitingChildren, phase.Planning,
	phase.Implementing, phase.Testing, phase.Reviewing, phase.Step, phase.Accepting,
	phase.Retro, phase.Merging, phase.Verifying, phase.Done, phase.Held)

// withoutCompletionMetadata removes both completion metadata fields, including an explicit false
// descriptor. It changes only its value copy, never the state the source supplied.
func withoutCompletionMetadata(issue Issue) (Issue, bool) {
	moved := issue.CompletionPhase != "" || issue.CompletionRetroReport != nil
	issue.CompletionPhase = ""
	issue.CompletionRetroReport = nil
	return issue, moved
}
