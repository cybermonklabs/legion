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
// Each effect takes LastEffect+1 as its ID; each obligation episode, and each wake of a wait with no
// open episode, takes LastEpisode+1; each place in the launch line takes LastSeq+1.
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
//     ends), Cause, the Manifest of the last good save, and whether the operation told its owner
//     a save failed (SaveTold) and work is lost unsaved (UnsavedTold).
//   - Agents, by Key: an agent whose Issue is "" is the project's controller, and a want of reason
//     controller is eligible for it alone; an agent whose issue has no record reads the zero Issue
//     (Status "", no admission, operation or pod) in every predicate. What the plan wants (Wants by
//     (Reason, Ref), TaskStopped, Role, Backend, Profile, NoPlugin); the process (Proc,
//     Launch, Pod, the start or stop Effect in flight, its Deadline, StopWhy); the line (Line,
//     Recover, RetryAt, OwedSince); the failure budget (Failures in the window, Deaths, Failure,
//     FailureText, the controller's Retries); a requested Replace; the Conversation to resume and
//     the Abandoned one with why; the next launch's choices (Fresh, FreshWhy, Mode,
//     LookupUnavailable, ByAgentLaunch, InPlaceOfResume); the registered Plugin, the LaunchHead and
//     the controller's session Ends; Work, the delivery core's last word; Told, the facts last sent.
//   - Holds, by Pod: the one agent launch loading a pod, starting (no bound), loading or settling
//     (each to Until).
//   - Waits, by Agent: each agent's declared wait (ID, Run), its Until (the time its obligation
//     opens with, again at a re-open after a backlog or a pause), Due (that time came while the
//     agent was not wanted, or was blocked) and the Episode of its open obligation (0 while none is
//     open).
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
// wait_ended (cause task). From the composed step: work_point. From the runner: tick, restart. From
// a person or the controller: release_kept.
//
// A producer applies an issue's issue_facts with the workflow status before the admitted of that
// run: an admitted of an issue outside the workflow, or of one with no record, is given back at
// once (return_slot) and changes nothing else. A wait_declared whose wait id holds "/", or whose
// For is not above 0, is refused: it changes nothing, and the agent's open wait stays.
//
// A result of freeze_pod, save_work, release_pod or thaw_pod may say the executor found another pod
// than the Target (Moved, or the outcome moved, with Live): the operation takes Live as the issue's
// pod and, when a pod is live, drains again to fix it as the Target. With no pod live:
//   - a kept volume (Live.Volume) that no good save covers is never released by the core: the
//     operation counts a failed try, tells save: once and drains again, so it saves once a pod_seen
//     names a pod for the volume (a live pod has a PodUID; issue_facts names a pod without one), or
//     releases it on release_kept (a person's or the controller's word, refused unless the
//     operation keeps a volume with no effect in flight), which tells unsaved: once, whatever an
//     older save left in Manifest; the park's allocation stays counted meanwhile. A good save
//     covers only the volume of the Target it saved: a releasing operation that finds another
//     volume keeps it the same way;
//   - the Target's own volume after its good save, or no volume at all, is released; before a
//     good save the loss is told as unsaved: once.
//
// An issue's agent starts only while its issue is in the workflow, whatever wants it: a retro or a
// production-check want of a closed issue, or of an issue with no facts, starts nothing. A released
// park of a closed issue restores its pod only after the issue returns to the workflow (a reopen),
// and its drop ends the park.
//
// An issue_facts that moves an issue from any other status ("" of an issue first known through
// pod_seen or desired included) to backlog opens a park when the issue has an allocation, a pod, or
// an agent live or stopping; an operation restoring or dropping schedules that park (Then); a
// replacement before that becomes the park; a park that a new admission set Back on goes on, giving
// back the allocation that admission replaced. That move also withdraws the open waits of the
// issue's agents (moot by Backlog), and a pause withdraws every agent's (moot by ProjectPause); each
// is kept, due once its Until has passed. A wait_declared while a backlog or a pause holds the agent
// opens no obligation: the wait is kept withdrawn, as those events withdraw one, so no work point
// tells an owner of an issue a person put in backlog or of a project a person paused. The issue's
// return from backlog to the workflow, and the resume, open each kept wait again as its next episode
// with its own Until, unless the other cause still holds. A move of the issue to closed ends every
// wait of its agents: an open one is mooted by RunEnd, a withdrawn one (no open episode) is dropped
// with nothing emitted, since a closed issue has no run left to owe a wait.
//
// # Effects
//
// To executors: start_session, stop_session, freeze_pod, thaw_pod, save_work, release_pod,
// restore_work, drop_saved (each answered by its result); return_slot and tell_ready (facts for the
// admission and workflow cores); alarm. To the composed step: open, close and moot of a wait's
// obligation (Kind "wait", Subject "<agent key>/<wait id>", WorkLimit "", Until the wait's Until),
// and refused (an event from outside the core refused as received, with no result: a wait_ended
// whose cause is none of task, news, fresh, run_end, which changes nothing).
// To the delivery core: up (ready), down (a stop or a live launch's end; a stop of a busy agent
// carries its reason as Cause), facts (an agent's computed Facts when they differ from Told), tell
// (a notice to an owner: failed:<agent>:<launch>, and save:<issue>:<epoch> and
// unsaved:<issue>:<epoch> with the operation's Epoch, each at most once in an operation), wake
// (task wait:<agent key>/<wait id>:<n>, n the episode the wake closes, or, with none open, a number
// of its own taken as LastEpisode+1 that opens and closes nothing, so no two wakes of an agent name
// one task; once a wait's work point finds its agent wanted and not blocked, or its agent is so
// again after that point; a stopped task blocks its agent).
//
// # Order of a step
//
// Copy the state; Now = max(Now, At); expire due deadlines by (time, order, key): 3 a launch not
// registered or ready by its Deadline, 4 a refused stop to send again, 5 a hold's Until; apply the
// event; run Reconcile (each issue's operation in key order, replacement openings in (Rank, Key)
// order, each agent's first rule R0 to R5 in key order, the line, then the due waits of agents
// wanted and not blocked, in agent order) until a round changes nothing, at most 3·agents +
// 2·issues + 2 rounds; emit facts per agent in key order; then the alarm.
package sessions
