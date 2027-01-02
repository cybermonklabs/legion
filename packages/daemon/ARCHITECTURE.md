# Legion daemon architecture

`packages/daemon` is the Go module `github.com/sjawhar/legion/daemon`: the Legion daemon and the `legion` CLI.
The daemon admits issues, reconciles their selected task plans and supervises their agents.
Agents call its API through the Legion integration of their host: Oh My Pi, Claude Code, or Codex.
Only a Codex implementer's bound parent thread can act on the daemon claim through its Legion tool.
`docs/site/src/content/docs/legion/concepts.md` describes the workflow as people see it.

## Shape

The task workflow uses current state from Dispatch and the daemon's runtime records.

- Envoy deliveries cue the affected issue to read again.
  Boot and reconnect subscribe before listing active issues, then read each issue's current state.
  Ordinary reread notices can be combined.
  Reports and other actionable events keep their receipt identities.

- The daemon still applies intake facts from Envoy deliveries, API writes and supervision events.
  Handlers include admission (`internal/admit`), the blocker mirror (`internal/blockers`) and the retained phase workflow (`internal/workflow`, with its core in `internal/core`).

- Supervision (`internal/supervise`) starts, watches and stops the agents the record calls for, through a runtime (tmux or Agent Sandbox) and each agent's `legion worker-shim`, which dials the daemon's worker stream.
  The Codex bridge starts or resumes the claim's exact native thread over a private Unix socket, shared with Codex Envoy's queued delivery path.
  A claim-wide lock stays held by the bridge and native app server until both stop.
  After interrupted registration, the bridge can resume the recorded thread or retry an empty home.
  It saves an interrupted first rollout write outside the sessions directory before retrying.
  Codex shell tools use a Linux sandbox that masks the bridge's authority socket, the role's private capability, the gateway token, and the retained phase receipts.
  The parent role service and model provider read their credentials outside that shell sandbox.
  Managed working-copy preparation, handoff snapshots, and update head reads start through the runtime's Legion executable.
  The same native filesystem restrictions apply to each process and its descendants.
  A Codex implementation turn ends without completing its assignment.
  Only the applicable handoff completes it.
  The bridge waits for the lifecycle's acknowledgment of each event.
  A failed write, a missing acknowledgment or a lifecycle exit ends the bridge after bounded settlement of any current prompt, so the worker can resume the same native thread.
  The bridge's error output carries the lifecycle's, whose last line names the cause of an exit.
  Queued turns report numbered provider outcomes through the claim API.
  The supervisor orders them with direct prompt results from the shim and defers wait-expiry or design news while the exact retired assignment can still be restored.
  Wait news names an exact wait.
  An update-ask delivery leaves that wait standing only when the daemon recognizes the claim's issued key, including its once-forwarded form.
  When the native app server reports managed input in the parent turn, the bridge reads the role's published `wait-declaration-sequence` file and records the sequence in the consumption receipt before forwarding the input to the lifecycle.
  A hook context reaches wait news only after the installed synchronous hook succeeds in the parent turn and the lifecycle matches the reserved inbox receipt by digest.

- Envoy's own program (`envoy-agent`) runs beside an Oh My Pi, Claude Code or Codex agent that the launcher runs through ACP: it registers the session, holds the role and delivers the messages.
  The daemon orders it, and turns the receiving of the plugin inside the agent off, only when the role has its own login at Envoy, its environment names no server of Envoy's native path, and the launcher's hello says `envoyProgram`.
  Otherwise the plugin of Oh My Pi or Claude Code receives: exactly one of the two does, so that no message is lost or comes twice.
  For Claude Code the hello must also say `envoyCommand`: the image has the commands `envoy` and `dispatch`, with which the agent then sends.
  Such a start gets no plugin of Envoy's (`claude-envoy`): no plugin directory and no `legion` tool server.
  The worker image puts the plugin's skills beside the skills of each role for Claude Code and Codex, because an agent without the plugin gets them from nowhere else.
  Codex has no plugin that receives, so the daemon refuses its start there, or waits for a pod of the newest worker image.
  The plugin finds the program at `ENVOY_AGENT_SOCKET`, and asks it for the topics, the role and the inbox of the agent.
  Codex gets no tool server for Envoy: it runs the command `envoy` in its shell, which finds the program in the same way.

