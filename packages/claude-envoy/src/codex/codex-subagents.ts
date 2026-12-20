import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  agentStreamFirstLine,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts"
import type { AgentStreamToolCallFields } from "@legion/pi-shared/agent-stream"
import { AgentWork, type AgentWorkEnd, type AgentWorkResult } from "@legion/pi-shared/agent-work"
import { cardCallStatus } from "@legion/pi-shared/call-status"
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
  codexStoppedOutput,
  codexTaskTitle,
  codexTaskTool,
  isCodexCallItem,
  isHostedItem,
} from "./codex-tool-kinds"
import type { CodexTranscriptEvent } from "./codex-transcript"

type ToolItemEvent = Extract<CodexTranscriptEvent, { kind: "tool-item" }>
type ToolCallEvent = Extract<CodexTranscriptEvent, { kind: "tool-call" }>
type ToolResultEvent = Extract<CodexTranscriptEvent, { kind: "tool-result" }>

/** One of a child's last calls, by its id, which its result finds it by; `recorded` once the record
 *  Codex completed for it gave its status, and `answered` once its output came. `unanswered` is the
 *  call as it reads once its turn ended with no result to it (`codexCallFields`' `turnEnded`). */
interface RecentCall {
  readonly id: string
  call: AgentStreamSubagentCall
  readonly unanswered: AgentStreamSubagentCall
  recorded?: true
  answered?: true
}

/** The call of the tool `name` with the fields `fields`, as a child's card lists it. */
function cardCall(name: string, fields: AgentStreamToolCallFields): AgentStreamSubagentCall {
  return {
    toolName: capAgentStreamLine(name),
    ...(fields.kind !== undefined && { kind: fields.kind }),
    ...(fields.title !== undefined && { title: fields.title }),
    ...(fields.status !== undefined && { status: fields.status }),
  }
}

/** What the session keeps of a child beside its state, which the session's work derives. */
interface Child {
  readonly title: string
  agent: string | undefined
  /** The words a record says the child ended with. */
  outcome: string | undefined
  /** The child's own rollout, once it is followed (`CodexSubagents.childEvent`). */
  path: string | undefined
  /** That rollout keeps the record of every call Codex completes (`history`). */
  paginated: boolean
  toolCount: number
  activity: string | undefined
  recentCalls: RecentCall[]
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
  if (event.failure !== undefined) return "failed"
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
 * call's record and a `wait_agent` call's output, which report each child's state and the words
 * it ended with; a V2 activity that its turn completed or was interrupted; and the child's own
 * history in its rollout (`transcriptReader`, which reads no line of the parent's history a
 * forked child copies), whose turns start and end it, a failed or stopped turn as failed with the
 * error or reason, an interrupted or budget-limited one as incomplete. A child takes a later task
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
 * A call's result lists, as its children, the threads its record started and those a
 * `send_message_to_thread` or `wait_threads` record names, only where the session or one of its
 * children started them (`children`).
 */
export class CodexSubagents implements CodexCallWork {
  readonly #since: number
  readonly #work: AgentWork<Child>

  /** `callsMoved` names the calls whose `callStatus` a lifecycle event moved, as it moves. */
  constructor(since: number, callsMoved?: (toolCallIds: readonly string[]) => void) {
    this.#since = since
    this.#work = new AgentWork<Child>(callsMoved === undefined ? {} : { callsMoved })
    this.#work.processGone(since - 1)
  }

  /** Forgets all work; whether there was a child. */
  clear(): boolean {
    const had = this.#work.children().length > 0 || this.#work.omitted > 0
    this.#work.clear()
    this.#work.processGone(this.#since - 1)
    return had
  }

  /** The rollout of the child `thread` that is followed, once one is. */
  path(thread: string): string | undefined {
    return this.#work.facts(thread)?.path
  }

  /** Keeps where the row `key` of the child `thread`'s rollout that holds a picture is, as its
   *  page read it (`pictureRow`). */
  keepPictureRow(thread: string, key: string, line: FileLine): void {
    this.#work.facts(thread)?.pictureRows.keep(key, line)
  }

