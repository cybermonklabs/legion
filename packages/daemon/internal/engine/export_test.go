package engine

// DropWakes makes e lose every wake of its pump from now on, as a daemon that stopped between a
// message's commit and its wake loses it.
func DropWakes(e *Engine) { e.dropWakes.Store(true) }

// MessageTaskForTest marks a task as delivery of the given row.
func MessageTaskForTest(t *Task, id int64) { t.message = id }
