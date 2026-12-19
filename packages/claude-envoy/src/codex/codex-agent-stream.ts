import { readFile } from "node:fs/promises"
import {
  type AgentStreamControlMessage,
  type AgentStreamHistoryPage,
  type AgentStreamToolStatus,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ChannelConnection } from "../channel-topics"
import { redactFields } from "../claude-transcript-events"
import { controlSubscription } from "../control-subscription"
import type { CodexRollout, CodexRowSource, RolloutRead, RowPick } from "./codex-history"
import { lineImage } from "./codex-pictures"
import { CodexSubagents } from "./codex-subagents"
import type { CodexToolItem } from "./codex-tool-items"
import {
  type CodexCallFacts,
  type CodexCallItem,
  type CodexCursor,
  type CodexResultFacts,
  codexCallFields,
  codexCommandStatus,
  codexCursorBody,
  codexItemFailed,
  codexItemTool,
  codexPlan,
  codexToolDescriber,
  codexToolKind,
  isCodexCallItem,
  isHostedItem,
  readCodexCursor,
  readCodexImageLocator,
} from "./codex-tool-kinds"
import {
  attachmentNote,
  type CodexAttachmentNote,
  type CodexTranscriptEvent,
  transcriptReader,
} from "./codex-transcript"

/**
 * The Agents page's live view of a Codex session.
 *
 * Every conversation row comes from the session's rollout (`./codex-transcript`), including
 * runtime context, hook deliveries, Envoy cards, other agents' words and Codex's own notes for a
 * local picture or sound it could not attach, each named as the rollout reader named it from the
 * session's inbox. Both a live read and a restart use the rollout's identities and order. The
 * shared publisher turns these rows into the version-1 frames the page already draws, only while
 * a viewer watches. The viewer's control subject is answered as the Claude Code and Oh My Pi
 * sessions answer it, "Load earlier turns" included: the shared publisher builds each page from
 * the rollout this stream draws (`attachRollout`, `./codex-history`), and each row of a page is
 * drawn again by the one projection the live view draws it with (`codexRow`).
 *
 * Each call carries its kind, title, status, times and view from the table of kinds
 * (`./codex-tool-kinds`), read from the call's arguments and the record Codex completes for it;
 * a code-mode script's nested call, which Codex records only as such a record, is a call row and
 * a result row of its own at the record's place, keyed by the record's id, and a hosted call's
 * record, which comes first, is read by the hosted call's own rows. A command whose output says
 * its process runs on, in a rollout that records every command's end, runs until that record
 * (`codexCommandStatus`). The session's to-do list goes out in the `plan` state frame, from its
 * `update_plan` calls, and the subagents it starts in the `subagents` state frame
 * (`./codex-subagents`), each with a cursor for a page of its own rows, read from its rollout by
 * the same reader and projection; the result of a call whose subagent that frame leaves out reads
 * as its subagents do, drawn again as that status moves. A picture a row holds is listed by its
 * row and part, and its bytes are read again from the row's line when a viewer asks (`imageData`).
 */
export interface CodexAgentStream {
  /** Takes the session's next event, in rollout order, with where the rollout's reader read it
   *  (`read`), which a history page reads the row's words from again. */
  event(event: CodexTranscriptEvent, read?: RolloutRead): void
  /** Takes the next event of the rollout at `path` of the subagent `thread` that the session
   *  started, read from its first line on (`followRollout`, `./codex-history`). */
  childEvent(thread: string, path: string, event: CodexTranscriptEvent): void
  /** Draws the conversation of `rollout`, which its follower hands this stream from its first
   *  line on (`followRollout`, `./codex-history`), and answers "Load earlier turns" with pages of
   *  it. What was drawn before goes. */
  attachRollout(rollout: CodexRollout): void
  rebind(sessionId: string): void
  /** The session's NATS connection closed for good and the server opened `connection` in its
   *  place (`channelReopener`): frames go out on it from now on, and the control subject is taken
   *  on it again once the connection is admitted as the session (`admitted`). */
  useConnection(connection: ChannelConnection): void
  stop(): void
}

