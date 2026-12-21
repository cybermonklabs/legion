import type { AgentStreamPlan } from "@legion/contracts"
import { agentStreamKey } from "@legion/pi-shared/agent-stream"
import { redactFields } from "../claude-transcript-events"
import { type FileLine, fileLineAt, fileLines, type LineAt } from "../file-lines"
import type { CodexToolItem } from "./codex-tool-items"
import {
  type CodexCallEnd,
  type CodexCallFacts,
  type CodexCallItem,
  type CodexPlanUpdate,
  type CodexResultFacts,
  codexItemEnd,
  codexItemFailed,
  codexItemTool,
  codexStoppedOutput,
  codexUpdatedPlan,
  isCodexCallItem,
} from "./codex-tool-kinds"
import {
  type CodexAttachmentNote,
  type CodexTranscriptEvent,
  transcriptReader,
} from "./codex-transcript"

/** Codex's models, as the page names a model: `provider/id`. */
export const CODEX_PROVIDER = "openai"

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

/** What the live view knew of a call when it drew one of its rows, beside the row's own record,
 *  and of the children a subagent's notice names. */
export interface CodexRowFacts {
  /** For a result, the tool its call named; none for an output no call of the session names,
   *  which shows as Codex's own row. */
  readonly toolName?: string
  /** For a result, the record Codex completed for its call. */
  readonly item?: CodexToolItem
  /** For an `update_plan` call's result, its list and the list before it. */
  readonly plan?: CodexPlanUpdate
  /** For a call drawn from its arguments, how the record Codex completed for it says it ended,
   *  where that record came (a subagent's page, as its card reads that record). */
  readonly end?: CodexCallEnd
  /** For a subagent's notice to its parent, the child it is about, as the `subagents` frame names
   *  it (`CodexSubagents.threadOf`). */
  readonly subagentIds?: readonly string[]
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
  /** The message lists pictures (`images`, its own or its tool's), each read again from the
   *  row's line. */
  readonly pictured?: true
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
export function callArguments(raw: string): unknown {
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
          ...(facts.subagentIds === undefined ? {} : { subagentIds: facts.subagentIds }),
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
        ...(event.card === undefined && event.images !== undefined && { pictured: true }),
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
        ...(event.plaintextArguments && { plaintextArguments: true }),
        ...(facts.item !== undefined && { item: facts.item }),
        ...(facts.end !== undefined && { end: facts.end }),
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
      const { item, plan } = facts
      const tool: CodexResultFacts = {
        at: event.at,
        ...(item !== undefined && { item }),
        ...(plan !== undefined && { plan }),
        ...(event.images !== undefined && { images: event.images }),
        ...(codexStoppedOutput(event.output) && { stopped: true }),
      }
      return {
        dispatchMessageId: undefined,
        ...(event.images !== undefined && { pictured: true }),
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
      const tool: CodexResultFacts = { at: event.item.at, item }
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

/** A row of a subagent's rollout, and where its line is in that rollout where the row holds a
 *  picture, which a picture of it is read again from, through the file its rollout's follower
 *  holds (`CodexRollout.withChildFile`, `lineBytes`). */
export interface CodexChildRow {
  readonly message: CodexRowMessage
  readonly picture?: FileLine
}

/** Each event of the subagent's rollout `body` with the line it was read from, by one reader, so
 *  a forked child's copied history is skipped (`transcriptReader`). */
function* childEvents(
  body: Uint8Array,
): Generator<{ readonly event: CodexTranscriptEvent; readonly line: LineAt }> {
  const read = transcriptReader()
  const decoder = new TextDecoder()
  for (const line of fileLines(body)) {
    const text = decoder.decode(line.body)
    for (const event of text === "" ? [] : read(text)) {
      const items =
        event.kind === "attachment-notes"
          ? event.items.filter((item): item is CodexTranscriptEvent => item.kind !== "note")
          : [event]
      for (const item of items) yield { event: item, line }
    }
  }
}

/** Where the row `key` of the subagent's rollout `body` is, where that row lists pictures. No
 *  picture row needs the rows before it drawn: a result names its tool by its call alone. */
export function codexChildPicture(body: Uint8Array, key: string): FileLine | undefined {
  const names = new Map<string, string>()
  const context: CodexRowContext = { model: undefined, paths: [] }
  for (const { event, line } of childEvents(body)) {
    if (event.kind === "tool-call") names.set(event.callId, event.name)
    if (event.kind !== "user" && event.kind !== "tool-result") continue
    const toolName = event.kind === "tool-result" ? names.get(event.callId) : undefined
    const row = codexRow(event, event.at, context, toolName === undefined ? {} : { toolName })
    if (agentStreamKey(row.message) !== key) continue
    return row.pictured === true ? fileLineAt(line.body, line.start) : undefined
  }
  return undefined
}

/**
 * The rows of the subagent `thread`'s rollout `body`, oldest first, read by the session's reader
 * and drawn by its projection, each at its own time or a millisecond after the row before it. A
 * call's record reaches its result as it does live, and a command whose record has yet to come
 * reads as the session's work says (`codexToolDescriber`); a nested call is a call and a result
 * of its own; a to-do update's result says what it changed in the subagent's own list before it.
 * Each row names `thread`, which its pictures are listed under (`codexImageLocator`).
 */
export function codexChildRows(body: Uint8Array, thread: string): CodexChildRow[] {
  const events = [...childEvents(body)]
  const names = new Map<string, string>()
  const items = new Map<string, CodexToolItem>()
  /** The list each `update_plan` call wrote, and the subagent's list before it. */
  const plans = new Map<string, CodexPlanUpdate>()
  let plan: AgentStreamPlan | undefined
  for (const { event } of events) {
    if (event.kind !== "tool-call") continue
    names.set(event.callId, event.name)
    const written = codexUpdatedPlan(event)
    if (written === undefined) continue
    plans.set(event.callId, { plan: written, ...(plan !== undefined && { previous: plan }) })
    plan = written
  }
  for (const { event } of events) {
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
  const rows: CodexChildRow[] = []
  const push = (row: CodexRow, line: LineAt) => {
    const message = { ...row.message, thread }
    rows.push(
      row.pictured === true ? { message, picture: fileLineAt(line.body, line.start) } : { message },
    )
  }
  for (const { event, line } of events) {
    switch (event.kind) {
      case "paths":
        learn(event.values)
        break
      case "settings":
        context = { ...context, model: event.model }
        break
      case "event":
        if (event.paths !== undefined) learn(event.paths)
        push(codexRow(event, place(event.at), context), line)
        break
      case "user":
        push(codexRow(event, place(event.at), context), line)
        break
      case "assistant":
      case "reasoning":
        push(codexRow(event, place(event.at), context), line)
        break
      case "tool-call": {
        // Only a record of a call ends it: a subagent's activity under the call's id is its own.
        const item = items.get(event.callId)
        const ended = item !== undefined && isCodexCallItem(item) ? codexItemEnd(item) : undefined
        push(
          codexRow(event, place(event.at), context, ended === undefined ? {} : { end: ended }),
          line,
        )
        break
      }
      case "tool-result": {
        const toolName = names.get(event.callId)
        const item = items.get(event.callId)
        const update = plans.get(event.callId)
        const facts: CodexRowFacts = {
          ...(toolName !== undefined && { toolName }),
          ...(item !== undefined && { item }),
          ...(update !== undefined && { plan: update }),
        }
        push(codexRow(event, place(event.at), context, facts), line)
        break
      }
      case "tool-item": {
        const { item } = event
        if (names.has(event.id) || !isCodexCallItem(item)) break
        const nested = { ...event, item }
        push(codexRow({ item: nested, kind: "item-call" }, place(event.at), context), line)
        push(codexRow({ item: nested, kind: "item-result" }, place(event.at), context), line)
        break
      }
      default:
        break
    }
  }
  return rows
}
