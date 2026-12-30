package documents

// The reasons a route's DecisionBlockExempt gives for leaving an ask block in its body unrefused.
// The ask writes are left alone by one decision: the same card is drawn for an ask block written
// in an ask's question, an option's label, an answer's text or a resolution's reason, and none of
// those writes is refused, because an ask already reaches a person, so a block inside one is ugly
// rather than silent; because that wording is held by the ask's own check
// (asking.RefuseLongWording) and not by the body bound the rule sits beside; and because refusing a
// person's answer text would stop the person answering the ask, which the rule exists to keep
// possible. Each /api/v2 route of the same writes is left alone for its /api/v1 route's reason.
const (
	reviewExemption = "while an approval request is open this route answers it, closing the ask with asking.Asks.AnswerRequest, and the decision that leaves an ask's own wording alone leaves an answer's text alone too; the same reason text reaches the stored review unchecked through POST /api/v1/asks/{id}/answer (asks/routes/end.go), so refusing one side would be inconsistent rather than protective. An ask block written there still draws a card nobody can answer on the approval chip"
)