  /** The rollout of the child `thread` and where in it the row `key` that holds a picture is, as
   *  its page read it; undefined for a row no page of a child the session holds read. */
  pictureRow(
    thread: string,
    key: string,
  ): { readonly path: string; readonly line: FileLine } | undefined {
    const child = this.#work.facts(thread)
    const line = child?.pictureRows.line(key)
    return child?.path === undefined || line === undefined ? undefined : { line, path: child.path }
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

  /** The subagents the result of a call whose record is `item` lists: those it started and those
   *  a task tool's record ties it to (`codexLinkedTasks`), each only where the session's work holds
   *  it, kept or forgotten, since Codex's task tools act on any task in the terminal. */
  children(item: CodexToolItem): readonly string[] {
    return [...CodexSubagents.started(item), ...codexLinkedTasks(item)].filter((thread) =>
      this.#work.linked(thread),
    )
  }

  /** The status and end of the result of the call `toolCallId`: the work it started gives them,
   *  else `own` (`AgentWork.result`). */
  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    return this.#work.result(toolCallId, own)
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
   *  starts under that call, runs or ends, with the call it is the record of where it is known;
   *  whether a child changed. */
  #linked(event: ToolItemEvent, call?: ToolCallEvent): boolean {
    const { item } = event
    const at = dated(item.endedAt ?? event.at)
    if (item.type === "subagent") {
      let changed = false
      if (item.activity === "started") {
        // A V2 spawn's task is ciphertext; the activity names the child's place in the clear.
        changed = this.#start(item.thread, event.id, at, () => item.path ?? callTask(call))
      }
      if (item.activity === "completed") {
        changed = this.#ended(item.thread, "completed", at) || changed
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
      const child = this.#work.facts(agent.thread)
      if (child !== undefined && agent.nickname !== undefined && child.agent === undefined) {
        child.agent = capAgentStreamLine(agent.nickname)
        changed = true
      }
      if (reports) changed = this.#report(agent.thread, agent.status, agent.message, at) || changed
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
      const [status, words] =
        typeof state === "string"
          ? [state, undefined]
          : (Object.entries(typeof state === "object" && state !== null ? state : {})[0] ?? [
              undefined,
              undefined,
            ])
      if (status === undefined) continue
      changed =
        this.#report(thread, status, typeof words === "string" ? words : undefined, dated(at)) ||
        changed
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
        return this.#ended(thread, turnEnd(event), dated(event.at), event.failure) || touched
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
        this.#called(child, event.callId, event.name, (turnEnded) =>
          codexCallFields(event.name, args, facts, turnEnded),
        )
        return true
      }
      case "tool-item": {
        const { item } = event
        const linked = this.#linked(event)
        // A subagent's activity under one of its calls' ids is that grandchild's record, never the
        // record that ends the call.
        if (child.calls.has(event.id) && isCodexCallItem(item)) {
          const end = codexItemEnd(item)
          child.recorded.add(event.id)
          this.#work.ended(event.id, { state: end, ...when(dated(item.endedAt ?? event.at)) })
          return this.#settled(child, event.id, end, true) || linked || touched
        }
        // A hosted call's record comes before the call, which counts it.
        if (!isCodexCallItem(item) || isHostedItem(item)) return linked || touched
        const name = codexItemTool(item)
        this.#called(child, event.id, name, (turnEnded) =>
          codexCallFields(name, undefined, { at: event.at, item }, turnEnded),
        )
        return true
      }
      case "tool-result": {
        if (!child.recorded.has(event.callId)) {
          this.command(event, child.calls.get(event.callId), child.paginated)
        }
        const recent = child.recentCalls.find((entry) => entry.id === event.callId)
        if (recent !== undefined) recent.answered = true
        const end = codexStoppedOutput(event.output) ? "incomplete" : "completed"
        return this.#settled(child, event.callId, end, false) || touched
      }
      default:
        return touched
    }
  }

  /** The subagents, oldest first, each with a cursor for its own rows where its rollout is
   *  followed, the count left out to keep them at the cap, and of those the count with no end;
   *  `mint` is the publisher's `mintCursor`. */
  list(mint: (body: string) => string | undefined): {
    readonly list: AgentStreamSubagent[]
    readonly omitted: number
    readonly runningOmitted: number
  } {
    const list = this.#work
      .children()
      .map(({ endedAt, facts, id, startedAt, state, toolCallId }) => {
        const ended = agentStreamSubagentEnded(state)
        const transcript =
          facts.path === undefined ? undefined : mint(codexCursorBody({ thread: id }))
        return {
          id: capAgentStreamLine(id),
          state,
          title: facts.title,
          toolCallId: capAgentStreamLine(toolCallId),
          ...(facts.agent !== undefined && { agent: facts.agent }),
          ...(facts.outcome !== undefined && { outcome: facts.outcome }),
          ...(startedAt !== undefined && { startedAt }),
          ...(endedAt !== undefined && { endedAt }),
          ...(facts.path !== undefined && { toolCount: facts.toolCount }),
          ...(facts.activity !== undefined && { activity: facts.activity }),
          ...(facts.recentCalls.length > 0 && {
            recentCalls: facts.recentCalls.map((recent) => this.#cardCall(recent, ended)),
          }),
          ...(transcript !== undefined && { transcript }),
        }
      })
    return { list, omitted: this.#work.omitted, runningOmitted: this.#work.runningOmitted }
  }

  /** The child's call `recent` as its card shows it (`cardCallStatus`): where it has no result
   *  and the child has ended, as it reads once its turn ended (`unanswered`). */
  #cardCall(
    { answered, call, id, unanswered }: RecentCall,
    childEnded: boolean,
  ): AgentStreamSubagentCall {
    const status = cardCallStatus(this.#work, id, call.status, answered === true, childEnded)
    if (childEnded && answered !== true && status === "incomplete") {
      return { ...unanswered, status }
    }
    return status === undefined || status === call.status ? call : { ...call, status }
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
        calls: new Map(),
        outcome: undefined,
        paginated: false,
        path: undefined,
        pictureRows: new PictureRows(),
        recentCalls: [],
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

  /** A record written at `at` says the child `thread` ended as `end`, with the words `message`;
   *  whether the child changed. Its words stand where the end they came with is the child's own,
   *  or newer. */
  #ended(thread: string, end: AgentWorkEnd, at: number | undefined, message?: string): boolean {
    const ended = this.#work.ended(thread, { state: end, ...when(at) })
    const child = this.#work.facts(thread)
    if (child === undefined) return ended
    const now = this.#work.state(thread)
    if (
      message === undefined ||
      now === undefined ||
      !agentStreamSubagentEnded(now.state) ||
      (at !== undefined && now.endedAt !== undefined && at < now.endedAt)
    ) {
      return ended
    }
    const outcome = capAgentStreamText(message, AGENT_STREAM_TOOL_LIMITS.outcomeChars)
    if (outcome === child.outcome) return ended
    child.outcome = outcome
    return true
  }

  /** A state a multi-agent record written at `at` reports for the child `thread`, with the words
   *  `message` a finished one ended with; whether the child changed. */
  #report(
    thread: string,
    status: string | undefined,
    message: string | undefined,
    at: number | undefined,
  ): boolean {
    const state = reported(status)
    if (state === undefined) return false
    if (state === "running") return this.#runs(thread, at)
    return this.#ended(thread, state, at, state === "incomplete" ? undefined : message)
  }

  /** The child's call `id` of the tool `name`, its fields `describe(turnEnded)`. */
  #called(
    child: Child,
    id: string,
    name: string,
    describe: (turnEnded: boolean) => AgentStreamToolCallFields,
  ): void {
    child.toolCount += 1
    const fields = describe(false)
    const recent: RecentCall = {
      call: cardCall(name, fields),
      id,
      unanswered: cardCall(name, describe(true)),
    }
    child.recentCalls = [...child.recentCalls, recent].slice(-AGENT_STREAM_TOOL_LIMITS.recentCalls)
    child.activity = capAgentStreamText(
      fields.title ?? name,
      AGENT_STREAM_TOOL_LIMITS.activityChars,
    )
  }

  /** The end of the child's call `id`, where it is among its last calls, as its record says
   *  (`recorded`) or as its output does; an output says nothing of a call its record ended.
   *  Whether the call changed. */
  #settled(
    child: Child,
    id: string,
    status: "completed" | "failed" | "incomplete",
    recorded: boolean,
  ): boolean {
    const recent = child.recentCalls.find((entry) => entry.id === id)
    if (recent === undefined || recent.recorded || recent.call.status === "failed") return false
    recent.call = { ...recent.call, status }
    if (recorded) recent.recorded = true
    return true
  }
}
