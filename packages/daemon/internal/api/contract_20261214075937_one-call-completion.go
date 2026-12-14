package api

// 20261214075937 one-call-completion: one call finishes a step. `POST /legion/v1/handoff/complete`
// takes `report`, the step's handoff report, one JSON object as text of at most 262,144 bytes,
// and the daemon writes the Dispatch handoff record itself, under the session the claim
// registered, keyed by the completion (`Idempotency-Key: legion-handoff-<hex SHA-256 of the
// completion's key>`), before it applies the completion naming that record; so `dispatch
// handoff-write` is no step of any role. The report is required on the completion of a phase with
// a handoff by the role that writes it (`HANDOFF_REPORT_REQUIRED`, 400) and refused on every other
// completion, on a production check's report (`CHECK_PHASE_FIELDS_UNEXPECTED`, which now names
// commit and report) and on a retro's report (`HANDOFF_REPORT_UNEXPECTED`, 400); a report that is
// not one JSON object, or over the cap, is `HANDOFF_REPORT_INVALID` (400). The same completion
// sent again with another report is `HANDOFF_RETRY_CHANGED` (409), and a write Dispatch did not
// take is `DISPATCH_WRITE_FAILED` (502), after which the same completion is sent again. The
// completion's key drops the record id and gains the entry and the commit. `handoffId` and
// `handoffVersion` leave the request: a body that names either is refused `HANDOFF_RECORD_RETIRED`
// (400), since the daemon would otherwise apply a record it never wrote, and the read-back's
// refusals `HANDOFF_RECORD_REQUIRED`, `HANDOFF_RECORD_NOT_FOUND`, `HANDOFF_RECORD_MISMATCH`,
// `HANDOFF_SESSION_MISMATCH` and this route's `DISPATCH_READ_FAILED` go, with the workflow's
// `HANDOFF_NOT_NEW`. A `HANDOFF_STALE_ENTRY` refusal also queues the task of the entry the phase
// is on to the claim, and its instruction says so. The next step's task carries the report
// verbatim with its phase word, version, author and head. A pod made by an older daemon runs a
// plugin that sends no report and names a record, whose every phase completion this daemon
// refuses, so DaemonAPIFloor moves to this entry and such a pod is updated.
const oneCallCompletionContract = 20261214075937

// DaemonAPIOneCallCompletion is this entry's number in this build: a plugin whose contract is
// below it names a record its worker wrote, which the completion route refuses.
func DaemonAPIOneCallCompletion() int { return entryNumber(oneCallCompletionContract) }

func init() {
	registerEntry(contractEntry{id: oneCallCompletionContract, slug: "one-call-completion",
		acceptedByName: []AcceptedField{
			{Route: "POST /legion/v1/handoff/complete", Field: "handoffId", LeftAt: oneCallCompletionContract,
				Ignoring: "a plugin below this entry names the handoff record its worker wrote with dispatch handoff-write; " +
					"the daemon writes the record now from the completion's report, so any value is refused (HANDOFF_RECORD_RETIRED)"},
			{Route: "POST /legion/v1/handoff/complete", Field: "handoffVersion", LeftAt: oneCallCompletionContract,
				Ignoring: "a plugin below this entry names the version of the handoff record its worker wrote; " +
					"the daemon writes the record now from the completion's report, so any value is refused (HANDOFF_RECORD_RETIRED)"},
		}})
}
