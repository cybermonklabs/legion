package going

const (
	AnswerStopped    = "ANSWER_STOPPED"
	AnswerSuperseded = "ANSWER_SUPERSEDED"
)

// Stop is the cancellation cause of a read-only answer.
type Stop struct{ Code string }

func (s Stop) Error() string { return s.Code }
