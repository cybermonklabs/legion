import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamStartedChild,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamFirstLine,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts"
import { AgentWork, type AgentWorkEnd, type AgentWorkResult } from "@legion/pi-shared/agent-work"
import { ForgottenChildren } from "@legion/pi-shared/forgotten-children"
import { type FileLine, PictureRows } from "../file-lines"
import { dated, when } from "../record-times"
import type { CodexToolItem } from "./codex-tool-items"
import {
  type CodexCallWork,
  codexCallFields,
  codexCommandRuns,
  codexCreatedTask,
  codexCursorBody,
  codexItemEnd,
  codexItemTool,
  codexLinkedTasks,
  codexTaskTitle,
  codexTaskTool,
  isCodexCallItem,
  isHostedItem,
} from "./codex-tool-kinds"
import type { CodexTranscriptEvent } from "./codex-transcript"

type ToolItemEvent = Extract<CodexTranscriptEvent, { kind: "tool-item" }>
type ToolCallEvent = Extract<CodexTranscriptEvent, { kind: "tool-call" }>
type ToolResultEvent = Extract<CodexTranscriptEvent, { kind: "tool-result" }>

/** What the session keeps of a child beside its state, which the session's work derives. */
interface Child {
  readonly title: string
  agent: string | undefined
  /** Its place in the session's tree of agents, as a multi-agent V2 activity record names it. */
  agentPath: string | undefined
  /** The child's own rollout, once it is followed (`CodexSubagents.childEvent`). */
  path: string | undefined
  /** That rollout keeps the record of every call Codex completes (`history`). */
  paginated: boolean
  toolCount: number
  activity: string | undefined
  /** The tools the child's own calls name, by call id. */
  readonly calls: Map<string, string>
  /** The ids of its own calls whose record Codex completed, which can come before the call's
   *  output: such an output starts no work, since its record has ended the call. */
  readonly recorded: Set<string>
  /** Where each row of its rollout that holds a picture is, as its page read it
   *  (`keepPictureRow`). */
  readonly pictureRows: PictureRows
}

/** What a multi-agent record's state (`AgentStatus`) says of a child: it runs, or how it ended;
 *  nothing of one still being started, which says less than any other. */
function reported(status: string | undefined): "running" | AgentWorkEnd | undefined {
  switch (status) {
    case "running":
      return "running"
    case "completed":
      return "completed"
    case "errored":
      return "failed"
    case "interrupted":
    case "shutdown":
    case "not_found":
      return "incomplete"
    default:
      return undefined
  }
}

/** How a child's own turn ended: failed where Codex reads its end as its agent erring, else
 *  incomplete where it was stopped, else completed. */
function turnEnd(event: Extract<CodexTranscriptEvent, { kind: "turn-ended" }>): AgentWorkEnd {
  if (event.failed) return "failed"
  return event.aborted ? "incomplete" : "completed"
}

/** The task the call `call` hands a subagent, as the table of kinds reads it from its arguments. */
function callTask(call: ToolCallEvent | undefined): string | undefined {
  if (call === undefined) return undefined
  let args: unknown = call.arguments
  try {
    args = JSON.parse(call.arguments)
  } catch {
    // Arguments that are not JSON are the text they are.
  }
  const fields = codexCallFields(call.name, args, {
    at: call.at,
    ...(call.namespace !== undefined && { namespace: call.namespace }),
    ...(call.plaintextArguments && { plaintextArguments: true }),
  })
  return fields.view?.kind === "subagent" ? fields.view.tasks[0]?.title : fields.title
}