export interface CodexAgentStreamOptions {
  readonly connection: ChannelConnection
  readonly sessionId: string
  readonly now?: () => number
  readonly warn?: (text: string) => void
  /**
   * Settles once the session's NATS connection is admitted as `session`, where the connection is
   * admitted as one session at a time: under its broker token a `/new`'s new id is the
   * connection's only once the move lands (`followSession`), and a subscribe before then is
   * refused and closed by the server. Where this is absent the connection may take every id's
   * subjects, and the new control subject is taken at once (`AgentStreamOptions.admitted`, the
   * Claude Code live view's).
   */
  readonly admitted?: (session: string) => Promise<void>
  /** Whether a viewer can take this session: false over the listener's relay socket, which
   *  carries no agent stream (`ControlSubscriptionOptions.liveView`). True by default. */
  readonly liveView?: boolean
}

/** Codex's models, as the page names a model: `provider/id`. */
const CODEX_PROVIDER = "openai"

/** The most commands this stream keeps redrawing once Codex completes their records: Codex keeps
 *  that many processes open at once (core/src/unified_exec/mod.rs:77 at rust-v0.171.0). */
const RUNNING_COMMANDS = 64

/**
 * What the live view knew of the session when it drew a row, which a history page draws the row
 * with again: a new object at each change, so each row keeps the one it was drawn with and never
 * one the session learned later.
 */
export interface CodexRowContext {
  /** Every directory and workspace root the session had named, in the order first named, hidden
   *  from an event's words: a path stays hidden after the session leaves it, as Claude Code's
   *  live view keeps a changed directory's old value. */
  readonly paths: readonly string[]
  /** The model the session's turns ran on, which an assistant message names. */
  readonly model: string | undefined
}

/** An event of the rollout that draws a row of its own. */
export type CodexRowTranscriptEvent = Extract<
  CodexTranscriptEvent,
  { kind: "event" | "user" | "assistant" | "reasoning" | "tool-call" | "tool-result" }
>

/** A record Codex completed for a call (`item_completed`). */
export type CodexToolItemEvent = Extract<CodexTranscriptEvent, { kind: "tool-item" }>

/** A record Codex completed that is a call's own record (`isCodexCallItem`). */
export type CodexCallItemEvent = CodexToolItemEvent & { readonly item: CodexCallItem }

/** What a row shows: an event of the rollout; Codex's note for a local file that the
 *  UserMessage after it told apart (`attachmentNote`); or the call, or the result, of a
 *  code-mode script's nested call, which Codex records only as the record it completes for it. */
export type CodexRowEvent =
  | CodexRowTranscriptEvent
  | { readonly kind: "note"; readonly note: CodexAttachmentNote }
  | { readonly kind: "item-call" | "item-result"; readonly item: CodexCallItemEvent }

/** What the live view knew of a call when it drew one of its rows, beside the row's own record. */
export interface CodexRowFacts {
  /** For a result, the tool its call named; none for an output no call of the session names,
   *  which shows as Codex's own row. */
  readonly toolName?: string
  /** For a result, the record Codex completed for its call. */
  readonly item?: CodexToolItem
  /** For a call, that its turn ended with no result. */
  readonly incomplete?: true
  /** For a result, its status where it is not its call's record's (`CodexResultFacts.status`). */
  readonly status?: AgentStreamToolStatus
}

/** A row's message, as the shared publisher reads a host's message. */
export interface CodexRowMessage {
  readonly role: "user" | "assistant" | "event" | "toolResult"
  /** The row's place in the conversation (`at` below). */
  readonly timestamp: number
  readonly [field: string]: unknown
}

/** One conversation row, as the shared publisher records it (`AgentStreamPublisher.record`). */
export interface CodexRow {
  readonly message: CodexRowMessage
  /** The Dispatch message a person's row is, which the publisher keeps beside its message. */
  readonly dispatchMessageId: string | undefined
}

