import type { FileHandle } from "node:fs/promises"
import {
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamControlMessage,
  type AgentStreamHistoryPage,
  type AgentStreamPlan,
  type AgentStreamToolApproval,
  agentStreamFramesSubject,
  agentStreamPlanDone,
  agentStreamSubagentPinned,
} from "@legion/contracts"
import { AgentStreamPublisher, agentStreamKey } from "@legion/pi-shared/agent-stream"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import type { ChannelConnection } from "../channel-topics"
import { controlSubscription } from "../control-subscription"
import { lineBytes } from "../file-lines"
import { dated } from "../record-times"
import { fileBody, withOpenedFile } from "../transcript-follower"
import { type CodexApprovalRelay, type CodexApprovals, followCodexApprovals } from "./codex-approvals"
import type {
  CodexRollout,
  CodexRowSource,
  RolloutEvent,
  RolloutRead,
  RowPick,
} from "./codex-history"
import { lineImage } from "./codex-pictures"
import {
  CODEX_PROVIDER,
  type CodexCallItemEvent,
  type CodexChildRow,
  type CodexRow,
  type CodexRowContext,
  type CodexToolItemEvent,
  callArguments,
  codexChildPicture,
  codexChildRows,
  codexRow,
} from "./codex-rows"
import { CodexSubagents } from "./codex-subagents"
import {
  type CodexCursor,
  type CodexPlanUpdate,
  type CodexResultFacts,
  codexCallFields,
  codexCommandRecordComes,
  codexCursorBody,
  codexItemFailed,
  codexToolDescriber,
  codexUpdatedPlan,
  isCodexCallItem,
  isHostedItem,
  readCodexCursor,
  readCodexImageLocator,
} from "./codex-tool-kinds"
import { attachmentNote, type CodexTranscriptEvent } from "./codex-transcript"

export interface CodexAgentStream {
  event(event: CodexTranscriptEvent, read?: RolloutRead): void
  childEvent(thread: string, path: string, event: CodexTranscriptEvent): void
  childEnded(thread: string): boolean
  attachRollout(rollout: CodexRollout): void
  caughtUp(): void
  rebind(sessionId: string): void
  useConnection(connection: ChannelConnection): void
  stop(): void
}

export interface CodexAgentStreamOptions {
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly now?: () => number
  readonly warn?: (text: string) => void
  readonly admitted?: (session: string) => Promise<void>
  readonly liveView?: boolean
  readonly codexStarted?: number
  readonly approvalRelay?: CodexApprovalRelay
}

const RUNNING_COMMANDS = 64

const LISTED_RESULTS = AGENT_STREAM_TOOL_LIMITS.subagents

interface Taken<T extends CodexTranscriptEvent = CodexTranscriptEvent> {
  readonly event: T
  readonly read: RolloutRead | undefined
}

interface Drawn<T extends CodexTranscriptEvent> {
  readonly taken: Taken<T>
  readonly place: number
  readonly context: CodexRowContext
}

interface Listed {
  readonly children: readonly string[]
  drawn: readonly (string | undefined)[]
}

type ToolCallEvent = Extract<CodexTranscriptEvent, { kind: "tool-call" }>
type ToolResultEvent = Extract<CodexTranscriptEvent, { kind: "tool-result" }>