/**
 * The work a Codex session started, read from the session's own records and each child's own
 * rollout and mapped to the lifecycle events of `AgentWork`, which derives every state from them:
 * each child's, each call's that started work (`result`), and the counts of the children the
 * `subagents` frame leaves out.
 *
 * A child is a subagent keyed by its thread. A record of the call that started it only starts it,
 * pending, under that call, with its task and its name: a `spawn_agent` call's
 * (`CollabAgentToolCall`), a multi-agent V2 `spawn_agent` call's activity (`SubAgentActivity`
 * `started`), or the record of a task tool's `create_thread` or `fork_thread` call, which names
 * the task it made. A child's own call's record starts a child the same way, under that call
 * (`childEvent`), so the session's work holds every subagent its records and its children's name.
 * A V2 child's task is ciphertext, so it is named by its place in the session's
 * tree of agents, which its activity holds in the clear, and by the nickname its own rollout's
 * `session_meta` gives. Its lifecycle records run it or end it: a later `wait` or `close_agent`
 * call's record and a `wait_agent` call's output, which report each child's state; a V2 activity
 * that its turn completed or was interrupted; and the child's own history in its rollout
 * (`transcriptReader`, which reads no line of the parent's history a forked child copies), whose
 * turns start and end it, a failed or stopped turn as failed, an interrupted or budget-limited
 * one as incomplete. A child takes a later task
 * in a turn of its own, so a turn that starts again runs it again. Of a child the frame forgot
 * past its cap only an end is read.
 *
 * A job is an `exec_command` of the session or of a child whose output says its process runs on,
 * in a rollout that keeps every command's record (`command`): it runs under its call until that
 * record ends it. A record Codex wrote before the output leaves no job to start.
 *
 * The server stops with the Codex process it follows, so no record of that process's end is
 * read. Records written before `since`, the start of that Codex process (else of this server,
 * where it cannot be read), are an earlier process's, which ended by then (`processGone`), so
 * work they start ends with it, as incomplete, and only a record of how it ended, or one written
 * since that says it runs, changes that: a turn's start, a running report, or a call or words of
 * the child's own.
 *
 * A call's result lists, as its children, the threads its record started, only where the session
 * or one of its children started them (`children`), each as its row shows it now (`startedChild`):
 * a `send_message_to_thread`, `wait_threads` or `followup_task` acts on a child it did not start,
 * so it lists none. A subagent's notice to its parent names the child by its thread or its place
 * in the tree of agents (`threadOf`).
 */
export class CodexSubagents implements CodexCallWork {
  readonly #since: number
  readonly #work: AgentWork<Child>
  readonly #mint: (body: string) => string | undefined
  /** The row of each child's call, from the work's facts, or as it showed the child once the work
   *  forgot it past its limit, and that child's rollout. */
  readonly #forgotten: ForgottenChildren<Child>