/** The arguments a nested call's row shows, from the record Codex completed for it. */
function nestedArguments(item: CodexCallItem): unknown {
  switch (item.type) {
    case "command":
      return { command: item.command, ...(item.cwd !== undefined && { cwd: item.cwd }) }
    case "file-change":
      return { files: item.changes.map((change) => change.path) }
    case "image-view":
      return { path: item.path }
    case "collab":
      return {
        ...(item.prompt !== undefined && { message: item.prompt }),
        targets: item.agents.map((agent) => agent.thread),
      }
    case "mcp":
    case "dynamic":
      return item.arguments ?? {}
    case "web-search":
      return {
        ...(item.query !== undefined && { query: item.query }),
        ...(item.url !== undefined && { url: item.url }),
      }
    case "image-generation":
      return item.prompt === undefined ? {} : { prompt: item.prompt }
    case "sleep":
      return {}
  }
}

/** A call's arguments as Codex records them: JSON where they parse, else the text they are. */
function callArguments(raw: string): unknown {
  try {
    return JSON.parse(raw)
  } catch {
    return raw
  }
}

/**
 * The row `event` draws at `timestamp`, its place, with what the session knew then (`context`)
 * and of the row's call (`facts`). This is the one projection of a rollout's rows: the live view
 * records what it gives, and a history page draws a row again with it from the row's line and what
 * the live view kept (`./codex-history`). A call's and a result's message carry the facts the
 * table of kinds reads them with (`CodexCallFacts`, `CodexResultFacts`); an execute call's result
 * shows the command's own output, where Codex recorded it.
 */
export function codexRow(
  event: CodexRowEvent,
  timestamp: number,
  context: CodexRowContext,
  facts: CodexRowFacts = {},
): CodexRow {
  switch (event.kind) {
    case "event":
      return {
        dispatchMessageId: undefined,
        message: {
          id: event.id,
          origin: event.origin,
          role: "event",
          timestamp,
          ...(event.content === undefined
            ? {}
            : { content: event.card ? event.content : redactFields(event.content, context.paths) }),
          ...(event.eventKind === undefined ? {} : { eventKind: event.eventKind }),
        },
      }
    case "note": {
      const { note } = event
      // The path's own place shows `[local path]` already; what Codex filled in may name it too.
      const filled = redactFields(note.filled, [...context.paths, note.path])
      return {
        dispatchMessageId: undefined,
        message: {
          content: `${note.opening}${filled}${note.closing}`,
          id: note.id,
          origin: "Codex context",
          role: "event",
          timestamp,
        },
      }
    }
    case "user":
      return {
        dispatchMessageId: event.dispatchMessageId,
        message:
          event.card === undefined
            ? {
                content: [{ text: event.text, type: "text" }],
                role: "user",
                streamId: event.id,
                timestamp,
                ...(event.images === undefined ? {} : { images: event.images }),
              }
            : {
                content: [],
                delivered: { body: event.text, notes: event.card.notes, sender: event.card.sender },
                role: "user",
                streamId: event.id,
                timestamp,
              },
      }
    case "assistant":
      return {
        dispatchMessageId: undefined,
        message: {
          content: [{ text: event.text, type: "text" }],
          ...(context.model === undefined
            ? {}
            : { model: context.model, provider: CODEX_PROVIDER }),
          role: "assistant",
          streamId: event.id,
          timestamp,
        },
      }
    case "reasoning":
      return {
        dispatchMessageId: undefined,
        message: {
          content: [{ thinking: event.text, type: "thinking" }],
          role: "assistant",
          streamId: event.id,
          timestamp,
        },
      }
    case "tool-call": {
      const tool: CodexCallFacts = {
        at: event.at,
        ...(event.namespace !== undefined && { namespace: event.namespace }),
        ...(facts.item !== undefined && { item: facts.item }),
        ...(facts.incomplete && { incomplete: true }),
      }
      return {
        dispatchMessageId: undefined,
        message: {
          content: [
            {
              arguments: callArguments(event.arguments),
              id: event.callId,
              name: event.name,
              type: "toolCall",
            },
          ],
          role: "assistant",
          streamId: event.id,
          timestamp,
          tool,
        },
      }
    }
    case "tool-result": {
      if (facts.toolName === undefined) {
        return {
          dispatchMessageId: undefined,
          message: {
            content: event.output,
            id: event.id ?? `${event.callId}:output`,
            origin: "Codex tool output",
            role: "event",
            timestamp,
          },
        }
      }
      const { item } = facts
      const tool: CodexResultFacts = {
        at: event.at,
        ...(item !== undefined && { item }),
        ...(event.images !== undefined && { images: event.images }),
        ...(facts.status !== undefined && { status: facts.status }),
      }
      return {
        dispatchMessageId: undefined,
        message: {
          content: [{ text: item?.type === "command" ? item.output : event.output, type: "text" }],
          role: "toolResult",
          timestamp,
          tool,
          toolCallId: event.callId,
          toolName: facts.toolName,
          ...(item !== undefined && codexItemFailed(item) && { isError: true }),
        },
      }
    }
    case "item-call": {
      const { id, item } = event.item
      const tool: CodexCallFacts = { at: event.item.at, item }
      return {
        dispatchMessageId: undefined,
        message: {
          content: [
            { arguments: nestedArguments(item), id, name: codexItemTool(item), type: "toolCall" },
          ],
          role: "assistant",
          streamId: id,
          timestamp,
          tool,
        },
      }
    }
    case "item-result": {
      const { id, item } = event.item
      const tool: CodexResultFacts = {
        at: event.item.at,
        item,
        ...(facts.status !== undefined && { status: facts.status }),
      }
      return {
        dispatchMessageId: undefined,
        message: {
          content: [{ text: "output" in item ? item.output : "", type: "text" }],
          role: "toolResult",
          timestamp,
          tool,
          toolCallId: id,
          toolName: codexItemTool(item),
          ...(codexItemFailed(item) && { isError: true }),
        },
      }
    }
  }
}

