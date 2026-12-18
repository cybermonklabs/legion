package audit

import "github.com/sjawhar/envoy/internal/cipher/proxyrules"

// AirlockCall is the airlock proxy's one INFO line for a call to a bound host that it carried or
// failed, as the proxy writes it under its call line's message: its answer id, who made it, which
// secret it was handled for, where it went, and how it ended. The proxy writes the same attributes
// under the line that ends a joined or a cut call whose grant stopped carrying it. A call the proxy
// refused writes its refusal record in place of this line, which is no AirlockCall.
//
// It is a log line and no audit row: it has no Row, so it is no Event, store.AppendAudit cannot
// take it, and a call writes no row. Its text is the caller's own (the method and the path) or
// the broker's, and never the placeholder or the value: the proxy cuts each text attribute to one
// log entry's field (answer.ClipFields) and writes the line through its placeholder mask.
type AirlockCall struct {
	AnswerID     string
	EnrollmentID string
	GrantID      string
	// Secret is the name the call was handled for, "" before one was chosen.
	Secret string
	Issue  string
	Host   string
	Method string
	// Path is the request's path alone: a query can carry anything a command put in it.
	Path   string
	Status int
	// Reason is why a call the airlock did not carry was not, "" for one it carried: the line
	// reads allowed from it, and names a reason only where there is one.
	Reason string
	// CheckRunID is the check run of a CI run's result grant, "" for any other grant, and left
	// out of the line then.
	CheckRunID string
	// Slot is which of the name's values the call used, "" where the name has one value, and
	// left out of the line then.
	Slot string
	// Way is how the name's credential went in, or would have: swap, mint, sign, exchange or
	// dpop; "" for a line of no name, and left out of the line then.
	Way string
	// UpstreamStatus is the status the service answered before the proxy answered the command,
	// 0 for a call no service answered, and left out of the line then.
	UpstreamStatus int
	// Cache is what the GitHub conditional cache did for the call (none, stored, revalidated or
	// changed), "" for a call it did not read, and left out of the line then.
	Cache string
	// Aborted is whether the copy of the service's answer was cut part way, so that ReverseProxy
	// aborted the handler while it carried it; false is left out of the line.
	Aborted bool
	// JudgeEvidence is present only on a call under a judged grant.
	JudgeEvidence *CallEvidence
}

// Attrs is the line's attributes in the order the line writes them, as slog takes them: answer_id,
// enrollment, grant, secret, issue, host, method, path, status and allowed, each always, then
// ci_check_run_id, slot, way, reason, upstream_status, cache and aborted, each where it is set.
// status and upstream_status are numbers, and allowed and aborted are booleans.
func (c AirlockCall) Attrs() []any {
	attrs := make([]any, 0, 32)
	attrs = append(attrs,
		"answer_id", c.AnswerID,
		"enrollment", c.EnrollmentID,
		"grant", c.GrantID,
		"secret", c.Secret,
		"issue", c.Issue,
		"host", c.Host,
		"method", c.Method,
		"path", c.Path,
		"status", c.Status,
		"allowed", c.Reason == "",
	)
	if c.CheckRunID != "" {
		// A CI run's result grant: the check run of the job whose write this is, which ties the
		// line to the run Dispatch stores the result for.
		attrs = append(attrs, "ci_check_run_id", c.CheckRunID)
	}
	if c.Slot != "" {
		attrs = append(attrs, "slot", c.Slot)
	}
	if c.Way != "" {
		attrs = append(attrs, "way", c.Way)
	}
	if c.Reason != "" {
		attrs = append(attrs, "reason", c.Reason)
	}
	if c.UpstreamStatus != 0 {
		attrs = append(attrs, "upstream_status", c.UpstreamStatus)
	}
	if c.Cache != "" {
		attrs = append(attrs, "cache", c.Cache)
	}
	if c.Aborted {
		attrs = append(attrs, "aborted", true)
	}
	if c.JudgeEvidence != nil {
		attrs = append(attrs, "judge_evidence", c.JudgeEvidence)
	}
	return attrs
}

// AllowEvidence copies the admitting row without respelling the operator's method, host or path.
func AllowEvidence(row *proxyrules.Allow) *AllowRow {
	if row == nil {
		return nil
	}
	return &AllowRow{Method: row.Method, Host: row.Host, PathPrefix: row.PathPrefix}
}
