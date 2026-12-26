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

interface Child {
  readonly title: string
  agent: string | undefined
  agentPath: string | undefined
  path: string | undefined
  paginated: boolean
  toolCount: number
  activity: string | undefined
  readonly calls: Map<string, string>
  readonly recorded: Set<string>
  readonly pictureRows: PictureRows
}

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

function turnEnd(event: Extract<CodexTranscriptEvent, { kind: "turn-ended" }>): AgentWorkEnd {
  if (event.failed) return "failed"
  return event.aborted ? "incomplete" : "completed"
}

function callTask(call: ToolCallEvent | undefined): string | undefined {
  if (call === undefined) return undefined
  let args: unknown = call.arguments
  try {
    args = JSON.parse(call.arguments)
  } catch {}
  const fields = codexCallFields(call.name, args, {
    at: call.at,
    ...(call.namespace !== undefined && { namespace: call.namespace }),
    ...(call.plaintextArguments && { plaintextArguments: true }),
  })
  return fields.view?.kind === "subagent" ? fields.view.tasks[0]?.title : fields.title
}

export class CodexSubagents implements CodexCallWork {
  readonly #since: number
  readonly #work: AgentWork<Child>
  readonly #mint: (body: string) => string | undefined
  readonly #forgotten: ForgottenChildren<Child>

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
      forget: (id, facts, pastLimit) => this.#forgotten.forgot(id, facts, pastLimit),
      turnStartedAt: options.turnStartedAt,
    })
    this.#forgotten = new ForgottenChildren(
      this.#work,
      (id, facts, state) => this.#entry(id, facts, state),
      (_id, facts) => facts?.path,
    )
    this.#work.processGone(since - 1)
  }

  clear(): boolean {
    const had = this.#work.children().length > 0 || this.#work.omitted > 0
    this.#work.clear()
    this.#forgotten.clear()
    this.#work.processGone(this.#since - 1)
    return had
  }

  path(thread: string): string | undefined {
    return this.#forgotten.path(thread)
  }

  keepPictureRow(thread: string, key: string, line: FileLine): void {
    this.#work.facts(thread)?.pictureRows.keep(key, line)
  }

  pictureRow(thread: string, key: string): FileLine | undefined {
    return this.#work.facts(thread)?.pictureRows.line(key)
  }

  static threads(event: CodexTranscriptEvent): readonly string[] {
    if (event.kind !== "tool-item") return []
    const { item } = event
    if (item.type === "collab") return item.agents.map((agent) => agent.thread)
    if (item.type === "subagent") return [item.thread]
    return CodexSubagents.started(item)
  }

  static started(item: CodexToolItem): readonly string[] {
    if (item.type === "collab") {
      return item.tool === "spawn_agent" ? item.agents.map((agent) => agent.thread) : []
    }
    if (item.type === "subagent") return item.activity === "started" ? [item.thread] : []
    const created = codexCreatedTask(item)
    return created === undefined ? [] : [created]
  }

  children(item: CodexToolItem): readonly string[] {
    return CodexSubagents.started(item).filter((thread) => this.#work.linked(thread))
  }

  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult {
    return this.#work.result(toolCallId, own)
  }

  startedChild(id: string): AgentStreamStartedChild | undefined {
    return this.#forgotten.started(id)
  }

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

  threadOf(agentPath: string): string | undefined {
    if (this.#work.linked(agentPath)) return capAgentStreamLine(agentPath)
    const child = this.#work.children().find(({ facts }) => facts.agentPath === agentPath)
    return child === undefined ? undefined : capAgentStreamLine(child.id)
  }

  ended(thread: string): boolean {
    const now = this.#work.state(thread)
    return now !== undefined && agentStreamSubagentEnded(now.state)
  }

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

  #linked(event: ToolItemEvent, call?: ToolCallEvent, name = call?.name): boolean {
    const { item } = event
    const at = dated(item.endedAt ?? event.at)
    const began = dated(item.startedAt ?? item.endedAt ?? event.at)
    if (item.type === "subagent") {
      let changed = false
      if (item.activity === "started") {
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

  command(event: ToolResultEvent, toolName: string | undefined, paginated: boolean): void {
    if (!codexCommandRuns({ output: event.output, toolName }, { paginated })) return
    this.#work.jobStarted(event.callId, event.callId, when(dated(event.at)))
  }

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
        } catch {}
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
        if (child.calls.has(event.id) && isCodexCallItem(item)) {
          child.recorded.add(event.id)
          this.#work.ended(event.id, {
            state: codexItemEnd(item),
            ...when(dated(item.endedAt ?? event.at)),
          })
          return linked || touched
        }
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

  #runs(thread: string, at: number | undefined): boolean {
    return this.#work.facts(thread) !== undefined && this.#work.running(thread, at)
  }

  #ranSince(thread: string, at: number | undefined): boolean {
    return at !== undefined && at >= this.#since && this.#work.running(thread, at)
  }

  #ended(thread: string, end: AgentWorkEnd, at: number | undefined, ran = false): boolean {
    return this.#work.ended(thread, { state: end, ...when(at), ...(ran && { ran }) })
  }

  #report(thread: string, status: string | undefined, at: number | undefined): boolean {
    const state = reported(status)
    if (state === undefined) return false
    if (state === "running") return this.#runs(thread, at)
    return this.#ended(thread, state, at, state !== "incomplete")
  }

  #called(child: Child, name: string, title: string | undefined): void {
    child.toolCount += 1
    child.activity = capAgentStreamText(title ?? name, AGENT_STREAM_TOOL_LIMITS.activityChars)
  }
}