/** `event` without its pictures, which a page of a subagent's rows lists no bytes of. */
function withoutImages<T extends { readonly images?: unknown }>(event: T): Omit<T, "images"> {
  const { images: _images, ...rest } = event
  return rest
}

/**
 * The rows of a subagent's rollout `raw`, oldest first, read by the session's reader and drawn by
 * its projection, each at its own time or a millisecond after the row before it. A call's record
 * reaches its result as it does live, and a command whose record has yet to come runs as the live
 * view reads it, by the session's own rule (`codexCommandStatus`, with `since`, when this process
 * began to follow the session); a nested call is a call and a result of its own. Its pictures are
 * left out (`withoutImages`).
 */
export function codexChildRows(raw: string, since: number): CodexRowMessage[] {
  const read = transcriptReader()
  const events = raw
    .split("\n")
    .filter((line) => line !== "")
    .flatMap((line) => read(line))
    .flatMap((event): CodexTranscriptEvent[] =>
      event.kind === "attachment-notes"
        ? event.items.filter((item): item is CodexTranscriptEvent => item.kind !== "note")
        : [event],
    )
  const names = new Map<string, string>()
  const items = new Map<string, CodexToolItem>()
  for (const event of events) if (event.kind === "tool-call") names.set(event.callId, event.name)
  for (const event of events) {
    if (event.kind === "tool-item" && names.has(event.id)) items.set(event.id, event.item)
  }
  let context: CodexRowContext = { model: undefined, paths: [] }
  let allocated = 0
  const place = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const learn = (values: readonly unknown[]): void => {
    const added = values.filter(
      (value): value is string => typeof value === "string" && !context.paths.includes(value),
    )
    if (added.length > 0) context = { ...context, paths: [...context.paths, ...new Set(added)] }
  }
  let paginated = false
  const rows: CodexRowMessage[] = []
  for (const event of events) {
    switch (event.kind) {
      case "paths":
        learn(event.values)
        break
      case "history":
        paginated = event.paginated
        break
      case "settings":
        context = { ...context, model: event.model }
        break
      case "event":
        if (event.paths !== undefined) learn(event.paths)
        rows.push(codexRow(event, place(event.at), context).message)
        break
      case "user":
        rows.push(codexRow(withoutImages(event), place(event.at), context).message)
        break
      case "assistant":
      case "reasoning":
      case "tool-call":
        rows.push(codexRow(event, place(event.at), context).message)
        break
      case "tool-result": {
        const toolName = names.get(event.callId)
        const item = items.get(event.callId)
        const status =
          item === undefined
            ? codexCommandStatus({ ...event, toolName }, { paginated, since })
            : undefined
        const facts: CodexRowFacts = {
          ...(toolName !== undefined && { toolName }),
          ...(item !== undefined && { item }),
          ...(status !== undefined && { status }),
        }
        rows.push(codexRow(withoutImages(event), place(event.at), context, facts).message)
        break
      }
      case "tool-item": {
        const { item } = event
        if (names.has(event.id) || !isCodexCallItem(item)) break
        const nested = { ...event, item }
        rows.push(codexRow({ item: nested, kind: "item-call" }, place(event.at), context).message)
        rows.push(codexRow({ item: nested, kind: "item-result" }, place(event.at), context).message)
        break
      }
      default:
        break
    }
  }
  return rows
}

