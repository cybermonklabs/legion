package engine

func DropWakes(e *Engine) { e.dropWakes.Store(true) }

func MessageTaskForTest(t *Task, id int64) { t.message = id }
