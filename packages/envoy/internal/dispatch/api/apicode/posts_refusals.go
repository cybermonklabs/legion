package apicode

var (
	NotAuthorRefusal          = Refusal{Condition: NotTheAuthor, Code: NotAuthor}
	EditLostRefusal           = Refusal{Condition: EditLost, Code: EditLostToConcurrentChange}
	TargetMissingRefusal      = Refusal{Condition: TargetMissing, Code: TargetNotFound}
	QuoteAmbiguousRefusal     = Refusal{Condition: QuoteAmbiguous, Code: TargetAmbiguous}
	AnchorBlockChangedRefusal = Refusal{Condition: AnchorBlockChanged, Code: AnchorOrphaned}
)