/** An event of the rollout, with where the rollout's reader read it. */
interface Taken<T extends CodexTranscriptEvent = CodexTranscriptEvent> {
  readonly event: T
  readonly read: RolloutRead | undefined
}

/** A row as the live view drew it, which a later record of its call draws again in its place
 *  and with what the session knew then. */
interface Drawn<T extends CodexTranscriptEvent> {
  readonly taken: Taken<T>
  readonly place: number
  readonly context: CodexRowContext
}

/** The result of a call that started subagents, as the live view drew it: the subagents its
 *  record names, the status they gave it then (`CodexSubagents.callStatus`), and how to draw it
 *  again in its place, with what the session knew then and a status they give it later. */
interface StartedResult {
  readonly threads: readonly string[]
  status: AgentStreamToolStatus | undefined
  readonly draw: (status: AgentStreamToolStatus | undefined) => void
}

type ToolCallEvent = Extract<CodexTranscriptEvent, { kind: "tool-call" }>
type ToolResultEvent = Extract<CodexTranscriptEvent, { kind: "tool-result" }>

export function startCodexAgentStream(options: CodexAgentStreamOptions): CodexAgentStream {
  const now = options.now ?? Date.now
  const warn =
    options.warn ?? ((text: string): void => void process.stderr.write(`envoy-channel: ${text}\n`))
  let session = options.sessionId
  const control = controlSubscription({
    connection: options.connection,
    session: () => session,
    ...(options.admitted === undefined ? {} : { admitted: options.admitted }),
    ...(options.liveView === undefined ? {} : { liveView: options.liveView }),
    warn,
    answer: answerControl,
    history: async (request, forSession) => {
      const page = await publisher.answerHistory(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
  })
  const mint = (body: string): string | undefined => publisher.mintCursor(body)
  const publisher: AgentStreamPublisher = new AgentStreamPublisher({
    answerCursor: (sessionID, body) => answerCursor(sessionID, body),
    describeTools: codexToolDescriber,
    imageData: (_sessionID, locator) => imageData(locator),
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  /** When this process began to follow the session: a record written before it is an earlier
   *  process's, whose work that ends with no record of its end ended with that process. */
  const since = now()
  /** The rollout keeps the record of every call Codex completes (`history`). */
  let paginated = false
  /** The rollout this stream draws, whose index answers "Load earlier turns", once one is
   *  attached. */
  let rollout: CodexRollout | undefined
  /** Preserve rollout order even when two rows share a timestamp or a timestamp moves back. */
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
  /** The calls of the turn under way that have no result yet, which its end draws again as
   *  incomplete. */
  const open = new Map<string, Drawn<ToolCallEvent>>()
  /** The record Codex completed for a call of the model's own, held until the call's output. */
  const items = new Map<string, Taken<CodexToolItemEvent>>()
  /** A command's result drawn before Codex completed its record, as a command still running at
   *  its output does, which that record draws again. Its output is the record's. */
  const running = new Map<string, Drawn<ToolResultEvent> & { readonly toolName: string }>()
  const subagents = new CodexSubagents(since)
  /** The result of each call that started a subagent the list holds, or left out while it runs,
   *  which a move of the status its subagents give it draws again (`publishSubagents`). */
  const started = new Map<string, StartedResult>()
  /** A person's message with an item shaped as Codex's note for a local file, and every event
   *  after it, held until the UserMessage that tells the note apart, so that each row keeps its
   *  place in the rollout. */
  let held:
    | {
        readonly message: Taken<Extract<CodexTranscriptEvent, { kind: "attachment-notes" }>>
        readonly later: Taken[]
      }
    | undefined
  /** A turn's rows from its start until it writes anything else, held so that each is hidden with
   *  every path the turn names. Codex writes a turn's context before its `turn_context`
   *  (core/src/session/mod.rs:4340-4355), and a developer message, such as the permissions one
   *  that lists the writable roots, before the environment item that names them
   *  (core/src/context_manager/updates.rs:32-60, core/src/session/world_state.rs:161-241). */
  let opening: Taken[] | undefined

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  /** Records `row`, and keeps where the rollout holds it (`source`) in the attached rollout's
   *  index, which a page reads the row's words from again. */
  const draw = (row: CodexRow, source: CodexRowSource | undefined): void => {
    if (!publisher.record(framesSubject(), row.message, false, row.dispatchMessageId)) return
    rollout?.drawn(row, source)
  }
  /** Where the rollout holds a row read at `read`, drawn with `drawnContext`: the event `pick`
   *  names, and the line of the record Codex completed for its call, where it did. */
  const sourceOf = (
    read: RolloutRead | undefined,
    drawnContext: CodexRowContext,
    pick: RowPick,
    facts: {
      readonly toolName?: string | undefined
      readonly item?: Taken<CodexToolItemEvent> | undefined
      readonly incomplete?: true
      readonly status?: CodexRowFacts["status"]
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
      ...(facts.incomplete && { incomplete: true }),
      ...(facts.status !== undefined && { status: facts.status }),
    }
  }
  /** Sends the subagents, and draws again each result whose status they moved. */
  const publishSubagents = (): void => {
    const { list, omitted, runningOmitted } = subagents.list(mint)
    publisher.setSubagents(framesSubject(), list, omitted, runningOmitted)
    for (const toolCallId of subagents.takeMoved()) {
      const result = started.get(toolCallId)
      if (result === undefined) continue
      const status = subagents.callStatus(toolCallId, result.threads)
      if (status !== result.status) {
        result.status = status
        result.draw(status)
      }
      if (status !== undefined && status !== "in_progress") started.delete(toolCallId)
    }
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
    publisher.noteViewer()
    if (arming) publisher.publishState(agentStreamFramesSubject(forSession))
    return answer
  }

  /** The base64 bytes of the picture `locator` names (`codexImageLocator`), read again from the
   *  line of its row. */
  const imageData = async (locator: string): Promise<string | undefined> => {
    const named = readCodexImageLocator(locator)
    const read = named === undefined ? undefined : rollout?.rowRead(named.key)
    const line = read === undefined ? undefined : await rollout?.lineText(read)
    return line === undefined || named === undefined ? undefined : lineImage(line, named.part)?.data
  }

  /** A page of the rows of the subagent `cursor` names, read from its rollout as it is now. */
  const childPage = async (
    sessionID: string,
    cursor: CodexCursor,
  ): Promise<AgentStreamHistoryPage | undefined> => {
    const path = subagents.path(cursor.thread)
    if (path === undefined) return undefined
    let raw: string
    try {
      raw = await readFile(path, "utf8")
    } catch {
      return undefined
    }
    const rows = codexChildRows(raw, since)
    return publisher.adapterPage(
      sessionID,
      cursor.end === undefined ? rows : rows.slice(0, cursor.end),
      (start) => mint(codexCursorBody({ end: start, thread: cursor.thread })),
    )
  }

  function answerCursor(
    sessionID: string,
    body: string,
  ): Promise<AgentStreamHistoryPage | undefined> {
    const cursor = readCodexCursor(body)
    return cursor === undefined ? Promise.resolve(undefined) : childPage(sessionID, cursor)
  }
  control.start()
  publishSettings()

  /** Draws the result of the call `toolCallId`, whose record is `item`, with `drawResult`: for a
   *  call that started subagents, with the status they give it where the list leaves one out, and
   *  kept to draw again while a later record can move that status (`publishSubagents`). */
  const drawStarted = (
    toolCallId: string,
    item: CodexToolItem,
    drawResult: (status: AgentStreamToolStatus | undefined) => void,
  ): void => {
    const threads = CodexSubagents.started(item)
    const status = subagents.callStatus(toolCallId, threads)
    drawResult(status)
    if (threads.length > 0 && (status === undefined || status === "in_progress")) {
      started.set(toolCallId, { draw: drawResult, status, threads })
    }
  }

  /** Draws a code-mode script's nested call: a call row and a result row from its record. */
  const nested = ({ event, read }: Taken<CodexCallItemEvent>): void => {
    draw(
      codexRow({ item: event, kind: "item-call" }, at(event.at), context),
      sourceOf(read, context, { id: event.id, kind: "item-call" }),
    )
    const place = at(event.at)
    const drawnContext = context
    drawStarted(event.id, event.item, (status) =>
      draw(
        codexRow(
          { item: event, kind: "item-result" },
          place,
          drawnContext,
          status === undefined ? {} : { status },
        ),
        sourceOf(read, drawnContext, { id: event.id, kind: "item-result" }, { status }),
      ),
    )
  }

  /** Takes the record Codex completed for a call: a nested call's rows, or the record of a call
   *  of the model's own, which its result reads, or draws a command's result again with. A hosted
   *  call's record comes before the call's own response item, which reads it in turn. A subagent's
   *  activity is the record of the call it names, where that call has no result yet, and draws
   *  nothing of its own. */
  const recorded = (taken: Taken<CodexToolItemEvent>): void => {
    const { event } = taken
    const { item } = event
    const changed = subagents.item(event, open.get(event.id)?.taken.event)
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
      } else if (open.has(event.id) || isHostedItem(item)) {
        items.set(event.id, taken)
      }
    }
    if (changed) publishSubagents()
  }

  /** Draws a call's result with the record Codex completed for the call, where it did, and the
   *  call again with that record where it says a call that asked for tasks failed, so that it asks
   *  for none (`codexCallFields`). A command whose output says its process runs on, in a rollout
   *  that keeps every command's record, runs until that record comes; one an earlier process ran
   *  never gets one, so it is incomplete (`codexCommandStatus`). A call that started subagents
   *  reads as they do where the list leaves one out (`drawStarted`). */
  const result = ({ event, read }: Taken<ToolResultEvent>): void => {
    const toolName = toolNames.get(event.callId)
    const call = open.get(event.callId)
    open.delete(event.callId)
    const item = items.get(event.callId)
    items.delete(event.callId)
    const place = at(event.at)
    const drawnContext = context
    const drawResult = (status: AgentStreamToolStatus | undefined): void =>
      draw(
        codexRow(event, place, drawnContext, {
          ...(toolName !== undefined && { toolName }),
          ...(item !== undefined && { item: item.event.item }),
          ...(status !== undefined && { status }),
        }),
        sourceOf(
          read,
          drawnContext,
          { id: event.callId, kind: "tool-result" },
          { item, status, toolName },
        ),
      )
    const status =
      item === undefined
        ? codexCommandStatus({ ...event, toolName }, { paginated, since })
        : undefined
    if (item === undefined) drawResult(status)
    else drawStarted(event.callId, item.event.item, drawResult)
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
    if (status !== undefined) {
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

  /** Draws each call of the turn that ended with no result again, as incomplete. */
  const ended = (): void => {
    for (const { context: drawnContext, place, taken } of open.values()) {
      draw(
        codexRow(taken.event, place, drawnContext, { incomplete: true }),
        sourceOf(
          taken.read,
          drawnContext,
          { id: taken.event.id, kind: "tool-call" },
          { incomplete: true },
        ),
      )
    }
    open.clear()
    items.clear()
  }

  const apply = ({ event, read }: Taken): void => {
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
      // A turn that starts while an earlier one has calls with no result ended with none: Codex
      // wrote no end of that turn, as where its process stopped.
      case "turn-started":
      case "turn-ended":
        ended()
        return
      case "tool-call": {
        toolNames.set(event.callId, event.name)
        const place = at(event.at)
        open.set(event.callId, { context, place, taken: { event, read } })
        draw(
          codexRow(event, place, context),
          sourceOf(read, context, { id: event.id, kind: "tool-call" }),
        )
        if (codexToolKind(event.name, event.namespace) === "plan") {
          let args: unknown
          try {
            args = JSON.parse(event.arguments)
          } catch {
            return
          }
          const plan = codexPlan(args)
          if (plan !== undefined) publisher.setPlan(framesSubject(), plan, event.callId)
        }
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
      case "reasoning":
        // A row outside a turn's opening, such as one of a world-state change Codex writes
        // mid-turn (core/src/session/mod.rs:3416-3448), may be the first to name a path; so may
        // an opening row of a turn that writes no `turn_context`.
        if (event.kind === "event" && event.paths !== undefined) learn(event.paths)
        draw(
          codexRow(event, at(event.at), context),
          sourceOf(read, context, { id: event.id, kind: event.kind }),
        )
        return
      default:
        return
    }
  }
  /** Shows the held message's rows in item order, each candidate as Codex's note where the
   *  UserMessage `user` shows it is one and dropped where not or where no UserMessage came, then
   *  applies the events held after it in the order they came. */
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

  /** Applies `taken`'s event in its place in the rollout, the rows of a turn's opening once they
   *  are let go among them, holding a person's message that may hold Codex's note for a local
   *  file until its UserMessage (`held`). */
  const take = (taken: Taken): void => {
    const { event } = taken
    if (held !== undefined) {
      switch (event.kind) {
        case "user":
          release({ event, read: taken.read })
          break
        // A message's UserMessage follows it within its turn, before any newer message.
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

  /** Forgets the conversation drawn so far: its places, the paths, tools, calls and subagents it
   *  named, the rows it holds and the rollout it was drawn from; whether it named any subagent. */
  const forget = (): boolean => {
    toolNames.clear()
    open.clear()
    items.clear()
    running.clear()
    started.clear()
    allocated = 0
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
        // Each opening row is hidden with every path the turn names: its `turn_context`'s, and
        // those its context items name, for a turn that writes none.
        if (event.kind === "paths") learn(event.values)
        for (const row of rows) {
          if (row.event.kind === "event" && row.event.paths !== undefined) learn(row.event.paths)
        }
        for (const row of rows) take(row)
      }
      take(taken)
      if (event.kind === "turn-started") opening = []
    },
    childEvent(thread, path, event) {
      if (control.stopped) return
      if (subagents.childEvent(thread, path, event)) publishSubagents()
    },
    attachRollout(next) {
      if (control.stopped) return
      if (forget()) publishSubagents()
      publisher.resetConversation()
      rollout = next
      // Every row of the rollout comes through the ring, from its first line on, so a row is
      // outside the ring only once the ring evicted it, which the publisher keeps track of.
      publisher.attachHistory(session, next)
    },
    rebind(next) {
      if (control.stopped || next === session) return
      session = next
      publisher.reset()
      forget()
      publishSettings()
      // The old id's control subject goes at once, and the new id's is taken once the connection
      // may take it (`CodexAgentStreamOptions.admitted`): a later `/new` before then takes its own.
      control.moved()
    },
    useConnection(next) {
      // A `/new` whose move had not landed when the connection closed is still not admitted, so
      // the subject is taken on the new connection through the gate.
      control.useConnection(next)
    },
    stop() {
      control.stop()
    },
  }
}
