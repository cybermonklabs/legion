package going

const (
	AnswerStopped    = "ANSWER_STOPPED"
	AnswerSuperseded = "ANSWER_SUPERSEDED"
)

// Stop ends a read-only answer with Code, as the cause of its context's cancellation or as the error of a read.
type Stop struct{ Code string }

func (s Stop) Error() string { return s.Code }
