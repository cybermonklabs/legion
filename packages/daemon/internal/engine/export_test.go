package engine

// DropWakes makes e lose every wake of its pump from now on, as a daemon that stopped between a
// message's commit and its wake loses it.
func DropWakes(e *Engine) { e.dropWakes.Store(true) }
