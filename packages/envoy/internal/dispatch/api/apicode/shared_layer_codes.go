package apicode

// SharedLayerCode is the code of the cases (Condition) for code, which a layer that every route shares
// gives: InvalidInput for a value that does not fit, ActorSessionMismatch for a caller that acts for
// another session, and CommentNotFound for a comment that no route of this server answers. Every other
// code is itself.
func SharedLayerCode(code Code) Code {
	switch code {
	case InvalidQuery, InvalidLimit, InvalidOffset, InvalidAsOf, InvalidJSON, InvalidBody, StateInvalid, InvalidKind, NULCharacter, InvalidUTF8:
		return InvalidInput
	case SessionScope:
		return ActorSessionMismatch
	case ThreadForbidden:
		return CommentNotFound
	}
	return code
}
