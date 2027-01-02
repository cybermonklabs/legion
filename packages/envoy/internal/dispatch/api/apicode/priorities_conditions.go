package apicode

var (
	PriorityMissing = shared("priority missing", PriorityNotFound)
)

var (
	// PriorityInputInvalid is a priority's title, id or write that names nothing the write
	// refuses, and an expected naming an attribute the same write does not write.
	PriorityInputInvalid = Condition{"priority input invalid"}
	// PriorityIDHeld is a priority's id the store already holds.
	PriorityIDHeld = Condition{"priority id held"}
	// PriorityWrittenSinceRead is a priority write whose expected title or description is no
	// longer the one the priority stores: somebody wrote it after the writer's edit began.
	PriorityWrittenSinceRead = Condition{"priority written since the edit began"}
)
