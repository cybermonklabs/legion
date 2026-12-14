// Package sessions is the pure step of the daemon's agent sessions: which agents run, their starts,
// stops and relaunches, their pods and the operations on them (a backlog's park, a pod's
// replacement), and declared waits. Step reads no clock, database, network or random source and
// starts no goroutine; the composed step (internal/core/daemon) routes each event to it and turns
// its cross-core effects into the delivery core's events.
//
// # Conventions
//
// Every number is an int64; every time is the runner's milliseconds, carried by each event. Every
// list is sorted by its key and holds no map; Step returns nil for every list it empties. 0 means
// none for every time, id, launch and episode, and a deadline d is due at t when d != 0 and t >= d.
// Each effect takes LastEffect+1 as its ID; each obligation episode takes LastEpisode+1; each place
// in the launch line takes LastSeq+1.
//
// # State
//
//   - Now, Alarm: the step's time and the alarm last asked for. Paused: the project's pause.
//   - Issues, by Key: each issue's Status, the Admission of its current run (0 from a backlog to the
//     next admitted), Rank, Owners (architects, nearest first), its live pod (Pod, PodUID, Volume),
//     the Drift kinds of that pod, a ReplaceAsked reason, its Epoch, and its Op: a park or a
//     replacement, its Phase, the Target pod it acts on (fixed when it leaves draining), the
//     Admission a park gives back, the Effect in flight, failed Attempts with RetryAt, DrainBy, Final
//     (a save after a release found unsaved work), Frozen (the pod's writers are held), Back (a new
//     admission came while a begun effect was in flight), Then (a park to open once a replacement
//     ends), Cause and the Manifest of the last good save.
//   - Agents, by Key: an agent whose Issue is "" is the project's controller. What the plan wants
//     (Wants by (Reason, Ref), TaskStopped, Role, Backend, Profile, NoPlugin); the process (Proc,
//     Launch, Pod, the start or stop Effect in flight, its Deadline, StopWhy); the line (Line,
//     Recover, RetryAt, OwedSince); the failure budget (Failures in the window, Deaths, Failure,
//     FailureText, the controller's Retries); a requested Replace; the Conversation to resume and
//     the Abandoned one with why; the next launch's choices (Fresh, FreshWhy, Mode,
//     LookupUnavailable, ByAgentLaunch, InPlaceOfResume); the registered Plugin, the LaunchHead and
//     the controller's session Ends; Work, the delivery core's last word; Told, the facts last sent.
//   - Holds, by Pod: the one agent launch loading a pod, starting (no bound), loading or settling
//     (each to Until).
//   - Waits, by Agent: each agent's declared wait, its WakeAt and the Episode of its open obligation.
//   - RateTAT, ReplaceTAT: the start bucket and the replacement-opening bucket.
//   - Pending, by ID: each effect whose result is awaited, Begun once an executor claimed it, Cancel
//     once withdrawn after that.
//
// No field lives only in memory: restart changes nothing.
//
// # Events
//
// From the plan and the workflow: desired, issue_facts, admitted, pause_set, replace_pod, retry,
// forget, stop_asked, wait_declared, wait_ended. From the runtime: drift, pod_seen, ended,
// pod_ended, inventory, stale. From the agent API: registered, register_refused, ready. Results of
// this core's effects: spawned, start_refused, stopped, frozen, thawed, saved, released, restored,
// dropped; begin claims one. From the delivery core: need, no_need, replace, fail, progress, work,
// wait_ended (cause task). From the composed step: work_point. From the runner: tick, restart.
//
// # Effects
//
// To executors: start_session, stop_session, freeze_pod, thaw_pod, save_work, release_pod,
// restore_work, drop_saved (each answered by its result); return_slot and tell_ready (facts for the
// admission and workflow cores); alarm. To the composed step: open, close and moot of a wait's
// obligation (Kind "wait", Subject the wait id, WorkLimit "", Until its WakeAt). To the delivery
// core: up (ready), down (a stop or a live launch's end), facts (an agent's computed Facts when they
// differ from Told), tell (a notice to an owner: failed:<agent>:<launch>, save:<issue>:<epoch>,
// unsaved:<issue>:<epoch>), wake (task wait:<id> at a wanted agent's wait's work point).
//
// # Order of a step
//
// Copy the state; Now = max(Now, At); expire due deadlines by (time, order, key): 3 a launch not
// registered or ready by its Deadline, 4 a refused stop to send again, 5 a hold's Until; apply the
// event; run Reconcile (each issue's operation in key order, replacement openings in (Rank, Key)
// order, each agent's first rule R0 to R5 in key order, then the line) until a round changes nothing,
// at most 3·agents + 2·issues + 2 rounds; emit facts per agent in key order; then the alarm.
package sessions
