import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamSubagent,
  type AgentStreamSubagentCall,
  type AgentStreamSubagentState,
  capAgentStreamText,
} from "@legion/contracts"
import type { AgentStreamToolCallFields } from "@legion/pi-shared/agent-stream"
import {
  codexCallFields,
  codexCursorBody,
  codexItemFailed,
  codexItemTool,
  firstLine,
} from "./codex-tool-kinds"
import type { CodexAgentRecord, CodexTranscriptEvent } from "./codex-transcript"

type ToolItemEvent = Extract<CodexTranscriptEvent, { kind: "tool-item" }>

/** One of a child's last calls, by its id, which its result finds it by. */
interface RecentCall {
  readonly id: string
  call: AgentStreamSubagentCall
}

interface Child {
  readonly id: string
  readonly toolCallId: string
  readonly title: string
  agent: string | undefined
  state: AgentStreamSubagentState
  outcome: string | undefined
  startedAt: number | undefined
  endedAt: number | undefined
  /** The child's own rollout, once it is followed (`CodexSubagents.childEvent`). */
  path: string | undefined
  toolCount: number
  activity: string | undefined
  recentCalls: RecentCall[]
  /** The tools the child's own calls name, by call id. */
  readonly calls: Map<string, string>
}

function capLine(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_TOOL_LIMITS.lineChars)
}

function finished(state: AgentStreamSubagentState): boolean {
  return state === "completed" || state === "failed" || state === "incomplete"
}

/** A time a record of the rollout gives, where it gives one: an undated line reads at 0. */
function dated(at: number | undefined): number | undefined {
  return at === undefined || at <= 0 ? undefined : at
}

/**
 * The subagents a Codex session started, each keyed by its thread, from the session's own records
 * and each child's own rollout. A `spawn_agent` call's record (`CollabAgentToolCall`) only links a
 * child to that call, with its task and its nickname: a child's state, outcome and times come from
 * its lifecycle records, never from the call that started it. Those are the records of a later
 * `wait` or `close_agent` call and a `wait_agent` call's output, which report each child's state
 * and the words it ended with, and the child's own rollout, which says when each of its turns
 * starts and ends and gives its calls, its latest words and its count of calls. A linked child with
 * none of those yet is pending. A child takes a later task in a turn of its own, so a turn that
 * starts again reads running again.
 */
export class CodexSubagents {
  readonly #children = new Map<string, Child>()

  /** Forgets every child; whether there were any. */
  clear(): boolean {
    const held = this.#children.size > 0
    this.#children.clear()
    return held
  }

  /** The rollout of the child `thread` that is followed, once one is. */
  path(thread: string): string | undefined {
    return this.#children.get(thread)?.path
  }

  /** The threads a session's event names as its children. */
  static threads(event: CodexTranscriptEvent): readonly string[] {
    return event.kind === "tool-item" && event.item.type === "collab"
      ? event.item.agents.map((agent) => agent.thread)
      : []
  }

