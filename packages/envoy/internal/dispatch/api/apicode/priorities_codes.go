package apicode

import (
	"net/http"
)

var (
	// PriorityChanged refuses a patch whose expected title or description is not the one the
	// priority stores now: somebody else wrote it after the writer's edit began, and the patch
	// would write over that change unseen (the api package's priorityChangedRefusal).
	PriorityChanged = both("PRIORITY_CHANGED", http.StatusConflict)
	// PriorityExists refuses a create of an id the store already holds, as a project create
	// refuses a key it holds (ProjectExists): a second create would write its own history over
	// the first write's.
	PriorityExists = both("PRIORITY_EXISTS", http.StatusConflict)

	PriorityInput = both("PRIORITY_INPUT", http.StatusBadRequest)

	PriorityNotFound = both("PRIORITY_NOT_FOUND", http.StatusNotFound)
)
