package answerstore

import "context"

// AnswerTransferEvidence verifies the deployed releases and settles earlier unkeyed requests
// before Dispatch moves a role's pending delivery from the Oh My Pi engine writer to the harness
// writer. Dispatch refuses the move when any method returns an error: an unreadable release or an
// unreadable Dispatch target counts as not ready.
type AnswerTransferEvidence interface {
	// VerifyOhMyPiKeyedRelease proves that the deployed Oh My Pi engine release of the previous
	// receiving binding sends the answer key for g.
	VerifyOhMyPiKeyedRelease(context.Context, Grant, Binding) error
	// VerifyHarnessKeyedRelease proves that the deployed harness release of the next receiving
	// binding sends the answer key for g.
	VerifyHarnessKeyedRelease(context.Context, Grant, Binding) error
	// DispatchTargets names every Dispatch that the writers of g can post to.
	DispatchTargets(context.Context, Grant) ([]string, error)
	// ProbeAnswerReservation posts one keyed answer twice at the named Dispatch target and
	// reports what it answered: 201 then 200, the same post, the replay header ?1 and one
	// stored reply.
	ProbeAnswerReservation(context.Context, string) (AnswerReservationProbe, error)
	// DrainUnkeyedAnswer settles an earlier unkeyed attempt of g that the named session received
	// as the given attempt: its stored reply with the principal that sent it, or proof that the
	// engine's process exited with no request sent.
	DrainUnkeyedAnswer(context.Context, Grant, string, int) (UnkeyedAnswerSettlement, error)
}

// PriorAnswerRegistration identifies the broker principal of an earlier unkeyed attempt from
// its historical registration evidence. An AnswerTransferEvidence implements it optionally.
type PriorAnswerRegistration interface {
	OriginalAnswerPrincipal(context.Context, Grant, string) (string, error)
}

// AnswerReservationProbe is what one Dispatch target answered to ProbeAnswerReservation.
type AnswerReservationProbe struct {
	CreatedStatus, ReplayStatus             int
	CreatedPost, ReplayedPost, ReplayHeader string
	StoredReplies                           int
}

// UnkeyedAnswerSettlement is the settled outcome of one earlier unkeyed attempt. Exactly one of
// Post and ExitedWithoutRequest is set; Binding names the session and principal that sent Post.
type UnkeyedAnswerSettlement struct {
	Binding              Binding
	Post                 string
	ExitedWithoutRequest bool
}
