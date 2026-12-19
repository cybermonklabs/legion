import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  AgentStreamSubagentRoster,
  type AgentStreamSubagentState,
  type AgentStreamToolStatus,
  agentStreamFirstLine,
  agentStreamSubagentEnded,
  capAgentStreamLine,
  capAgentStreamText,
} from "@legion/contracts"
import type { AgentStreamToolCallFields } from "@legion/pi-shared/agent-stream"
import type { CodexAgentRecord, CodexToolItem } from "./codex-tool-items"
import {
  codexCallFields,
  codexCommandStatus,
  codexCreatedTask,
  codexCursorBody,
  codexItemFailed,
  codexItemTool,
  codexTaskTool,
  isCodexCallItem,
  isHostedItem,
} from "./codex-tool-kinds"
import type { CodexTranscriptEvent } from "./codex-transcript"

type ToolItemEvent = Extract<CodexTranscriptEvent, { kind: "tool-item" }>
type ToolCallEvent = Extract<CodexTranscriptEvent, { kind: "tool-call" }>

/** One of a child's last calls, by its id, which its result finds it by; `recorded` once the record
 *  Codex completed for it gave its status. */
interface RecentCall {
  readonly id: string
  call: AgentStreamSubagentCall
  recorded?: true
}

interface Child {
  /** Its thread, as Codex's records name it. */
  readonly id: string
  /** The call that started it, as Codex's records name that call. */
  readonly toolCallId: string
  readonly title: string
  agent: string | undefined
  state: AgentStreamSubagentState
  /** When the record that gave the child its state was written, where it says. */
  stateAt: number | undefined
  /** A record of the child was written while this process followed the session, so the process
   *  that runs it is this one's. */
  live: boolean
  outcome: string | undefined
  startedAt: number | undefined
  endedAt: number | undefined
  /** The child's own rollout, once it is followed (`CodexSubagents.childEvent`). */
  path: string | undefined
  /** That rollout keeps the record of every call Codex completes (`history`). */
  paginated: boolean
  toolCount: number
  activity: string | undefined
  recentCalls: RecentCall[]
  /** The tools the child's own calls name, by call id. */
  readonly calls: Map<string, string>
}

/** What a child the list left out while it ran keeps until a record ends it: the call that
 *  started it, and when the record that gave it its state then was written. */
interface LeftOut {
  readonly toolCallId: string
  readonly stateAt: number | undefined
}

/** A state a multi-agent record reports (`AgentStatus`), as the contract names it; none for a
 *  child still being started, which says less than any other. */
function reportedState(status: string | undefined): AgentStreamSubagentState | undefined {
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
function turnEnd(
  event: Extract<CodexTranscriptEvent, { kind: "turn-ended" }>,
): AgentStreamSubagentState {
  if (event.failure !== undefined) return "failed"
  return event.aborted ? "incomplete" : "completed"
}

/** A time a record of the rollout gives, where it gives one: an undated line reads at 0. */
function dated(at: number | undefined): number | undefined {
  return at === undefined || at <= 0 ? undefined : at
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
  })
  return fields.view?.kind === "subagent" ? fields.view.tasks[0]?.title : fields.title
}

/**
 * The subagents a Codex session started, each keyed by its thread, from the session's own records
 * and each child's own rollout. A record of the call that started a child only links the child to
 * that call, with its task and its name: a `spawn_agent` call's (`CollabAgentToolCall`), a
 * multi-agent V2 `spawn_agent` call's activity (`SubAgentActivity` `started`), or the record of a
 * task tool's `create_thread` call, which names the task it created. A V2 child's task is
 * ciphertext, so it is named by its place in the session's tree of agents, which its activity
 * holds in the clear, and by the nickname its own rollout's `session_meta` gives. A child's state,
 * outcome and times come from its lifecycle records, never from the call that started it: a later
 * `wait` or `close_agent` call's record and a `wait_agent` call's output, which report each child's
 * state and the words it ended with; a V2 activity that its turn completed or was interrupted; and
 * the child's own history in its rollout (`transcriptReader`, which reads no line of the parent's
 * history a forked child copies), which says when each of its turns starts and ends, and whether it
 * failed, and gives its calls, read by the session's own rule for a command that runs on
 * (`codexCommandStatus`), its latest words and its count of calls. A record older than the one that
 * gave a child its state changes nothing. A linked child with none of those yet is pending. A child
 * takes a later task in a turn of its own, so a turn that starts again reads running again. A
 * child no record of which was written since this process began to follow the session (`since`),
 * and that no record ended, ran in a process that has ended, so it reads incomplete.
 *
 * A child the list leaves out past its cap (`AgentStreamSubagentRoster`) while it runs counts among
 * those left out that still run (`runningOmitted`) until a record of the kinds above ends it, by
 * the same rule of times. No card shows it, so the call that started it reads as its subagents do
 * (`callStatus`), and each call whose status that moves is named once (`takeMoved`). A child of a
 * process that has ended is left out as incomplete, by `since`; the end of the process that runs
 * this server is never read, since the server stops with it when its standard input ends.
 */
