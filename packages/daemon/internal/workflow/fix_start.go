package workflow

import ()

// What a start of a step of a task is told of the task's fix and of its CI. The answer of the read
// of a fix's failed job starts the fix (fixJobRead, startFix), whose own start is told the fix's
// task (fixTask). Every start's sentences of a fix and of the task's CI are built from the start's
// typed facts alone (startFacts, fixLines): the fix's own, a step's beside the fix, and a step's
// whose branch beside the fix a way 2 kept.

// wayNone is the way of a fix a stop, a leave or a new generation ended (record.TaskFix.Way): it
// takes none of R7a's three, and no later end of a step takes one for it (afterFix, besideFix).
const wayNone = 4
