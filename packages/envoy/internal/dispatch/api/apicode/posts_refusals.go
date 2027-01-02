package apicode

var (
	NotAuthorRefusal          = Refusal{Condition: NotTheAuthor, Code: NotAuthor}
	EditLostRefusal           = Refusal{Condition: EditLost, Code: EditLostToConcurrentChange}
	TargetMissingRefusal      = Refusal{Condition: TargetMissing, Code: TargetNotFound}
	QuoteAmbiguousRefusal     = Refusal{Condition: QuoteAmbiguous, Code: TargetAmbiguous}
	AnchorBlockChangedRefusal = Refusal{Condition: AnchorBlockChanged, Code: AnchorOrphaned}
)

// MissingComment is the refusal for an id that no comment has, and for a comment that its caller may not read.
func MissingComment(id string) error {
	return Refuse(CommentNotFound, "no comment has the id %s", id)
}
