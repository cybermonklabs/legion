// Package agentsession is the pure core of a harness session: Step decides from the session's
// State and one Event (an event of the session's log, as ids, or one of the driver's own) what the
// driver does next, as Effects. It reads no clock, database, network or random source and starts no
// goroutine. Admit and Accept are the two rules outside Step that the Lean copy proves too: the
// gateway acknowledges an input with the seq of the entry it reached, and the log commits a fenced
// write only under the head's epoch before its lease expires.
//
// The Lean copy is internal/core/lean/Cores/AgentSession; internal/core/agentsession/leancopy
// compares the two after each event.
//
// # How the driver uses Step
//
// Decisions and facts. A decision is an effect the driver writes to the log fenced by its epoch
// (StartTurn, PlanTool, ApplyCancel, MarkMayHaveRun, EndTurn, Compact, EndSession,
// PublishChildEnd), and the model_reply the driver writes after a CallModel. Step applies a
// decision to the state when it emits it, and the decision's own log event confirms it
// (TurnStarted, ToolPlanned, CancelApplied, ToolResult, TurnEnded, Checkpoint, SessionEnded,
// ChildEndPublished; a model_reply is fed as Reply). The State keeps each decision not yet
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
// Acquire. On acquire the driver decodes the newest checkpoint's core_state with Init (an empty
// one is a new session: it then feeds Opened with the session's parent and one-turn flag), feeds
// every event after the checkpoint's covers_to_seq and discards their effects, since each was
// carried out by an earlier holder or is still owed. The events it feeds are the log's: each log
// kind as the event of the same name, compact_requested as ContextFull{Method}, and
// compaction_failed as CompactFailed except the records of CompactSkipped, which it does not feed.
// A rewind checkpoint is fed as Rewound, not Checkpoint. Events with no log record are not fed:
// LeaseLost, LimitReached, and ContextFull from a full window. A limit and a failed compaction
// each write cancel_applied with their code, and a cancel_applied or turn_ended of the current turn
// is followed whatever the turn's phase and whether a cancel stands, so a replay stops and ends
// such a turn as its holder did. It then reconciles the unfinished calls with
// the executor and feeds Recovered once, whose lists may be empty. Recovered emits every decision
// not yet confirmed and the outstanding work: StartTurn of a turn still starting, ApplyCancel of a
// cancel not yet applied, PlanTool of a call still planning, RunTool of a planned call the executor
// holds no live or exited process of (no tool_started is in the log, so it never started), Attach
// of each live or exited call (and KillTool under a cancel), MarkMayHaveRun of a started call the
// executor holds no record of or the driver did not list, CallModel of a model step whose reply is
// not in, EndTurn, Compact (while its boundary still splits no call and covers no unanswered input
// of the open model call, as Compaction says), Rewind, EndSession and PublishChildEnd.
//
// Turns. A wake Input starts a turn when none runs and no rewind waits. Otherwise it waits to join
// a model call or start the next turn. A quiet Input does not wake a turn; the model sees it at
// its next call. A Reply with calls plans them; one with none ends the turn when Final, unless
// a wake input waits, which takes another model call; a Reply that is not Final and has no calls
// takes another model call (a paused turn, or a Stop hook that continues the run: the driver feeds
// that reply with Final false). A Reply with a Fault ends the turn with the fault's code. When the
// last open call of a step gets its result, the turn ends done when one of the step's calls ends
// the turn (ToolPlanned with EndsTurn; EndTurn names it in EndedBy), and calls the model again
// otherwise.
//
// A turn's inputs. EndTurn lists the inputs that started the turn (State.Started) and those a
// recorded model reply's request held (State.Taken), whatever the end code. An input a later model
// call took whose reply never came (State.Joined; the driver aborts that call under a stop) is
// listed too, so a cancel does not send its request again and a failed compaction does not loop.
// It waits again only when the turn ends on its cost limit: it then starts the next turn as a
// starting input, and so runs at most once more. A closing session lists nothing of it and keeps
// it; the log holds it. The split is decided when EndTurn is emitted, not at its turn_ended: the
// state then holds the listed inputs in Started and Taken and the waiting ones in Joined, so a
// close that commits in between changes neither the record nor the state.
//
// Calls. RunTool is emitted only once tool_planned is in, and never for a call the state knows as
// started, marked may-have-run or done. A call a before-tool hook refused ends with its
// tool_result (status not_started) after RunTool and never starts. Step reads no result's status:
// any tool_result closes its call. A ToolStarted or ToolResult for a call the state does not
// know is remembered as done, so no later reply runs that id. The state remembers each call until
// the checkpoint that covers its result.
//
// Stopping a turn. CancelRequested (code cancelled), LimitReached (the turn reached its cost limit;
// cost_limit) and CompactFailed (context_overflow) stop the turn starting or running when Step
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
// seq that splits no call and covers no unanswered input of the open model call. No CoversTo lies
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
// owed Compact and stops an open turn with context_overflow (see Stopping a turn). With no open
// turn, an owed rewind can go ahead; otherwise the next input tries again.
//
// Rewinding. Only a root that is not one-turn can rewind. Requests wait in log order and stop a
// running turn as a cancel does. The log refuses turn_started while a rewind waits, so a request
// withdraws a starting turn, returning its inputs to Waiting without giving back its turn number.
// When idle, with no compaction or unresolved tool call, Rewind lists the waiting wake inputs.
// No new input can reach the log between that effect and the checkpoint it writes: after a crash
// Recovered can send the same list. Rewound removes exactly the listed inputs. The log commits
// the replacement inputs in the same transaction; the next rewind waits until the driver has
// fed them so its list includes any replacement wake inputs. If a close commits first, the
// session's end lists the unfinished rewind requests as refused. They stay in the core until
// session_ended commits so recovery can write the same outcome.
// The checkpoint state omits the rewind extension when all its fields are zero. An older driver
// refuses any stored checkpoint with the extension, even if the rewind has since finished.
//
// Sessions. A child or a one-turn root ends when its first turn ends. Only a child emits
// PublishChildEnd after session_ended. CloseRequested ends any session: it cancels an open
// turn and emits EndSession{closed} once it ends, or at once when no turn is open.
//
// Saved schedules. internal/core/agentsession/leancopy/testdata/schedules holds runs of events
// (*.sched, one event per line after an optional start state, as leancopy.FormatSchedule writes
// and ParseSchedule reads): the simulation tests write the events their driver fed to Step there,
// TestStepAgreesWithLean runs each against the Lean copy, and the replay tests rebuild the saved
// runs of a limit, a limit fed while a call runs, and a failed compaction.
package agentsession