  /** A record Codex completed for one of the session's calls; whether a child changed. */
  item(event: ToolItemEvent): boolean {
    const { item } = event
    if (item.type !== "collab") return false
    const reports = item.tool === "wait" || item.tool === "close_agent"
    const at = dated(item.endedAt ?? event.at)
    let changed = false
    for (const agent of item.agents) {
      let child = this.#children.get(agent.thread)
      if (child === undefined && item.tool === "spawn_agent") {
        child = this.#start(agent.thread, event.id, item.prompt)
        changed = true
      }
      if (child === undefined) continue
      if (agent.nickname !== undefined && child.agent === undefined) {
        child.agent = capLine(agent.nickname)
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
      const child = this.#children.get(thread)
      if (child === undefined) continue
      const [status, words] =
        typeof state === "string"
          ? [state, undefined]
          : (Object.entries(typeof state === "object" && state !== null ? state : {})[0] ?? [
              undefined,
              undefined,
            ])
      if (status === undefined) continue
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
   *  A thread the session started no child on is not read. */
  childEvent(thread: string, path: string, event: CodexTranscriptEvent): boolean {
    const child = this.#children.get(thread)
    if (child === undefined) return false
    const following = child.path !== path
    child.path = path
    switch (event.kind) {
      case "turn-started":
        this.#become(child, "running", dated(event.at))
        return true
      case "turn-ended":
        this.#become(child, event.aborted ? "incomplete" : "completed", dated(event.at))
        return true
      case "assistant": {
        const said = firstLine(event.text)
        if (said === "") return following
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
        this.#called(child, event.callId, event.name, codexCallFields(event.name, args, undefined))
        return true
      }
      case "tool-item": {
        if (child.calls.has(event.id)) {
          return this.#settled(
            child,
            event.id,
            codexItemFailed(event.item) ? "failed" : "completed",
          )
        }
        const name = codexItemTool(event.item)
        const fields = codexCallFields(name, undefined, { at: event.at, item: event.item })
        this.#called(child, event.id, name, fields)
        return true
      }
      case "tool-result":
        return this.#settled(child, event.callId, "completed") || following
      default:
        return following
    }
  }

  /** The subagents, oldest first, each with a cursor for its own rows where its rollout is
   *  followed; `mint` is the publisher's `mintCursor`. */
  list(mint: (body: string) => string | undefined): AgentStreamSubagent[] {
    return [...this.#children.values()].map((child) => {
      const transcript =
        child.path === undefined
          ? undefined
          : mint(codexCursorBody({ kind: "child", thread: child.id }))
      return {
        id: child.id,
        state: child.state,
        title: child.title,
        toolCallId: child.toolCallId,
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
  }

  #start(thread: string, toolCallId: string, prompt: string | undefined): Child {
    const child: Child = {
      activity: undefined,
      agent: undefined,
      calls: new Map(),
      endedAt: undefined,
      id: capLine(thread),
      outcome: undefined,
      path: undefined,
      recentCalls: [],
      startedAt: undefined,
      state: "pending",
      title: capAgentStreamText(firstLine(prompt ?? thread), AGENT_STREAM_TOOL_LIMITS.entryChars),
      toolCallId: capLine(toolCallId),
      toolCount: 0,
    }
    this.#children.set(thread, child)
    if (this.#children.size > AGENT_STREAM_TOOL_LIMITS.subagents) {
      const oldest = this.#children.keys().next()
      if (oldest.done !== true) this.#children.delete(oldest.value)
    }
    return child
  }

  /** A state a multi-agent record reports for `child` (`AgentStatus`); whether it changed the
   *  child. A record that the child is still being started says less than any other. */
  #report(child: Child, agent: CodexAgentRecord, at: number | undefined): boolean {
    const before = JSON.stringify([child.state, child.outcome])
    switch (agent.status) {
      case "pending_init":
        return false
      case "running":
        this.#become(child, "running", at)
        break
      case "completed":
        this.#become(child, "completed", at, agent.message)
        break
      case "errored":
        this.#become(child, "failed", at, agent.message)
        break
      case "shutdown":
      case "not_found":
        if (!finished(child.state)) this.#become(child, "incomplete", at)
        break
      default:
        return false
    }
    return JSON.stringify([child.state, child.outcome]) !== before
  }

  #become(
    child: Child,
    state: AgentStreamSubagentState,
    at: number | undefined,
    outcome?: string,
  ): void {
    if (state === "running") {
      if (finished(child.state)) child.endedAt = undefined
      child.startedAt ??= at
    } else if (finished(state) && !finished(child.state)) {
      child.endedAt = at
    }
    child.state = state
    if (outcome !== undefined) {
      child.outcome = capAgentStreamText(outcome, AGENT_STREAM_TOOL_LIMITS.outcomeChars)
    }
  }

  #called(child: Child, id: string, name: string, fields: AgentStreamToolCallFields): void {
    child.toolCount += 1
    const call: AgentStreamSubagentCall = {
      toolName: capLine(name),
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

  /** The end of the child's call `id`, where it is among its last calls; whether it was. */
  #settled(child: Child, id: string, status: "completed" | "failed"): boolean {
    const recent = child.recentCalls.find((entry) => entry.id === id)
    if (recent === undefined || recent.call.status === "failed") return false
    recent.call = { ...recent.call, status }
    return true
  }
}
