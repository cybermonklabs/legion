package workflow

// ChildTodo is what a todo on a recorded child of a live tree does (ChildTodoOf).
type ChildTodo string

const (
	// ChildTodoFirstStart is the child's first start. Admission starts its first phase once its
	// dependencies, the tree's approval and a slot allow.
	ChildTodoFirstStart ChildTodo = "first_start"
	// ChildTodoKeep is the managing architect's start signal seen again on a child whose run has
	// started: the run and its status stand, so no second worker starts.
	ChildTodoKeep ChildTodo = "keep"
	// ChildTodoObserve is that signal on a started child the record holds out of the workflow. It
	// starts nothing; admission records the observation.
	ChildTodoObserve ChildTodo = "observe"
	// ChildTodoReenter takes the child into its tree again: a person's or the controller's todo, or
	// the architect's on a child that carries no run or is held.
	ChildTodoReenter ChildTodo = "reenter"
)

// ChildTodoOf decides a child's todo from its stored phase, whether the managing architect wrote
// it, and whether the record holds the child in the workflow. The phase leaves Admitted in the
// transaction that starts the first phase, so a todo replayed, relisted or delivered again after
// that start is never a first start, and the architect's signal never runs the child twice.
func ChildTodoOf(phase Phase, byArchitect, inWorkflow bool) ChildTodo {
	switch {
	case phase == Admitted:
		return ChildTodoFirstStart
	case !byArchitect || phase == "" || phase == Done || phase == Held:
		return ChildTodoReenter
	case inWorkflow:
		return ChildTodoKeep
	}
	return ChildTodoObserve
}