export class CodexSubagents {
  readonly #since: number
  readonly #children = new AgentStreamSubagentRoster<Child>({
    forget: (child) => this.#forgot(child),
    state: (child) => this.#shown(child),
  })
  /** Each child the list left out while it ran, by its thread, until a record ends it. */
  readonly #leftOut = new Map<string, LeftOut>()
  /** The calls whose `callStatus` may have moved since `takeMoved`. */
  readonly #moved = new Set<string>()

  constructor(since: number) {
    this.#since = since
  }

  /** Forgets every child; whether there were any. */
  clear(): boolean {
    this.#leftOut.clear()
    this.#moved.clear()
    return this.#children.clear()
  }

  /** The rollout of the child `thread` that is followed, once one is. */
  path(thread: string): string | undefined {
    return this.#children.get(thread)?.path
  }

  /** The threads a session's event names as its children. */
  static threads(event: CodexTranscriptEvent): readonly string[] {
    if (event.kind !== "tool-item") return []
    const { item } = event
    if (item.type === "collab") return item.agents.map((agent) => agent.thread)
    if (item.type === "subagent") return [item.thread]
    const created = codexCreatedTask(item)
    return created === undefined ? [] : [created]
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

  /** A record Codex completed for one of the session's calls, with the call it is the record of
   *  where the session holds it; whether a child changed. */
  item(event: ToolItemEvent, call?: ToolCallEvent): boolean {
    const { item } = event
    const at = dated(item.endedAt ?? event.at)
    if (item.type === "subagent") {
      let child = this.#children.get(item.thread)
      let changed = false
      if (child === undefined && item.activity === "started") {
        // A V2 spawn's task is ciphertext; the activity names the child's place in the clear.
        child = this.#start(item.thread, event.id, item.path ?? callTask(call) ?? item.thread, at)
        if (child === undefined) return false
        changed = true
      }
      if (child === undefined) {
        if (item.activity !== "completed" && item.activity !== "interrupted") return false
        const state = item.activity === "completed" ? "completed" : "incomplete"
        return this.#leftOutEnded(item.thread, state, at)
      }
      this.#touch(child, at)
      if (item.activity === "completed") changed = this.#become(child, "completed", at) || changed
      if (item.activity === "interrupted" && !agentStreamSubagentEnded(child.state)) {
        changed = this.#become(child, "incomplete", at) || changed
      }
      return changed
    }
    const created = codexCreatedTask(item)
    if (created !== undefined) {
      if (this.#children.get(created) !== undefined) return false
      // A fork carries no task of its own; its call names only the task it forks.
      const task =
        (item.type === "mcp" || item.type === "dynamic") &&
        codexTaskTool(item.tool, item.server) === "create"
          ? codexCallFields(codexItemTool(item), undefined, { at: event.at, item }).title
          : undefined
      return this.#start(created, event.id, task ?? created, at) !== undefined
    }
    if (item.type !== "collab") return false
    const reports = item.tool === "wait" || item.tool === "close_agent"
    let changed = false
    for (const agent of item.agents) {
      let child = this.#children.get(agent.thread)
      if (child === undefined && item.tool === "spawn_agent") {
        const task = codexCallFields(codexItemTool(item), undefined, { at: event.at, item }).title
        child = this.#start(agent.thread, event.id, task ?? agent.thread, at)
        changed = child !== undefined || changed
      }
      if (child === undefined) {
        if (reports) {
          changed = this.#leftOutEnded(agent.thread, reportedState(agent.status), at) || changed
        }
        continue
      }
      this.#touch(child, at)
      if (agent.nickname !== undefined && child.agent === undefined) {
        child.agent = capAgentStreamLine(agent.nickname)
        changed = true
      }
      if (reports) changed = this.#report(child, agent, at) || changed
    }
    return changed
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
      const child = this.#children.get(thread)
      if (child === undefined) {
        changed = this.#leftOutEnded(thread, reportedState(status), dated(at)) || changed
        continue
      }
      this.#touch(child, dated(at))
      changed =
        this.#report(
          child,
          { status, thread, ...(typeof words === "string" && { message: words }) },
          dated(at),
        ) || changed
    }
    return changed
  }

  /** The next event of the rollout of the child `thread`, at `path`; whether the child changed.
   *  A thread the session started no child on is not read, and of one the list left out only the
   *  end of a turn is. */
  childEvent(thread: string, path: string, event: CodexTranscriptEvent): boolean {
    const child = this.#children.get(thread)
    if (child === undefined) {
      return (
        event.kind === "turn-ended" && this.#leftOutEnded(thread, turnEnd(event), dated(event.at))
      )
    }
    const following = child.path !== path
    child.path = path
    const wasLive = child.live
    if ("at" in event) this.#touch(child, dated(event.at))
    const touched = following || child.live !== wasLive
    switch (event.kind) {
      case "history":
        child.paginated = event.paginated
        return touched
      case "agent":
        if (child.agent !== undefined) return touched
        child.agent = capAgentStreamLine(event.nickname)
        return true
      case "turn-started":
        return this.#become(child, "running", dated(event.at)) || touched
      case "turn-ended":
        return this.#become(child, turnEnd(event), dated(event.at), event.failure) || touched
      case "assistant": {
        const said = agentStreamFirstLine(event.text)
        if (said === "") return touched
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
        child.calls.set(event.callId, event.name)
        this.#called(
          child,
          event.callId,
          event.name,
          codexCallFields(event.name, args, {
            at: event.at,
            ...(event.namespace !== undefined && { namespace: event.namespace }),
          }),
        )
        return true
      }
      case "tool-item": {
        const { item } = event
        if (child.calls.has(event.id)) {
          return (
            this.#settled(child, event.id, codexItemFailed(item) ? "failed" : "completed", true) ||
            touched
          )
        }
        // A hosted call's record comes before the call, which counts it.
        if (!isCodexCallItem(item) || isHostedItem(item)) return touched
        const name = codexItemTool(item)
        this.#called(
          child,
          event.id,
          name,
          codexCallFields(name, undefined, { at: event.at, item }),
        )
        return true
      }
      case "tool-result": {
        const status = codexCommandStatus(
          { ...event, toolName: child.calls.get(event.callId) },
          { paginated: child.paginated, since: this.#since },
        )
        return (
          (status !== "in_progress" &&
            this.#settled(child, event.callId, status ?? "completed", false)) ||
          touched
        )
      }
      default:
        return touched
    }
  }

  /** The subagents, oldest first, each with a cursor for its own rows where its rollout is
   *  followed, the count left out to keep them at the cap, and of those the count with no recorded
   *  end; `mint` is the publisher's `mintCursor`. */
  list(mint: (body: string) => string | undefined): {
    readonly list: AgentStreamSubagent[]
    readonly omitted: number
    readonly runningOmitted: number
  } {
    const list = [...this.#children.values()].map((child) => {
      const transcript =
        child.path === undefined ? undefined : mint(codexCursorBody({ thread: child.id }))
      return {
        id: capAgentStreamLine(child.id),
        state: this.#shown(child),
        title: child.title,
        toolCallId: capAgentStreamLine(child.toolCallId),
        ...(child.agent !== undefined && { agent: child.agent }),
        ...(child.outcome !== undefined && { outcome: child.outcome }),
        ...(child.startedAt !== undefined && { startedAt: child.startedAt }),
        ...(child.endedAt !== undefined && { endedAt: child.endedAt }),
        ...(child.path !== undefined && { toolCount: child.toolCount }),
        ...(child.activity !== undefined && { activity: child.activity }),
        ...(child.recentCalls.length > 0 && {
          recentCalls: child.recentCalls.map((recent) => recent.call),
        }),
        ...(transcript !== undefined && { transcript }),
      }
    })
    return { list, omitted: this.#children.omitted, runningOmitted: this.#children.runningOmitted }
  }

  /** The status the subagents the call `toolCallId` started, `threads` by its record, give it where
   *  the list leaves one of them out (`AgentStreamSubagentRoster.callStatus`), so that the call
   *  carries what no card shows; undefined where the list holds each of them. */
  callStatus(toolCallId: string, threads: readonly string[]): AgentStreamToolStatus | undefined {
    return threads.every((thread) => this.#children.get(thread) !== undefined)
      ? undefined
      : this.#children.callStatus(toolCallId)
  }

  /** The calls whose `callStatus` may have moved since this was last asked, each once: each whose
   *  child the list left out, and each whose child left out while it ran has ended since. */
  takeMoved(): string[] {
    const moved = [...this.#moved]
    this.#moved.clear()
    return moved
  }

  /** Notes the child the list left out: its call's status moves, and one left out while it runs
   *  keeps what a record of its end is read by. */
  #forgot(child: Child): void {
    this.#moved.add(child.toolCallId)
    if (!agentStreamSubagentEnded(this.#shown(child))) {
      this.#leftOut.set(child.id, { stateAt: child.stateAt, toolCallId: child.toolCallId })
    }
  }

  /** A record written at `at` says the child `thread`, which the list left out while it ran, is
   *  in `state`: an end moves it to the children left out that have ended, and moves its call's
   *  status. A record older than the one that gave the child its state when it was left out says
   *  nothing of it now. Whether the count of running children left out changed. */
  #leftOutEnded(
    thread: string,
    state: AgentStreamSubagentState | undefined,
    at: number | undefined,
  ): boolean {
    const left = this.#leftOut.get(thread)
    if (left === undefined || state === undefined || !agentStreamSubagentEnded(state)) return false
    if (at !== undefined && left.stateAt !== undefined && at < left.stateAt) return false
    this.#leftOut.delete(thread)
    if (!this.#children.leftOutEnded(thread, state)) return false
    this.#moved.add(left.toolCallId)
    return true
  }

  /** The state the child shows: its own, but incomplete for one that has not ended and that no
   *  record since this process began to follow the session names. */
  #shown(child: Child): AgentStreamSubagentState {
    return child.live || agentStreamSubagentEnded(child.state) ? child.state : "incomplete"
  }

  /** Notes that a record of `child` was written at `at`. */
  #touch(child: Child, at: number | undefined): void {
    if (at !== undefined && at >= this.#since) child.live = true
  }

  /** The child a record of its start written at `at` names, made the first time, and none for a
   *  child forgotten to keep the list at its cap (`AgentStreamSubagentRoster`). */
  #start(
    thread: string,
    toolCallId: string,
    task: string,
    at: number | undefined,
  ): Child | undefined {
    return this.#children.child(thread, () => {
      const child: Child = {
        activity: undefined,
        agent: undefined,
        calls: new Map(),
        endedAt: undefined,
        id: thread,
        live: false,
        outcome: undefined,
        paginated: false,
        path: undefined,
        recentCalls: [],
        startedAt: undefined,
        state: "pending",
        stateAt: undefined,
        title: capAgentStreamText(agentStreamFirstLine(task), AGENT_STREAM_TOOL_LIMITS.entryChars),
        toolCallId,
        toolCount: 0,
      }
      this.#touch(child, at)
      return child
    })
  }

  /** A state a multi-agent record reports for `child`; whether it changed the child. A record that
   *  the child stopped short says nothing of one that has ended. */
  #report(child: Child, agent: CodexAgentRecord, at: number | undefined): boolean {
    const state = reportedState(agent.status)
    if (state === undefined || (state === "incomplete" && agentStreamSubagentEnded(child.state))) {
      return false
    }
    const ended = state === "completed" || state === "failed"
    return this.#become(child, state, at, ended ? agent.message : undefined)
  }

  /** Gives `child` the state `state` a record written at `at` says; whether the child changed. A
   *  record older than the one that gave the child its state says nothing of it now. */
  #become(
    child: Child,
    state: AgentStreamSubagentState,
    at: number | undefined,
    outcome?: string,
  ): boolean {
    if (at !== undefined && child.stateAt !== undefined && at < child.stateAt) return false
    const before = JSON.stringify([child.state, child.outcome, child.startedAt, child.endedAt])
    if (state === "running") {
      if (agentStreamSubagentEnded(child.state)) child.endedAt = undefined
      child.startedAt ??= at
    } else if (agentStreamSubagentEnded(state) && !agentStreamSubagentEnded(child.state)) {
      child.endedAt = at
    }
    child.state = state
    child.stateAt = at ?? child.stateAt
    if (outcome !== undefined) {
      child.outcome = capAgentStreamText(outcome, AGENT_STREAM_TOOL_LIMITS.outcomeChars)
    }
    return JSON.stringify([child.state, child.outcome, child.startedAt, child.endedAt]) !== before
  }

  #called(child: Child, id: string, name: string, fields: AgentStreamToolCallFields): void {
    child.toolCount += 1
    const call: AgentStreamSubagentCall = {
      toolName: capAgentStreamLine(name),
      ...(fields.kind !== undefined && { kind: fields.kind }),
      ...(fields.title !== undefined && { title: fields.title }),
      ...(fields.status !== undefined && { status: fields.status }),
    }
    child.recentCalls = [...child.recentCalls, { call, id }].slice(
      -AGENT_STREAM_TOOL_LIMITS.recentCalls,
    )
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
