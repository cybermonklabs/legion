package audit

// Facts is what an audit row's facts column holds (facts v1): the session, person, services,
// secrets and decision frozen from the row's enrollment and request in its own transaction when
// the row is appended, so a later change to those rows changes none of it. The grant log reads
// these frozen facts, or the one-time legacy facts the expansion's backfill producer froze
// afterwards, never a live join. Its keys, their JSON types and what each leaves out when empty
// are store.GrantLogEvent's own for the same fields (TestFactsKeepTheGrantLogEventNames), since
// the grant log answers these fields and the export archives these bytes. A row that names
// neither an enrollment nor a request freezes the empty object; a row an older broker wrote
// holds no facts at all (SQL NULL).
//
// A row that names an enrollment and no request (enrollment.*, grant.moved) holds Session,
// Person and ClaimedService alone. Reason and Detail are a session's and a model's text, held
// redacted (FreezeFacts).
type Facts struct {
	Session         FactsSession  `json:"session,omitzero"`
	Person          string        `json:"person,omitzero" source:"operator"`
	Service         string        `json:"service,omitzero" source:"broker"`
	ClaimedService  string        `json:"claimed_service,omitzero" source:"operator"`
	Secrets         []FactsSecret `json:"secrets,omitzero"`
	State           string        `json:"state,omitzero" source:"broker"`
	Approver        string        `json:"approver,omitzero" source:"operator"`
	DecidedBy       string        `json:"decided_by,omitzero" source:"operator"`
	LifetimeSeconds int           `json:"lifetime_seconds,omitzero"`
	Reason          string        `json:"reason,omitzero" source:"session"`
	Detail          string        `json:"detail,omitzero" source:"model"`
}

// FactsSession is the row's enrollment: its kind, the session it recorded and the runtime it
// proved, as store.GrantLogSession names them.
type FactsSession struct {
	Kind      string `json:"kind,omitzero" source:"broker"`
	SessionID string `json:"session_id,omitzero" source:"operator"`
	RuntimeID string `json:"runtime_id,omitzero" source:"operator"`
}

// FactsSecret is one secret of the row's request and how its policy evaluation decided it, as
// store.GrantLogSecret names them. Facts holds them in name order.
type FactsSecret struct {
	Name     string `json:"name" source:"broker"`
	Decision string `json:"decision" source:"broker"`
}

// Facts is f with the text a session and a model wrote, the request's reason and its decision's
// detail, redacted by r: what a record holds of them.
func (r Redactor) Facts(f Facts) Facts {
	f.Reason, f.Detail = r.Text(f.Reason).String(), r.Text(f.Detail).String()
	return f
}

// FreezeFacts is the facts event e's row freezes, given joined, the grant log's join of the row's
// enrollment and request read in the row's own transaction at the moment it is appended. A
// request.created row names the service the broker verified from its own detail, since the row
// the join reads that service from is the one being appended. The reason and the detail are
// redacted by the release's own Redactor for a grant.used row (GrantUsed.Redactor), so a value
// that release handed out reaches the facts no more than it reaches the row's detail, and of the
// credentials of a known shape alone for every other row. A pointer to either event is read as
// the event itself, since its method set makes it an Event too.
func FreezeFacts(e Event, joined Facts) Facts {
	var redact Redactor
	switch e := e.(type) {
	case RequestCreated:
		joined.Service = e.Detail.Service
	case *RequestCreated:
		joined.Service = e.Detail.Service
	case GrantUsed:
		redact = e.Redactor
	case *GrantUsed:
		redact = e.Redactor
	}
	return redact.Facts(joined)
}
