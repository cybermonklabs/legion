package apicode

var (
	ValueInvalidRefusal          = Refusal{Condition: ValueInvalid, Code: InvalidInput}
	ValuePastBoundRefusal        = Refusal{Condition: ValuePastBound, Code: CapExceeded}
	JSONBodyInvalidRefusal       = Refusal{Condition: JSONBodyInvalid, Code: InvalidJSON}
	OwnerBusyRefusal             = Refusal{Condition: OwnerBusy, Code: EditQueueFull}
	ActingSessionMismatchRefusal = Refusal{Condition: ActingSessionMismatch, Code: ActorSessionMismatch}
	ProjectNotCoveredRefusal     = Refusal{Condition: ProjectNotCovered, Code: ProjectScope}
)
