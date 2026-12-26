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

export const CODEX_PROVIDER = "openai"

export interface CodexRowContext {
  readonly paths: readonly string[]
  readonly model: string | undefined
}

export type CodexRowTranscriptEvent = Extract<
  CodexTranscriptEvent,
  { kind: "event" | "user" | "assistant" | "reasoning" | "tool-call" | "tool-result" }
>

export type CodexToolItemEvent = Extract<CodexTranscriptEvent, { kind: "tool-item" }>

export type CodexCallItemEvent = CodexToolItemEvent & { readonly item: CodexCallItem }

export type CodexRowEvent =
  | CodexRowTranscriptEvent
  | { readonly kind: "note"; readonly note: CodexAttachmentNote }
  | { readonly kind: "item-call" | "item-result"; readonly item: CodexCallItemEvent }

export interface CodexRowFacts {
  readonly toolName?: string
  readonly item?: CodexToolItem
  readonly plan?: CodexPlanUpdate
  readonly end?: CodexCallEnd
  readonly subagentIds?: readonly string[]
}

export interface CodexRowMessage {
  readonly role: "user" | "assistant" | "event" | "toolResult"
  readonly timestamp: number
  readonly [field: string]: unknown
}

export interface CodexRow {
  readonly message: CodexRowMessage
  readonly dispatchMessageId: string | undefined
  readonly pictured?: true
}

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

export function callArguments(raw: string): unknown {
  try {
    return JSON.parse(raw)
  } catch {
    return raw
  }
}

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

export interface CodexChildRow {
  readonly message: CodexRowMessage
  readonly picture?: FileLine
}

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

export function codexChildRows(body: Uint8Array, thread: string): CodexChildRow[] {
  const events = [...childEvents(body)]
  const names = new Map<string, string>()
  const items = new Map<string, CodexToolItem>()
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
