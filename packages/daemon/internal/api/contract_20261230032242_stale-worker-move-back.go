package api

// 20261230032242 stale-worker-move-back: `POST /legion/v1/phase/backward` refuses a phase worker's
// move back where the worker's claim serves an earlier run of the issue than the one the daemon
// records, `409 BACKWARD_STALE_GENERATION`, and changes nothing. Its words tell the worker that the
// run its step belongs to is over and that it ends its turn. Before, only an architect's move named
// the run it was asked for, so a worker whose turn began before the issue was admitted again could
// move the new run: a child that waited for a slot as a root of its own became `in_progress` with no
// slot, and the next pass of admission ended it at `done`. A worker whose claim took no task names no
// run, and its move is judged as before. A client reads the refusal as it reads the other refusals of
// this route. No request or answer shape changes, and no value table widens.
const staleWorkerMoveBackContract = 20261230032242

func init() {
	registerEntry(contractEntry{id: staleWorkerMoveBackContract, slug: "stale-worker-move-back"})
}
