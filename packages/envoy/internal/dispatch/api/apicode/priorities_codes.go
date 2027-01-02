package apicode

import (
	"net/http"
)

var (
	// PriorityChanged refuses a patch whose expected title or description is not the one the
	// priority stores now: somebody else wrote it after the writer's edit began, and the patch
	// would write over that change unseen (the api package's priorityChangedRefusal).
	PriorityChanged = v2Only("PRIORITY_CHANGED", http.StatusConflict, "The priority's expected title or description is not the one it stores now: somebody else wrote it after the edit began, and the patch would write over that change unseen.")
	// PriorityExists refuses a create of an id the store already holds, as a project create
	// refuses a key it holds (ProjectExists): a second create would write its own history over
	// the first write's.
	PriorityExists = v2Only("PRIORITY_EXISTS", http.StatusConflict, "A priority with that id is already written.")

	PriorityInput = v2Only("PRIORITY_INPUT", http.StatusBadRequest, "No priority can be written from the body: for example its title is empty or longer than an issue title, its id is no priority id, the patch names nothing to write, or its expected is malformed or names an attribute the patch does not write.")

	PriorityNotFound = v2Only("PRIORITY_NOT_FOUND", http.StatusNotFound, "No priority has the id the request names.")
)