  /** `callsMoved` names the calls whose `callStatus` a lifecycle event moved, as it moves, `mint`
   *  is the publisher's `mintCursor`, which signs the cursor of each child's own rows, and
   *  `turnStartedAt` is when the session's newest turn started, read at each use, which decides
   *  the children left out that the `subagents` frame still counts (`AgentWork`'s `omitted`). */
  constructor(
    since: number,
    options: {
      readonly callsMoved?: (toolCallIds: readonly string[]) => void
      readonly mint?: (body: string) => string | undefined
      readonly turnStartedAt: () => number | undefined
    },
  ) {
    this.#since = since
    this.#mint = options.mint ?? (() => undefined)
    this.#work = new AgentWork<Child>({
      ...(options.callsMoved !== undefined && { callsMoved: options.callsMoved }),
      forget: (id, facts, pastLimit) => this.#forgotten.forgot(id, facts, pastLimit, facts.path),
      turnStartedAt: options.turnStartedAt,
    })
    this.#forgotten = new ForgottenChildren(this.#work, (id, facts, state) =>
      this.#entry(id, facts, state),
    )
    this.#work.processGone(since - 1)
  }

  /** Forgets all work; whether there was a child. */
  clear(): boolean {
    const had = this.#work.children().length > 0 || this.#work.omitted > 0
    this.#work.clear()
    this.#forgotten.clear()
    this.#work.processGone(this.#since - 1)
    return had
  }

  /** The rollout of the child `thread` that is followed, once one is, also once the work forgot
   *  the child past its limit. */
  path(thread: string): string | undefined {
    return this.#work.facts(thread)?.path ?? this.#forgotten.path(thread)
  }

  /** Keeps where the row `key` of the child `thread`'s rollout that holds a picture is, as its
   *  page read it (`pictureRow`). */
  keepPictureRow(thread: string, key: string, line: FileLine): void {
    this.#work.facts(thread)?.pictureRows.keep(key, line)
  }

  /** Where in the rollout of the child `thread` the row `key` that holds a picture is, as its page
   *  read it; undefined for a row no page of a child the session holds read. */
  pictureRow(thread: string, key: string): FileLine | undefined {
    return this.#work.facts(thread)?.pictureRows.line(key)
  }

  /** The threads whose rollouts the session's event, or a followed child's, names, which are
   *  followed as children of the session's work. */
  static threads(event: CodexTranscriptEvent): readonly string[] {
    if (event.kind !== "tool-item") return []
    const { item } = event
    if (item.type === "collab") return item.agents.map((agent) => agent.thread)
    if (item.type === "subagent") return [item.thread]
    return CodexSubagents.started(item)
  }

  /** The subagents a record says its call started: a `spawn_agent` call's, a V2 spawn's activity
   *  `started`, and the task a task tool's call created or forked. */
  static started(item: CodexToolItem): readonly string[] {
    if (item.type === "collab") {
      return item.tool === "spawn_agent" ? item.agents.map((agent) => agent.thread) : []
    }
    if (item.type === "subagent") return item.activity === "started" ? [item.thread] : []
    const created = codexCreatedTask(item)
    return created === undefined ? [] : [created]
  }

  /** The subagents the result of a call whose record is `item` lists: those it started, each only
   *  where the session's work holds it, kept or forgotten. */
  children(item: CodexToolItem): readonly string[] {
    return CodexSubagents.started(item).filter((thread) => this.#work.linked(thread))
  }

  /** The status and end of the result of the call `toolCallId`: the work it started gives them,
   *  else `own` (`AgentWork.result`). */
  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    return this.#work.result(toolCallId, own)
  }

  /** The child `id` as the row of a result that lists it shows it: its title, kind, state and the
   *  cursor of its own rows where its rollout is followed, for a child the work forgot past its
   *  limit as that row showed it then, in the state the work still gives it; undefined for a child
   *  the session's work never held. */
  startedChild(id: string): AgentStreamStartedChild | undefined {
    return this.#forgotten.started(id)
  }

  /** The child `id` of `facts` in `state`, as the row of a result that lists it shows it. */
  #entry(id: string, facts: Child, state: AgentStreamSubagentState): AgentStreamStartedChild {
    const transcript =
      facts.path === undefined ? undefined : this.#mint(codexCursorBody({ thread: id }))
    return {
      id,
      title: facts.title,
      ...(facts.agent !== undefined && { agent: facts.agent }),
      state,
      ...(transcript !== undefined && { transcript }),
    }
  }

  /** The child a subagent's notice to its parent names by `agentPath`, the notice's `agent_path`,
   *  as the `subagents` frame names it: Codex names a child there by its place in the tree of
   *  agents where it has one, else by its thread (core/src/agent/control/spawn.rs:1038-1048 at
   *  rust-v0.171.0), and a place is known from a V2 activity record of a child the work keeps.
   *  Undefined for a child the session's work does not hold. */
  threadOf(agentPath: string): string | undefined {
    if (this.#work.linked(agentPath)) return capAgentStreamLine(agentPath)
    const child = this.#work.children().find(({ facts }) => facts.agentPath === agentPath)
    return child === undefined ? undefined : capAgentStreamLine(child.id)
  }

  /** Whether the child `thread` has ended. */
  ended(thread: string): boolean {
    const now = this.#work.state(thread)
    return now !== undefined && agentStreamSubagentEnded(now.state)
  }

  /** A record Codex completed for one of the session's calls, with the call it is the record of
   *  where the session holds it; whether a child changed. */
  item(event: ToolItemEvent, call?: ToolCallEvent): boolean {
    const { item } = event
    if (item.type === "command") {
      this.#work.ended(event.id, {
        state: codexItemEnd(item),
        ...when(dated(item.endedAt ?? event.at)),
      })
      return false
    }
    return this.#linked(event, call)
  }

  /** The children the record `event` of a call, the session's or a child's own (`childEvent`),
   *  starts under that call, runs or ends, with the call it is the record of, or its tool's name
   *  (`name`), where it is known; whether a child changed. A later task a call hands a child that
   *  had ended runs it again as that call's work (`AgentWork`'s `resumed`), so the call that
   *  started the child keeps the end of the run it started: a V2 `followup_task`, which starts the
   *  child's turn where V2's `send_message` only queues its message
   *  (core/src/tools/handlers/multi_agents_v2/followup_task.rs:43, send_message.rs:43 at
   *  rust-v0.171.0), a V1 `send_input`, which starts or steers its turn
   *  (core/src/agent/control.rs:138-168), and a task tool's `send_message_to_thread`. Codex writes
   *  a V1 `send_input`'s record also where the send failed, naming the receiver `not_found` where
   *  it held no such thread (core/src/tools/handlers/multi_agents/send_input.rs:102-139), and such
   *  a send runs nothing. */
  #linked(event: ToolItemEvent, call?: ToolCallEvent, name = call?.name): boolean {
    const { item } = event
    const at = dated(item.endedAt ?? event.at)
    const began = dated(item.startedAt ?? item.endedAt ?? event.at)
    if (item.type === "subagent") {
      let changed = false
      if (item.activity === "started") {
        // A V2 spawn's task is ciphertext; the activity names the child's place in the clear.
        changed = this.#start(item.thread, event.id, at, () => item.path ?? callTask(call))
      }
      const child = this.#work.facts(item.thread)
      if (child !== undefined && item.path !== undefined) child.agentPath = item.path
      if (item.activity === "interacted" && name === "followup_task") {
        changed = this.#work.resumed(item.thread, event.id, began) || changed
      }
      if (item.activity === "completed") {
        changed = this.#ended(item.thread, "completed", at, true) || changed
      }
      if (item.activity === "interrupted") {
        changed = this.#ended(item.thread, "incomplete", at) || changed
      }
      return changed
    }
    const created = codexCreatedTask(item)
    if (created !== undefined) {
      // A fork carries no task of its own; its call names only the task it forks.
      return this.#start(created, event.id, at, () =>
        (item.type === "mcp" || item.type === "dynamic") &&
        codexTaskTool(item.tool, item.server) === "create"
          ? codexCallFields(codexItemTool(item), undefined, { at: event.at, item }).title
          : undefined,
      )
    }
    if (
      (item.type === "mcp" || item.type === "dynamic") &&
      codexTaskTool(item.tool, item.server) === "message"
    ) {
      const [target] = codexLinkedTasks(item)
      return target !== undefined && this.#work.resumed(target, event.id, began)
    }
    if (item.type !== "collab") return false
    const reports = item.tool === "wait" || item.tool === "close_agent"
    let changed = false
    for (const agent of item.agents) {
      if (item.tool === "spawn_agent") {
        changed =
          this.#start(
            agent.thread,
            event.id,
            at,
            () => codexCallFields(codexItemTool(item), undefined, { at: event.at, item }).title,
          ) || changed
      }
      if (item.tool === "send_input" && agent.status !== "not_found") {
        changed = this.#work.resumed(agent.thread, event.id, began) || changed
      }
      const child = this.#work.facts(agent.thread)
      if (child !== undefined && agent.nickname !== undefined && child.agent === undefined) {
        child.agent = capAgentStreamLine(agent.nickname)
        changed = true
      }
      if (reports) changed = this.#report(agent.thread, agent.status, at) || changed
    }
    return changed
  }

  /** The output `event` of a call of the tool `toolName` in a rollout that keeps every command's
   *  record where `paginated`: one that says its process runs on starts a job of its call, which
   *  the command's record ends (`item`, `childEvent`). */
  command(event: ToolResultEvent, toolName: string | undefined, paginated: boolean): void {
    if (!codexCommandRuns({ output: event.output, toolName }, { paginated })) return
    this.#work.jobStarted(event.callId, event.callId, when(dated(event.at)))
  }

  /** A `wait_agent` call's output, `{"status": {<thread>: <state>}, "timed_out": …}`, at `at`;
   *  whether a child changed. */
  waited(output: string, at: number): boolean {
    let parsed: unknown
    try {
      parsed = JSON.parse(output)
    } catch {
      return false
    }
    const statuses =
      typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)
        ? Reflect.get(parsed, "status")
        : undefined
    if (typeof statuses !== "object" || statuses === null || Array.isArray(statuses)) return false
    let changed = false
    for (const [thread, state] of Object.entries(statuses)) {
      const status =
        typeof state === "string"
          ? state
          : Object.keys(typeof state === "object" && state !== null ? state : {})[0]
      if (status === undefined) continue
      changed = this.#report(thread, status, dated(at)) || changed
    }
    return changed
  }

  /** The next event of the rollout of the child `thread`, at `path`; whether the child changed.
   *  A thread the session's work holds no child on is not read, and of one the frame forgot only
   *  the end of a turn is. */
  childEvent(thread: string, path: string, event: CodexTranscriptEvent): boolean {
    const child = this.#work.facts(thread)
    if (child === undefined) {
      return event.kind === "turn-ended" && this.#ended(thread, turnEnd(event), dated(event.at))
    }
    const touched = child.path !== path
    child.path = path
    switch (event.kind) {
      case "history":
        child.paginated = event.paginated
        return touched
      case "agent":
        if (child.agent !== undefined) return touched
        child.agent = capAgentStreamLine(event.nickname)
        return true
      case "turn-started":
        return this.#runs(thread, dated(event.at)) || touched
      case "turn-ended":
        return this.#ended(thread, turnEnd(event), dated(event.at)) || touched
      case "assistant": {
        const ran = this.#ranSince(thread, dated(event.at))
        const said = agentStreamFirstLine(event.text)
        if (said === "") return ran || touched
        child.activity = capAgentStreamText(said, AGENT_STREAM_TOOL_LIMITS.activityChars)
        return true
      }
      case "tool-call": {
        let args: unknown = event.arguments
        try {
          args = JSON.parse(event.arguments)
        } catch {
          // Arguments that are not JSON are the text they are.
        }
        this.#ranSince(thread, dated(event.at))
        child.calls.set(event.callId, event.name)
        const facts = {
          at: event.at,
          ...(event.namespace !== undefined && { namespace: event.namespace }),
          ...(event.plaintextArguments && { plaintextArguments: true as const }),
        }
        this.#called(child, event.name, codexCallFields(event.name, args, facts).title)
        return true
      }
      case "tool-item": {
        const { item } = event
        const linked = this.#linked(event, undefined, child.calls.get(event.id))
        // A subagent's activity under one of its calls' ids is that grandchild's record, never the
        // record that ends the call.
        if (child.calls.has(event.id) && isCodexCallItem(item)) {
          child.recorded.add(event.id)
          this.#work.ended(event.id, {
            state: codexItemEnd(item),
            ...when(dated(item.endedAt ?? event.at)),
          })
          return linked || touched
        }
        // A hosted call's record comes before the call, which counts it.
        if (!isCodexCallItem(item) || isHostedItem(item)) return linked || touched
        const name = codexItemTool(item)
        this.#called(child, name, codexCallFields(name, undefined, { at: event.at, item }).title)
        return true
      }
      case "tool-result":
        if (!child.recorded.has(event.callId)) {
          this.command(event, child.calls.get(event.callId), child.paginated)
        }
        return touched
      default:
        return touched
    }
  }

  /** The subagents, oldest first, each with a cursor for its own rows where its rollout is
   *  followed, the count left out to keep them at the cap, and of those the count with no end. */
  list(): {
    readonly list: AgentStreamSubagent[]
    readonly omitted: number
    readonly runningOmitted: number
  } {
    const list = this.#work
      .children()
      .map(({ endedAt, facts, id, startedAt, state, toolCallId }) => {
        const transcript =
          facts.path === undefined ? undefined : this.#mint(codexCursorBody({ thread: id }))
        return {
          id: capAgentStreamLine(id),
          state,
          title: facts.title,
          toolCallId: capAgentStreamLine(toolCallId),
          ...(facts.agent !== undefined && { agent: facts.agent }),
          ...(startedAt !== undefined && { startedAt }),
          ...(endedAt !== undefined && { endedAt }),
          ...(facts.path !== undefined && { toolCount: facts.toolCount }),
          ...(facts.activity !== undefined && { activity: facts.activity }),
          ...(transcript !== undefined && { transcript }),
        }
      })
    return { list, omitted: this.#work.omitted, runningOmitted: this.#work.runningOmitted }
  }

  /** The child `thread` that a record written at `at` says the call `toolCallId` started, pending,
   *  titled by `task()` or else by its thread, made the first time; whether it is new. */
  #start(
    thread: string,
    toolCallId: string,
    at: number | undefined,
    task: () => string | undefined,
  ): boolean {
    if (this.#work.linked(thread)) return false
    this.#work.child(
      thread,
      toolCallId,
      () => ({
        activity: undefined,
        agent: undefined,
        agentPath: undefined,
        calls: new Map(),
        paginated: false,
        path: undefined,
        pictureRows: new PictureRows(),
        recorded: new Set(),
        title: codexTaskTitle(task() ?? thread),
        toolCount: 0,
      }),
      { state: "pending", ...when(at) },
    )
    return true
  }

  /** A record written at `at` says the child `thread` runs; whether its state changed. */
  #runs(thread: string, at: number | undefined): boolean {
    return this.#work.facts(thread) !== undefined && this.#work.running(thread, at)
  }

  /** A row of the child `thread`'s own, a call or its words, written at `at`, says it runs where
   *  the Codex process this server follows wrote it (`since`), so a turn that began before an
   *  earlier process ended runs again only where its rows go on after it. Whether its state
   *  changed. */
  #ranSince(thread: string, at: number | undefined): boolean {
    return at !== undefined && at >= this.#since && this.#work.running(thread, at)
  }

  /** A record written at `at` says the child `thread` ended as `end`, and with `ran` that a run of
   *  it started, so the end holds also for a child an earlier process's end ended before any of
   *  its own records was read (`AgentWork`'s `ended`); whether its state changed. */
  #ended(thread: string, end: AgentWorkEnd, at: number | undefined, ran = false): boolean {
    return this.#work.ended(thread, { state: end, ...when(at), ...(ran && { ran }) })
  }

  /** A state a multi-agent record written at `at` reports for the child `thread`; whether the
   *  child changed. A report that the child completed or errored is of the end of a turn it took,
   *  so it says a run of it started. */
  #report(thread: string, status: string | undefined, at: number | undefined): boolean {
    const state = reported(status)
    if (state === undefined) return false
    if (state === "running") return this.#runs(thread, at)
    return this.#ended(thread, state, at, state !== "incomplete")
  }

  /** The child's call of the tool `name`, titled `title` where its fields name one: it counts,
   *  and it is what the child does now. */
  #called(child: Child, name: string, title: string | undefined): void {
    child.toolCount += 1
    child.activity = capAgentStreamText(title ?? name, AGENT_STREAM_TOOL_LIMITS.activityChars)
  }
}
