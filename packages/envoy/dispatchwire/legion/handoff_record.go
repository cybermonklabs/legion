package legion

// HandoffWrite is the body of POST /api/v2/issues/{key}/handoffs, which records one handoff of
// an issue's phase: the actor it is recorded for, null for the caller itself, the phase it ends,
// the handoff as the text of one JSON object, and the session of the step it reports, which only
// the Legion daemon of the issue's project sends.
type HandoffWrite[Actor any] struct {
	Actor       *Actor  `json:"actor"`
	Phase       string  `json:"phase"`
	Body        string  `json:"body"`
	StepSession *string `json:"step_session,omitempty"`
}
