// Package agentsession is the pure core of a harness session: Step decides from the session's
// State and one Event (an event of the session's log, as ids, or one of the driver's own) what the
// driver does next, as Effects. It reads no clock, database, network or random source and starts no
// goroutine. Admit and Accept are the two rules outside Step that the Lean copy proves too: the
// gateway acknowledges an input with the seq of the entry it reached, and the log commits a fenced
// write only under the head's epoch before its lease expires.
//
// The Lean copy is internal/core/agentsession/lean/Cores/AgentSession; internal/core/agentsession/leancopy
// compares the two after each event.
//
// # How the driver uses Step
//
// Decisions and facts. A decision is an effect the driver writes to the log fenced by its epoch
// (StartTurn, PlanTool, ApplyCancel, MarkMayHaveRun, EndTurn, Compact, CompleteStop), and the
// model_reply the driver writes after a CallModel. Step applies a decision to the state when it
// emits it, and the decision's own log event confirms it (TurnStarted, ToolPlanned, CancelApplied,
// ToolResult, TurnEnded, Checkpoint, StopComplete; a model_reply is fed as Reply). The State keeps each decision not yet
// confirmed, so Recovered can emit it again.
//
// Order. The driver feeds the log's events in seq order, its own decisions included, as they read
// from the log: after a write it feeds the events below the write's seq that it has not fed, then
// the write's. Step ignores an event whose seq is not above State.Seq, so an event fed twice is
// applied once; ToolStarted and ToolResult still move their call forward, as facts about a call.
//
// Effects. The driver carries out a step's effects in order, and stops at the first fenced write
// that fails: the lease is lost, and it feeds LeaseLost, after which Step emits nothing. A Run
// returns once the executor's fenced tool_started committed or failed, so the driver reads no later
// event before the call it runs has started or failed.
//
// Acquire. On acquire the driver decodes the newest checkpoint's core_state with Init, in the layout
// the checkpoint records (an empty one is a new session: it then feeds Opened with the session's
// parent from the head row), feeds
// every event after the checkpoint's covers_to_seq and discards their effects, since each was
// carried out by an earlier holder or is still owed. The events it feeds are the log's: each log
// kind as the event of the same name, compact_requested as ContextFull{Method}, and
// compaction_failed as CompactFailed (HistoryRefused when it names a refused reply, the record of
// a failed repair of a refused history, Stopping for a stopping terminal). It does not feed a
// nothing_to_compact outcome. The driver's own events with no log record are not fed: LeaseLost,
// LimitReached, and ContextFull from a full window. A limit and a compaction failure that stops
// a turn each write cancel_applied with their code; cancel_applied or turn_ended of the current turn
// is followed whatever the turn's phase and whether a cancel stands, so a replay stops and ends
// such a turn as its holder did. It then reconciles the unfinished calls with
// the executor and feeds Recovered once, whose lists may be empty. Recovered emits every decision
// not yet confirmed and the outstanding work: StartTurn of a turn still starting, ApplyCancel of a
// cancel not yet applied, PlanTool of a call still planning, RunTool of a planned call the executor
// holds no live or exited process of (no tool_started is in the log, so it never started), Attach
// of each live or exited call (and KillTool under a cancel), MarkMayHaveRun of a started call the
// executor holds no record of or the driver did not list, CallModel of a model step whose reply is
// not in, EndTurn, Compact (while its boundary still splits no call, covers no unanswered input
// of the open model call and passes no event the model has not read, as Compaction says, and
// CompactSkipped{stopping} instead while a stop or a hold is pending), CompleteStop of each stop
// still completing whose session is quiet, and the evidence or completion still owed (Stops and
// holds).
//
// Turns. A wake Input starts a turn when none runs, and otherwise waits: it joins the running turn
// at its next model call, or starts the next turn. A quiet Input changes nothing; the model sees it
// at its next call. A Reply takes any waiting wake inputs through its recorded request sequence.
// A final reply with no calls ends the turn only when no wake input still waits. A paused reply
// asks for another step. A Reply with a Fault ends the turn with the fault's code, including a
// partial reply cut by the model's output limit. When the last open tool call gets its result, the
// turn ends done only if an ending tool succeeded (EndTurn names it in EndedBy). Otherwise the
// model sees the results in its next step.
//
// A turn's inputs. EndTurn lists the inputs that started the turn (State.Started) and those a
// recorded model reply's request held (State.Taken), whatever the end code. An input a later model
// call took whose reply never came (State.Joined; the driver aborts that call under a stop) is
// listed too, so a cancel does not send its request again and a failed compaction does not loop.
// It waits again when the turn reaches its cost limit or the driver hits its step limit before
// sending the request. The split is decided when EndTurn is emitted, not at its turn_ended. The
// state then holds the listed inputs in Started and Taken and the waiting ones in Joined.
//
// Calls. RunTool is emitted only once tool_planned is in, and never for a call the state knows as
// started, marked may-have-run or done. A refused call can get a tool_result without starting.
// Any result closes its call, but only an OK result can make an ending tool end the turn.
// A ToolStarted or ToolResult for a call the state does not
// know is remembered as done, so no later reply runs that id. The state remembers each call until
// the checkpoint that covers its result.
//
// Stopping a turn. CancelRequested (code cancelled), LimitReached (the turn reached its cost limit;
// cost_limit) and CompactFailed (context_overflow, or history_refused when the compaction was the
// repair of a window a provider refused) stop the turn starting or running when Step
// reads them, and are no-ops otherwise or under a standing cancel: ApplyCancel{Turn, Kill, Code}
// writes cancel_applied with the code and lists the calls that may have a process, KillTool kills
// each, and the turn ends with the code once no call is open. No call of that turn runs after it:
// the log refuses a later tool_started of the turn. A cancel_applied sets the turn's code and closes
// each call of the turn that never started; a started one closes with its own result. A cancel and
// a failed compaction stop the turn at their own record (cancel_requested, compaction_failed). A
// limit has none, so LimitReached only emits the stop's records and changes no state: the stop
// applies at its cancel_applied, as a replay applies it, and a tool's result that commits between
// the two applies alike. Until then Step may still emit RunTool (a tool_planned in that window; the
// log refuses its tool_started, as ApplyCancel is carried out first) and CallModel (the last result
// in that window): the driver drops or aborts a CallModel once the state no longer calls and writes
// no model_reply for it, as for a cancel. The driver feeds LimitReached once per turn; a second one
// before the cancel_applied writes a second cancel_applied, which Step ignores. A crash between
// LimitReached and its cancel_applied loses the limit, which has no record yet: the new holder must
// detect it again.
//
// Compaction. ContextFull asks for a checkpoint by its method. Step chooses CoversTo, the newest
// seq the model has read that splits no call and covers no unanswered input of the open model
// call. The model has read the log up to State.Shown, the request_seq of the newest answered
// reply: no CoversTo passes it, so a result no request has shown yet (a may_have_run warning
// included) stays after the checkpoint word for word, and so does the newest reply. No CoversTo lies
// between the reply that made a call (the last Reply before its ToolPlanned, whose seq the state
// records as the call's Opened) and the call's result. While a model call is open, CoversTo stays
// below the oldest input that call took whose reply is not in the log, so the next window never
// holds an input without the reply that answers it; the inputs that started the turn count only
// until the turn's first recorded reply, which held them. A call a stop aborted is not open: no
// reply comes, and the turn's end lists the inputs it took.
// When no such seq is above the newest checkpoint's, Step emits CompactSkipped{nothing_to_compact},
// so every request ends in a logged outcome; while a Compact waits for its checkpoint it emits
// nothing, as that compaction's outcome ends the request. The checkpoint's core_state is the State
// after the event at CoversTo. CompactFailed says no method produced a checkpoint: Step drops the
// owed Compact and stops an open turn with context_overflow, or with history_refused when the
// compaction was the repair of a window a provider refused for good, as the window did not overflow
// (see Stopping a turn); with none open it emits nothing, and the next input tries again.
// Recovery abandoning a compaction under a stop emits CompactSkipped{stopping} but retains its
// pending state until CompactFailed{Stopping:true}, the durable terminal, is read. That terminal
// clears compaction and retries completion without changing the turn's end reason. A later holder
// therefore observes the same ordering between compaction termination and stop completion.
//
// Stops and holds. No session ends: a child takes a wake input after its first turn as a root does.
// StopRequested cancels an open turn as CancelRequested does and adds its origins to the holds;
// HoldSet holds the work of a session whose ancestor stops. While a stop or a hold is pending, no
// turn starts and no compaction does (CompactSkipped{stopping}); a wake input waits. A stop
// completes once its session is quiet: no turn and no open call, no compaction, the record of its
// children in (ChildrenStopping) and each of them stopped (ChildStopped), and evidence for each
// executor incarnation that started processes for the session (ToolStarted) that they ended: a
// ProcessesEnded whose cutoff covers the incarnation's last start (of the session's whole control
// group, for a lost generation), or CallsFenced. A tool_result is no evidence. Step asks for missing
// evidence with EndProcesses, once per newest request, and then emits CompleteStop for each stop
// not yet completing, which settles the waiting inputs that committed before it: they stay in the
// conversation and never run. A refused completion (CompleteRefused) puts its inputs back and its
// stop pending; the driver then feeds RetryStops. StopComplete and HoldReleased start a turn of the
// waiting inputs once nothing is pending.
// The last StopComplete clears its evidence-round markers. Recovery retains a round already
// recorded by EvidenceAsked, but drops an unrecorded request so it can be retried.
//
// Saved schedules. internal/core/agentsession/leancopy/testdata/schedules holds runs of events
// (*.sched, one event per line after an optional start state, as leancopy.FormatSchedule writes
// and ParseSchedule reads): the simulation tests write the events their driver fed to Step there,
// TestStepAgreesWithLean runs each against the Lean copy, and the replay tests rebuild the saved
// runs of a limit, a limit fed while a call runs, and a failed compaction.
package agentsession
