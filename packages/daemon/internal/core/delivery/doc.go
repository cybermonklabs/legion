// Package delivery is the pure step of task and notice delivery: each task entry owed to an agent,
// sent under one id that no resend changes, and each notice owed to its recipient. Step reads no
// clock, database, network or random source and starts no goroutine; the composed step
// (internal/core/daemon) routes each event to it and turns its cross-core effects into the sessions
// core's events.
//
// # Conventions
//
// Every number is an int64; every time is the runner's milliseconds, carried by each event. Every
// list is sorted by its key and holds no map; Step returns nil for every list it empties. 0 means
// none for every time, id, launch, invocation and episode, and a deadline d is due at t when d != 0
// and t >= d. Each effect takes LastEffect+1 as its ID; each obligation episode takes
// LastEpisode+1; each task and each notice takes LastSeq+1 as its Seq.
//
// # State
//
//   - Now, Alarm: the step's time and the alarm last asked for.
//   - Sessions, by Agent: what the sessions core last told of the agent (Known, Facts); its stream
//     (Launch, Up, Activity, TurnBy, Turn, TurnAt, LastStep, the Seen watermark, Background); the
//     ask (Asked) and the compaction (Compact) in flight; the prompt budget (PromptFailures,
//     PromptRetires); what the next prompt tells of the last launch (EndToTell, EndOOM, Abandoned);
//     Entries, by Role: the highest entry of each role Given and Served; Needs, by value: the notice
//     ids whose need the sessions core was told; Told, the work last told.
//   - Tasks, by (Agent, Seq): what the task asks (Run, Role, Entry, NewsOnly, Wait, Assignment); its
//     Phase (queued, rendering, preparing, prompting, accepted, running); Sends; the open invocation
//     Inv (ID, LastSend, Launch, Rendered, Digest, Prepared, Accepted, SawStart, RefusalTold);
//     Closed, the last send of every closed invocation; the render, prepare or prompt Effect in
//     flight; Started, Doubt, SendAt, Deadline, ProviderErrors, Interrupted, Note, and Withdrawn, the
//     word its records were mooted by.
//   - Notices, by Seq: each notice owed to To: its Route, Phase (waiting, publishing, accepted), the
//     current Attempt (N, Recipient, Launch, Effect, AcceptedAt, Shown), Attempts, RetryAt, Telling
//     (a notice the composed step made to tell an owner, no obligation of its own) and Cause.
//   - Owed, by (Kind, Subject): each obligation this core opened and has not ended, with its Episode
//     and, for a deliver obligation, the Carrier: <agent>/<task id> of the task that carries it now.
//   - Pending, by ID: each effect whose result is awaited, Begun once an executor claimed it, Cancel
//     once withdrawn after that.
//
// Activity and TurnBy live only in memory: restart sets them to unknown and "", forgets every Seen
// watermark, and puts each accepted or running task in Doubt until Now + ResultBound. Every other
// field is durable.
//
// # Events
//
// From producers: task_ready, task_withdrawn, notice_ready, notice_withdrawn, compact_asked. From
// the stream adapter: connected, turn_started (a replayed one names its task), turn_ended,
// step_seen, activity_reported, prompt_result, late_refusal, turn_outcome, notice_shown. Results of
// this core's effects: rendered, prepared, prompt_answer, agent_state, published, compact_ended;
// begin claims one. From the sessions core: up, down, facts; its wake comes as task_ready and its
// tell as notice_ready. From the composed step: work_point, and notice_ready of a Telling notice.
// From the runner: tick, restart.
//
// # Effects
//
// To executors: render, prepare, prompt, ask_state, compact, publish (each answered by its result);
// task_started, task_ended and invalidate_work (facts for the record); alarm. To the composed step:
// open, close and moot of a deliver obligation (Subject <agent>/<task id> of the task that first
// carried it, Owner the agent's Facts.Owner, WorkLimit DeliverBound while the agent's session is
// up, else StartBound); open and moot of a notice obligation (Subject core.DeliveryNoticeSubject of
// the notice's original To and its id, so a notice of another producer with the same name is another
// obligation; Owner its To, WorkLimit NoticeBound); notice_carried, which names the obligation it
// ends by that Subject and its Episode. The composed step applies a carriage to its obligation table.
// To the sessions core: need and no_need (on an edge of Needs),
// replace, fail, progress (a real turn's end), work (an agent's computed Work when it differs from
// Told), wait_ended (a task, not a resend, for an agent whose facts say Waiting).
//
// # Order of a step
//
// Copy the state; Now = max(Now, At); expire due deadlines by (time, order, key), each handler
// reading its row again: 6 an accepted task's turn wait, when not in doubt (back to the queue in the
// same invocation, a prompt failure charged); 7 a running task's result bound, when not in doubt and
// its agent is not in a turn; 8 a doubted task's bound; 10 a turn that showed no step for its role's
// stall bound, when not frozen; 11 the controller's turn bound. Apply the event. Dispatch in rounds
// until a round changes nothing, at most 3·sessions + 3·notices + 2 rounds: each round takes each
// session in key order (ask its activity, add the relaunch record's task, take the next step of its
// lowest queued task), then each notice in Seq order (route it, cancel or void an attempt its
// recipient no longer takes, keep the order of its route, wait out RetryAt, publish it, or tell its
// need). Emit work per session in key order; then the alarm.
//
// A notice is carried, and its obligation ends, at the turn_ended of the turn that showed it:
// notice_shown records that a turn of the attempt's launch showed the notice, and the turn_ended of
// that launch carries it. Within that step the carried notice emits no_need, then notice_carried. A
// down of that launch before the turn ended voids the attempt as for any accepted notice: the notice
// stays owed, its need stays told, and it goes again to the next launch, so a turn that a pod loss
// cut carries nothing. A begun publish the down cannot take back keeps its attempt until its result,
// without the show, and a show of that launch read after the down is not recorded. A withdrawn
// notice emits no_need, then moot.
//
// # Rules no single function shows
//
//   - Work: Busy is Activity unknown, turn or compacting, or a task of the agent beyond the queue;
//     Owes is Activity turn or a task not withdrawn; Queued is a queued task not withdrawn whose
//     SendAt has come; Quiet is not Busy, no Background, no task's effect in flight and no
//     compaction.
//   - A publish goes to an agent only when it is Known and not blocked, its session is Up on the
//     launch its facts name, and the facts say Ready and Recipient: the composed step applies a down
//     before the facts that follow it, so a voided notice is never published again to the launch
//     that ended, and no blocked agent is ever published to.
//   - Routing: a notice to an agent that is blocked or has no Known session goes to the controller;
//     else to the first of the agent and its Owners that is a recipient; else to the controller. The
//     controller is the agent whose Known facts say Controller, and "operator" where none does or
//     where that agent is itself blocked; a notice to "operator" goes there. A notice routed to
//     "operator" is never published or needed: it waits for the composed step to take it to a
//     person, and since a waiting notice is routed again in every round, it leaves "operator" once
//     an unblocked controller's facts come.
//   - Every event that carries an Obs and passes its guard advances Seen when that Obs is newer,
//     prompt_result and turn_outcome included; prompt_result and late_refusal advance it only when
//     they name the session's launch. Such an event changes Activity only when its Obs is newer,
//     except a lost prompt answer with no Obs, which sets it unknown. A busy answer or result, or a
//     busy late refusal, clears TurnBy when it names the task, whatever its Obs.
//   - A replayed start sets its task running, confirms it, and arms Deadline = Now + ResultBound: the
//     replayed turn is over. An accepted answer changes the phase only of a task still prompting; when
//     it saw that task's turn start, it sets the task running, confirms it and arms the same bound,
//     since that turn may have ended already. Expiry 7 waits while a turn runs, and the turn's end
//     arms the bound again.
//   - A deliver obligation opens only once the sessions core told of the agent and while the agent
//     is not blocked. A block moots each record a task of the agent carries; the unblock, and the
//     agent's first facts when they say no block, open one for each task of the agent that is not
//     withdrawn, not running and carries none. confirm, task_withdrawn and a render with nothing left
//     to say end every record the task carries, in Owed order.
//   - A task is one agent's: two agents' tasks may share an id (a producer's id may be another
//     agent's relaunch record id), so a deliver record's Subject and Carrier name the agent with the
//     id, and task_ready, task_withdrawn, results, late refusals, replayed starts and turn ends find
//     their task by agent and id. A task_withdrawn that names no agent finds no task.
//   - A withdrawn task is removed, and charged nothing, at every rule that puts it back in the queue;
//     no record is opened for it again. A withdrawn notice is removed in every phase, a begun publish
//     of it cancelled first, so that publish's result only leaves Pending.
//   - Every no_need removes its id from the route's Needs; carriage and withdrawal take back the
//     need whenever the id is there.
//   - Every moot names one of the shared leaf's withdrawal words: task_withdrawn and
//     notice_withdrawn moot by TaskWithdrawn, whatever reason the producer gives; a render with
//     nothing left to say by NothingToTell; a block by Backlog when the facts say backlog, by
//     ProjectPause when they say paused, and by TaskStopped otherwise. A superseded entry moots
//     nothing: its records pass to the task that supersedes it.
//   - A show report records a notice whose exact attempt (N, recipient, launch) is publishing or
//     accepted, while that launch is up, and may come before the publish's result. Only the
//     turn_ended of that launch's turn carries the notice. A publish result after the show leaves
//     the attempt accepted whatever its outcome, and a block or a lost Recipient keeps it: only the
//     end of that launch clears the show. An attempt not shown is voided by a block or a lost
//     Recipient, and its notice routed again.
//   - A refused start at the branch tells the owner once per invocation (Inv.RefusalTold), under the
//     notice id refused:<agent>/<task>:<invocation>, so two agents' tasks of one id each tell their
//     own owner.
//   - A task's Deadline is not cleared when it goes back to the queue: the alarm reads every
//     Deadline after Now, and each expiry reads its row's phase again.
//   - A news-only task is ignored while the agent holds any task that is not news-only, withdrawn
//     ones included.
package delivery
