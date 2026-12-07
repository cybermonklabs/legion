package api

import "github.com/sjawhar/legion/daemon/internal/phase"

// 20261207105549 completion-phase: dispatch://INFRA-4113 -- `GET /legion/v1/issues/{key}/record`
// takes a query parameter `claim`, a claim token, and the record it answers a caller that names one
// gains `completionPhase` (`api.Issue.CompletionPhase`): the phase of the run that claim runs, or
// last ran, at the issue's generation (record.Store.RunPhase), read as the phase of that run's
// place on its task's line: `retro` at a retro, `merging` at a merge, and at a step the phase the
// role the run started as runs as, `planning`, `implementing`, `testing` or `reviewing`,
// `accepting` for the key owner's acceptance, and `step` for a role the deployment defines. It is
// absent where the caller names no claim, where the claim it names runs no run at the issue's
// generation, and from every issue of `GET /legion/v1/state`, which names no claim. The completion
// route reads a completion against that same phase (`POST /legion/v1/handoff/complete`,
// answerCompletion), and
// so does the workflow (its reportedPhase). Why: a phase the issue's phase and the claim's role
// alone decided (phase.Of, and pi-shared's completedPhase, which mirrored it) is no answer for an
// issue whose plan runs several tasks, nor for a role that works more than one step of a plan; the
// `legion` tool reads the record before a handoff_complete to find the handoff record that
// completion reports, and now takes the phase from this key rather than working one out. A caller
// whose contract (the one it states, else its pod's) is below this entry is served the record
// without `completionPhase` (the entry's band, `withoutCompletionPhase`), since a reader of an
// older contract parses the issue with a strict schema and would refuse the whole body for a key
// it does not name. The entry adds one enumerated field, the issue's `completionPhase`
// (`issues.*.completionPhase` of the state, which never carries a value of it, and
// `completionPhase` of the record, which withIssueRecordRows takes from it), its eight words
// recorded whole at this entry, so no value of it is served down. `packages/contracts/src/
// legion-api.ts` mirrors the key on `legionIssue`, optional, a `z.enum` of the eight words. No
// other route, no request body and no other key or value of any answer moves.
//
// completionPhaseContract is this entry's id, never a contract number: each build numbers the
// entry by its place in main's merge order (entryNumber), and every row below names the entry by
// this constant, so no line moves when another entry merges before it.
const completionPhaseContract = 20261207105549

func init() {
	registerEntry(contractEntry{
		id: completionPhaseContract, slug: "completion-phase",
		bands: []stateNarrowing{
			{contract: completionPhaseContract, issue: withoutCompletionPhase, dropped: "the issue record's completionPhase"},
		},
		enumeratedFields: []EnumeratedField{
			// `completionPhase` of the issue record (Issue.CompletionPhase, record.Store.RunPhase).
			// It arrived with the key, which is served down whole below this entry
			// (withoutCompletionPhase), so no value of it is held back.
			{Answer: AnswerState, KeyPath: issueKeyPath + "completionPhase", Values: completionPhases},
		},
	})
}

// completionPhases is every value of the issue record's `completionPhase`, the phase of a run's
// place on its task's line (record.Store.RunPhase), recorded at completionPhaseContract, the entry
// the field arrived at whole.
var completionPhases = valuesFrom(completionPhaseContract,
	phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Retro, phase.Merging, phase.Step)