export function startCodexAgentStream(options: CodexAgentStreamOptions): CodexAgentStream {
  const now = options.now ?? Date.now
  const warn =
    options.warn ?? ((text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`))
  let session = options.sessionId
  let approvals: CodexApprovals | undefined
  const control = controlSubscription({
    connection: options.connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
    ...(options.approvalRelay !== undefined && {
      approval: async (decision) => approvals?.decide(decision) ?? "unavailable",
      interrupt: async (request) => approvals?.interrupt(request) ?? {
        v: AGENT_STREAM_PROTOCOL,
        outcome: "cannot_stop",
        reason: "The managed Codex session is not ready.",
      },
    }),
    history: async (request, forSession) => {
      const page = await publisher.answerHistory(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
  })
  const mint = (body: string): string | undefined => publisher.mintCursor(body)
  const since = options.codexStarted ?? now()
  const moved = new Set<string>()
  const subagents = new CodexSubagents(since, {
    callsMoved: (toolCallIds) => {
      for (const toolCallId of toolCallIds) moved.add(toolCallId)
    },
    mint,
    turnStartedAt: () => turnStartedAt,
  })
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: (sessionID, body) => answerCursor(sessionID, body),
    dispatchCards: true,
    describeTools: codexToolDescriber(subagents, options.approvalRelay !== undefined),
    imageData: (_sessionID, locator) => imageData(locator),
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  let paginated = false
  let rollout: CodexRollout | undefined
  let allocated = 0
  let context: CodexRowContext = { model: undefined, paths: [] }
  const learn = (values: readonly unknown[]): void => {
    let paths: string[] | undefined
    for (const value of values) {
      if (typeof value !== "string" || (paths ?? context.paths).includes(value)) continue
      paths ??= [...context.paths]
      paths.push(value)
    }
    if (paths !== undefined) context = { ...context, paths }
  }
  const toolNames = new Map<string, string>()
  const provisional = new Set<string>()
  let openingApprovals: Map<string, AgentStreamToolApproval> | undefined
  const calls = new Map<string, Drawn<ToolCallEvent>>()
  const items = new Map<string, Taken<CodexToolItemEvent>>()
  const running = new Map<string, Drawn<ToolResultEvent> & { readonly toolName: string }>()
  let plan: { readonly plan: AgentStreamPlan; readonly call: RolloutEvent | undefined } | undefined
  const updates = new Map<
    string,
    { readonly update: CodexPlanUpdate; readonly source: CodexRowSource["plan"] }
  >()
  let turnStartedAt: number | undefined
  let activeTurn: string | undefined
  const listing = new Map<string, Listed>()
  let held:
    | {
        readonly message: Taken<Extract<CodexTranscriptEvent, { kind: "attachment-notes" }>>
        readonly later: Taken[]
      }
    | undefined
  let opening: Taken[] | undefined
  let earlier: number | undefined

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const showApproval = (approval: AgentStreamToolApproval): void => {
    publisher.setToolApproval(approval)
    if (openingApprovals !== undefined) {
      if (approval.state === "pending") openingApprovals.set(approval.id, approval)
      else openingApprovals.delete(approval.id)
      return
    }
    const { toolCallId, toolName, input } = approval
    if (
      approval.state !== "pending" ||
      toolNames.has(toolCallId) ||
      publisher.placeOf(`m:${toolCallId}`) !== undefined
    ) return
    // Code-mode calls first enter the rollout at item_completed. Show the native
    // item now, but only register a history source when the rollout supplies it.
    const place = at(now())
    const call = codexRow({
      kind: "tool-call",
      id: toolCallId,
      callId: toolCallId,
      name: toolName,
      arguments: JSON.stringify(input),
      at: place,
    }, place, context)
    if (publisher.record(framesSubject(), call.message, false)) provisional.add(toolCallId)
  }
  const followApprovals = (): void => {
    if (options.approvalRelay !== undefined) {
      approvals = followCodexApprovals(options.approvalRelay, session, showApproval, warn)
    }
  }
  const startedNow = (children: readonly string[]): (string | undefined)[] =>
    children.map((id) => {
      const child = subagents.startedChild(id)
      return child === undefined ? undefined : JSON.stringify(child)
    })
  const draw = (row: CodexRow, source: CodexRowSource | undefined): void => {
    if (!publisher.record(framesSubject(), row.message, false, row.dispatchMessageId)) return
    rollout?.drawn(row, source)
    const toolCallId = row.message["toolCallId"]
    if (row.message.role === "toolResult" && typeof toolCallId === "string") {
      moved.delete(toolCallId)
      const item = (row.message["tool"] as CodexResultFacts | undefined)?.item
      const children = item === undefined ? [] : subagents.children(item)
      if (children.length > 0) {
        const listed = { children, drawn: startedNow(children) }
        rememberBoundedEntry(listing, toolCallId, listed, LISTED_RESULTS)
      }
    }
  }
  const sourceOf = (
    read: RolloutRead | undefined,
    drawnContext: CodexRowContext,
    pick: RowPick,
    facts: {
      readonly toolName?: string | undefined
      readonly item?: Taken<CodexToolItemEvent> | undefined
      readonly plan?: CodexRowSource["plan"]
      readonly subagentIds?: readonly string[] | undefined
    } = {},
  ): CodexRowSource | undefined => {
    if (rollout === undefined || read === undefined) return undefined
    const item = facts.item
    return {
      context: drawnContext,
      pick,
      read,
      ...(facts.toolName !== undefined && { toolName: facts.toolName }),
      ...(item?.read !== undefined && { item: { id: item.event.id, read: item.read } }),
      ...(facts.plan !== undefined && { plan: facts.plan }),
      ...(facts.subagentIds !== undefined && { subagentIds: facts.subagentIds }),
    }
  }
  const publishSubagents = (listed = subagents.list()): void => {
    const pinned = listed.list.filter((child) => agentStreamSubagentPinned(child, turnStartedAt))
    publisher.setSubagents(framesSubject(), pinned, listed.omitted, listed.runningOmitted)
    for (const [toolCallId, { children, drawn }] of listing) {
      const changed = startedNow(children).some(
        (child, index) => child !== undefined && child !== drawn[index],
      )
      if (changed) moved.add(toolCallId)
    }
  }
  const redrawMoved = (): void => {
    for (const toolCallId of moved) {
      publisher.redrawResult(framesSubject(), toolCallId)
      const listed = listing.get(toolCallId)
      if (listed !== undefined) listed.drawn = startedNow(listed.children)
    }
    moved.clear()
  }

  const publishSettings = (): void => {
    if (context.model === undefined) {
      publisher.setSettings(framesSubject(), { reported: false })
      return
    }
    const id = `${CODEX_PROVIDER}/${context.model}`
    publisher.setSettings(framesSubject(), {
      model: id,
      models: [id],
      reported: true,
      thinking: null,
    })
  }

  function answerControl(
    request: AgentStreamControlMessage,
    replying: boolean,
    forSession: string,
  ): string | undefined {
    const answer =
      request.type === "replay" && replying
        ? JSON.stringify(publisher.replay(forSession, request.frames))
        : undefined
    const arming = !publisher.watched
    publisher.noteViewer(request.approvals === true)
    if (arming) publisher.publishState(agentStreamFramesSubject(forSession))
    return answer
  }

  const withChildFile = async <T>(
    thread: string,
    use: (file: FileHandle) => Promise<T>,
  ): Promise<T | undefined> => {
    const path = subagents.path(thread)
    if (path === undefined) return undefined
    try {
      return await (rollout === undefined
        ? withOpenedFile(path, use)
        : rollout.withChildFile(thread, use))
    } catch {
      return undefined
    }
  }

  const childRows = async (thread: string): Promise<CodexChildRow[] | undefined> => {
    const body = await withChildFile(thread, fileBody)
    return body === undefined ? undefined : codexChildRows(body, thread)
  }

  const imageData = async (locator: string): Promise<string | undefined> => {
    const named = readCodexImageLocator(locator)
    if (named === undefined) return undefined
    let line: string | undefined
    if (named.thread === undefined) {
      const read = rollout?.rowRead(named.key)
      line = read === undefined ? undefined : await rollout?.lineText(read)
    } else {
      const { key, thread } = named
      if (subagents.pictureRow(thread, key) === undefined) {
        const body = await withChildFile(thread, fileBody)
        const picture = body === undefined ? undefined : codexChildPicture(body, key)
        if (picture !== undefined) subagents.keepPictureRow(thread, key, picture)
      }
      const found = subagents.pictureRow(thread, key)
      const bytes =
        found === undefined
          ? undefined
          : await withChildFile(thread, (file) => lineBytes(file, found))
      line = bytes === undefined ? undefined : new TextDecoder().decode(bytes)
    }
    return line === undefined ? undefined : lineImage(line, named.part)?.data
  }

  const childPage = async (
    sessionID: string,
    cursor: CodexCursor,
  ): Promise<AgentStreamHistoryPage | undefined> => {
    const rows = await childRows(cursor.thread)
    if (rows === undefined) return undefined
    const handed = cursor.end === undefined ? rows : rows.slice(0, cursor.end)
    const { page, start } = publisher.adapterPage(
      sessionID,
      handed.map((row) => row.message),
      (start) => mint(codexCursorBody({ end: start, thread: cursor.thread })),
      subagents.ended(cursor.thread),
    )
    for (const { message, picture } of handed.slice(start)) {
      const key = agentStreamKey(message)
      if (picture !== undefined && key !== null)
        subagents.keepPictureRow(cursor.thread, key, picture)
    }
    return page
  }

  function answerCursor(
    sessionID: string,
    body: string,
  ): Promise<AgentStreamHistoryPage | undefined> {
    const cursor = readCodexCursor(body)
    return cursor === undefined ? Promise.resolve(undefined) : childPage(sessionID, cursor)
  }
  if (options.approvalRelay?.transcript() === null) followApprovals()
  control.start()
  publishSettings()

  const nested = ({ event, read }: Taken<CodexCallItemEvent>): void => {
    provisional.delete(event.id)
    draw(
      codexRow({ item: event, kind: "item-call" }, at(event.at), context),
      sourceOf(read, context, { id: event.id, kind: "item-call" }),
    )
    draw(
      codexRow({ item: event, kind: "item-result" }, at(event.at), context),
      sourceOf(read, context, { id: event.id, kind: "item-result" }),
    )
  }

  const recorded = (taken: Taken<CodexToolItemEvent>): void => {
    const { event } = taken
    const { item } = event
    const changed = subagents.item(event, calls.get(event.id)?.taken.event)
    if (isCodexCallItem(item) && !toolNames.has(event.id) && !isHostedItem(item)) {
      nested({ event: { ...event, item }, read: taken.read })
    } else {
      const late = running.get(event.id)
      if (late !== undefined && item.type === "command") {
        running.delete(event.id)
        const facts = { item: taken, toolName: late.toolName }
        draw(
          codexRow(late.taken.event, late.place, late.context, {
            item,
            toolName: late.toolName,
          }),
          sourceOf(late.taken.read, late.context, { id: event.id, kind: "tool-result" }, facts),
        )
      } else if (calls.has(event.id) || isHostedItem(item)) {
        items.set(event.id, taken)
      }
    }
    if (changed) publishSubagents()
  }

  const result = ({ event, read }: Taken<ToolResultEvent>): void => {
    const toolName = toolNames.get(event.callId)
    const call = calls.get(event.callId)
    calls.delete(event.callId)
    const item = items.get(event.callId)
    items.delete(event.callId)
    const update = updates.get(event.callId)
    updates.delete(event.callId)
    const place = at(event.at)
    if (item === undefined) subagents.command(event, toolName, paginated)
    draw(
      codexRow(event, place, context, {
        ...(toolName !== undefined && { toolName }),
        ...(item !== undefined && { item: item.event.item }),
        ...(update !== undefined && { plan: update.update }),
      }),
      sourceOf(
        read,
        context,
        { id: event.callId, kind: "tool-result" },
        { item, plan: update?.source, toolName },
      ),
    )
    if (call !== undefined && item !== undefined && codexItemFailed(item.event.item)) {
      const { taken } = call
      const asked = codexCallFields(taken.event.name, callArguments(taken.event.arguments), {
        at: taken.event.at,
        ...(taken.event.namespace !== undefined && { namespace: taken.event.namespace }),
      })
      if (asked.view?.kind === "subagent") {
        draw(
          codexRow(taken.event, call.place, call.context, { item: item.event.item }),
          sourceOf(taken.read, call.context, { id: taken.event.id, kind: "tool-call" }, { item }),
        )
      }
    }
    if (toolName === undefined) return
    if (item === undefined && codexCommandRecordComes({ ...event, toolName }, { paginated })) {
      running.set(event.callId, {
        context,
        place,
        taken: { event: { ...event, output: "" }, read },
        toolName,
      })
      const [oldest] = running.keys()
      if (running.size > RUNNING_COMMANDS && oldest !== undefined) running.delete(oldest)
    }
    if (toolName === "wait_agent" && subagents.waited(event.output, event.at)) publishSubagents()
  }

  const apply = ({ event, read }: Taken): void => {
    approvals?.event(event)
    switch (event.kind) {
      case "paths":
        learn(event.values)
        return
      case "history":
        paginated = event.paginated
        return
      case "settings":
        if (event.model !== context.model) {
          context = { ...context, model: event.model }
          publishSettings()
        }
        return
      case "turn-started": {
        if (approvals !== undefined) {
          activeTurn = event.turnId
          publisher.setTurn(framesSubject(), { running: true, turnId: activeTurn, stoppable: true })
        }
        turnStartedAt = dated(event.at) ?? turnStartedAt
        if (plan !== undefined && agentStreamPlanDone(plan.plan)) {
          publisher.setPlan(framesSubject(), { entries: [] })
        }
        const listed = subagents.list()
        if (listed.list.length > 0) publishSubagents(listed)
        return
      }
      case "turn-ended": {
        if (approvals !== undefined && activeTurn !== undefined) {
          if (event.turnId !== undefined && event.turnId !== activeTurn) return
          activeTurn = undefined
          publisher.setTurn(framesSubject(), { running: false, stoppable: true })
        }
        calls.clear()
        items.clear()
        updates.clear()
        const through = publisher.newestPlace()
        if (through !== undefined) publisher.turnEnded(framesSubject(), through)
        return
      }
      case "tool-call": {
        toolNames.set(event.callId, event.name)
        const place = at(event.at)
        calls.set(event.callId, { context, place, taken: { event, read } })
        draw(
          codexRow(event, place, context),
          sourceOf(read, context, { id: event.id, kind: "tool-call" }),
        )
        if (provisional.delete(event.callId)) {
          publisher.supersede(framesSubject(), `m:${event.id}`, `m:${event.callId}`)
        }
        const written = codexUpdatedPlan(event)
        if (written === undefined) return
        const previous = plan
        const call = read === undefined ? undefined : { id: event.id, read }
        plan = { call, plan: written }
        updates.set(event.callId, {
          source:
            call === undefined
              ? undefined
              : { call, ...(previous?.call !== undefined && { previous: previous.call }) },
          update: { plan: written, ...(previous !== undefined && { previous: previous.plan }) },
        })
        publisher.setPlan(framesSubject(), written, event.callId)
        return
      }
      case "tool-item":
        recorded({ event, read })
        return
      case "tool-result":
        result({ event, read })
        return
      case "event":
      case "user":
      case "assistant":
      case "reasoning": {
        if (event.kind === "event" && event.paths !== undefined) learn(event.paths)
        const named =
          event.kind === "event" && event.agentPath !== undefined
            ? subagents.threadOf(event.agentPath)
            : undefined
        const facts = named === undefined ? {} : { subagentIds: [named] }
        draw(
          codexRow(event, at(event.at), context, facts),
          sourceOf(read, context, { id: event.id, kind: event.kind }, facts),
        )
        return
      }
      default:
        return
    }
  }
  const release = (
    user: Taken<Extract<CodexTranscriptEvent, { kind: "user" }>> | undefined,
  ): void => {
    if (held === undefined) return
    const { message, later } = held
    held = undefined
    for (const item of message.event.items) {
      if (item.kind !== "note") {
        apply({ event: item, read: message.read })
        continue
      }
      if (user === undefined) continue
      const note = attachmentNote(item, user.event)
      if (note === undefined) continue
      draw(
        codexRow({ kind: "note", note }, at(message.event.at), context),
        rollout === undefined || message.read === undefined || user.read === undefined
          ? undefined
          : {
              context,
              pick: { id: item.id, kind: "note" },
              read: message.read,
              user: { id: user.event.id, read: user.read },
            },
      )
    }
    for (const taken of later) apply(taken)
  }

  const take = (taken: Taken): void => {
    const { event } = taken
    if (held !== undefined) {
      switch (event.kind) {
        case "user":
          release({ event, read: taken.read })
          break
        case "turn-started":
        case "turn-ended":
        case "attachment-notes":
          release(undefined)
          break
        default:
          held.later.push(taken)
          return
      }
    }
    if (event.kind === "attachment-notes") {
      held = { later: [], message: { event, read: taken.read } }
      return
    }
    apply(taken)
  }

  const forget = (): boolean => {
    approvals?.stop()
    approvals = undefined
    activeTurn = undefined
    provisional.clear()
    openingApprovals = undefined
    toolNames.clear()
    calls.clear()
    items.clear()
    running.clear()
    moved.clear()
    updates.clear()
    listing.clear()
    plan = undefined
    turnStartedAt = undefined
    allocated = 0
    earlier = undefined
    paginated = false
    context = { model: context.model, paths: [] }
    held = undefined
    opening = undefined
    rollout = undefined
    return subagents.clear()
  }

  return {
    event(event, read) {
      if (control.stopped) return
      const taken: Taken = { event, read }
      if (opening !== undefined) {
        if (event.kind === "event" || event.kind === "attachment-notes") {
          opening.push(taken)
          return
        }
        const rows = opening
        opening = undefined
        if (event.kind === "paths") learn(event.values)
        for (const row of rows) {
          if (row.event.kind === "event" && row.event.paths !== undefined) learn(row.event.paths)
        }
        for (const row of rows) take(row)
      }
      take(taken)
      redrawMoved()
      const written = "at" in event ? dated(event.at) : undefined
      if (written !== undefined && written < since) earlier = publisher.newestPlace()
      if (event.kind === "turn-started") opening = []
    },
    caughtUp() {
      if (control.stopped) return
      if (earlier !== undefined) publisher.turnEnded(framesSubject(), earlier)
      if (openingApprovals !== undefined) {
        const pending = openingApprovals
        openingApprovals = undefined
        for (const approval of pending.values()) showApproval(approval)
      }
    },
    childEnded(thread) {
      return subagents.ended(thread)
    },
    childEvent(thread, path, event) {
      if (control.stopped) return
      if (subagents.childEvent(thread, path, event)) publishSubagents()
      redrawMoved()
    },
    attachRollout(next) {
      if (control.stopped) return
      if (forget()) publishSubagents()
      publisher.resetConversation()
      rollout = next
      publisher.attachHistory(session, next)
      if (options.approvalRelay !== undefined) openingApprovals = new Map()
      followApprovals()
    },
    rebind(next) {
      if (control.stopped || next === session) return
      session = next
      publisher.reset()
      forget()
      publishSettings()
      if (options.approvalRelay?.transcript() === null) followApprovals()
      control.moved()
    },
    useConnection(next) {
      control.useConnection(next)
    },
    stop() {
      approvals?.stop()
      control.stop()
    },
  }
}