- A conversation of the harness has no launcher socket, so `envoy-agent` joins it at the harness's gateway instead (`-harness-gateway`, `-harness-token-file`, `-harness-session`): it registers the conversation's session ID at Envoy and submits each message with `_dev.theorem.legion/submit`, as the gateway's relay service `service:envoy`, which the gateway lets message a session and not read it.
  The ID that the program gives a message, the same for each copy that Envoy stores, is the submit's delivery ID, so a message that Envoy sends again adds nothing.
  The program acknowledges a message only after the gateway answers with the input's place in the conversation's log and no quarantine reason, or refuses it for good.
  It keeps a message that the gateway cannot take now without holding up the later ones: a conversation set aside, `forbidden` (which the gateway also answers while the conversation's tree has no free slot), a gateway with no submit method, and a call with no answer in 30 seconds.
  A message that stalls the gateway, or whose submit loses the connection a second time, goes behind the others and waits some seconds.
  When the gateway refuses a message's pictures, as invalid or too large, the message goes again once with a line of text for each picture.
  The program ends, and leaves the message to Envoy, when the gateway says the conversation has ended or holds no such conversation; it serves no `envoy` command socket, since that socket belongs to the agent that starts it.
  A message that may wake starts a turn in an idle conversation, and goes into a running turn while that turn still takes input, else into the next one; a quiet one waits for the next turn.
  An answer in Dispatch comes back to the conversation because the conversation wrote as its own session: where a tool's environment sets `DISPATCH_HOST`, the driver sets `DISPATCH_SESSION_ID` to the conversation's own ID, over any value of `--tool-env`, `--tool-secret-env` or the session's spec.
  That is the environment a tool starts with, not a credential bound to the session: a tool can still change its own environment.

- The agent runner (`internal/agentrun`) runs one agent program over the Agent Client Protocol, with one package for each program (`claudecode`, `codex`, `ohmypi`) and the agent's records on the disk (`journal`).
  The launcher (`internal/launcher`) calls it in its own process for a start that carries an `agent` order: the run's host starts the program as a generation of the role, in the role's namespaces, and its daemon is the launcher's connection, so `launcher_turn_ended` goes out on it and its answer comes back past the command loop.
  One goroutine writes the start and the end of each turn into the journal, in the order in which the program says them, and no prompt starts while one of them waits to be written.
  When a person stops a turn after the program took its prompt, a result that comes after the end of that turn still belongs to it, so it starts no new try and does not touch the next message's turn.
  Only the ID of a message proves that the conversation shows it.
  The launcher sends a saved report or wait to Dispatch itself, with the login of the run that saved it and with the bytes and the key of its file, again and again until it has a final answer.
  The daemon has no part in that, so both also arrive while no daemon is up, or when no agent starts any more.
  The hello of a launcher that sends them itself says `sendsReports`, and it says `dispatchTaskStart` when its image has `dispatch task start`, by which the agent gets its task.
  Only a launcher that says both takes a start through ACP (`launcherconn.Session.TakesAgentRun`).
  A launcher from v41.31.0 to v49.2.0 gives each saved report to the daemon in a `launcher_saved_report` instead, if an agent ran through ACP under its role.
  The daemon answers that frame with an error and logs which report it is: the launcher keeps the file on its disk and sends it again, and the connection stays open.
  An unknown frame would end the connection, and with it each stop and start that waits for the launcher's answer.
  The agent gets its task with `dispatch task start`, which asks Dispatch itself and writes what it got into the file `task.json` beside the saved reports.
  The launcher only reads that file, and removes it before a new run of the agent, so a task that the agent started is always the one in the file.

- The launcher asks a worker about a launch of which the worker says nothing (`internal/agentrun/open_task.go`).
  It looks when a turn ends by itself: a task is started, no report of that launch is saved, and no wait that the agent declared for it is open; or a message said that a launch waits and the agent did not start it.
  The daemon's notice that a launch waits can reach the worker past the launcher, through the program's own Envoy plugin, so the daemon also sends the launcher `launcher_task_waits` for each launch whose notice Envoy took, and again after the session registered anew or the daemon started anew: the launcher counts that word as such a message.
  A wait is open until its `wake_at`, or until a later turn of the agent starts that is not a compaction.
  So an agent that answers another message during its wait, and ends that turn, is asked: it declares the wait again, or nobody would wake it.
  A background job that runs does not count as a wait, because a job that never ends would hold the task and nobody would hear of it: the question names the job and asks for a wait with a time.
  The question starts in the same step that saves the turn's end, so no message comes between them, and its ID has the launch and the newest wait for it.
  So a restart does not ask again, and the agent gets a second question about one launch only after it declared another wait.
  A new run remembers the launch that the file named before, until the agent starts a task or hears of the next launch: nobody else tells an agent that was started anew between two turns.
  The end of the turn also holds that ID and the launch, so the next run asks when the program or the disk failed before the question, or when turn admission was closed until then.
  A question that waits goes with the verdict on the next turn that ends by itself: the program can work by itself while turn admission is closed, and report.
  It never goes into a turn that works, and it does not start when the worker has saved its report by then.
  When the agent ends its turn again without an answer, the turn's end names the launch in `silent`, and the daemon tells the architect once for each launch.

- The controller's orders come the other way, on the same connection: the launcher's hello names the orders that it takes, and `launcher_cancel_turn`, `launcher_compact` and `launcher_task_waits` each name the generation and the conversation that they are for, so a late order for an agent that was replaced changes nothing.
  `launcher_admission` names only the generation: it closes or opens the runner's turn admission, or reads it, before and after a suspend of the actor.
  While admission is closed the runner starts no turn and a client's new message gets the hub's own error `admission_closed` and is sent again later; a turn that runs goes on, a stop still ends it, and a message that went in before the close gets its usual answer.
  A turn that the program starts by itself, as Claude Code does for the end of a background job, still starts, since the runner cannot refuse it, and sets `inputSinceClose`.
  The answer gives `closed`, `turnOpen` (a turn of the runner or of the program runs or waits for the journal), `jobsRunning` (a background job of the program runs; for Claude Code, a task that is not ambient in its last `background_tasks_changed` since the launcher opened it, or the end of such a task that Claude Code told (`task_notification`) and has not yet taken up, until its next `session_state_changed` idle), `resultWaiting` (the end of a job, what the agent has to read about a cancelled call, or the question about a task that the agent left open, waits to go into the conversation; the jobs that a person's stop ended do not count, since they wait for the next prompt, and a result that only the program has stops counting when a turn that the model completed came after what the runner told of it), `workOwed` (a new try, or interrupted or cancelled work, waits) and `inputSinceClose`.
  The launcher answers the admission orders of a connection one at a time and in their order, beside its other commands, so a stop never waits for them.
  A launcher without an agent run for the generation answers `unsupported`; an order that breaks the protocol gets `malformed`, an agent that has not opened its conversation yet `not-known`, and a generation that does not run or has ended `stale`.
  A compaction is a turn of the runner of its own kind, so the daemon sees an ordinary start and end.
  Claude Code and Codex send an update that says what became of it, and Oh My Pi shows it only in its saved conversation.
  The launcher does not try a failed one again, and work that failed before it keeps its own new try.
  A failed command of the program, a message whose first word is a command that the program lists, is the same: no new try of its own, and no count of a failed try.
  A program keeps a prompt that it took in its memory for as long as it lives, so the text of that message is written again only after the program has ended without showing it.

- The end of a turn goes to the daemon after each report that the turn saved has Dispatch's final answer, or an answer of Dispatch that can still change, and later ends wait behind it.
  A report without an answer goes to Dispatch in the middle of the turn too, one to two minutes after it was saved.

- A saved wait holds the end of its turn back in the same way until it is over.
  It is over when the agent has another launch or none, when its time has come, when a later wait or report of the same launch is saved, when a later turn of the agent has asked the model, or, for a job of the agent's own, when the program of the agent has ended, and then nobody sends it any more.
  A compaction and a command that the program answers itself end no wait, as in the daemon.
  Dispatch can still take such a wait late, from a request that was on its way when the later turn began.
  So the launcher then gives the daemon the end of the turn that saved the wait, and the daemon ends exactly that wait as interrupted.
  If the later turn has declared a wait of its own by then, Dispatch stores the late one as interrupted and the newer one stands: the ID of a wait is a UUID of version 7, which carries the time of its save.
  One function says that a wait is over (`whyOver`), from the files, the journal and the time at the moment of each use, and nothing keeps its answer.
  The number in each file gives the order of the saves, and the clock only the order of two files without a number or with the same one.

- When no agent runs, the launcher goes on with the saved reports and waits and with the ends that the daemon has not taken, and it tells the daemon how many reports have no answer, and how many of them and of the waits hold the launch open.
  When a report has no final answer 30 minutes after its save, the launcher names it in its state with the reason of the last try, and the daemon tells the architect of the issue once for each key.
  In a tmux pane the launcher uses the login of the pane, the file that `DISPATCH_TOKEN_FILE` names, which the agent's own `dispatch` command uses too.
  That login lasts longer than a run, and the launcher ends with its pane, so a report that is left then goes at the next start of the role.
  In a pod each start makes a new key, which ends the login of the run before, so a start waits until Dispatch has answered the reports of that run.
  It waits for no wait, because the next launch ends that.
  After 20 seconds the launcher says what the start waits for (`waitsFor`), and the daemon orders it again and charges no failure.
  The daemon replaces no pod whose disk ends with it while a report on the disk has no answer; an answer that came and cannot be written counts, and a wait without an answer does not.
  The same holds for a kept volume that the next pod does not keep, or keeps in another class or size.
  The agent hears of a refusal that its command did not get in a turn of its own, unless another report of that attempt counts by then.
  The journal gives the key of each saved report and wait to exactly one end, also after a restart, and an answered request is deleted only after that.
  A wait stays until a report of its attempt counts or the agent gets another attempt, and `dispatch task start` names the file of the newest wait of the launches before it to a later launch of the attempt, because no launch takes the wait of another one over.
  A report that came after its launch was over stays longer: `dispatch task start` names its file when the same attempt starts again, so that the agent checks the work that is there and does not do it again.
  When no process of the agent program is left, the runner reads the rest of its output, for at most two seconds, so that the clients have its last lines.
  When the agent program ends by itself, the runner returns only after each saved report and wait has its answer, however long that takes, and an order to end the run ends that wait.
  The launcher sends what is left then, also after a restart of its own, until the next start of the agent takes over.
  It also keeps the work that the launcher owes after an interrupted turn, or after a failed one with a new try, and a turn that the program started itself and that completes does not settle it.
  A disk that ends with its pod takes the journal with it, so the daemon stores with the claim which process ran the turn that the agent owes (`SessionRun.OwedTurnGeneration`): it owes one from the turn's first request to the model, until that turn ends or somebody stops the turn, the claim or its work.
  A task that leaves its agent, such as a cancelled one, ends the owed turn of a process that served it, unless the agent still has another open task.
  A project release, a pause and the end of the pod leave the owed turn, and the start order of the next run says so (`cutTurn`).
  A journal that knows the conversation decides alone and ignores that word; one that does not, as on a new disk, goes on with the turn.
  One process at a time has the journal open, and a second launcher of the same agent ends at once.
  When the journal cannot be saved until the runner ends, the runner returns an error with the number of turns whose end is missing there.

- A report counts only until Dispatch has the end of its launch, so the daemon tells that end only when the launcher of the agent names no report without an answer (`unansweredReports` in its state).
  A declared wait that is not over counts there as a report does, because the daemon would otherwise start the next agent at once, and that launch ends the wait.
  This matters when the launcher started again, or when the daemon ordered the end of the run: an agent that ends by itself has its answer before the launcher tells its end.
  An answer that can still change holds no launch open, because the next agent has to repair what it names.
  While that launcher is away, the daemon waits for five minutes at most, and it does not wait when the pod is gone.

- More ACP clients join the agent that the runner runs, on a local socket (`internal/acphub`; the names of the connection are in `packages/envoy/legionacp`).
  Each `session/update` of the program and each start and end of a turn gets a number, the same for every client, so a client that joins late or again asks for exactly the lines that it does not have.
  The lines are in unlinked files, and memory holds where each one ends, so a slow client holds up neither the program nor another client, and it loses its connection when the launcher can write nothing to it for 30 seconds.
  (The kernel takes the next bytes only when there is room for some 30 KB of them, so a client that is behind must read that much in this time.)
  At the end of the run each client has at least 5 seconds for the rest, and the end of the session is its last line, also when the journal cannot be saved.
  The hub keeps at most 128 MiB of them, on the disk with the role's journal, and drops the oldest quarter at that size.
  When that disk is full, it drops all but the newest quarter, and a line that still finds no room is lost and its number stays free: the agent goes on.
  A client that asks for older ones gets an error with the first line that is still there, and a client that is so slow that its next line is gone loses its connection.
  A join says what still holds of the earlier lines, for the agent's own conversation and not for those of its subagents, and an update that changes nothing of it, such as the settings again, gets no line.
  A compaction whose end the program did not send before it ended gets a line that says it failed.
  Each message of the run has its lines once, also when it goes to the program again for a new try.
  The numbering begins again with each start of the program, because `session/load` then sends the conversation again: a client sees a new name of the log and starts over.
  The program's own connection stays with the runner: clients never speak to the program, and only the runner knows which turn runs, so a stop goes through it and names the turn.
  The hub believes a connection that says that it may write.
  Every 20 seconds the runner asks the program a question that changes nothing and that the adapter before the program cannot answer alone, and after 30 seconds without an answer the clients see that the program does not answer.
  A long tool call does not stop the answer, so only a program that hangs shows so.
  When the adapter answers that the program behind it has ended, the runner ends the run, also when no turn runs.
  An agent has the same user as the launcher, so the mode of the socket does not protect it: it is in the roles directory, over which each role's mount namespace has an empty file system.
  The controller's pod is built as the pod of one role, so this holds for the controller too.
  A launcher without `--roles-dir` has no such place, so nobody can join its agent, and its log says so.
  The commands in `beside` of the agent order run outside the role's namespaces, get the path of the socket, and start again when they end.
  After the end of the run they have up to 5 seconds to finish their work and exit, then the launcher kills them.

- The messages of people and of other agents come through the same socket (`internal/agentrun/messages.go`).
  One lock decides for each message whether it goes into the turn that runs or starts a turn, so two clients that send the same message at once put it in once.
  The sender names each message, and the journal has that name before the program gets the message, so a repeat gets the same answer and does not go in again, also after a restart.
  The launcher takes a message during a turn for each program: for a program that takes none itself, the answer comes when the turn is over.
  When no message can go in, the answer says why: no turn runs, a person's stop holds the message, or the message is a command of the program.
  A message is saved when the program's own conversation on the disk shows it, and from then on its name never goes in again, however old it is.
  The good end of a turn that a client's message started proves it too, in the same save as the end, whatever the conversation shows.
  The launcher remembers a name for seven days when it did not find the row in the conversation; a later repeat can go in again.
  For an order of the daemon and for the result of a job, only the conversation counts.
  When a message went into a turn that ended well or died, and left no trace there, it goes in again only as a prompt.
  After a stopped or failed turn it can also go into a turn that runs.
  The journal counts the turns of its own that the program or the launcher did not survive; after the third one the message is refused, and stays so.

- Only a request to the model is work: the journal saves with the first request of a turn that the model was asked, and a turn that asked nothing, such as a command that Claude Code answers itself, lifts no stop, settles no debt and counts as no try.
  A program that cannot say when it asks the model, such as Codex or Oh My Pi, has each of its turns counted as asking it from its start.

- After a model error that a new try can clear, the launcher tries again by itself, as many times in a row as its order says, and the end of the failed turn after that says that it was the last try (`lastTry`).
  After an error that no new try clears, such as a bad request, a conversation that is too long or a refusal of the content by the model, the first failed turn is the last try.
  The daemon decides the claim with that end, once, also when the launcher sends the end again.
  An error that the next message would meet too fails the claim of each role with the cause `provider_error`, as it does for an agent that the launcher does not run.
  New tries that ran out and a refusal of the content end a worker as exhausted, and an architect keeps its process, so its next message gets a new try.

- When a message went into a turn that ran and the conversation has it, it is unread until the model answers a request that had it.
  No start or end of a turn, no failure, no compaction and no new launcher changes that: the journal keeps the mark, and only `readUnread` takes it away.
  Codex can write a message into the conversation at the very end of a turn and ask the model nothing more, so when no turn runs and nothing else starts one, the launcher starts one turn that points to all unread messages.
  The count of the failed tries goes on in that turn, so after a last new try it has one try.
  No message gets a second such turn: when it fails for good, the next turn has the messages.
  Only a message that the launcher found in the conversation after that turn began gets one of its own.
  A message that Oh My Pi keeps when its turn ends is unread too, although the conversation does not show it: the turn that points to unread messages is the prompt that Oh My Pi gives it to the model with, so that prompt has none of its words.
  Oh My Pi 19 puts the message right behind that prompt, so the prompt names both places.
  The journal keeps that mark until the next run, because the message is only in the memory of the program.
  For a program that keeps messages, the journal therefore also has the words of each message that went into a turn, until the conversation shows it: when the program ends first, the next run gives each such message a turn with its words, the oldest one first, also when its sender does not repeat it.
  After a person's stop that turn starts only after the next prompt's, and a stop of that turn itself drops the message when the conversation does not show it.
  After a person's stop, a full context or a refusal of the model no such turn starts before the turn of another prompt has asked the model and ended, and no turn starts to tell the agent of a refused report either.
  The end of a job that went into a turn that ran follows the same rule, and the journal has it before the program gets it.
  The launcher steers such a word only into a turn that has asked the model, since a word steered into any other turn starts work.
  When that turn is over and the conversation does not show it, the launcher looks for it for at least 1.5 seconds more before it gives it to another turn: after a stopped or failed turn, Claude Code can run a message that waited in a turn of its own, and writes it after the answer to the prompt.
  The launcher can send it before the program began the turn, and the program then answers that no turn runs; so the launcher sends it into that turn again, at most five times.
  When the launcher died before it found such a message or such an end in the conversation, the next one looks for it at its start.

- Before the launcher says that a message is saved, it syncs the program's conversation file, once for all messages that came into it since the last time (`rows.Disk`).
  When it cannot find the row, or cannot sync it, it says so only for a message whose own turn ended well, for a command that the program lists, once its own turn ended, and for a note of its own (a job that a stop ended or that a death took, a workspace that was made anew), once a turn that had the note ended well.
  The journal also keeps what an agent still has to hear of a workspace that was made anew, until the conversation shows the message that had it or a turn that had it ends well, because the program writes lines of its own before the first prompt, and a later start then cannot see that the workspace is the newer one.
  A note of its own that went with a prompt whose turn failed or was stopped goes with the next prompt again, also while the launcher still looks for it, unless the conversation shows it when that prompt goes out; the word about jobs that a death took goes again once the launcher has stopped looking for it.
  A Claude Code role that takes its tasks by command always has `LEGION_WORKSPACE_RECREATED=false`: its launcher makes the same comparison with the conversation that the run goes on with, and says it once, in front of the next prompt.

- No program writes a command, such as `/compact`, into the conversation in the words of the message (Claude Code writes a row of its own form under the ID), and a program runs it only as a prompt.
  So it does not go into a turn that runs, and it is saved when its own turn ended, unless the program died in that turn.
  A program also runs commands that its list does not name: an order that is one is saved when the conversation still does not show it a few looks after its turn completed.

- The launcher gives each try of a message an ID of its own in the `_meta` of the request (`dev.theorem.legion/messageId`), and the journal has that ID before the program gets the message.
  The program saves the message under that ID, so the launcher looks for the IDs of all tries and never compares words (`proof.go`): the same words from two people stay two messages.
  Claude Code can write several waiting messages into one row, and that row then has the ID of each one, in their order.
  No released adapter keeps the ID, so the build of the image changes the adapter (`docker/change-acp-adapter.sh`), and the changed adapter says so in its answer to `initialize`.
  No program promises to keep it, so `scripts/e2e/agent-view.sh --case message-ids` must pass for each new version of a program or an adapter.
  The launcher does not start an agent whose adapter does not say so: without the ID, a new launcher could not tell whether the program has a message, and could give it a second time.

- When a person stops a turn and the conversation does not show a message that went into it, every client sees that the message is dropped, and nothing starts by itself with it until a later turn completes.
  A prompt with it before that is refused and starts nothing.
  Its sender can still send it into a turn that runs and has asked the model, and when that turn fails without it, the stop holds it as before.
  Before the first request of a turn to the model, the message waits for that request, and is refused when the turn ends without one.
  While the turn of a command has not asked the model, such as a command that the program answers itself, the message is refused at once.
  Oh My Pi keeps a message that the model did not read and gives it to the model with the next prompt, whoever sends that, so there the clients see that the message is waiting, the stop holds it until that prompt, and a repeat does not go in.
  When the program ends first, the message is gone, and it is dropped as above.
  A message whose own turn failed is dropped too, once that turn gets no new try and the conversation does not show the message.
  After a full context or a refusal of the model no turn starts by itself, because the next one would end in the same way.
  A command that would put the agent into a mode of its own, such as Codex's `/plan`, is refused and is not among the commands that clients see.
  The writer of each message is in the journal while the message is in flight, and then in a file beside it (`writers.jsonl`), under the ID by which the launcher knows the message again, because `session/load` sends the conversation again without the writer.
  For Claude Code and Codex that is the ID that the program gives the message.
  Oh My Pi gives each message a new ID each time it sends the conversation, and an Oh My Pi that can do so names beside it the ID under which the launcher sent the message, and gives each line its own time.
  Where it names only the cursor behind a message, the launcher finds its ID in the row that this cursor names, with one look into the conversation for each start, and a message without a cursor has no writer.
  It also makes one text of a note of the launcher and the message that the note went with, and it can keep other words than it got, such as the text of a skill in the place of its command.
  So the launcher saves in that file, before each message goes to Oh My Pi, a digest of the text that Oh My Pi should keep, and the length of its own note in it.
  Only where Oh My Pi sends exactly that text again do the clients see its writer, and then they get the note and the message apart.
  Where that file does not tell, the clients see no writer, and never a guessed one.

- A client that may write can also change the agent itself through that socket, and the runner does each of these three things for every program.
  A `!` command (`shell.go`) runs beside the program, with its directory and its environment, also during a turn, one at a time and for at most 120 seconds.
  Only a person runs one: a connection for many writers that names an agent, Legion or nobody as the writer is refused.
  As each command of the launcher for the role, it has a home layer of its own in memory: it does not see what the agent wrote elsewhere in its home, and what it writes there goes with it.
  Its ID is on the disk before it starts, in `shell.jsonl` beside the journal, so it never runs twice, and one whose end a restart hid says so.
  The next prompt begins with what ran and what came out, and the clients do not see that as words of the person.
  A setting (`settings.go`) goes to the program, and all clients get what then holds, also where the program tells only the one who asked.
  The journal has each setting that a client chose in this conversation, in order, and the runner sets them again at each start, before the clients see the session, because the program forgets them.
  Plan mode is refused, because an agent of Legion has no tool to leave it.
  A side question (`copies.go`) goes to a copy of the conversation that can only read: Codex runs it in its read-only sandbox, and Claude Code gives it no tool, no tool server and no hook.
  Oh My Pi answers it in an aside, as its `/btw` does, and only a version that says so is asked: an older one opens a whole second agent.
  A copy is of the whole conversation, so one that names a cursor is refused.
  What the copy says reaches only the client that asked, and the program deletes the copy when that client leaves.
  A line of a session that the program did not name yet waits in the hub, and 1 MiB of such lines is the limit.

- A client that may write can also take a message back (`rewind.go`), when the program sent a cursor for the place before it, which none does for one that went into a turn that ran, and only Oh My Pi does for the first message of a conversation.
  When somebody else wrote since the last line that the client had, the answer says so and nothing stops.
  The answer is `busy`, and nothing stops, while another turn runs and nobody knows yet whether a stopped message is in the conversation.
  Otherwise the runner holds every new turn back, stops the turn that runs, and lets the program take the message and all after it out of the conversation.
  A message that Oh My Pi kept from an earlier turn went to the model behind the next prompt, so it goes with that prompt, and the runner names it too.
  What went stays where Oh My Pi keeps its conversation, in the database or in a file, so the launcher reads only the rows from the first one to the present end of the conversation.
  The journal keeps the ID of each message that went, so none of them goes in again, and the launcher owes nothing more for their turns.
  It also keeps what each note of the launcher's own said, such as that the workspace is new or which jobs died, until that note is taken back.
  Such a note then comes again with the next prompt, and so does the end of a job that no message told of yet (`unsaidAfter`).
  It has these IDs before the program is asked, and a launcher that dies before the answer counts them as taken back.
  A program that does not answer within a minute is ended, because nobody can tell what its conversation holds.
  When the stop came before the program wrote the message down, the program refuses the cursor.
  Claude Code can still write it about a second later, so the runner asks again for five seconds; a message that is not written by then counts as taken back too.
  The agent reads again of a `!` command that only a taken-back prompt told it of.

- A launcher can end before it found a message in the conversation.
  So at a start the runner looks for each message without a proof before the program sends the conversation again, and those lines have the ID and the writer too (`findWriters` in `writers.go`).

- The session of an agent of the new way is the ID of its ACP conversation and nothing else, so the launcher takes `ENVOY_SESSION_ID` out of the program's environment: Claude Code's plugin reads that variable before the ID of the conversation, and a program that carried one would register under one name and report its turns under another.
  The state directory, and Claude Code's directory in it, is one path for the launcher and for the role, because the issue's volume is mounted at the same place in both; only the private directory of a generation has two views, and a path outside the role's own directory is refused by name.
  The launcher reaches the files of a Claude Code or Codex conversation, the journal, the `!` commands, the lines for the clients, the saved requests and answers, the text of the role and the enrolment file only through `rolefile.Walk`, and refuses a transcript path outside the config directory.
  Codex and Oh My Pi read the text of the role themselves, at each start.
  What lies below `/var/run/legion` it takes from the real path of the directory that the image and the pod give, resolved once, because `/var/run` is a symlink in the image.
  Each file of a run is read in the pod's image before the run begins, and the error names the file, the sandbox and the pod, because the launcher knows no name of its image.
  The keeper takes a fence for each conversation of the run, and it reads that its generation still holds the claim before it turns to another conversation, a new one or one it left; a launcher whose claim a later generation took then saves nothing more.
  Each conversation's source list goes with its transcript: the keeper claims, saves and reads both again under that conversation's fence, and a list whose row holds entries already goes on growing where the transcript beside it is no longer saved.
Where the disk lacks entries of that list and the transcript there holds no words beyond its row, the keeper appends them and never replaces the file, because the plugin can be writing to it.
  An end of a turn that was saved before a restart goes out under the run and the conversation in which the turn ran, not under the one that sends it, and the hello says which of these frames the daemon takes.
  A living process is served according to its recorded order, across a configuration change or daemon restart; the configuration chooses the next process.
  An agent that has ended a task wakes its issue's task pass by one idle report: a task of a plan, one that an import carried over, the notice after a relaunch and an agent run alike, and also where a restarted daemon learns that the turn ended.
  The report goes out once the turn is over and the prompt's result is known.
  Where the daemon retires the ended delivery itself, the report also waits until the retirement is written, since the pass that it wakes reads the row; a task of a plan stays pending, so its report waits for no such write.
  A held message without a task launch is consumed by a legacy process before that role switches to tasks by command, while the daemon's own relaunch sentence never holds back a command task.
  A process that takes tasks by command refuses new unbound typed deliveries before they can enter its queue.
  Agent-run support is enabled at boot only for configured roles or a recorded living agent run, before the runtime advertises it.
  An interruption is marked as told by the runner only when both the ended process and its living replacement were agent runs.

- The daemon itself registers the conversation that a launcher tells it, binds it at the secrets broker with the key that the launcher made, and says that it is ready, for each agent that a launcher runs: it takes the same step as a plugin's `POST /legion/v1/claims/register` and `/ready`, so an agent without a plugin works too.
  Each state of the launcher asks for it and the claim's machine completes it once for each launch, so a plugin that registers the same session keeps its secret, a refusal stays in the claim's `lastStartFailure` until the next state succeeds, and a restarted daemon needs no record of it.

- What a start says to a process that takes tasks by command, and that its task and its catch-up do not say, goes as one message to the session the claim runs: when the start is done, the message takes the place of its outbox row under the same ID, and it names only that start.
  Its text is written once, when that session is ready to take it, in one transaction with the marks of the news in it: the start's own words if they still hold just before, and the news of the approved design that the agent is owed at that moment.
  A try that failed sends the stored text again under the same key, and what the agent is owed after the write goes as a message of its own; the next such message of an agent is written only after the one before it has ended.
  A message that a daemon before this rule stored has its text already and goes without that order.
  News alone starts no such agent that a person stopped or whose launches ran out: it waits as a message for the agent's next session.

- When an agent can take news of the approved design again, the daemon looks at the news of its tree again, and the transaction that writes that change queues the look: an agent takes its typed task or the task is withdrawn, a claim leaves a state that is gone, or a person's stop of it is lifted.
  A start of news lifts no stop: for a typed agent whose stop holds it ends without acting, and the lift queues the look.
  A start of news keeps such a look from its agent only until the start has begun, because it reads the news when it begins.

- A stop by a person or the controller ends the start that waits for an architect, once that start runs under it.
  So the transaction that lifts the stop queues the start of the root's step of now, if the agent was never given that step and no start brings it (`workflow.ArchitectStoppedEntry`).
  A start that the stop ends locks the row of the claim before its end is stored: if the stop was lifted meanwhile, the start runs again, because the lift saw it and queued no other.
  A root that Dispatch stopped gets no step this way: the lift of the claim's stop gives its architect no leave to work.
  Nothing looks at an idle architect for a step that it may have lost: a start that waits outlives a failure, a death, the daemon's own end of the session, a pause and a restart, because its row stays in the outbox.

- A person's stop also holds against the end of a wait that the architect declared on a person.
  While it holds, the daemon queues no word of that end, and a word that meets the stop ends without a start.
  The transaction that stores that end forgets that the word was queued, unless the claim was already given it: then that delivery stays, and the word is not queued again.
  After a retry or a newer start lifts the stop, the daemon reads the issue again, and that read queues a forgotten word once, if the wait still stands (`reconcilePersonWaits`).
  The word serves its wait and not a generation: when the issue's next generation starts while the word waits, it is said in that one.
  The word is also forgotten where its start ends for another reason before the architect was given it, for example because the issue left the workflow (`forgetUnsaidWait`).

- A command of the role holds its generation before it makes its home, and no command starts for a generation that has ended, so a stop that reads no child and a next start cannot run beside the commands of the generation before them.
  Each command builds its home in a directory of its own, which goes when the command ends; the directory that holds those homes goes with the last command out.
  A command's process group is ended while the leader is not yet reaped, because a reaped leader's ID is free and the kill could otherwise reach another group.

- Clients carry the daemon's own writes out to other services, among them Dispatch, the Envoy listener and GitHub.

## Invariants

- Different issues can reconcile at the same time, with work for one issue ordered by that issue's revision and key.
  Admission, pause and release keep their own records.
  Task reconciliation takes no shared project lock, except to apply a fact or to record a changed priority or the close of a delivered issue, and holds no database lock across a network call or process start.
  Existing wakes retain their source receipts and cue the issue that needs to read again.

- A pass of admission gives a starting slot only to an issue that it has read at Dispatch.
  Two passes read the waiting issues, the owed pass and the pass over a listing.
  Each also reads the project's order there, last and right before its transaction (`readOrderForPass`), because the event that carries the order can come after the event that freed the slot.
  So the order is never older than what the pass knows of the issues, and no transaction waits for Dispatch.
  The pass over the listing at the daemon's start reads the order after its transaction, because that transaction marks the stored order as unread.
  For a session's `todo` of a child, a pass reads the child's parent alone, and it can give the parent a slot by the order the daemon has.

- A read of the order that fails or takes too long holds no slot back: the daemon writes a warning, and the pass goes by the order it has.
  The owed pass waits for the order at most `owedPassOrderLimit`, and a listing at most `listingOrderLimit`.
  The listing's limit is shorter, because an issue is in the line only after its listing and the listings run one after another.
  No issue that is new to the daemon waits behind the owed pass, but a changed status of an issue it has can wait for it.
  A Dispatch without the route has no order to give, so there the daemon writes no warning.

- An issue can lose its place for one slot.
  Nothing else is lost, but the issue can then wait long, because a slot is held for the whole run of a tree.
  A slot that comes free between the read of the order and the transaction goes by the order that was read.
  After a read that failed or took too long, it goes by the order that the daemon has.
  An issue that goes to `todo` is in the line once its listing is done, and that listing waits for the one that runs before it.
  The two reads of the order add at most twice `listingOrderLimit`, however many issues wait, because one listing takes all of them.
  A slot that comes free in that time can go to an issue below it.
  An issue that becomes ready after the owed pass has read the issues, by a person's answer or because its blocker ended, can be passed over by that pass.

- An issue that goes to `todo` while the owed pass waits for the order loses no slot to that pass, if its listing records it in that time.
  The listing is a pass of its own, and it gives or reserves a free slot; the owed pass is then out of date and gives nothing.
  If the listing waits for the order too, the owed pass can end first and give the slot to an issue below it, which is the same cost as above.
  Where no other pass ran meanwhile, the owed pass stops at the first issue in the line that it has not read, gives nothing below it, and wakes a listing of that issue.
  So does the owed pass that reads every issue again because Dispatch asked for it, also where another pass ran meanwhile.

- Four kinds of event are held back until the daemon has read the order: `workflow.task.dependency_changed`, `plan.recorded`, `pull_request.finalized` and `issue.pull_request_attribution_changed`.

- When reconciliation records a changed open status for an existing native workflow, the current Dispatch read advances its lifecycle revision only through a complete event range whose changes the read applies.
  The issue worker applies events with separate workflow effects.

- A write of an issue stores its whole row, so a writer that holds an older copy would undo what another writer committed meanwhile.
  The row counts its writes (`issues.row_version`), and a whole write from a copy that is older than another transaction's write is refused (`treelock.CheckIssueCopy`).
  A write of single columns raises that count only where a whole write stores those columns too; a stop is stored outside the whole write, so a pass of admission reads it again under the row's lock.
  `store.TransactScoped` runs a refused transaction once more, under the project barrier and the admission lock, so that no fact and no admission pass runs beside it.
  A confirmed priority (`ConfirmPriority`) takes neither lock and raises the count too, so it can refuse the second run as well, and the transaction then ends with that refusal.
  A decision that rests on an issue and writes no row of it holds the row with `KeepIssue`, which refuses an older copy too.
  A fact holds the project barrier from before it reads the issue until it commits.
  A changed priority that an event or a listing shows is recorded under the same barrier, with the admission lock taken after it (`store.TransactKept`): a transaction that asked for the barrier while it held the admission lock could deadlock with a fact.
  An admission pass holds no barrier, so before it writes an issue it locks the row, and only where its copy is still current (`LockCurrentIssue`).
  It waits for no row that a fact holds, because that fact can wait for the admission lock in turn.
  It leaves an issue that is held or has changed as it is and owes the next pass, which reads that issue again (`lockOrOwePass`).
  A queued root joins the tree of its parent only where a transaction settles the retained trees.
  So a pass that settles none opens no tree for a root that the last settlement left, and it leaves the next pass owed (`leftUnadopted`).
  The row holds the revision of Dispatch that its priority comes from (`issues.priority_seq`), because events and listings arrive in any order.
  A writer records no priority from an older revision.
  A listing that shows the recorded priority again raises that revision in a transaction of its own that locks the one row, so an unchanged listing takes no project lock.

- `intake.ApplyFact` commits a processed event mark in the same transaction as its handlers' changes before the delivery is acknowledged.
  Delivery is at least once and unordered across topics.
  An unspent fact or a refused production-check report leaves no processed mark, so a later delivery is judged again.
  The workflow engine names every fact type that a handler takes, also one that only admission or another handler acts on (`Engine.apply`, `internal/workflow/engine.go`).
  It answers a fact of a type it does not name in the same way and says so (`Result.Unnamed`): a missing name does not say whether another handler took the fact.
  `intake.ApplyFact` then writes one ERROR line for that event, with its type, its issue, its source and its ID, once the transaction commits.
  This path takes the pool's fact gate before it borrows a connection.
  It takes the exclusive project barrier after the transaction's opening batch establishes its identity and reads the leader epoch under the leader gate's shared key.
  The exclusive barrier also takes the older database-wide lock to exclude older daemons during an upgrade.

- Each reader of a durable consumer opens one pull at a time, for one message, so the time a message has to be acknowledged starts at its delivery.
  It opens the next pull once it has handled the message or handed it on, so it can have several in hand.
  The Dispatch reader hands its messages to two workers, and a reader that gets a kept role wake hands it to the queue of its issue.
  The NATS client forgets an open pull, without ending it, when its connection breaks or it misses the hub's heartbeats.
  So `consumeOwn` (`internal/intake/own_reading.go`) ends the reading there, once the message in hand is handled, and begins a new one on an inbox of its own.
  The hub drops a pull whose inbox nobody hears, but after a silent death of the network it can hold the old pull for up to 30 seconds beside the new one; a pull that it refuses with 400 was never open.
  Before each new reading it asks the hub for the consumer: the client asks by itself only after two unanswered pulls of one reading, and a reading here ends after the first.
  The reader ends with an error when the hub says that the consumer or its stream is gone, or when its connection is closed; it asks again after every other answer, such as a starting hub's refusal, and after none.

- The intake runs without the notification stream's own metadata, so its NATS user needs no right to read it.
  It does not look for messages that the stream lost.
  Instead the daemon reads the current Dispatch roster at each start, at each NATS connect and whenever it makes a missing Dispatch consumer again, without waiting for a read of the stream.
  An attempt to open that consumer that fails can have made it all the same, so the next one that succeeds has the roster read too.
  That read repairs the state of issues; a wake report, a stored notice or a hand-off that the stream lost stays lost.
  It takes the stream's age to be `subjectforms.NotificationRetention`, which Envoy makes the stream with; a deployed stream with another age is not noticed.
  What a reconcile must know of the stream, it asks through a probe consumer on the Dispatch consumer's own subjects.
  A probe with no answer is unknown: it never reads as idle or caught up, and the reconcile keeps its hold.
  A stream that is made again takes its consumers with it and starts at sequence 1, so a sequence means something only together with the Dispatch consumers it was read through: their names, creation times and filters, and the rank projects that the daemon selected last (`intake.DispatchSource`).
  Those are compared for equality alone, since a creation time comes from the clock of whichever server led.
  A failed attempt to change the rank projects moves no source by itself; it only refuses the reads that it overlaps.
  A read takes the count of attempts before the count of the changes that took effect (`fenceDispatch`): the other way round, it could pair an old selection with a fence that holds.
  A target and a position of two sources release nothing.
  What a read infers, that a consumer is idle or covers more than it acknowledged, releases only the hold it was read for, at the target the hold had then.
  An acknowledgement stays true, so one that reaches the target also releases a hold that began, or took its target, after the read.
  The hold poll applies a position once for each version of the hold, so held work that changed while its release committed stays held under a new version.
  Where the held work's target is not of the consumers that run, the hold poll reads one new target for all of it, which can include events stored since.
  A proof that a quiet consumer has handled everything holds for the one read it was made for: nothing remembers it, because without the stream's metadata no sequence says how far it reached.
  A failure record knows its message by the consumer, the stream sequence and the time the stream stored it, so a message of a stream made again is never taken for an earlier one at the same sequence.

- The daemon reads three wake subjects, the shared one and its project's own public and private ones, each through a consumer of its own, whatever the project's privacy and the daemon's NATS grant.
  One wake can stand on two of them with one event id, and it acts once by that id.
  The two readers of the project's own wakes start at the beginning of their subject when they are new or lost.
  They never start at the daemon's recorded place, since a newer wake that was applied moves that place past an older one that waits for its retry.
  So these readers read old wakes again.
  Whether a wake still has work is read before the project barrier: a marked wake, one that a discarded give-up of this project holds, and one for a session that no claim of the project holds end there, so an old wake holds up no other fact.
  That read writes nothing, and a run of wakes that end there writes its place at most once a second, because each write waits for the disk and a new wake waits behind them all.
  A discard writes no mark, because a replay of the discarded give-up by its id must still apply, so the transaction that applies a wake reads the discard again under the barrier.
  A replay by the id of any copy's give-up applies the wake; a replay of a consumer's give-ups follows the discard of another copy and closes its own record as discarded.
  A wake whose early read or place write fails is delivered again, as one whose handler failed.
  The first delivery of a wake that is already marked is taken for the other copy, so it is acknowledged alone: the copy that applied asks for the reload of a kept role wake's issue, also when it is delivered again.
  A reader that was lost before that reload was made delivers the same copy as a first delivery too, and then the daemon's next start, which reloads every open issue, makes up for it.
  A wake for a session that no claim of the project holds stays unmarked, so that the daemon of another project on the same database can apply it.
  A role names its project, so a role wake is always marked, also while the role has no agent; without the mark, a reader that starts again could start the agent that came later.

- Outside a fact and a pass of admission, a transaction that writes a person's kept decisions or the approval kept for a root takes the exclusive project barrier and then the lock of admission before its first row (`store.TransactKept`).
  A fact and a project-wide pass hold the first of the two locks, and the second too where they ask for admission; a pass of admission holds the second alone.
  Each can lock these rows and the claims of several trees in an order of its own, so a write outside both locks could wait for the pass while the pass waits for it.
  A claim's task request chooses its locks from a read before its transaction, so a request that read its issue as a child starts no root's architect, even when the issue has become a root meanwhile; the architect's next request does.
  One write needs neither lock: `parkDecision` keeps a single decision and locks no claim and no approval, so it never holds what a pass waits for while it waits for the pass.
  A task write of the supervisor takes them only where its task or the stored one names some of these rows, or its claim holds some (`store.TransactTask`).
  Such a task write can join a transaction only where that transaction took them itself, as those do that write owed worker events and the launch that a pause owes.
  An outbox row that names some of these rows is deleted under both locks too, since its deletion ends its claim on them and so writes them (`record.NamesKept`).

- A fact that asks for admission takes the lock of admission in the first handler of `admit.Handlers`, before a handler writes a row that a pass of admission writes too, such as Dispatch's copy of an issue.
  `asksAdmission` names these facts.
  A fact that only writes an issue is not one of them: the count of the row's writes keeps it and a pass from undoing each other.
  A project-wide pass takes the same lock before its first row.
  Every other fact, such as the confirmation of a task, takes the project barrier alone on its first run, with one exception.
  The handler of the stored notice of a message that nobody read (`intake.KeptNotice`) takes the lock of admission with `store.TransactKept`, before it gives back what the message named.

- One daemon is meant to serve a project: one Deployment replica, `internal/registry` on a state directory, `store.ProjectLock` on a database.
  `store.ProjectLock` is a session's advisory lock, so once the first daemon's session ends a second daemon can take it while the first still runs.
  A second daemon on one state directory stops at `statelock.Acquire`, which takes that directory's lock file, and the worker-stream listener refuses a socket another listener still answers on.
  `internal/issuelock` locks only within one process, so it does not hold two daemons apart.
  After the hold and the migrations, each boot takes its project's next leader epoch (`pg.Pool.TakeEpoch`), and each write's opening batch reads it under the gate's shared key: a write of an older epoch commits nothing, and its daemon exits with status 1.
  Only the migrations, the epoch take and the claim index build write without that gate.
  A write on any other connection that skips the gate still commits, with no error, after a newer boot has taken the epoch, so a change that opens such a connection gives its reason in its pull request (`internal/platform/pg/gatewalk` holds the list).

- A claim write that is older than the claim's row changes nothing and fails with `store.ErrStaleWriter`.
  `store`'s `upsertClaim`, which every write of a whole claim goes through, refuses a launch generation lower than the row's, and a tree that is neither the row's nor the one that the claim's issue is in.
  The leader epoch holds two daemons apart, and this rule holds two writers of one daemon apart, such as a machine that missed the answer to its own admission.
  The machine that made such a write reads its claim again from the row, also where the write would have taken over a recovered process.
  It compares no tree epoch: no decision reads `claims.tree_epoch`, and `claims.tree_left` marks a claim whose tree was opened again since the claim joined it.
  A write of a lower generation that runs no process is the exception in `Store.PutClaim`, `Store.AdmitClaim` and the replay of a pause's stop: they answer it as done and leave the newer launch's state as it is.

- The daemon's Postgres tables are its alone, and its schema is embedded and forward-only, so it migrates with nothing but itself.
  It brings the schema forward before it serves, and builds the indexes of `claims` in `store`'s `claimIndexes` beside the serving API rather than in a migration (`store.Store.BuildClaimIndexes`): a migration runs before the daemon serves, where an index build would stop every claim write while it reads the table.
  That holds for each migration after the base of `store`'s guard (`TestEveryMigrationAfterTheBaseLeavesTheIndexesOfClaimsAlone`); some migrations in the base build indexes of `claims`, `20261205105245_claims_reads` among them.
  The newest of them, `20261211045931_issues_lingering_roots`, builds `claims_issue_lifecycle`: claim writes wait for it within the migration step's own bound, and an operator may build it beforehand with `create index concurrently`, which the migration then skips.

- The rules of `internal/classify` are pure functions.

- One state machine per role claim (`internal/supervise`) is the only place process facts, agent facts, timers and API requests meet.
  It holds its lock through each runtime call, so an event during a relaunch meets the claim the relaunch left.
  It reads no configuration and knows no runtime's implementation; a runtime reports process facts only.

- The runtime suite (`internal/runtime/runtimetest`) checks the same process contract in tmux and Agent Sandbox for Oh My Pi and Claude Code.
  A runtime that can freeze a place without replacing its processes also tests freeze and thaw through `runtime.Freezer`.

- Tasks that reuse an agent wait for that agent to be free.
  An independent task with an available agent may start while another task is running.

- `internal/claim` imports no Legion package but `fault` and Envoy's `listenerwire`, whose generated `LegionProjectToken` turns a project key into a claim's project token, and `internal/paneuser` only small helpers: many packages name claims and the pane user, and declaring either in one of them would make it the root of the rest.

- `internal/stateevent` holds the state event shape, since `record` and `api` both use it and `api` imports `record`, so `record` cannot take it from `api`.

- The role-keyed claim state in the state lane is the claim selected by the whole-state projection, not the claim whose process wrote last.
  The daemon injects publication at the pool's transaction-final boundary, after every source mutation and before commit.
  The same dispatcher maintains every affected enabled lane in the source transaction, including a peer lane whose claim a foreign issue write changes.
  Change marks retain actual old and new owner identities; retained membership comes from stored project rows, never an issue-key prefix.
  Transaction-local marks are append-only exact values with no unique text key, so publication adds no composite-key width limit to source writes.
  Each owning lane consolidates its marks by issue, preserving descendant intent from any write.
  The marks of changed issues, the selected-state baselines and the queued events roll back with their transaction or savepoint.

- A linger deadline changes which claims the state shows with no write of its own, so `state_publication` holds the instant up to which the lane has published them, and each published state read shows claims as of that instant and never as of its own clock.
  The state source chooses its mode when it is composed: without a workflow it uses its own clock for claim visibility and publishes no state events, even when an earlier run left a publication cutoff.
  It disables only its own lane and still maintains an enabled peer affected by its writes.
  A publishing workflow commits its cutoff before serving, and a published state read fails if that cutoff is missing.
  Publication only moves that instant forward, and refreshes in the same transaction every issue that a deadline it passes can change: a snapshot taken after a deadline and before its timer agrees with its own sequence number.

- Publication takes all candidate claim-project token locks before the complete sorted set of state counters, then sorted project/issue baseline locks.
  The counter set includes pending ordinary state rows, so the deferred sequencer cannot invert the order.
  An immediate insert trigger records pending state intent separately from claim marks, so state-only writes join the same counter order without a mark heap.
  Discovery reads transaction settings before any table, and commits that enqueue no state row, publish no change and have no eligible linger timer need no outbox relation lock.
  A project-only candidate takes its counter even before a binding exists and rereads that binding there, without acquiring a token lock afterward.
  Write transactions run at read committed, so selection reads after the counter lock see the preceding publisher's committed source changes and baseline.
  That counter lock alone keeps one baseline for each exact project and issue: the publisher that holds it updates the baselines its lane already has and inserts only the absent ones, so no write may make a baseline without it.
  The baseline table has no unique key for this, because an index over both texts refuses the longest issue key that `issues` stores.
  A baseline is the state lane's record of what it published, not tree state, so the tree write fence leaves its table open as it leaves `state_publication`: one root's change can rewrite the baseline of an issue in another tree.
  The finalizer permits project reads only within derived publication; each underlying project-wide query retains its read fence for other callers.

- A boot commits its event first, its exact project-token/run binding and its full claim rebaseline in one transaction before serving.
  The dispatcher is installed before post-migration startup writes, so those writes can maintain a peer before the local run is bound.
  Peer publication uses the lane's bound run for all its pending state rows and preserves its visibility cutoff; only that lane's own publisher advances its clock boundary.
  Rebinding uses the exact pending-lane set discovered before the locks; state rows created by the publisher already carry that lane's run.

- The same baseline records synthetic issue presence from non-controller shown claims, including roles with no displayed worker.
  Only a key with no retained issue row in this project has that synthetic phase; initialization and removal never overwrite a recorded phase.
  A lifecycle outbox timer refreshes selection at each linger deadline without changing a claim or polling.
  The timer's outbox row ends only when the instant that `state_publication` holds has reached that deadline.
  A claim of this project on another project's issue goes on this project's lane, selected with no phase or run, since those rows are the other project's.
  The same rule applies when another daemon maintains this lane: retained keys use this lane's own phase/run inputs, and unretained keys use none.
  The pool hook covers daemon writes made through its supported transaction boundary, not arbitrary external SQL.
  The migration does not exclude older daemon writers that lack this finalizer; their writes have no same-source publication guarantee.
  Removing the binding and baseline schema requires stopping every daemon that shares the database; live schema removal is unsupported.

- Under `runtime.tmux.pane_user`, each pane's own command starts its shim as the pane user, and every act the daemon may no longer make in its own process crosses to the pane user through one bounded protocol: `paneuser.Switch` runs `sudo -n -E -H -u <pane user> -- <legion> pane-host <op>`, and each op and each answer line has a bound.
  Both run under the one sudo rule the operator writes, which admits `<legion> worker-shim` and `<legion> pane-host` and nothing else; the daemon never installs it.
  Without a pane user, a pane reads every key the daemon reads.

- The leak guard runs the shared public leak check and keeps no visibility: the only visibility it reads is the one the shared check asks `legion gh` for, read fresh each time.
  A pane's `legion gh` with no check named anywhere clears the call with nothing read.
  Where the check runs for a gh call, `legion gh` first copies these files the call names into a 0700 `gh-files-*` directory under the same base (`keepGhFiles`, `packages/daemon/internal/leakguard/gh.go`): a `--body-file`, `--notes-file`, `--input`, `--from-file`, `--field name=@file`, `--env-file` or `--recover`, the key file of `gh repo deploy-key add`, `gh ssh-key add` and `gh gpg-key add`, and each release asset of `gh release create` and `gh release upload`.
  The check reads those copies in place of the caller's files, though it reads no file of a `gh secret` call, and gh sends them: an asset by its copy's path, which keeps the file's name and its `#label`, and any other file as `/dev/fd/3` onward, so a file changed after the scan does not reach GitHub.
  A path that is not a regular file, such as a named pipe, `<(…)`, `/dev/null`, a device or a directory, is refused (exit 2), and so are files other than release assets that hold more than 64 MiB together, the bound of the check's own read of a call.
  Release assets count toward the same 64 MiB, because the base is memory: an asset that does not fit in what is left of them is refused (exit 2) before the check runs, naming the asset, its size and the bound, though the check itself reads an asset of any size.
  Send such an asset in a `gh release upload` call of its own, or upload one over 64 MiB from outside the role, such as from a release workflow.
  `gh gist create` (and `gh gist new`) is refused at the route, as the shared check refuses it.
  For a call with no release asset the directory is removed before gh runs, which reads the copies through open descriptors; for a call with one it is removed when gh exits.
  A gh call's log line omits `session`, `app_slug`, `owner`, `repository` and `guard` when empty, and its `guard` is `none`, `whole` or `refused`.
  The leak guard runs no rule file of the deployment's: `private_name_rules_file` in `legion.yaml` and `LEGION_PRIVATE_NAME_RULES_FILE` in the daemon's environment change nothing, and the daemon reads no file they name; boot and `legion config check` warn once of each.

- GitHub's API takes no idempotency key, so the relay keys each comment a session posts on a repository of an owner its gh bundle holds a directory for: a REST `POST /repos/{owner}/{repo}/issues/{n}/comments`, and a GraphQL `addComment` of the variable `$input`, under no alias, as `gh pr comment` and `gh issue comment` send it.
  A comment whose earlier attempt, made within 15 minutes, has no answer keeps that attempt's id and looks for the comment that attempt made before it posts: it waits until the latest send is 15 seconds old, reads the comments GitHub has, and reads again every 5 seconds until that send is 3 minutes old.
  With `LEGION_GH_KEYED_EVENTS=1` in the call's environment (off by default), the relay does not read every 5 seconds.
  It runs `legion events wait` once, from the attempt's first send less a minute until the latest send is 3 minutes old, for a `created` comment whose body holds the attempt's marker (`--match kind=comment --match action=created --contains body=<marker>`), on the comment's Envoy subject: `notifications.github.<owner>.<repo>.*.<n>.comment` for a REST post; for a GraphQL `addComment`, which names no issue, `notifications.github.<owner>.<repo>.*.*.comment` where the call names a repository, and `notifications.github.<owner>.*.*.*.comment` where it does not (an edge listener refuses that subject, so such a wait fails).
  An event whose comment body ends with the marker makes the relay read the comments once, when the event comes or when the send is 15 seconds old, whichever is later; the relay takes no other event as the comment's.
  Where that read finds no comment with the marker, or no such event comes by the bound, the relay reads once at the bound, and posts again where that read finds none.
  The relay starts `legion events wait` only where its own binary has that command.
  Where it has none, where the wait fails, as where an edge listener refuses its subject, and where the call gives no subject to wait on, the relay reports a failure on standard error and reads every 5 seconds from 15 seconds after the send until the bound, exactly as with `LEGION_GH_KEYED_EVENTS` unset, so it posts again only where that loop would.
  After a wait that ran, a read that is no answer is made again 5 seconds after it ends, past the bound where it must, until the look's reads and the 5-second gaps between them have taken as long as the 5-second loop had left when the look started (165 seconds for a look that starts within 15 seconds of the send, none for one that starts after the bound), so it makes no more reads than that loop would make from the same start.
  An owner or repository spelled in another case than GitHub's own name, whose subject matches no event, and a comment whose body the event cut short before its marker, get the read at the bound alone.
  With `LEGION_GH_KEYED_EVENTS=1`, a dispatch's look waits in the same way, on `notifications.github.<owner>.<repo>.workflow.<file>.requested`, for a `workflow_dispatch` run at the ref whose title holds the id (`--match kind=workflow --match event=workflow_dispatch --match head_branch=<ref> --contains display_title=<id>`).
  Envoy's workflow event carries no run title yet, so such a look lists the runs once, at the bound.

- The daemon's `POST /legion/v1/reviews/submit` route runs the same shared check over its final review body, footer included, and over each inline comment body before it creates a GitHub review (`checkReviewText`, `packages/daemon/internal/api/review_submit.go`).
  It checks each text as the body of a `gh pr review` of the repository the daemon serves now, a configured rename included, and checks again on an elapsed retry that creates a review; a replay or a recovery of a review already posted makes no GitHub write and runs no check.
  A refusal answers `422 REVIEW_TEXT_REFUSED` and a check that cannot run answers `503 REVIEW_TEXT_CHECK_FAILED`; each names `body` or `comments[<index>].body` and makes no GitHub write.
  The route takes the daemon's resolved `leak_check` setting: with it, a check the daemon does not find, or a check of another digest, refuses the review; with none, a daemon that resolves no check skips it, as a pane's `legion gh` does.
  The checker's environment holds none of the daemon's credentials.
  Other daemon GitHub writes run no check.

- Go is the source of truth of the API: `packages/contracts/src/legion-api.ts` mirrors `internal/api`, and its golden fixture holds the two together.
  A contract entry can hold a key or value it adds to the state back from a caller below that entry, so an older caller reads the shape it knows.
  The state word of an operator claim answer, and whether it holds `inTurn`, follow only the contract its request states: a request that states none, or an invalid one, is answered the stored state and no `inTurn`, as before the claim words, because a `legion claims` of that time states none and refuses a key it does not know.
  The current `legion` states its own contract on every request to an operator route, so it is answered the claim word and `inTurn`, the form the mirror declares.
  The state-contract exporter reflects the full state, observed state and state-lane message from their producer types, including their custom JSON representations.
  Dispatch selects its transport fields from those schemas without importing a daemon Go package.

- The daemon imports Envoy packages only from outside Envoy's `internal/`, which Go bars to another module.

- Durable notice and status-reason rows keep raw intent, their original row marker and their existing HTTP key.
  The reason of an ordinary status is a durable row of its own, so replacing a status assertion does not discard its reason.
  An ordinary status row from an older daemon holds its reason inside; where that row is dropped or ends without posting it, the reason takes the row's id and creation time as a row of its own.
  A reason that Dispatch refuses for good is the exception: the architect's `message-refused` notice tells it.
  A close reason waits until Dispatch confirms the close, then takes the close row's id and creation time, so two runs that finish one close find the same post.
  Such a reason replaces a row that another run still holds, because that run can end without queuing the reason.
  Before each request, and before a run that still holds its row ends without asking, the daemon reads the newest close request Dispatch holds for the issue: where it is this row's own and it closed the issue, the reason is posted and nothing is asked, even after a person moved the issue again.
  A run that lost its lease while it waited for the issue's lock ends at once: it reads and asks nothing, and it leaves every close request of the issue queued.
  A run of a close request that a step, a second `close_root` or a move of the issue dropped before it started asks for no close, so a person who takes the issue back is not overruled; a run that is already past its check of the lease can still close the issue.
  Its row stays only to look: under the same id, it posts its reason where that request had closed the issue before its answer was lost, and otherwise it ends.
  That row is due at once, because the issue's later status rows wait behind it.
  A dropped close request without a reason is deleted.
  A close that comes due while a run holds the issue's request gets a second request beside it, since Dispatch can have refused the held one already and answers a repeated request with its first answer.
  Every end of the held request but a refusal removes that second one, so it never closes an issue that a person took back after the first close.
  One function normalizes the complete marker-bearing text for both canonical measurement and transport; the durable payload keeps its raw line endings.
  Dispatch's notice receiver owns escaping party addresses and appending bounded artifact-refusal data before the ordinary comment transaction.
  The public `dispatchbody` package exposes that same interpretation for new-reason acceptance; queued rows are not re-admitted by a newer daemon.
  A receiver that does not serve the notice route leaves the row pending.
  The fixed intake fence and generic comment callers keep the ordinary comment route.

- The daemon reads the typed blocks of a stored Dispatch document only from Dispatch's own reads of them, the version read with its blocks (`dispatch.Client.VersionBlocks`) and the changes read (`ArtifactChanges`), never by parsing the document's Markdown.
  The daemon and Dispatch deploy apart, so Dispatch's build can be newer than the daemon's, and a Markdown reader older than the Dispatch that wrote a version drops each block it cannot read and reports nothing.

- The daemon declares its contract number to Dispatch on each request it sends (`dispatch.New`), at boot and every 5 minutes after, paused or idle (`declareContract`), with the boot's credential.
  Dispatch's server reads no `Legion-Daemon-Contract` header and records no daemon's contract, so no Dispatch read is gated on the declaration.
  The period is a fixed constant of the build.

## Decisions

### The workflow

- Dispatch owns the selected plan, task custody, attempts, reports, checks and delivery evidence.
  The workflow engine uses typed facts and local runtime state.
  Task state is derived from those facts.
  Repository history and document contents are outside the engine's decision input.

- The task receiver requests verified close when the selected task work settles.
  An architect's `close_root` request and the phase workflow's completion path use the same Dispatch close route.
  Dispatch decides verified close from its own evidence and commits the issue status.
  The daemon takes the closed state from Dispatch.

- One function decides what happens next for a task that the daemon starts: `taskgraph.NextStart`, in `internal/core/taskgraph/start.go`.
  It says what an earlier launch left to settle, which fact to read, what to wait for, and which session or new process serves the task.
  Its executor (`taskStart` in `internal/daemon/task_start.go`) reads the facts, carries out the one step that the function names, and asks again.
  The executor chooses no step: a refusal, a stale answer and a failed start are facts for the next decision.
  The checks right before a side effect (`taskLaunchHold`, `taskTreeHold` and Dispatch's confirmation) may refuse the step and never choose another one.
  An agent goes on in the session that its claim recorded, and the recorded file says only where that conversation lies.
  A session keeps the role that it started with, so a task of another role, or of a model that the session did not run, starts in a new session in the role of the task.
  A recovery notice speaks of the process of the session that is left, so it is dropped with that session.

- An agent that takes its tasks by command is given its next task in its open turn (`inTurn` in `internal/core/taskgraph/start.go`).
  The report of its earlier task must be accepted first, and the running process and its session must fit the new task.
  An agent that was started for a task is given that task in its first turn too, because its first words order it to start the task.
  Every other task waits for the end of the turn: one in another checkout, for another model or role type, at a commit that only a new process checks out, or for an agent whose tasks are typed to it.
  No decision about an agent in its turn starts, stops or replaces a process.
  A review task always waits for the end of the turn, because it starts a new process.
  After the task is bound, the daemon reads the issue once more, because nothing else in the turn tells the holds of the pod that the agent can have begun it.

- When Dispatch shows an issue done, its task reconcile releases each task the issue's team holds, and so stops the process the task's launch runs.
  It keeps a retro's task.
  It also keeps a task whose current attempt's launch the agent of an open retro after the close ran (`record.LingerRetroAgents`), until that retro ends, because the retro still uses that session (workflow's close spares that agent in `keptRetroAgents`); it starts nothing again for that retro.
  It also keeps a legacy production check's task (`legacyProductionTask`, a key under `generated/production/`) whose current attempt has no report yet (`taskgraph.Slot.ContinueAfterClose`), and may launch that task again after a verified close.
  A stop of the issue, a cancel of the task or a release under way still releases each of these; a person's removal of the done root's legion label also releases the retro worker's task.
  It keeps no retro worker's task whose claim failed or ran out of tries (`supervise.IsGone`), or is over: queued on the done issue while its role holds no open production check, as a stop of the agent, its own exit, the death of its process or the daemon's end of its session leaves it; that claim runs no process.
  A failed claim's retro ends when the workflow applies the claim's `ClaimFailed`, marked `RetroOnly` (`failsAnOpenRetro` in `internal/daemon/workflow_supervision.go`), unless the retro opened after the failure while a start that launches the agent again is queued (workflow's `endRetrosOfGoneAgent`); an over claim's retro may never end.
  The keep reads the open production checks of the issue for that rule, not the claim's stored over mark (`supervise.ClaimOver`): the store moves the mark only with a write of the claim or a move of its issue's status, so the mark stays unset after the last open check of the claim's role closes.
  A stop, an own exit or the daemon's end of the session reports the claim's durable state where its write leaves the claim over (`endReportsOver` in `internal/supervise/end.go`, for a worker's or an architect's claim, since an architect's claim can hold an owner's task), and on an open issue reports nothing; the death of the process reports that state too.
  The claim's task observation of that state wakes the issue's task reconcile, which releases the task.
  A check's close reports no state of the claim and wakes no reconcile, so the task that the check kept stays held until the issue's next reconcile; only a check that an earlier release opened can keep a claim so, since the daemon opens no production check now and each boot closes the open ones.
  When a retro after the close ends and its agent works no other open retro, workflow ends that agent with an `issue_close` row (`stopIssueAfterRetro`); the outbox then wakes the task reconcile of the issue whose task that agent holds, because nothing else reads a done issue again, and that reconcile releases the task.
  Each decision that names a task logs one info line, `task release: …`, that names the tasks it released and the tasks it kept, each with why (`internal/daemon/task_closed_retro_workers.go`); while it keeps a task, a decision that repeats the last one logs nothing.

- The retained phase workflow accepts worker requests through `handoff_complete` and `request_backward_move`.
  It refuses both where the worker's claim serves an earlier run of the issue, since that turn's step belongs to a run that is over.
  People and controllers may move issues through their authorized Dispatch status writes.
  An architect uses `sign_off`, `close_root` or, from accepting, `request_backward_move`.
  Only an architect grant permits `sign_off` or `close_root`.
  An architect starts a child it manages that never started by adding the child's own `legion` label and writing `todo` in Dispatch itself; `release_children` and `rerun_child` answer `410 ROUTE_REMOVED`.
  Where Dispatch proves the managing architect's session, that architect can park its started child in `backlog` and, from the same session, move it back to `todo` when the parent is unchanged and the child can run; a person or the project's controller restarts a started child in any other case.

- A session's status write is not a phase decision; the daemon can record the Dispatch status and leave the retained run in its own phase.
  A controller may park merged verification and resume its own project's stopped child with `todo`, without dropping its checks.
  A stopped root needs a person's own `todo` or one the daemon writes for a person's approval of its primary spec.
  An `issue.stopped` notice can leave out the stopped ancestor, where the daemon may not know that issue.
  Such a stop has the effect of a stop by an issue of another project; the record names `HiddenAncestor` (`internal/record/stop.go`) as its source, never the issue that got the notice, so that issue's own moves neither use up the notice nor gain authority over it.
  A listing can update the Dispatch status the daemon shows, but only the issue's own authorized event can resume a stop.
  A listing that shows a stopped issue at `todo` records that status at the move it proves, and no later than a `todo` the record shows whose event has not arrived; that event still resumes the stop, once.
  On the task route, a stopped root's own `todo` whose event never arrives reaches the issue worker's custody write from the read that shows it, a snapshot reload or a listing; that write clears the stop on it only where no later stop of the root (a move to a parked status or the removal of the `legion` label) follows it in the root's own log.
  Resuming a parent does not resume its stopped descendants.
  Stopped roots keep their queue entry and visible blockers without becoming eligible for a slot.
  Verification parks with no stop recorded still resume on an in-workflow status.
  Neither a session nor a controller can close it with a status write.
  A person's manual close does not record a check pass.

- Dispatch replays an idempotency key only on the route that kept it, so a daemon that moves a keyed status write to another route gives the write a key of its own there.
  `expected_sequence` then refuses a write that the earlier release landed, and the daemon reads the issue again.
  An admission whose own-write row stood before the refusal takes the daemon's own move to `in_progress` as the admission that landed; a person's move still ends it.

- Legion admits a root, an orphan as a root of its own, or a child only when that issue itself carries the `legion` label, so it can share a Dispatch project with people and other agents; a parent's label does not carry to its child.
  Under the main admission rule, P0 issues hold slots outside `admission_cap`, under a bound of their own where `admission_p0_bound` sets one.
  Dispatch's typed answer alone decides whether a native issue takes a slot.
  Its visible unfinished blockers and their source revision are kept separately for display; no admission decision reads that copy.
  A project that may turn private needs a database of its own: in a database that the daemons of two projects share, the row of a hidden child stays for its own project's daemon, so a parent in the other project still waits for that child.

- The design gate is the tree root's, and decisions are nodes of the spec.
  A closed gate holds a merger's start; closing it over a merger already running sends a notice and moves no phase.
  The daemon publishes each unfinished issue's tree gate state to Dispatch, an unknown state when its tree root is unavailable, and retries the publication through the outbox, except where Dispatch answers that it has no such issue (`permanentRefusal` in `internal/daemon/outbox.go`).

- An authored `plan.md` is registered at a specific version and supplies the task graph.
  Each runnable task has one role.
  Tests, reviews, joins and architect acceptance are tasks.
  Use `needs` for prerequisite tasks and `attests` for independent test or review targets.
  A check-only task can run without an implementation task or pull request.

- A retained phase completion writes its handoff in Dispatch under the session registered by the claim.
  A retry after a lost answer advances nothing twice.

- A finished report makes work available to a check or join.
  An ordinary dependent of a separately merging task waits for delivery.
  A join takes the named input revisions into one checkout and its agent resolves conflicts and prepares the assigned pull request.
  Checks of the join read the same revision.

- When no authored plan is selected, the daemon submits the project's default workflow to Dispatch as a task graph.

- The daemon persists the take request and readiness revision before asking Dispatch for custody.
  Dispatch confirms the task's current readiness and attempt before launch.
  The task, attempt and launch identify delivery to the worker and the report it sends.
  A lost answer can be retried with the same identity.
  Dispatch confirms a launch number only once each earlier number of the attempt is retired or sealed, so the daemon first retires each earlier launch that Dispatch holds and seals each number that Dispatch never got.
  Dispatch takes the end of a launch as a checkout mismatch only where the launch has no session and its placement names a revision or is an imported worktree, so the daemon asks for that end first for a launch that no process served, and retires the launch in the ordinary way where Dispatch answers `RUN_REPORT_CONFLICT`.
  The worker can report to Dispatch during a daemon outage.
  Where the daemon ended after Dispatch confirmed a launch and before it saved the launch's session, and the task then got its report, no start comes back to that launch, so the next look at the issue saves the session that Dispatch holds for the same reservation (`saveReportedSession` in `internal/daemon/task_launch_delivery.go`).

- Conversion stages durable identities before the daemon takes its leader epoch and imports each issue's records into Dispatch as one write.
  The same import can be retried after an interruption.
  Existing sessions keep their work, reports, waits and evidence.
  An issue starts no new work until its import and retained reports have settled.
  A wait that a worker declared before the import can end after it, at its time or when the issues that it waited for finish.
  The daemon then tells only the session that declared the wait, while Dispatch still holds that launch, and it starts no process: a worker that is gone goes on with the next launch that Dispatch gives.

- Dispatch groups a failure with reports from checks whose launches it had already confirmed and that attest one of the same task attempts.
  It sends the findings together and returns each named unmerged task once.
  An applicable CI failure goes to the implementation fix immediately.
  Later findings go to that active fix.
  An accepted historical report remains readable while the current attempt keeps its own evidence.

- The daemon writes the reviewer's round rules into each task and held message of the reviewer, under the project's `review_on_github` (`reviewround.Contract`), so a repository role file in `mode: replace` cannot drop them.
  Under those rules the reviewer posts its own GitHub review with `gh api`; Legion posts none.

- The branch belongs to the task and stays stable across plan edits.
  The brief names it: the branch of the task's id (`internal/taskbranch`) unless the task already holds an imported branch or a pull request, and each launch records the branch its brief named, so a renamed task keeps it.
  A launch that takes over the process of one whose session was lost is bound before it has a brief, so it takes that launch's branch.
  The producer or joiner prepares its checkout and opens or reuses the pull request when its task merges separately.

- Editing a plan preserves unaffected attempts.
  A role, model or agent edit applies to the next attempt, and the next brief uses the task's edited text.
  Cancellation of unmerged implementation requires a remote tag that Dispatch verifies reaches the retained revision.
  The tag stays available and the architect closes any pull request Dispatch identifies as obsolete.

- A review report carries its exact checked revision.
  A repeat review receives the previous report and revision for the same task.
  A GitHub review serves the repository's merge rules.
  The worker's Dispatch report supplies the task verdict.
  In a retained approval-mode phase round, the review App's decision must match the submission that an existing plugin's `submit_review` recorded in `submitted_reviews` for the claim, session and reviewed head (`review-routes-retained` keeps that route for such plugins).
  GitHub can rewrite `commit_id`, so use the recorded head.
  The daemon ends the review's body with a Legion footer, `<!-- legion: {"session":…,"phase":"review","head":…,"entry":"…"} -->`, for readers outside Legion, and decides no round from a footer;
  the footer names the entry only where the reviewer's claim serves one when it submits.

- In a retained phase round, a review whose submission reached the daemon (`recorded_at`) before the reviewer's entry was first raised decides nothing, whatever entry its record names and whatever time GitHub gives it: a submission can still be queued, in flight or half read when its task enters reviewing again.
  One that reached it after that raise decides, whichever entry it names, since a carried reviewer can submit before its claim serves the new entry.
  A step started again within its entry, as a relaunch on another role profile starts it, raises nothing.
  `recorded_at` moves to a retry's time only where no earlier post can have landed (`attempted_at` is null).

- At merge, Dispatch checks standing evidence for every named test and review and an independent pass for each included implementation task, except in the architect-only experiment.
  The merger works on the assigned pull request at its recorded head under the repository's rules.
  Its retro can run alongside it and holds neither the merge nor the close.
  Dispatch verifies close from protected delivery, current check passes, closed children and the absence of open defects and requests.
  The daemon asks that close when the issue's workflow snapshot shows every task delivered or passed and no merger still at work; it reads no check or pull request for that decision, from GitHub or from the snapshot.
  A merger whose task the plan dropped starts no more, so the daemon retires its launch in Dispatch once its process has ended and its launcher has no report left to send (`endMergersOfDroppedTasks` in `internal/daemon/task_launch_delivery.go`).
  Dispatch refuses a close it cannot verify, as with `CLOSE_CHECK_PENDING` until each required check passes; the daemon leaves the refusal standing and asks again at a later revision of the snapshot, as when a check result arrives.
  A defect found after delivery is a new task of the issue's plan.
  Cancellation and manual close convey neither delivery nor a pass.

- After an issue's close, the daemon starts one kind of queued task worker alone: the issue's own retro, where that retro is a task in Dispatch whose attempt is current and whose team holds its plan.
  It starts none once the cleanup of the issue's tree is reserved, and asks for that again right before the process (`TreeCleanupBegun`).
  Every close spares the retros that the daemon would start after it and a retro already at work, whoever made the close and also where the daemon first sees it in the project's list, and a verified close spares an agent still running a previously taken Dispatch production task too (`heldTaskCloseWorkers` in `internal/daemon/task_reconcile.go`).
  A close that reaches the engine without that list, as `close_root` does on a root that Dispatch already shows `done`, stops the retro's worker once, and the next read of the issue starts it again.
  A root that leaves the workflow, by a close, a park or the loss of its label, passes over each child that the daemon's own record holds as closed, so such a child's retro goes on (`beginLinger` in `internal/workflow/linger.go`).
  On tmux, where no pod pass runs, an agent that such a child still holds stays until a linger of the tree ends.
  A start that the wake pacing holds says at that moment whether it is the issue's own retro (`supervise.TaskStart`), and a close before its turn then leaves its machine in memory until the turn is spent.
  Each waiting retro of the issue keeps its machine too while its pod waits for an update round, since a sweep opens that round only for a machine in memory; it goes once a read of the issue succeeds (`keepWaitingRetro` in `internal/daemon/task_launch.go`).
  Whichever launch builds the issue's next pod gives a slot to each retro whose launch is open then, so one round serves them all (`OpenRetroClaims` in `internal/store/tree_lifecycle.go`).
  The grant route mints for that retro after the close, only for the process that runs its open launch (`lingerKeeps` in `internal/api/credentials.go`).

- The daemon submits no pull request merge and changes no merge setting.
  A merger report can lead the daemon to read GitHub.
  The protected merge evidence comes from GitHub.

### The pure cores and their runner

- `internal/core` holds pure decisions.
  A transition reads no clock, database, network or random source and starts no goroutine.
  The packages under `internal/core` import no other package of this repository, so tests can exercise each step as a function of its state and event.
  Test files are outside that rule, and so is the test helper `core/agentsession/leancopy/leanlink`, whose `leancopy` build imports `internal/testwait`.

- `internal/corerun` applies each core event under its subject's lock, commits the next state with the effects in one transaction and delivers declared wait points through the `corerun.Core` interface.
  The cores define the decisions.

- Task reconciliation reads a coherent Dispatch workflow snapshot for its issue.
  The worker scheduler orders reads for that issue while letting other issues proceed.
  The daemon resumes live launches by their saved identity and evaluates current state at boot.

- `internal/corerun/workflowcore` is the workflow core's adapter: it loads an issue's state from the daemon's tables, writes back what a step changes, and reaches the engine through an interface of its own (`Engine`), the port.
  Imports run one way: the adapter imports neither `internal/workflow` nor `internal/daemon`, and `internal/workflow` imports no adapter but takes its door to the core as an argument of `workflow.New` (`workflow.CoreDoor`), which the daemon builds over its runner and a test over `internal/workflow/workflowtest`.

- The composed step (`core/daemon`) gives each event to the core that owns it and holds the one table of obligations, `core_obligation_tables`, that every core opens, closes and withdraws through `core.Open`, `core.Close` and `core.Moot`: the table keeps each obligation's identity, owner and creation time, and a declared wait's deadline.
  An obligation has no work point, alert or outage, and time alone tells no one of it (INFRA-6532 spec R7).

- The one point the table asks is the deadline an agent gives its own declared wait (`core.Open`'s `Until`): an outbox row of kind `core_point` on a lane of its own (`record.LaneCorePoint`), due at that runner time on the core's clock, whose event the composed step gives as a wake to the core that holds the wait and to no one else.

- A root's goal check is a timed outbox row of its own (`goal_check_due`), not an obligation of the composed step, because a wake owes no work and has no deadline, alert or outage.

### Agents, workspaces and pods

- A claim keeps its session across restarts.
  Supervision records that a role took its delivery before it asks admission to run another pass.
  On a normal stop, supervision waits for this work before the daemon closes the store.
  Work that is still in flight at the shutdown's drain deadline is cancelled.
  `noticeArchitect` in `internal/daemon/notice_routing.go` chooses the claim a notice goes to.
  Catch-ups and owner-step notices stay with the issue's own architect in order across a relaunch.
  The root architect's ready launch and a recovered handout queue one tree catch-up per launch and issue generation.
  An answered wait queues its own catch-up once for that entry.
  The workflow records each notice key in the transaction that queues the notice, not when supervision records readiness.
  A restored launch without a notice key can receive another catch-up.
  Launcher warnings about a worker's overdue call, unsaved conversation or unanswered report wait for the executing team's architect when the team has that role.

- The settings list (`PI_CONFIG_FILES`) of a role that the daemon starts on Oh My Pi is never empty, and neither is that of a check that reads the settings of these roles.
  Oh My Pi fills an empty list from an `.env` file, the checkout's among them, so a repository could name settings that count as the operator's.
  A role's list starts with the daemon's own file (`OMPWorkerSettingsYAML` in `internal/runtime/omp_worker_settings.go`), the controller's too, in both runtimes.
  The tmux boot gate and the image probe read the settings of the roles without that file, so where the operator names none their list is `:`, which names no file.
  The answer engine runs no role: it names its one file with `--config`.

- The store holds each open decision about a conversation that is not saved (`internal/daemon/unsaved_conversation.go`).
  The daemon waits once after a failed save, so that it can tell the controller of many failures together, and then decides once whom to tell.
  The count that starts the wait commits the failure with its run, its time and its error, so the decision needs no later report from a launcher.
  They are in the key of a `processed_events` row, and PostgreSQL limits the size of a key, so the error is redacted and cut.
  The row ends in the transaction of its decision, or of the save that makes the decision needless; a failure that the hour between two notices holds back stays open.
  A daemon that starts takes up the open decisions of its project before it reads what the launchers told it, so a failure that is also reported again waits once.
  It waits longer than a launcher's longest pause between two tries to connect (`shimwire.LauncherReconnectCap`), since a launcher can still tell of a save.
  A run that no launcher has reported since the start can have ended after a save that nobody told, so the notice about it says only what the daemon knew before the restart.

- The worker host checks the current launch authority before exposing a task message.
  A project pause, a project release and a stop each block delivery from the affected launch.
  The daemon learns that a launch ended from the runtime before it starts a replacement.

- A project pause creates no role stop records.
  Running sessions keep their processes and conversations, and their pods stay.
  An operator's pause holds new controller launches and tasks until Resume, while the controller's running process and turn continue.
  During Pause, `POST /legion/v1/claims/task` can still remind a live role of the task it already took or an architect of its open acceptance.
  The daemon keeps the original process, session and generation while the pause holds a replacement before it releases the original claim.
  If the replacement already released its original claim, the daemon finishes stopping that process before holding the replacement until Resume.
  A launch that reaches Pause before entering the wake pacing waits there without taking a place.
  The pause gate also holds a claim that this daemon owns for another project's issue.
  A held role launch keeps its pacing turn if it had already reached it.
  A task start whose turn came during Pause joins the pacing again after Resume.
  Several role launches that received their pacing turns during the pause can start together at Resume.
  During Pause, no outbox row that launches a role, hands it a task or a message, or starts a production check's look is claimable (`pauseHolds`, `internal/record/outbox.go`).
  These are the `supervise` rows whose op is `start`, and the rows of the kinds `notice`, `phase_ended`, `hook_prompt`, `cap_prompt` (a kept prompt to an agent of a task), `role_message`, `update_ask`, `agent_message`, `report_return`, `check_wake`, `check_bound`, `wait_due` and `goal_check_due`.
  A held row takes no lease, so it keeps its place and spends no retry.
  A held message waits for its role to hold its topic again while that role is still active or has a launch owed, including a role stopped by an earlier daemon.
  Another pause holds that message again.
  An exit, failure, retirement or departure from the workflow ends that delivery.
  During Pause, `GET /legion/v1/state` carries `paused` with the pause's `id`, `since`, `by` and `reason`.
  Its `held` list shows each held outbox row, its kind, issue, claim where present, and the seconds it has waited.
  The `waitsOn` list can show pending stops left by an earlier daemon.
  The daemon logs `pause: the project is paused` with the pause, who paused and the reason.
  Against a daemon process that has run no release, `legion project release` answers 409 `PROJECT_PAUSED` during Pause, including a dry run, without recording a release or deleting a pod.
  The refusal names the pause that stands.
  A daemon process that has already run a release answers with the view of that release instead, paused or not.

- On upgrade, a pending `pause_stop` row from an earlier daemon is cancelled without stopping the role.
  The daemon logs `outbox pause stop ended its stop row` for such a row, with its cancellation.
  At boot, pending stop rows left by an earlier daemon are expedited so they can be cancelled.
  The resume's transaction cancels any pending stops left by an earlier daemon.
  It also queues the starts an earlier daemon already recorded as owed.
  An earlier daemon's `pause_stop` row that is still present after Resume ends without acting.
  Where the earlier daemon already stopped a role and recorded that the pause owes it a launch, Resume keeps the exact claim generation and releases the owed launch.
  This includes a launch recorded after Resume when an earlier stop cut the worker's start short.
  For a task worker, the roster reads the queued claim before starting the owed launch.

- A phase worker between turns can ask for its task through its plugin (`POST /legion/v1/claims/task`).
  The daemon answers with the task delivery the claim holds, the phase's resume task or an acceptance owner's owed task.
  A phase worker, or a tree root's own architect, behind the entry it stands on is answered no task; its ask queues it that entry's start, which comes as a delivery.
  So a phase worker's task names as its floor the plugin contract that asks; a session registered below that floor is never sent the task and does not fall back to the older plugin: the daemon relaunches it onto its own plugin, whose ready gets the task, and a session no relaunch can move (a Claude Code worker under Kubernetes runs its image's plugin) keeps the task owed.
  At boot, a live claim below the floor that owes its step and runs no turn is given its recorded task with the floor the same way.
  The floor refuses no registration: the task alone waits for a process on a plugin that meets its floor, and the stale-plugin rule still refuses, as before, the registration of a session whose launch installs a plugin other than the daemon's.
  Silence alone sends no task.
  An `owner-step` notice is an Envoy notice and carries no floor.

- A declared wait belongs to the current task attempt and names what the worker waits for and when it wants to wake.
  The daemon checks the claim's session and secret and accepts a wake time up to 24 hours after it records the wait.
  A wake time that has passed is due immediately.
  A later declaration has its own identity, so a delayed end applies only to its original wait.
  The daemon's owed answer names the wait, so the plugin sends no ordinary reminder or task request.
  The daemon gives no task to a plugin that asks before the wake time.
  The wait survives restarting the same session or replacing its pod.
  News that reaches the session, new work, the wake time, a later declaration or a fresh session can end the wait.
  The daemon tells Dispatch how a wait on a task launch ended: `deadline` from its wake time on, also where the worker reports the daemon's own message of that time as news before the daemon ends the wait, `interrupted` for news before that time, because nobody compares the news with what the worker waits for, and no reason at an operator's retry.
  Ending the attempt, including through completion, a stop or a new generation, also ends its wait.
  The daemon records the unfinished `blocked_by` dependencies at declaration.
  When none of those dependencies still blocks this generation, the daemon ends the wait and wakes the worker through the same path as the deadline.
  The decision uses the Dispatch mirror, not the worker's free-text reason for waiting.
  The controller tick refreshes blocker status for each waiting worker, even when another task keeps working, the issue has no slot or the worker runs a retro after close.
  A dependency still blocks until its blocker is `done`: the daemon reads no blocker's pull requests, so no merge ends the wait.
  A project pause defers this wake until settlement after the pause.
  The retro has its own wait, independent of the merge and close.
  A pod-update message is no news.
  The lifecycle outbox delivers deadline wakes under tmux and Kubernetes.
  When the wake time comes and the process that declared the wait is gone, the daemon ends the wait and sends no wake, so that the next launch of the attempt starts.
  For an agent whose launcher says its turns, the start of a turn after the one that declared the wait ends the wait, unless the turn is no work of the agent.
  The daemon compares the two at each read of the issue, and reads it when a turn starts, when that turn first asks the model and when the end of a turn is saved.
  A wait for the agent's own background job (`own_job`) ends as soon as its process is gone.
  While the wait stands, the daemon also holds the message that a task waits for this agent, because that message would start a turn and so end the wait.
  It asks Dispatch again every 30 seconds and sends the message when the wait has ended, however it ended.
  State, issue records and the CLI show each standing wait.
  A declared wait belongs to one run.
  The issue releases its admission slot only when every step that takes work has a standing wait.
  Otherwise, releasing the slot would hold starts for tasks that are not waiting.
  A release for declared waits writes its time on each of them, and that time on any run of the issue's current generation lets the slot come back without a free one.

- A declared wait does not end while a person's stop holds the worker that declared it: neither its time nor the end of its blockers starts a stopped worker.
  `legion claims retry` queues a start of the worker behind the stop.
  From then on the stop keeps no wait: the same transaction ends a wait whose time came or whose blockers are done, and the worker hears of it once.
  So the issue gets back the admission slot that it gave up for the wait, and the start of the retry, which lifts the stop, can need that slot.
  The word of a wait that ended just before the stop stays in the outbox until then.

- A new session gives a blocked issue no leave to start: a stopped or ended worker whose step needs an admission slot, and that is retried in a fresh session, waits until its issue holds one, as a retry in its own session does.
  A worker whose step needs no slot, or that has no open step, starts at once.
  The retry leaves the old session behind at once, so the new session hears nothing of a wait that the old one declared.

- A turn is no work of the agent when it is a compaction or when its program asks the model nothing in it, such as `/context`, which Claude Code answers itself.
  The agent hears nothing of such a turn, so a declared wait stands and still wakes the agent, and the time since which the issue is quiet goes on.
  The launcher says so with `unasked` in its state and in the end of the turn, and says the state again without it at the first request to the model.
  A turn that a person stopped is work, also before its first request: its end never says `unasked`, so it ends the wait.
  A launcher that does not send the field counts each turn except a compaction as work.
  Each later state names the last turn that the launcher sent as `unasked` or as a compaction (`lastUnasked`), so a daemon that starts again knows which turn ran when the daemon before it stopped.
  When that turn has asked the model meanwhile and the store has no time of work for it, the daemon saves one at the launcher's first state or at the end of the turn.
  A later turn that first asks the model while no daemon runs gets none.

- An agent that takes its tasks by command gets one message for each launch, and the daemon repeats none on a timer (`taskwayNotices`).
  The idempotency key names the issue, the attempt and the launch, and Envoy gives a message whose key it knows to nobody a second time.
  The daemon publishes the same message again, with the same key, when the publish failed, when the daemon starts, and when a pause of the project ends.
  It can know the session of a launch before the agent registers it, and Envoy then refuses the message and keeps nothing of it.
  A refused message goes out again when the session registers, and every 30 seconds until Envoy takes it.
  Each message that Envoy takes has a line in the daemon's log, with the session, the launch and the cause.
  It sends nothing to an agent that has read its task, which Dispatch says.
  It also sends nothing to an agent whose claim is in a tree that its issue has left, because the move ends that agent.
  Envoy's report `delivery_ready` says that messages reach a session again after they may not have, so a message from before it can be lost.
  The daemon then sends the message again at once, under a key that also carries the time of the report (`taskwayNotices.reached`).
  The message names the task's attempt and launch, so a second one brings no task a second time.
  The daemon keeps no record of what it sent, and the report wakes no agent.

- The review launch pins the head and base revisions its Dispatch task names.
  A reviewer posts its own GitHub review; the daemon posts none.

- The issue's working copy and every task's working copy share one clone of the repository; a task's working copy is a jj workspace of that clone.
  Dispatch confirms the placement of a task before its worker starts.
  On tmux a separate placement opens the task's working copy at the confirmed revision on its first launch.
  Later launches in that copy preserve its revision, files and unpushed work.
  The worker starts in the selected copy and `LEGION_WORKSPACE` continues to name the issue's working copy for commands that act on it.
  If tmux cannot open the selected copy it returns the checkout mismatch to Dispatch without starting a pane.
  In a virtual pod, secondary tasks' working copies live on the issue volume and the issue's working copy uses the virtual path.
  The daemon's delivery of a task changes no working copy.
  Before delivery, a launch can provision the issue's working copy: on tmux the daemon does (`provisionIn` in `internal/daemon/outbox.go`), and under Kubernetes the pod's `workspace-init` does.
  A replacement issue pod restores the working copy of each running task with a branch on origin before its role starts.
  The daemon queues no standalone issue-branch creation or reset.
  The implementer can run `legion working-copy --branch <branch> --from <revision>` in its own turn to prepare its branch and print the working copy's directory.
  The command creates a missing branch on origin at that revision, or at the head of origin's default branch if `--from` is omitted.
  A next change's implementer on the issue's branch can get `legion working-copy --branch <branch> --base <base> --merged-head <commit>`.
  The commit is the merged pull request's final head, not the merge or squash commit.
  The command resets an existing branch only if its tip is the merged head or one of its ancestors.
  It refuses to move a working copy that reaches work at risk, as `leftBehindRevset` in `internal/workspace/work.go` counts it (`leftBehind` in `internal/workspace/start_at_branch.go`).
  The command reports branch creation and reset failures to the agent.
  The issue record and `legion state` show no branch refusal.
  Checkers use their assigned checkout and the inputs named in the task brief.
  A change to the shared clone takes the clone's lock, and a task's checkout takes its own working copy's lock and lets the clone's lock go before it writes files, so one task's checkout does not hold the clone's lock while it writes files.
  Removing a task from a plan does not remove its working copy.
  On tmux, issue-wide removal still removes the task working copies before the issue's own, in the daemon's process without a pane user or in the pane user's bounded helper.

- A launch can warm the workspace's codegraph index (`internal/workspace/codegraph.go`), from the role's shim or, for an agent that the pod's launcher runs, from a command beside it (`internal/launcher/agentrun.go`), and the pod's role prompt tells a session never to build it (`internal/prompts/roles/pod.md`).
  A role that the launcher runs itself has no shim.
  The start of each such role but the project controller carries `LEGION_WARM_CODEGRAPH=1`: once the agent's conversation is open, the launcher runs the same warm-up as a command of the role beside the agent (`legion pane-host warm-codegraph-pod-run <workspace>`).
  A warm-up first looks at a held lease each second until the holder refreshes it, which shows that the holder lives, or until the lease is free or stale: so the warm-up after a killed build waits for at most 60 s and then builds.
  A lease that is a symbolic link to nothing, or a directory with a file in it, is never taken over: no warm-up of that workspace builds the index until someone removes the lease.
  A stop of a role that the launcher runs gives the build no grace: the launcher sends SIGKILL to the warm-up and its build with everything else of that agent.
  Once no process of that agent is left, and before it answers the stop, the launcher removes what the build of the workspace left: the record that says `running`, the lease and the build's own locks.
  A lock is the build's own when it names the process that the record names and was written after the build began.
  The lease of such a warm-up names the run of the agent, so the launcher removes it also after a stop that came before the record, during `codegraph status`.
  So the next warm-up begins at once and builds the index again: with `codegraph init` where the stop came before CodeGraph had made the index, and with `codegraph index` otherwise.
  Where `status` on the index that the stop left answers complete, nothing runs.
  The stop is no failed build, also when the pod itself is stopped in order.
  The launcher leaves the record and the locks where the record names no build of that run of the agent, and it leaves a lease that names another run or none.
  A build that dies with its container or its pod leaves the lease, the record and the locks behind, and so does the build of a task's working copy at a stop.

- CodeGraph has three locks in `.codegraph/`, each with the process ID of its holder: `codegraph.lock` and, for `codegraph index`, `rebuild.pid` and `writer.pid`.
  Another process soon has the ID of a dead build, since each role of a gVisor pod and each warm-up beside an agent has process IDs of its own that start at 1; CodeGraph then takes that build for a live one and refuses the next one with exit 1.
  So each warm-up in a pod that has the lease first removes every lock that nobody holds.
  A lock that a running CodeGraph holds stays where the warm-up sees that process, whatever the age of the lease.
  While the process that `codegraph.lock` names holds it, the warm-up makes no repair (`codegraph index`): where `status` reports an index that is not current, or gives no answer it can read, the warm-up runs `status` alone; where `status` reports no index, it still runs `codegraph init`.
  A lock holds while the process that it names runs and started before the lock was written; a process that started later only has the number again.
  The start comes from `/proc`, so a process that seems to have started up to 1 s after the write still counts as the holder, and a step of the wall clock forward of more than that can make a warm-up remove the lock of a CodeGraph that runs.
  A lock that names no process holds while it is younger than 5 s.
  When its own build ends in any way, the warm-up removes that build's locks, since `codegraph index` leaves `rebuild.pid` and `writer.pid` at a non-zero exit (CodeGraph 1.6.4).
  The record of the last build (`.codegraph/legion-warm.build`) also names the process ID of the build and, for a role that the launcher runs, the name of the agent's run; it is written once more with the process ID when the build runs.
  A record that still says `running` adds one failure to those it already counts where it names the very run that asks, a run of an earlier launcher, or no run (`warmBuild.failures`).
  One more build runs after a first failure, and a second failure in a row holds the later warm-ups of that workspace under the same CodeGraph version and memory cap, each of which runs `status` alone; another version or cap allows a new attempt.
  Where the record names another run under the launcher that runs now, it adds no failure and keeps the failures it already counts.
  A stop of that run's agent, at which the launcher ends the build of a task's working copy, can explain such a record, but the record cannot tell that stop from the death of a build of another role that still runs, so that build is made once more and does not count.
  CodeGraph's own lock is no help between roles of a gVisor pod: it knows its holder by a process ID, and there each role, and each warm-up that the launcher runs beside an agent, has process IDs of its own.
  The warm-up has the same limit: it can remove the lock of a CodeGraph that runs in another role, and it can take a process of its own role for the holder of such a lock and build nothing at that start.
  The lease keeps the warm-ups of all roles apart while its holder touches it, so this concerns only a CodeGraph that a role runs by itself against its role prompt, and the build of a warm-up that itself stood still for more than 60 s.
  A role that the launcher runs has the warm-up under a `role-init` of its own, as a command of the launcher (`legion pane-host warm-codegraph-pod-run`).
  The memory guard protects that `role-init` and that command, and may end the `codegraph` build below them: the command then records the build as `killed`, and the agent runs on.
  A role that the pod's launcher runs has no worker shim and records no session evidence (`public.legion_session_evidence`).

- Under Kubernetes, one pod per issue runs every role in one container under one memory limit, in gVisor or a GKE Sandbox microVM; near the limit, a gVisor pod's launcher kills the processes `internal/memoryguard` chooses.
  A pod's home goes with the pod; each role's `/tmp` and `/var/tmp` are on the pod's volume.
  Where the pod's launcher runs watchman as jj's file monitor for the issue's workspace, it runs it for the pod's life, in namespaces that cover every directory a role's namespace covers: any client of watchman's socket can have it run a command, and every role reaches the socket.
  The authenticated role launcher advertises whether it can open a task's assigned worktree before it starts the worker.
  Role initialization opens that worktree at the confirmed revision when it is new, keeps an existing copy and its edits, and uses the issue's working copy for the default placement.
  A merger or retro agent whose task names the issue's working copy, a pull request and its head gets such a worktree of its own, because the implementer pushes from a copy of its own and the issue's working copy stays on the default branch: it opens at the head of the agent's first such task, and the brief of each task gives the command that moves it to that task's head, so the agent keeps its process and its conversation from one pull request to the next.
  A role that cannot open its assigned checkout reports the mismatch for its own generation.

- A Claude Code launch that names its claim takes ownership of its session before the launcher reads the session's saved files: claim, session, launch generation and an id of that one opening, in a row of the session table.
  Each of its saves reads that row in the transaction of the write, and is refused where another opening owns the session.
  Ownership covers four files: the transcript, its source-session list, the phase reminder and the handled-message record.
  A new opening adds an empty line to the row of each of its files, or makes the row, so a launcher that compares only a row's byte length with the one it last saved finds that the row moved.
  For the same reason each of its saves leaves the row longer than it was.
  After a shorter rewrite of the file that takes one empty line for each byte that is missing, about 60,000 after a rewrite that cut out 60 kB: fewer and longer lines would do only if every reader of the row, Claude Code's own included, skipped them too.
  A launcher of a release without this ownership that starts late, and reads the rows only after a later opening took them, can still save over them.
  A same-length rewrite by an old unfenced launcher is not detected by the length-only ownership record.
  A launcher whose plugin keeps no host records leaves no `keepsRecords` in that record, and the next opening reports it as an unfenced write of no bytes, which leaves the source list complete: the plugin then takes the session's follows from the listener again.
  In the same transaction the opening reconciles source evidence against the original saved transcript and list before adding whole local transcript lines.
  Missing, shortened or divergent source evidence beside retained unsaved transcript bytes becomes durably incomplete before those bytes enter the table.
  An unreadable local transcript, unlike an absent one, makes the source list durably incomplete before restore; so does an unreadable local list whose row holds entries.
  An ownership upgrade that first adds the source list, or a detected unfenced transcript write, also invalidates completeness.
  The source callback reports local bytes and how the local transcript compares with its saved row; `ReconcileKeeperSources` in `internal/ompsessions/keeper_sources.go` decides valid prefixes, pending reservations and durable loss.
  It uses bytes read before the transaction, so disk work holds no database lock.
  The opening then adds whole transcript and host-record lines that the row lacks, up to the first invalid UTF-8 or zero-byte line, and restores the rows before the agent starts.
  So the file begins with the exact bytes of its row, except where the two really differ and the local file is taken: the first save then replaces the row.
  Where a transcript and its row really differ, each with a line that the other lacks in that place, the one whose file was written later is taken: after a rewrite, the disk of a lost node can come back as it was before it.
  The launcher logs both lengths, both times and which one it took; the local file stays where the times are equal or the row has none.
  At a start the time of a row never goes back: a row that takes lines from a file, or takes the place of one that is only its beginning or is cut inside a line, gets that file's time where that is later.
  Where a file begins with exactly the bytes of its row, empty lines included, and holds no further line that the table can take, the row keeps its time: a start that put the file back and then failed does not make the conversation look newer than its workspace.
  The keeper maps the byte offsets of a file to those of its row, which the empty lines shift.
  A bound file's name is part of ownership and cannot change; an older three-file opening can add the source-list path without weakening the other bindings.

- A Claude Code launch that names no claim takes no ownership, and its session confirms a host record once the record is on local disk, which can be before the keeper's next save.
  So before the agent starts, its keeper syncs the directories on the path of each file that it restores or keeps, up to the session's root, the file's own directory included, after the rename where it writes the file; a restore with a claim syncs none, since that launch confirms each record against the session database.
  The root is the role's `XDG_STATE_HOME` where that is absolute, is not `/` and holds `CLAUDE_CONFIG_DIR`, else `CLAUDE_CONFIG_DIR`; a restore that makes the root or directories above it also syncs the directory that holds each directory that it made, `/` included.
  Where the keeper keeps the session in the session database, such a launch whose `CLAUDE_CONFIG_DIR` is `/` is refused, and so is a file that is not below the root; a directory that the restore cannot open or sync fails the start.
  Where the root or a directory above it was already there, the directory that holds it is not synced, even where an earlier start made it and failed before its syncs.
  The launcher takes no lock on the path: the rename and the last sync reach the file's directory through one walk of the path, and every other sync looks its directory up by path again.
  A restore that writes the saved transcript first removes the transcript's local source list, so such a restore that fails after the removal leaves the list removed.
  It syncs a kept file's directories, not its bytes: its own restores sync the bytes that they write, and the host-record writer syncs the records that it reads, and each append, before it confirms them.

- The keeper saves only whole lines of a transcript and of the handled-message record; it saves the phase reminder as it stands, with or without a newline at its end.
  The first unstorable line and every line after it stay in the local file; later saves do not skip that line to save its suffix.
  A record's last line without its newline stays there too.
  Where a resume rewrites the transcript file, a transcript's last line without its newline goes from the file as well, since nobody was told that it was saved: cut inside a character, it would be a line that the table cannot take.
  A resume restores the saved transcript and the whole lines of the matching local suffix, including those that the table cannot take.

- The host-record file ends in `.ndjson`, since readers of the session table take each row that ends in `.jsonl` for a conversation.
  The row of the host-record file is replaced only while it holds no record, because each record says that something was handled.
  A start writes the saved records back where the local file is missing or does not begin with them.
  A running keeper neither saves nor confirms a file that is shorter than the saved records or differs from their last 4096 bytes.
  Every periodic, final or requested save reads the transcript's new bytes first, then reads and saves their source evidence, then saves exactly those captured transcript bytes before the records.
  Adopting a pending transcript write rechecks its full prefix digest and repeats that entire read-and-save order.
  A failed or unconfirmed source write leaves the transcript unchanged for that pass.
  Detecting a transcript rewrite ends its append state before the source write, so a failed source save cannot make a later pass append to the old beginning.
  Transcript writes and transcript-byte confirmations compare the source row's length with the launcher's last confirmed length in the same transaction, locking sources before the transcript.
  The plugin writes each source entry durably to disk before the words it describes, and the launcher relies on that ordering.
  Source entries survive restore and append; the launcher strips the row's empty fencing lines before writing source files locally.
  A never-written source reservation stays unknown until the hook's first valid list.
  A lost list gets a `complete:false` entry that cannot be erased by a later owned rewrite, adoption or takeover.
  Source-file reads are bounded at 1 MiB plus one byte; an oversized file retains known entries and records incomplete evidence.
  A valid source-list extension read after the acquisition snapshot survives restore and stays remembered even if the file is cut before the next save.
  A shortened running list records incomplete evidence before transcript bytes advance; a shorter list can be restored as whole only when the saved transcript already covers the local transcript.
  An unfenced keeper saves and restores no source list and removes the local list only when it restores a transcript from its row.

- Before a requested save answers that transcript rows or host records are saved, it reads them back from the database and compares them with the file.
  On one connection it reads back only the records behind the prefix that it confirmed last, where the new prefix extends that one; a new connection starts again from the first byte, since it can reach a restored database.
  The receipt of a row names its session, journal, transcript incarnation, launch generation and opening.
  The save socket takes rows of the keeper's own transcript and a prefix of its own host-record file, and refuses a row of any other path.
  An opening that another one replaced gets no receipt and saves nothing more.
  A new opening notes a transcript write by a launcher that takes no ownership, as during a rollback, and each later opening reports it until the host acknowledges it with a checkpoint that is saved.

- The Claude bridge reports a sent person's input as withdrawn only when exact lifecycle evidence says it was cancelled before starting.
  Otherwise a Stop returns outcome-not-known without listing it as withdrawn.
  A line that repeats an input (`repeats`) is a later copy of the same message.
  It takes the place of a copy that still waits, or that went to Claude Code and has no answer yet: that copy's own line then ends as `repeat_pending`, so Claude Code gets the message once.
  Two connections are read in no fixed order, so a message's first line can also come after its later copy.
  The later copy then keeps its place, and the first line ends as `repeat_pending`, or with the answer that a Stop already gave.
  A later copy of a message that Claude Code confirmed is refused as `repeat_pending` and never queued, so the plugin gives it back and finds the message's line in the transcript when it comes again.
  Claude Code can echo an input and then drop it, so an echo confirms nothing by itself.
  One that comes after Claude Code started the input, or said that it completed, counts.
  An earlier one is only noted, and it counts once Claude Code says that the input completed, or names it in a result that ran a turn, also after its step.
  An input that Claude Code dropped stays dropped, also when an echo of it comes after that, so a later copy goes to Claude Code.
  An echo of a message's first line with no other word can also mean that Claude Code had the input before, so the bridge refuses that line as `repeat_pending` and ends its step.
  It still counts the message as with Claude Code: a later copy waits for what Claude Code says of it, and a Stop that caught the line says that the outcome is not known.
  An input whose step ended with none of these stays open.
  Its answer can come at any later time or never, so it gives its place at its connection back; a connection has 64 places, and reads no further line while messages that wait hold all of them.
  A connection whose client is gone keeps its socket and two goroutines while such an input of its own is open: until the input is answered, a later copy of the message takes its place, or Claude Code ends.
  Claude Code's later word that it dropped such an input makes the message not taken, and a Stop answers outcome-not-known.
  A Stop withdraws a message only where Claude Code never got a copy of it or confirmed that it dropped each one, and its answer names the first input of each withdrawn message (`withdrawnInputs`).
  A later copy of a message that a Stop answered gets the Stop's answer, `withdrawn` or `not_known`, and does not run; once Claude Code says that it dropped each input of the message, `not_known` becomes `withdrawn`.
  Where a copy names an input that this bridge never had, as after a move to a new pod, a Stop answers outcome-not-known, since the first copy may have run at the earlier bridge.
  A connection that asked for no capabilities gets `withdrawn` for each person's message that a Stop found with Claude Code, and never `not_known`: a plugin that does not ask takes that for a failed delivery, and the message would come again after the Stop.
  It gets `repeat_pending` only for a line that names an input (`inputUuid` or `repeats`), and such a plugin names none.
  Stable input UUIDs prevent a repeated tuple from creating another synthetic turn, and capability-negotiated inbox replies are correlated by request id so an unsettled repeat cannot block later mail.

- A fresh clone checks that every object its refs reach is there, or takes the repository cache's check of exactly the history it received in place of its own.
  The cache checks that history in a repository of exactly the files its `/tar` streams, once for each snapshot, and names the snapshot's digest on each `/tar` of it; a pod skips its own `git fsck` only where its clone holds that digest's refs, packs and indexes and no other ref.
  This trusts the cache no further than the pod already does, since the pod takes the cache's indexes to name every object it reads.

- The repository cache fetches when something says GitHub moved, not on a fixed timer (`fetchSchedule`, `internal/repocache/schedule.go`):

  - A push notice.
    The daemon passes each `notifications.github.repository_cache` notice to the ready cache of its repository as `POST /fetch?branch=<branch>`, or with no branch for an edit, rename or transfer of the repository (`NoteRepositoryChange`, `internal/runtime/sandbox/repocache.go`).
    The cache answers a push to a branch other than its default branch, as of its last fetch, with `204` and owes nothing for it; the daemon does not filter on a health read, which a rename could leave old.

  - A reader's tip.
    An issue pod names the default branch's tip it listed from GitHub in `GET /healthz?tip=<commit>`.

  - The backstop.
    With neither, the cache fetches one hour (`--backstop`) after the last fetch began, for a notice that was lost; a backstop below `refresh_minutes` is `refresh_minutes`.

  An owed fetch starts once `refresh_minutes` has passed since the last fetch began, so the cache never fetches more often than a fetch every `refresh_minutes` would.
  A fetch that fails stays owed, and is tried again `refresh_minutes` after it began.
  Between fetches, upkeep comes every `refresh_minutes`, as the fixed timer's turns did, and asks nothing of GitHub: it publishes the ready clone's packs to the bucket and checks the history `/tar` streams, so a failure of either is tried again within `refresh_minutes`.
  An owed or failed fetch always takes the next turn before upkeep; an upkeep already running ends first, as the timer's turn did.
  The daily repack runs after a fetch, so when nothing moves it runs up to one backstop after its turn.

- The cache's `GET /healthz` answer also carries the default branch's name (`branch`).
  With `?tip=<commit>`, a commit that `/tar` does not stream (the checked snapshot's tips, or the clone's `HEAD` where the cache keeps no snapshot, do not reach it) owes a fetch.
  Where the last fetch that ended began more than `refresh_minutes` ago, the answer waits up to 20 seconds for that fetch and the history check after it to end (`tipWait`), and while it runs answers `503 {"ready":true,…,"fetching":"<commit>"}`;
  the issue pod asks again after 10 seconds, for up to five minutes (`workspace.CacheFetchWait`), then takes the clone as it is and fetches the rest from GitHub.
  Where it began within `refresh_minutes`, the clone is as fresh as a fetch every `refresh_minutes` would keep it, and the answer comes at once.
  `POST /fetch[?branch=<branch>]` owes a fetch and answers 202, or answers 204 and owes nothing when the branch is not the default branch the cache holds.
  `/healthz` and `/fetch` need no token: the daemon reaches the cache at its pod's IP, where it sends no credential, and neither request can make the cache fetch more often than `refresh_minutes`; `?tip=` tells the asker only whether `/tar` streams a commit it names, and runs at most four `git merge-base` checks at once (`maxTipChecks`).
  `/healthz`, `/fetch`, `/tar` and `/packs` name their repository in a `Legion-Repository` header on every answer.

- A controller pushes copies of a pod's unpushed commits as `legion/<KEY>-kept-*` branches.
  When a provision starts with no `refs/remotes/origin/legion/<KEY>-kept-*` ref in the clone, and neither GitHub's default branch nor a recorded default branch that GitHub still has is named `legion/<KEY>-kept-*`, its fetch and the clone's `remote.origin.fetch` include one more negative refspec, excluding `legion/<KEY>-kept-*`, after the ten that exclude `legion/<KEY>0*` through `legion/<KEY>9*`.
  A clone that holds a `refs/remotes/origin/legion/<KEY>-kept-*` ref when a provision starts uses the list without the kept exclusion, as before it was added, in the provision's fetch and in its `remote.origin.fetch`: its kept refs follow GitHub, and `--prune` deletes one that GitHub deleted.
  So does a clone whose default branch or recorded default branch is named `legion/<KEY>-kept-*`, since git would not fetch a default branch that the exclusion matches.
  The next provision that starts with no kept ref in the clone and no such default writes the kept exclusion.
  A new clone therefore fetches no kept branch unless a default branch is named like one; the git cache can fill such a recorded default into the clone before its first provision chooses a list.
  A kept ref that a role writes into a clone with the kept exclusion, by a fetch by name, `jj git fetch --branch` or a push to a kept name, stays until the next provision: `git fetch --prune` and `jj git fetch` with that list neither move nor delete it, so until then the pod's work reads count the commits under it as pushed, even after GitHub deletes the branch.

- A workspace read excludes recorded merge heads only when the store confirms the merge and the issue's own repository identity.
  Unconfirmed history, linked repositories and start or delivery payloads authorize no exclusion.
  A head of another object format cannot consume the workspace's merged-head slots or reach its Git traversal.
  A first read retries an older reader once only on its exact refusal of a supported 64-digit merged head in the read's own result frame, retaining 40-digit heads and the same reader and budget.
  Where a read lists a commit or a changed working copy, the daemon reads `origin`'s branches, tags and notes of the pod's repository as they stand (`workspace.NewOriginTips`).
  Where `origin` names such a commit and the read has room for more heads, the daemon reads the workspace again, leaving out each listed commit that `origin` names, and the commit of a changed working copy where `origin` names it, each with its ancestors (`leaveOutOriginHeld`): the merged heads and the origin tips share the request's limit of 100 heads.
  A read of `origin` that fails leaves the read's count as it is, except where only the read of its notes failed: the branches and tags it read are still weighed.

- A tmux pane's worker shim adopts its detached descendants and stops them before it reports the session ended.
  Under Kubernetes the role's process namespace or the launcher's role-specific user namespace provides the same boundary, without deleting the shared pod.
  Stopping a run does not save the working copy or change its pull request's place in the merge queue.

- First admission fixes whether an issue uses the exact-issue Codex opt-in.
  Later selection changes cannot switch an admitted issue's implementer backend.
  A selection conflict holds restart and ends the round over a confirmed live pod while keeping that pod.
  If the original pod is gone, terminal or terminating, the owning daemon queues the report of its work before ending the round.
  A terminal or terminating pod can still have a bound scratch disk.
  An unread pod status or a failed report write keeps the round open.
  A pod status from a Sandbox or pod store whose list or watch has failed is unread.
  While the sweep cannot read the pod, the disk block that the Sandbox stores still holds the round, so the sweep records and tries no replacement over that disk.
  The first scoped role launch fixes ownership of the retained volume.
  An incompatible storage class or size blocks recovery while that disk remains retained.
  If a replacement detects this mismatch before taking the pod, the update round ends and frees its slot for other issues.
  Automatic updates wait for compatible storage before opening another round.
  Cleanup of an old tree preserves the scoped disk when the issue has another live home.
  Task text follows the receiving pod's recorded checkout.
  For a scoped issue, the daemon waits for the ready owner's verified checkout before saving the first acceptance notice.
  Before displacing a live pod that needs a new clone, the daemon checks the destination repository cache.
  This includes replacement for a changed worker stream, and the relabel of a Sandbox whose issue has no home tree.
  An unavailable repository cache holds the replacement too if the new pod needs it.
  A role that needs a different checkout waits for that pod's update round before it starts.

- `runtime.kubernetes.sandbox.microvm.keep_volume_limit` acts only where a launch creates an issue Sandbox with a kept claim template, a new one or one that replaces a Sandbox without a kept claim (`keptCreateTurn` in `internal/runtime/sandbox/keptlimit.go`).
  There the daemon counts the project's Sandboxes that own a kept claim, scoped ones included, in a list read from the API server.
  The list names the project's label, so another project's Sandboxes in the same namespace do not count.
  The count reads Sandboxes, not claims: a Sandbox owns its claim before Agent Sandbox makes it, and the claim goes when the Sandbox goes, so a count of claims would miss one the controller has not made yet.
  The daemon's own record is not used, because it can disagree with the cluster.
  A replacement of a Sandbox that owns a kept claim with another that owns one does not count: it adds no claim.
  The count and the create are one step: the daemon holds one turn per project from the count until the API server answers the create, or until the daemon reads the Sandbox back after an answer that did not come.
  So two launches at one below the limit cannot both pass, and a create whose answer is lost is retried under the same decision.
  A replacement holds the same turn from the delete to the create, so no other launch counts the gap.
  When a launch gives up while its create can still land, the daemon counts that Sandbox's name as a kept claim for one minute, the API server's default request timeout, or until a list shows the name on a Sandbox that is not being deleted.
  A create can still land when no answer came, or when the answer was a timeout or another 5xx: the API server can answer 504 while it still writes the object.
  The minute ends for a count only if the count's list started after the minute, so a list read before the create landed and answered after the minute still counts it.
  A name counts once, also while its Sandbox is being deleted, and a list that shows it being deleted does not end its minute (`countKeptVolumes`).
  In the daemon's first minute, a launch at the limit is refused without the minute's wait, and a launch that finds its Sandbox does not count, so neither waits for the minute.
  The launch at the limit still takes the project's turn before it counts, and a launch below the limit holds that turn while it waits out the minute (`decideKept`), so the launch at the limit can wait for the turn that long.
  The create itself records the refusal on the Sandbox, as the annotation `legion.dev/kept-volume-refused` with the count and the limit (`1/1`).
  The Event's name is the Sandbox's name and UID, so a later daemon that tells the same refusal again finds that Event and writes no second one.
  Once the Event is written, or refused for good with a 4xx answer other than 408 or 429, the daemon writes the annotation `legion.dev/kept-volume-refusal-told` in the background, so no later launch tells the refusal again.
  If the Event write fails in another way, or the mark cannot be written, a later daemon tells the refusal again.
  A launch under `codex_issues` that waits at the limit adds one to the counter `legion_kept_volume_limit_refusals_total` once for each wait, not at each try.

- An issue's Sandbox belongs to the tree where the issue lives now (`sandboxHome`, `internal/runtime/sandbox/cleanup.go`).
  The cleanup of the tree that the issue left keeps that Sandbox, with its pod and its disk.
  The Sandbox gets the new tree's label only once no worker of the issue can still run outside that tree.
  A Sandbox labelled with its issue's own key while no tree of that key is live has no old tree to wait for, so it gets the label at once.
  A root that is back in todo and waits for its slot keeps its tree's Sandboxes, also after that tree's last cleanup is confirmed.
  If it leaves that wait for backlog, icebox or a close, the orphan sweep deletes them once that cleanup is confirmed.
  A launch that still names the old tree is refused before it takes, makes or relabels a Sandbox (`refuseLeftTree` and `launchOfLeftTree`, `internal/runtime/sandbox/relaunch.go`).

- No pod is released for idle time.
  Ordinary workflow teardown deletes the pod of a child that left the workflow after its roles stop and no retro or production check keeps it, without reading its workspace.
  A workflow close or withdrawal queues a separate `issue_suspend` effect for each affected issue after its per-role stops, unless it keeps an agent running or a retro that has yet to start (`leave`, `beginLinger`, `internal/workflow/linger.go`).
  After any close a retro can keep its pod to finish and report, and after a verified close so can an agent still running a previously taken Dispatch production task.
  A close as `done` closes any open production check in the daemon as `not_run`.
  A merged child leaving the workflow without closing can still have a worker for an open daemon check.
  A separate cleanup pass closes such a pod that still stands while the child's tree runs on, and the pod of each issue that closed in a tree that lingers, without reading its workspace either.
  It asks Dispatch whether a retro that is a task there still stands, and keeps the pod where it gets no answer.
  Both paths delete the pod and its volume, so durable work belongs in pushed commits or Dispatch.
  Worker launches, prompts, ends, accepted role notices and send-back prompts go through the outbox's worker lane to `notifications.legion.<token>.worker`, separate from the state lane.
  A prompt's result that the store did not take can stay with the claim's machine, and a rebuild of the machine keeps it.
  The machine writes it only once the decision on that prompt's acknowledgement or refusal has run: in the same transaction as a later delivery write, which records the prompt's outcome, or alone at the end of a decision that makes no delivery write once the row holds the machine's state.
  The worker lane's five-minute tick also asks each machine to write its owed results that way, so an idle machine writes one within minutes of the store's recovery.
  A machine keeps an owed result at most a day; after that it logs the result as dropped and never writes it.
  The result carries an id that every write of it repeats, and the transaction that queues it records the id in `worker_event_ids` and queues nothing when the id is already there, so a write whose commit reply was lost and is made again queues one row.
  The worker lane's tick deletes ids a week old, longer than a machine keeps any owed result, so no id is forgotten while its result can still be written.
  Like an owed claim write, an owed result lives in the daemon's process, so a daemon that restarts before the store takes it loses it.

- An update round opens over an issue pod only while a role waits for a new pod, when the issue's repository was corrected, or when the controller asks with `replace_pod`.
  Any other difference between a pod and what the daemon would make now opens none: a round interrupts running work and can take commits that no role had pushed, and a pod keeps working with what it was made with.
  A role that its pod cannot run has no other way to a new pod, and a pod of the repository that the issue left can never run its next step.

- An issue pod is built with sixteen free places, `place-1` and up (`claim.PodPlace`, `freePodPlaces` in `internal/daemon/task_pod_place.go`), beside the slots of the agents that are known then.
  An agent of the plan that the live pod has no slot for, as after a change of the plan, starts at once in the first place that no agent has had.
  The place's name becomes the name of the agent's claim, for its later tasks and in each later pod of the issue, and a later pod gets sixteen free places again.
  So the start waits for no update round: a round waits for each begun task, and such a task can wait for the task that starts.
  While a launch builds the pod, its slots are read from the Sandbox that the launch wrote, and a start waits a few seconds for that Sandbox (`IssuePodSlots` in `internal/runtime/sandbox/drift.go`): the launch may have read the agents before the plan was there, as with the default plan of a new issue.
  When each place has had an agent, the start takes the place of an agent whose tasks are all over, first of one that the plan has no open task for, and the place then gets a new session.
  When the tasks of all those agents are open, the start waits until one of them ends, and reserves no launch before that.
  A pod from before the places has none, so there such an agent keeps its own name and waits for the update round.

- An open round replaces its pod once nothing holds the pod, and no hold has a time limit.
  A replacement that uses a repository cache also waits, once nothing holds the pod, if that cache is not ready.
  The round asks no agent anything and reads no workspace.
  An agent holds the pod while it has begun a task that is unfinished, between turns and in a declared wait too, until Dispatch takes the task's report, another attempt replaces the task, the task leaves the plan or the agent's process ends; this is so for an agent that the launcher runs as for one that uses the plugin.
  A turn, a machine of the issue in a decision, and background work that an agent's last report names hold the pod as well; a report that has not come holds nothing.
  An agent that the launcher runs also holds the pod in a turn and until the launcher sends that turn's end, which it holds back until Dispatch has answered each report the turn saved.
  The daemon keeps that owed end in its process.
  After a restart, such an agent holds the pod as a turn does until its launcher says its state, which says whether the launcher still holds such an end.
  The launcher also sends the end when Dispatch gave a report an answer that can still change.
  That report then holds the pod by the count of the reports on its disk.
  While the round is open, a task that its agent has not begun waits for the new pod, and the daemon binds no new task to a session in the round's pod.
  That is not so while an agent of the pod waits in a begun task, by a wait that it declared for something other than a job of its own (`taskEnds.waitsForOthers`): it can wait for such a task, so the tasks begin in the round's pod until the wait is over.
  A round that ends with no replacement wakes that task at once.
  For a role that uses the plugin, the task is the one its claim's delivery carries and that the daemon has sent.
  For a role that the launcher runs, it is the launch that the end of the agent's last turn named, and a launch whose declared wait is open.
  The daemon keeps the first in its database, so a daemon that starts again knows it too.
  While a turn of the agent runs, and after a daemon restart until the launcher has told the agent's state, it is also each open launch bound to the agent's run, because the agent can have started it in that turn.
  The daemon reads the ends of these tasks from the issue's task attempts at each task reconcile (`taskEnds`), and until it has read the agent's issue, and the issue of each open launch that the store held for the agent at the daemon's start, the pod is held.
  A role that the launcher runs sends no activity report, so it gets no hold for background work.
  Each sweep that finds the pod held logs `supervise: the pod of this update round is held; the replacement waits until nothing holds it`, which names each claim under the hold it makes: `unfinishedTask`, `deciding`, `working`, `turnUnread`, `reportOwed`, and `background` with the kinds of work each claim reports.

- A pod with no role process in it has no process to replace it through, and a role launched into it would be launched a second time once the round replaces the pod.
  So the daemon replaces such a pod before any launch goes into it, wherever nothing holds the pod (`roundPodEnds`).
  The project's pause holds it.
  The sweep makes that replacement after its walk, through the runtime's `ReplaceIssuePod` (`replaceIssuePodForRound`), which ends the round's own pod of the issue's Sandbox as `ReplacePod` ends a pod, and replaces nothing where the issue has no Sandbox, where the Sandbox is suspended, or where it holds another pod.
  It reads the claims again before the pod's launch turn and under it, and gives the replacement up for that sweep while a claim's machine is in a decision, which can be a launch into the pod that has not recorded its process yet, while a claim records a process in the pod or its launch waits on it, while the project's pause holds the pod, or where a role of the issue started a turn after the replacement began.
  A replacement by issue that Kubernetes refuses is retried at the next sweep.
  A launch reads the same rule when it runs (`roundPodEndsAtLaunch`, the Sandbox runtime's `RoundPodEnds`, `relaunch.go`).
  Under the pod's launch turn, a launch that would keep the live pod of its issue asks the daemon whether the round over that pod ends by this rule, so the rule is read when the launch runs and not when its claim was resumed.
  Where no role process runs in the pod and nothing holds it, the launch replaces the pod as the round's own replacement and starts its role in a new pod, so the role is launched once.
  As the round's replacement does, the launch keeps the pod while a report on the pod's disk has no answer or while the repository cache the new pod needs is not ready.
  It evicts the pod as a round's replacement does, and where the eviction does not land, the launch waits for the round (`runtime.AwaitingPodRound`) and is charged nothing against its launch budget.
  The next sweep reads the replaced pod gone, or another pod in its place, and ends the round with the replacement's line, marked `atLaunch` (`endRoundALaunchReplaced`).
  In every other case the launch goes into the kept pod, which the round replaces once nothing holds it, as for any claim.
  Once the round replaces that pod, each role launched into it is launched a second time, through the wake pacing: that is what keeping the pod costs.
  An end of a round names a role as one that was in the round's pod only where an agent of that role registered in that pod, or where the daemon cannot know which pods it registered in (`roundWorkers`).

- A replacement evicts the pod through the Eviction API, with the pod's UID as a precondition, and suspends the Sandbox only after Kubernetes accepted the eviction: Agent Sandbox at once makes a running Sandbox's pod again from its old template.
  A refused eviction keeps the pod, and the next sweep asks again for the same pod; after a 403 the daemon reads its permission and the pod again, and it never deletes the pod instead.
  An admission policy keeps the daemon's evictions in its own project (`docs/site/src/content/docs/legion/running-legion.md`, "An identity for the daemon", gives it).
  The replacement asks once more, under the pod's own launch turn and immediately before it acts, whether it is still due.
  A hold found then, or a turn that a role of the issue started after the replacement began, aborts it: nothing is evicted, the round stays open, and the next sweep decides again.
  A 404 or a 409 means the pod of that name is not the pod the round named, and the daemon does nothing to it.
  A refused replacement or an unreadable pod also keeps the round open until a later sweep succeeds.
  The daemon records the eviction as its own act before it asks for it, as it records a suspension, so the pod's end reads `pod_end_ours`.
  The replacement's line, `supervise: the pod of this update round is replaced and the round is over`, names the issue, the round, the pod and the round's reasons, and whether the disk is gone or on a kept volume (`diskRecovery`).
  The daemon records each replacement that may take a disk before the runtime acts (`pod_replacements`): a round's replacement before its call to the runtime, so the last word under the pod's launch turn is the last decision before the eviction, a launch's replacement as the round's own, and a launch's own replacement (`runtime.TakenPod`).
  Each record has an identity of its own (`operation`), never the pod's: two acts on one pod are two records, and no record is written over another.
  The record names the round, its reasons and the repository the pod was built from, or, for a launch's own act, the launch's claim and why it replaced the pod.
  A target is taken once, so the finish of a record deletes every record that names a target the act took (`FinishPodReplacement`, which first locks every record of the issue in one statement, oldest first, so two finishes of one issue at once take the rows in one order and neither is aborted as a deadlock).
  A yield deletes the record that yields and changes nothing of the record it yields to.

- `legion project release` waits, for each issue pod of its first list on its own and all those pods at the same time, while a role of it is in a turn or its last activity report names a running subagent or background job, until none of its roles does or until the bound.
  A report that has not come holds nothing, and neither does a report the daemon cannot read.
  Every 5 seconds the release reads each pod's holds again, and it reads the roles' activity reports only where no role of the pod is in a turn.
  A pod none of whose roles is in a turn or reports such work is not held, and neither is a pod in which no role runs.
  A pod is held as well while a started agent of it has begun a task that is unfinished, between its turns and in a declared wait too, and no bound ends that hold: the bound comes, the release logs once that the task still holds the pod, and it goes on waiting.
  The hold is the one an update round reads (`unfinishedTask`).
  An agent whose report Dispatch took holds nothing, though it stays idle in the pod.
  The release logs which hold keeps the pod, an unfinished task or a turn or background work, and logs it again when that changes: a task can end while a turn goes on, and from then on the bound ends the wait.
  As each pod's wait ends, the release stops its role processes, and a pod no role held is deleted as soon as its stop is done.
  What a turn the bound cuts wrote goes with the pod.
  Once the first list's issue pods and the claims that have no pod are done with, a pod left standing after a failed stop or delete included, the release lists the project's Sandboxes again, from the Kubernetes API rather than the daemon's watch of it, since a Sandbox whose create the daemon sent just as the release began can land after the first list.
  Each issue pod that the first list did not hold waits as above, on its issue's claims as they stand then, and the release stops in it the claims of that issue that it listed when it began.
  A list that fails here is tried again, up to four tries 10 seconds apart, as the release's first list is, and one that fails each time stops the release short.

- Before an update round replaces a pod, each member's claim durably records the replacement, its old incarnation and the pod's UID.
  Shutdown can report a turn's end before the runtime sees the pod displaced.
  That report leaves the current task for the session that resumes.
  The claim's state machine restores the record when it is built, before a timer or event can settle the task, even after a refused write; claim writes within the daemon's process keep it, and letting the held process go clears it.
  The sweep reconciles it apart from the replacement notices, which a success may already have deleted.
  If the replacement is cancelled, the daemon clears the record durably before it sends or ends work.
  It reaches no API, tool or state projection.

- The caller record (`internal/callerrecord`) is an object that the deployment makes and the model gateway reads: the daemon only updates it, never creates or deletes it, and reads it before it lists the callers, so an update at that read's version never holds an older list than another writer's.

- `git_base_url` is a deployment's defence, not a boundary: a role can rewrite its clone's remotes.
  A `git_ca_file` bundle is trusted only for that base's scheme, host, port and path prefix.

- The worker image is public and ships no Claude Code, whose license grants no redistribution, and no Chrome: a pod downloads each when it needs it.

- Never give a test or a migration the database `OMP_SESSION_SQL_DSN_FILE` names: it is the live sessions database every pod shares.

- Each Go write of a session's row also writes the row of its id and the references of its blobs, by the rules of Oh My Pi's store and in the same transaction, where the database holds those tables (`keys` in `internal/ompsessions/ompsessions.go`).
  Oh My Pi and Legion find a session by the first, and Oh My Pi keeps a blob by the second.
  The references name every blob that the content names, also one that the blob table does not hold.
  Oh My Pi can store that blob after the write, and a `gc` that reads the references in place of the transcripts can delete a stored blob that none of them names.
  The write locks the stored blobs that the session names or named before, since a `gc` locks a blob before it reads whether a reference names it.

### Credentials, the controller and prompts

- The daemon serves a repository once the reads of its installations find both role Apps installed there.
  Until those reads answer, it serves no repository but the name a configured rename moved one to.
  Each of Legion's roles acts as one App, the implement App or the review App (`AppRoleFor` in `internal/appauth/identity.go`), so no role holds the other App's token; the split is a defence, not a boundary against code one role of the issue plants for another to run.
  A project's `github_apps.one_app_for_both_roles` gives up that split: every role acts as the one App; with a key each role's token holds its own role's permissions, and an App on `token_command` gives every role what its command's profile releases, which the daemon does not narrow to the role's set.
  A role an issue's plan defines acts by its type: the implement App for the type implementation, the review App for any other.
  The `gh` shim picks the credential for the owner a command names, so no agent supplies a token; the jj overlay and `legion git`, not roles, write commit attribution.

- A repository whose installation or name reads keep failing, unanswered or answered with an error, is read again on the refresher's 30 s to 10 min ladder six times, then parks (`readStreak` in `internal/daemon/repository_parking.go`).
  A read that another caller starts while the read that parks still waits for GitHub goes out too, so unanswered reads can send one read past the six re-reads for each caller that starts one then.
  A parked repository is read again once an hour for 24 hours, then once every 24 hours after its last read (`parkedBackstop`), for each new issue, spawn or follow that needs it, once on the first answer GitHub gives the daemon for another repository of its owner, and at the daemon's start; every other read on a timer, in the recovery, the follow and the issue reconcile, takes its stored answer.
  So with no new work, a parked repository's stored error, and each issue queued behind it, lasts at most one hour past GitHub's recovery during the 24 hourly tries, and at most 24 hours past it after them, plus up to 10 minutes for the recovery, the follow or the issue reconcile to run.
  A retained listing that admission drops is listed again five minutes later by a wake of the issue reconcile for its issue; that wake retries the listing, so it reads a parked repository from its stored answer (`relistDroppedListings` in `internal/daemon/retained_relist.go`).
  While a repository the ladder would read is parked, the ladder keeps its grown wait, so a repository that starts failing then is read again on that wait, not from 30 s (`rereadsParked`).
  An answer that a role App is not installed ends the streak and is read again on the ladder as before, since the daemon hears no installation event.

- A daemon that mints with an App's own key keeps that App's installation list for five minutes (`installationListKept` in `internal/appauth/appauth.go`), the window it already keeps a refused narrowing for, so the sandbox credential refresh, which builds every bundle each minute, reads `GET /app/installations` about once in five minutes for each App, not once for each bundle.
  It reads the list again at once when a mint needs an owner the list lacks, when an installation answers 404, when a token GitHub refused is forgotten, and when the controller's default owner is not in the list; a rate refusal reads nothing again.
  A failed read fails each bundle as before, and no list is served past its five minutes, except to a relaunch of the project's controller in a launch chain, below.
  Each mint still reads its installation before the exchange (`exchangeGranted` in `internal/appauth/permissions.go`), so the kept list changes which installations a bundle asks for and never the permissions a token asks for.
  A mint that finds its installation suspended takes that owner out of the kept list, as a fresh list would, so no later bundle reads or exchanges for it.
  So a new installation of an owner no pod names, an uninstall, a suspension no mint finds, a reinstall, or an uninstall of the controller's default owner reaches the bundles within about six minutes; a controller a launch chain relaunched gets them when its credentials are built again.
  An App on `token_command` keeps for the same five minutes the owners its command last released when asked for every installation, timed from the start of that run (`recordOwners` in `internal/appauth/tokencommand.go`), so the refresh runs that listing about once in five minutes for each App, and without `app_operations_url` the boot's key proof takes the owners its logins read released.
  It runs the listing again when a token GitHub refused is forgotten and when the controller's default owner is not in the list, also where a listing that no caller waited for has just finished;
  an owner the broker answers it has no installation on leaves the kept list at once, as a suspended one does with a key.
  With `app_operations_url` the boot reads the login and lists the installations for the key proof through Cipher, and the rate reading lists them through Cipher too; a Cipher listing names every account the App is installed on, also those the broker does not release, so it changes the installation ids alone and never the kept list (`ownerListing` in `internal/appauth/appauth.go`).
  Each lease still runs the command for its own owner, so a failed run and a narrowing refusal reach the bundles as before;
  a new installation or an uninstall reaches them within about six minutes, an uninstall sooner where a lease of that owner runs first.
  Such an App's tokens read `GET /apps/<slug>` once for each role, slug and App id while the daemon runs (`checkAppID`), not once for each token; each token still reads its own `viewer` login.

- The keeper bounds the GitHub reads of its controller's launches in a launch chain, which a spawn request or a relaunch starts and the controller's running ends (`LaunchReads` in `internal/appauth/launch_reads.go`).
  A relaunch takes the owners from the last installation list the daemon holds, of any age, and lists again only where it holds none or the list lacks the owner the launch asks for, so a relaunch after a failure that is not GitHub's lists nothing.
  A launch credential GitHub does not answer (an outage, a rate limit, no answer in time) is sent again at most five times, then parked, and a parked credential sends nothing; the machine's retries and the keeper's relaunches keep their own timers.
  It lets through the first try after a new spawn request, the first after GitHub answers the App for another caller, and 24 hourly tries; after those, one try after a spawn request, a relaunch or such an answer, at most one an hour.
  So a GitHub fault's end can reach the controller up to an hour late, the price of not listing at every relaunch of a long fault.
  A definite answer, and a failure that is not GitHub's, such as a token command's or a wait on a person's approval, is not counted and ends the park; a credential refresh reads as out of a chain, and a restarted daemon holds nothing parked.

- An outbox hand-over retry takes the answers an earlier attempt of its row read for the same repository: each role App's installation, the kept name and default branch, and the webhook App check, each where that attempt answered it (`handoverRead` in `internal/daemon/outbox.go`).
  A Dispatch failure or a refused transaction starts such a retry, not a change on GitHub, so it reads GitHub only for what the earlier attempt left unanswered.
  A retry whose issue Dispatch now resolves to another repository reads that repository fresh, and a restarted daemon reads as a first attempt.

- The controller is the one persistent session, and hears a parked tree's decisions; among agents, only its grant may name an agent to stop, retry or compact, to give a fresh session, or whose turn to cancel.
  Its own commands (`legion controller`) get that grant for the secret that the controller was started with, so a later start of the controller ends their login.
  A round its `replace_pod` opens waits for the same holds as any other round, and it reads no workspace: nobody looks for unpushed work first, so what is not on origin when Legion replaces the pod is lost with its disk, unless the replacement reuses the pod's kept volume.
  A replacement check that finds the project paused holds the round.
  The sweep reads the issue's claims again before it replaces the pod, and a pause that it finds then holds the round (`readReplacement` in `internal/daemon/podupdate.go`).
  A launch into the round's pod checks the pause as well, and a pause keeps the pod (`launchRoundPodEnds`).
  Moving an issue to Backlog in Dispatch stops its local team.
  An operation that ends an issue's work, such as `close_root`, stops its agents except those that a retro keeps.

- A failed role-lane delivery starts no worker recovery task.
  `noticeAnswered` in `internal/daemon/notice_exceptions.go` decides whether to retry a notice, leave it waiting or end it.
  It goes by the answer to the daemon's own publish: the daemon hears no listener's report of a role message that was not delivered, since such a report carries the text of any project's message.
  A notice that the listener could not deliver is tried again from its own row, under its own key, with no limit on the tries: the daemon queues no copy of a notice.
  A copy that an earlier release queued is still sent.
  `settleStoredNotice` in `internal/daemon/stored_notices.go` ends a notice that nobody read in its keep window, or that its reader refused, once Envoy stores word of it.
  Only Envoy's services write `notifications.envoy.kept.daemon.>`, and the daemon marks a stored notice's id in the transaction that applies the notice, so a second delivery of it changes nothing.
  A successful publish says nothing about a read, so a catch-up that ends this way gives back the decisions and the approval that the daemon forgot for it when it recorded them as told.
  A decision stays away while the approval that replaced it stands in its gate.

- One side serves the roles of a stack for the daemon: the Envoy role service where `role_service` is set, else the Envoy listener.
  Each role message, and each question who holds a role that a sender or the clear of a session rests on, goes to that side through `notify.Roles`.
  One place chooses the side, for the outbox and for the clear of a session alike (`roles` in `internal/daemon/daemon_credentials.go`).
  The daemon never tries the other side after a call that failed.
  The first side can have the message although no answer came, the two sides share no record of a key, and a role's holder on one side is not its holder on the other, so a second try could deliver twice or clear a session that still holds its role.
  A sender asks it one thing about that side, `WaitsForAnswer`: whether the daemon keeps for every role message what it waits for, and alerts on it, or only for a message past its hour.
  The controller's check (`internal/controller/liveness.go`) asks the same side: the listener with a request of its own, and the role service through the senders' client.
  The state topic, the worker topic and a direct message to a session are no role messages, and go to the listener on every stack.

- A role message that its side keeps for a suspended agent (`stored`), or that it kept and nobody read (`ended`, a `410` from the listener), is over: the daemon sends it no second time, and no record says that a session has it (`unreadEnd` in `internal/daemon/outbox.go`).
  A decision that such a message named stays owed, so a later catch-up names it again: told twice is better than lost.
  The daemon can hear of one end twice, from the answer to a send and from the stored notice about the same message, in either order.
  The first one leaves a mark (`record.KeptUnreadSource`), and the second gives nothing back: a later catch-up can have told the decisions since.
  The first one owes again only what the daemon forgot for that catch-up, which its settlement records (`record.KeptForgottenSource`).
  That a catch-up told a decision does not say so: the issue can move to another tree while the catch-up is on its way, and then a message of that tree tells the decision.
  What the daemon did not forget for it is still owed, or another message told it.
  A mark written with a new told mark says that this record is kept (`record.MarkKeptTold`).
  Without it an older daemon told the catch-up, or a rollback came in between and its way back deleted the mark.
  Then all that the catch-up told is owed again, with a warning in the log.
  A kept approval can outlast the run of the tree that was told it.
  A settlement of an earlier run forgets it only while its own row claims it.
  An admission decides on the approval of each step that has a gate, and marks that it did (`admit.KeepStaleApproval`).
  For a step without a gate it decides nothing, so what the earlier run owed goes on, also once nobody read it.
  In a deployment with no gated step it decides on every step, and drops the approval.
  At the stored notice of a catch-up, its row and each copy of it lose what they claim, and none of them is sent after the mark: such a send would tell a decision that stays owed.
  A late report of the listener about it queues no copy either.
  An `expired` stored notice still queues a catch-up for what is owed and no queued one names, since after `stored` nothing else has to.

- An answer that does not come, cannot be read, says `unavailable` or is an error that refuses nothing never means that nobody holds a role.
  On it the daemon waits and asks again: it clears no session, parks no decision, starts no agent and ends no message.
  Where the role service gave it, one alert opens once a message has waited 15 minutes for an answer that decides something.
  A refusal of the role service for a fault of the daemon's setup says nothing about the message either, so the message waits, and one alert for that fault opens once a message has waited an hour.
  An answer that decides nothing never takes the place of a setup fault that the message already waits for (`SettleSendFault` in `internal/record/send_fault.go`).
  An attempt that fails in the daemon before it has an answer changes nothing of what the message waits for.
  An answer can name the time before which it wants no other attempt.
  The row keeps that time beside what it waits for, and nothing that makes a waiting row due earlier goes below it, also after a restart (`ExpediteOutbox` in `internal/record/store_outbox_leases.go`).

- A message about an agent's work, which is a hook prompt, a phase-ended message or a kept prompt to an agent of a task, waits an hour for a session (`KeptForRole` in `internal/record/outbox.go`).
  The daemon tests that hour on the answer, with the listener as with the role service.
  Past it, a refusal of the message or no holder of the role ends it, and so does the daemon's own refusal to send to a claim that records a session it does not hold (`heldBack` in `internal/daemon/outbox.go`).
  An answer that decides nothing never ends it: after a change of the side, the message would else end though the new side was never asked.
  A daemon that presents its broker token to the listener names its own session, `legion-daemon:<P>`, as their sender, so Envoy keeps each of them for its hour, and that answer ends the outbox row.
  A daemon with an `envoy_token_file` names no sender session, so Envoy keeps none of them and each one's outbox row keeps it instead (`publishKeptToRole` in `internal/daemon/kept_role_message.go`).
  With the listener, such a message that is past its hour and has no decision opens the alert `role_send_overdue`, one for all of them.
  With the listener, such a message leaves that alert only when it goes out or ends, or when it gets a refusal or the hold of a project release (`settleSendFault` in `internal/daemon/send_fault.go`).
  It writes one `LEGION FLEET ALERT` for all such rows, once also after a restart.
  `roles` is how many roles wait, `oldestRole` the one that has waited longest, `waitingSince` since when, and `lastAnswer` what it last got: `no_answer`, `unreadable`, the listener's own word such as `delivery_failed`, or an error such as `error_503`.
  A new start of the role closes it for no row, though the hour of that row then runs again from the ready of its session.
  Look at the Envoy listener and at its NATS server; for `error_401` at the daemon's token, and for `error_421` at the address the daemon has for the listener.
  A wait for the launch of the role leaves it there, since that wait asks nobody and the message is past its hour already.
  With the role service, that wait takes the message out of the alerts too, since the message then waits for the launch and for no answer.

  - At any age, such a message ends before a send only where its role's claim failed or is over, or where the work that it is about has ended (`keptRoleMessageWorkOver` in `internal/daemon/kept_role_message.go`).
    The work has ended where the issue's own work has, as the grant of a claim tests it too (`record.WorkEnded`), where a new run or a next change of the issue started, or where the record shows that this message has nothing left to say.
    Where the record does not show it, the daemon sends: a message too many costs less than a message lost.

  - A hook prompt has nothing left to say once its role completed a run of its step that started after the hook fired, also where the step has started again since.
    The step's row shows its newest completion alone, and a start of a new entry clears that.
    So the daemon reads an earlier completion from the event that ended the step (`CompletedStepSince` in `internal/corerun/workflowcore/load.go`).
    That event names an entry and no run, so an entry that also has a run from before the hook does not count there.
    A run that reported and was stopped before its step ended leaves no such event: once its step has started again, the daemon sends the prompt.
    A role that works more than one task of the issue still gets the prompt, since the row does not say which task it is for.
    A prompt that the listener refuses for what it holds (400 or 413) ends at any age with an ERROR line, `outbox row's message is refused for what it holds and dropped`, and with no comment.

  - A new run is one that started after the message was queued (`run_retros.started_at`), or whose first step did.
    `RunBeganAfter` in `internal/record/run_retro.go` holds the whole rule.
    A first step whose start has no date counts as one from before the message.
    The date of the run alone does not say so, since a merge that the record learned late dates the run back to that merge.
    The number of the run alone does not say so either, since a child that is admitted again as a root of its own gets a new number and goes on with the run it had, whose row it carries along (`CarryRunRetro`).
    The record marks such a run (`handed_over_roots`), and each issue has one mark, which a later one replaces.
    So a run in a tree of its own with a number up to that of the mark counts as carried.
    An issue whose number is above that of its newest such row has started a new run too, since a run gets its row with its first phase.
    So the daemon's clock dates these rows, as it dates the runs that they are compared with.

  - An attempt that got no decision can have reached its role.
    A row keeps that until it ends (`undecided_before` in `outbox.send_fault`), since a later refusal does not say what became of an earlier attempt, and no text about its end then says that nobody received the words.

- An answer about an earlier holder of a role changes nothing.
  The daemon keeps the highest epoch that it has seen for each role in `role_epochs`.
  It raises that number at each answer that names one, before the caller sees the answer (`epochKeeper` in `internal/daemon/role_epoch.go`), so no sender carries the epoch of an earlier question or of a refusal.
  An effect carries the epoch of its own answer alone.
  Each effect that says who holds a role still compares and raises in its own transaction, since a newer holder can be seen between the answer and the effect: the clear of a claim's session, and the record of whom a message reached (`store.RaiseRoleEpoch`).
  Where the raise at the answer fails, the caller still gets the answer, since a send that was taken must not go out again for it.
  The role service repeats a recorded answer for 72 hours, so a repeated answer can name a former holder after a newer one has been seen, also after a restart.
  The daemon takes no epoch from the listener's own answers, so without `role_service` the table stays empty and this check refuses nothing.
  The epoch of a clear travels with the claim to the one write that carries the clear and leaves the claim there, so a newer holder never stops a later write of the claim.
  A retry in a new session of a worker that a task holds makes that write before it starts the worker past its stop, so a refused clear leaves the worker stopped and with its session.

- Each attempt of a role send has one key: a send takes a new key after a refusal of the side that serves the roles, and once after a take by another session; every other retry keeps the key.
  The role service answers one publication id with the outcome it recorded for 72 hours, a refusal and a take included, so a refused or taken send sent again under its key would meet that outcome again.
  At the role service a refusal is the answer `refused`, or its error 400, 403 or 409.
  At the listener it is a 400, 403, 404, 409 or 413 of the publish route whose body the daemon read, whatever that body says: a proxy in front of the listener can answer the same.
  Diagnostic text is bounded, but the publisher reads the complete response under its existing request timeout before it marks a refusal; a read error beyond the diagnostic prefix keeps the outcome unknown.
  A 5xx or a 504 can follow a message the listener stored, and a 401 or a 421 is no answer of the role service, so each keeps the key.
  A held role message applies terminal and registration decisions to its final claim snapshot before publication.
  A failed launch follows the existing undelivered disposition; a launch that still can register waits until it records a target session.
  A queued claim that retains a known session can still receive the message.
  Once the target is known, the message goes out only while the holder read of that side names no other session, so a take needs a holder change between that read and the publish.
  The outbox's one publish path makes each outbox attempt's key (`record.SendKey`) and counts each refusal on the row under its lease before the executor decides on it, and the executor of a held role message counts a take the same way, so no outbox executor makes another key.
  The executor of the notice about a closed child's failed check makes that same key itself, when it keeps the notice's first message with the architect it goes to.
  The answer loop derives its forward key from its question's durable refusal count and raises that count on a recorded refusal, without an outbox lease.
  A forwarded question may be stored for its agent, so the loop starts no answer to it until the side says what became of the forward: it sends the same key again, also once the agent has stopped.
  Only a refusal, or the end of the message before its agent read it, gives the question back to the loop, and the write that counts a refusal gives it back.
  Where a listener serves the role, a refusal proves less: the listener looks for a copy that it keeps, and not for one that a former holder got, so the person who asked can then get an answer from the agent and one from the loop.
  The role service refuses a wrong setup before it looks for a stored message, so the same can happen after such a refusal.
  A repeat can be the first copy that is stored, for a stopped agent that still counts as live or for a new session of the role: the question is then with that session, the loop never answers it, and the person waits for that session.
  Every retry of one row under one key sends the bytes the first attempt of that row under it kept, and a counted refusal or take drops them, so the first attempt under the next key keeps what its executor composes then; a copy that an earlier release queued is a row of its own, which normally goes out first under the copied attempt's key with the bytes it composes.
  The state lane's message, a direct message to a session and an alert are no role sends, and keep their keys.

- A saved publication (`outbox.first_publish`) wins as a whole, including its key, message and payload, before notice-key retention, controller read-back retention and publication.
  A saved publication the row cannot use remains pending before any executor exit or publish, with its saved record unchanged and a durable row-and-field diagnostic that includes no payload bytes: one with no key, no message or no valid JSON payload, one on a notice row whose payload does not decode as a notice, and a `first_publish` whose JSON does not have the shape of a saved publication.
  A read of outbox rows reads past such a `first_publish` to the rows beside it.
  The row sends nothing and borrows no fields from a new composition; it is retried on its own until its saved field is repaired, and later notices for that architect go past it while it holds the same bytes.
  An earlier release that queued a copy of an older id-only notice key recorded that origin in `processed_events`, under its own source and keyed by the physical copy row, in the transaction that queued it.
  Without a saved publication, that copy keeps the exact id-only key before its first recorded refusal; afterward its key names the original row, the copy's stable database `created_at` and the refusal count.
  That first refusal changes a legacy copy's base once; a timestamped copy retains the base of the attempt it copies.
  The origin mark survives a rollback and has no expiry: notice copies receive fresh outbox ids, so a mark left after its physical row ends is inert and cannot affect another copy.
  An architect-notice copy queued by an older release before upgrade or during a permitted rollback, with neither a legacy-origin mark nor any saved first publication, instead starts under `legion-outbox:<original row>:<physical copy created_at>`.
  Both older enqueue paths qualify: a listener exception report and a saved id-only publication answered `504 receipt_timeout`.
  The daemon does not recover its copied key from a surviving source record; an id-only original and its inherited timed copy can deliver the same notice twice.
  This population is unmeasured, and source recovery is not proved impossible.
  This first-copy limitation changes neither the literal identity of a marked copy nor full saved-publication replay, incomplete-record preservation, later retry rules or the limit of a rollback, that the listener serves the Legion roles.
  A catch-up's decision to withhold the approval it keeps is written in the transaction that keeps those bytes, under the same lease, so the settlement after a delivery reads the decision of the text delivered, not of an earlier composition.

- Dispatch, not the daemon, delivers comment mentions to roles: a comment on no ask is no fact.

- The daemon joins whole files without reading headings.
  Issue roles get their own parts plus `pod.md` and `common.md`.
  A role defined in a plan or repository file also gets the built-in instructions for its type of work, where those instructions exist.
  The role's claim and recorded step set the scope of its workflow operations.
  The controller gets its own part plus `common.md` and its headless or terminal launch part.
  A repository's `.legion/roles/<role>.md` for a built-in role overlays the role prompt, or under `mode: replace` takes the place of the role's own parts and keeps the issue guidance or the controller's `common.md` and launch part.
  Both architects keep the root goal-check instructions in `architect-operations.md`, even under `mode: replace`.
  The task brief or the daemon's refusal supplies the submission or report requirements that the runtime enforces.
  Repository role files cannot remove that text.
  A role file with an invalid mode falls back to its last good copy, and with no copy the launch fails;
  the controller reads its repository's skills at the same commit as its role files.
  A launch reuses a role file held at the branch head the daemon knows.
  Where the webhook listener runs with `ENVOY_GITHUB_REPOSITORY_CACHE=on`, it sends the exact branch name after a push, or the repository name and ID after a rename, transfer or default branch edit.
  The daemon receives only these cache notifications on its GitHub subscription.
  Both checks run on demand and also run after their time bounds when notifications are unavailable.
  A 404 saying GitHub knows no such commit is read once more and then fails the read.
  The boot gate checks that Oh My Pi resolves every task agent and skill that Legion's role prompts and pi-legion's shipped skills and agents name (root `ARCHITECTURE.md`, "Skills, in `skills/`").

- Legion holds a configured Claude Code role's model destination and proxy to the host's route.
  A role with `ANTHROPIC_API_KEY` uses Claude Code's native host-managed environment route.
  For `model_key_command`, the bridge gives Claude Code a per-process settings file with the native helper, the host proxy and the host's TLS trust or system defaults.
  For a role in `acp_roles`, the launcher writes that file into the private directory of the generation and names it in the request that opens the conversation.
  The helper runs inside the role and Claude Code refreshes its output without putting it in the process environment.
  Claude Code still reads the role's other settings and the repository's hooks.
  Repository code runs as the role and can read what the role can.

## Build and deploy

`legion` builds under the root `go.work` and Bazel; a merge to `main` releases it through `.github/workflows/release.yaml`, tagged `legion-v<version>`, when `.github/scripts/release-plan.sh` finds a new version in the commits since the last public release, from their Changie fragments or from those of them on Legion's paths, by their types and the patch paths they touch.
`release.yaml` builds the worker image on a push to `main` or from a selected `source_commit` on manual dispatch from `main`.
The same worker stages supply the distribution image's binaries, plugins, and runtimes for deployments that provide their own base.

A daemon built with the Go build tag `legion_stagefault` is a staging candidate, and only such a build reads the two fault files; a release build ignores both variables.
`LEGION_STAGE_FAULTS_FILE` names a JSON file (`internal/stagefault`) whose faults withhold the text of a task's first prompt, lose a send of a task on its way to the session, or pin the plugin pair that a launch installs.
`OWNER_FAULTS_FILE` names a file of lines (`internal/intake`): while a line `hold-wake <reader>` names one of the daemon's own wake readers by its durable name, the daemon keeps one wake of that reader unacknowledged.
The reader's oldest unacknowledged message then ages.
A hold takes only a wake newer than every wake of that reader that the daemon already chose to acknowledge.
The daemon records only the newest wake of each reader that it chose to acknowledge, and the acknowledgement of a wake at or below it may already be sent or on its way.
JetStream applies an acknowledgement to the message's stream sequence, whichever delivery sends it, so if that acknowledgement arrives it settles the wake, and JetStream then ignores the hold's reports in progress.
While a line `term-wake <reader>` names one of the daemon's own wake readers and no other fault line names that reader, the daemon sends a termination for one wake of that reader that it would acknowledge, through the intake's give-up path.
If the termination arrives, JetStream sends one `MSG_TERMINATED` advisory for that wake.
The termination updates the reader's last-handled time, as an acknowledgement does.
While a line `max-deliver-one <reader>` names one of the daemon's own wake readers and no other fault line names that reader, the daemon sets that reader's delivery limit (`MaxDeliver`) to 1 and sends a negative acknowledgement for one wake of that reader that it would acknowledge.
If the negative acknowledgement arrives, JetStream sends one `MAX_DELIVERIES` advisory for that wake and does not deliver it again.
That wake also updates the reader's last-handled time.
A line of either kind added while the daemon runs takes effect without a restart.
When the daemon sees the `max-deliver-one` line gone after it set the limit, it tries to set the reader back to no limit.
A release build opens its wake readers with no delivery limit, even where a test build left one, and never sets one.
Each of these two lines does this to one wake, and to another only after the daemon has seen the line gone and then back.
Like a hold, each takes only a wake newer than every wake of that reader that the daemon already chose to acknowledge.
While a line `hold-all-wakes <reader>` names one of the daemon's own wake readers, the daemon holds every wake of that reader that it would acknowledge, each apart from the others, and reports each in progress (`+WPI`) at once and at each heartbeat.
Like a hold, it takes only a wake newer than every wake of that reader that the daemon already chose to acknowledge, and while it is in the file the one-wake lines of that reader take no wake.
A cue line `answer-wake <reader> <wake> <answer> [<time>]` gives one of these held wakes its answer.
`<wake>` is the wake's stream sequence, or `first`: the reader's oldest held wake.
A `first` cue answers one wake, and another only after the daemon has seen the line gone and then back, so the reader's next wake stays held while the cue stays.
`<answer>` is `+ACK`, `+OK`, `empty`, `+NXT`, `+TERM`, `-NAK` or `+WPI`, sent on the wake's reply subject.
The daemon sends `+ACK` and `+TERM` as it does for its own acknowledgement and give-up, and publishes the other payloads itself, because `jetstream.Msg` sends no `+OK`, empty payload or `+NXT`, and after its `Nak` it refuses the acknowledgement that ends the hold.
`+ACK`, `+OK`, an empty payload, `+NXT` and `+TERM` settle the wake, and the daemon does nothing more with it; the `+NXT` names no reply subject, so no next message goes to one.
After `-NAK` the daemon ignores the wake's deliveries again and sends it nothing more, and a `+WPI` cue keeps the wake in progress, also after the `hold-all-wakes` line goes.
A `-NAK` cue first sets the reader's delivery limit to 1 while a `max-deliver-one` line of that reader is in the file, and the daemon lifts the limit when that line goes, as for `max-deliver-one` alone.
`<time>` is an RFC 3339 time, such as `2027-01-02T01:09:00Z`: the cue names no wake before it, so the daemon gives the answer at the first heartbeat at or after it, and at once where the time is past or absent.
When no `hold-all-wakes` line and no cue holds a held wake, the daemon acknowledges it.
A test changes the file in one step, as a ConfigMap update does, so that no read sees it half written.

`cmd/legion-store-check` rehearses a project's move to this build on a dump of its store.
It restores the dump on the scratch PostgreSQL server that `SCRATCH_DSN` names, runs the build's migration and the store-only part of its boot on copies, and compares every row before and after.
Then it ends each queued notice to the controller that this build no longer sends, as the daemon's first pass over its queue does.
It takes the migrations from `store.Migrations`, as `Store.Migrate` does, so both run the same SQL.
Each lost or changed row needs an entry in `reviewed.json`.
An entry lets a row go where the same work, known by its identity (project, issue, generation, kind, subject, episode, text), stands somewhere after the move (`rows`, a condition that finds it).
It can also let a row go that is only a cache, a flag or a reminder (`source`, with the fact in the source), or that the coordinator of the move retired (`decision`).
Everything else holds: an entry that has none of the three, and each row that does not meet the condition of its entry.
A hold refuses the store with the entry, the number of rows and the evidence that the move needs, and the coordinator of the move decides on it.
So an entry for a new migration starts as a hold.

`reviewed.json` also says which rows are the protected classes: live sessions, attempts, workspaces, pauses, queued starts, wait deadlines and valid evidence.
Each line has a table, a condition, the line of the daemon's source from which the condition comes, and a control row.
The report counts each class before and after, and a row that is added to a class needs an entry too, also in a table that the move makes, so a second start or a second attempt is refused.
An entry compares agents as the daemon names them (`record.ClaimOrOwn`), so a start that names its agent and one that leaves it to the daemon are starts of one agent.
A start that names no agent of its issue and project counts as no start, so an entry for an added start holds it.
The check makes each start that a migration queues or changes again, from the store before the move (`owed_starts.sql` and `resumed_starts.sql`).
The queued start must have the same value in every field, so its text, its agent and its obligation are the ones that the store held (`derived_after`, made by `deriveStarts`).
A field with another value holds the start, and the finding names the field.
An entry that keeps a queued start or the queued stop of a session also needs the new daemon to run it (`runnable_after`, made by `outboxRuns`).
The check asks the daemon's own functions, each on the moved store: whether the row serves the current run and tree of the issue, whether the issue and its step still stand, and whether its agent can take it.
A start or a stop is held if its result depends on Dispatch, on a person, on a setting, on a time limit or on the moment when the daemon acts.
It is also held if it has a field that the check does not judge (`saysOnlyJudgedFields` in `waits.go`), so a new field of the daemon holds until someone reviews it.
If the agent already holds an unread task of the same entry, the daemon sends that task in place of the start, so each field of it must be the one that the start gives (`isTheTaskOf` in `runnable.go`).
A start may stay where the daemon makes it wait and a stored fact of the daemon ends that wait, for example until a slot is free.
The condition must also find the control row, which the query adds to the table and nothing stores; otherwise the class is not counted, and the run cannot end with exit 0.
The control row shows a wrong condition, and not one that is too narrow.
At the end the check restores the dump again and compares it with the first restore, row by row.

The daemon's own code then reads the moved copy, and changes nothing in it: the loader of the workflow core reads each issue with its obligations, and the converter of the task import (`daemon.ReadStagedTaskImport`) reads each issue that the import takes over.
A refusal of that code is a finding that names the issue.
The converter asks Dispatch nothing here, so what only an answer of Dispatch shows stays open.
Exit 0 means that no loss was found, 3 that there are findings, and 2 that the check could not run, could not finish or did not judge a part of the store.
It does not judge a task import that the new daemon has already finished, so a store that holds one never gets exit 0.
It refuses a store that lacks a migration which `reviewed.json` does not hold, so a build with a new migration needs that review before a rehearsal can pass.
The package's tests read the same list, so they fail in the pull request that adds the migration until it has its entry.
A dump without any table is an empty store: the check takes the project from the record, which must name no version and no row and declare no version, and runs every migration and the boot.
A version that the build does not know is refused unless the record declares it in `expected_versions`, a list of numbers, because only the deployment knows which database has one.
The store must then hold each declared version.
The record must name the one project of the store.
The check reads the projects from every table with a column `project`, and from the issue of each protected row whose table has no such column.
Two tables do not count: `dispatch_issues`, where the daemon keeps what Dispatch says of issues of other projects too, and `dispatch_issue_refills`, where a migration left a mark for each project of those issues.

A dump is code: its triggers and functions run during a migration.
So the check first copies the dump into a directory that only it can write to, hashes that copy, and uses nothing else.
It reads the list of the copy, and refuses an object that no migration of the build makes.
A user without special rights then restores the definitions alone, without a row, into a database of their own.
They must be exactly those that the build's migrations make for the versions that the dump holds.
An index of `claims` that the daemon builds while it serves (`Store.BuildClaimIndexes`) may be in the dump too, with exactly the daemon's definition.
The functions come first and are compared before a table is made, because PostgreSQL works out the constant part of a generated column while it makes the table.
Only then does the check restore a row or run the build on one: where one of these first steps does not finish, or one definition differs, the run ends with exit 2.
It then prints one line for each definition that differs, `definition KIND NAME: only in the store`, `only in the build` or `differs`: the name alone, never the text, and at most twenty of them.
The run stops at the first group that differs (functions and types, then tables, then the rest), so the next run can name more.
The superuser of `SCRATCH_DSN` makes only that user, the empty databases, and a login trigger in a database while it is restored.
That trigger needs PostgreSQL 17 or later on the scratch server.
The check does not start on a server that holds a database beside those of a fresh one.
Each connection first asks the server for its identifier and start time, and closes if they are not those of the first one.
So a server that restarted, or another one in its place, gets no statement that writes, and the run ends with exit 2.
`pg_restore` opens its own connection, so the login trigger asks the same there: a server that restarted refuses the connection before its first statement, and another server does not hold the database with this run's random name.
The check trusts whoever made the archive for the statements that `pg_restore` runs without listing them.
It cannot close the network around that server: whoever starts the check must do that.

Of the stored values it prints only project keys, issue keys, and the words that the migrations or `reviewed.json` name.
Any other word appears as a number, with the query that finds it.

These losses it cannot see: a row that a migration adds wrongly outside the protected classes, a new column with a wrong value, an entry whose condition, decision or cited fact is wrong, and work that stands only in Dispatch, in GitHub or in a runtime.
The [store check image workflow](../../.github/workflows/store-check-image.yaml) builds its image, and publishes it from `main` alone.

An issue's agents run as tmux panes on one host or in one Agent Sandbox pod per issue.

## Where to start

- `internal/daemon/daemon.go`: how a legion is assembled.

- `internal/intake/task_issue.go` and `internal/daemon/task_reconcile.go` are the task intake and reconciliation entry points.

## Component notes

`.dispatch/architecture/daemon.md` at the repository root is this module's note, with `scripts/e2e/`, the live proofs.
`daemon-api.md`, `daemon-identity.md`, `daemon-state.md`, `daemon-supervision.md`, `daemon-workflow.md` and `workspace.md` beside it describe its parts.
