// Package engine runs a submitted write as a task on the keys it declares: at most one task runs
// on a key at a time, tasks of one key run in the order they were submitted, at most Workers tasks
// run at once, and at most QueueBound wait or run. A task that holds several keys runs only once it
// heads the queue of each of them, so two tasks that share keys never wait for each other in a
// cycle.
//
// Each fact type has one owner and a repeat policy (Owners); the engine refuses a fact no owner
// answers for. A periodic resync (Engine.Resync) reconciles each live key from committed state.
//
// A task's Open closure opens its transaction through the Postgres layer. Engine keys do not
// serialize with the workflow's project barrier, and the daemon does not route writes here.
package engine
