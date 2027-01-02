import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts"
import { sizedImage } from "@legion/pi-shared/agent-stream"
import { WAITING_RESULTS_KEPT } from "@legion/pi-shared/agent-stream-tools"
import { rememberBoundedEntry } from "../bounded-set"
import { redactFields } from "../claude-transcript-events"
import type { CodexRowSource, RolloutRead, RowPick } from "./codex-history"
import {
  attachmentNote,
  type CodexAttachmentNote,
  type CodexItemCall,
  type CodexTranscriptEvent,
  PROCESS_RUNNING,
} from "./codex-transcript"

export const CODEX_PROVIDER = "openai"

function retainedOutput(output: string): string {
  const shown = capAgentStreamText(output, AGENT_STREAM_LIMITS.toolChars)
  return Buffer.from(shown, "utf16le").toString("utf16le")
}

export interface CodexRowContext {
  readonly paths: readonly string[]
  readonly model: string | undefined
}

export type CodexRowTranscriptEvent = Extract<
  CodexTranscriptEvent,
  { kind: "event" | "user" | "assistant" | "reasoning" | "tool-call" | "tool-result" }
>

export type CodexNestedCall = Extract<CodexTranscriptEvent, { kind: "tool-item" }> & {
  readonly call: CodexItemCall
}

export type CodexItemRowEvent = {
  readonly kind: "item-call" | "item-result"
  readonly callId: string
  readonly call: CodexItemCall
}

export type CodexRowEvent =
  | CodexRowTranscriptEvent
  | CodexItemRowEvent
  | { readonly kind: "note"; readonly note: CodexAttachmentNote }

export interface CodexRowMessage {
  readonly role: "user" | "assistant" | "event" | "toolResult"
  readonly timestamp: number
  readonly [field: string]: unknown
}

export interface CodexRow {
  readonly message: CodexRowMessage
  readonly dispatchMessageId: string | undefined
}

export function codexRow(
  event: CodexRowEvent,
  timestamp: number,
  context: CodexRowContext,
  toolName?: string,
  failed = false,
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
          ...(event.eventKind === undefined ? {} : { eventKind: event.eventKind }),
          ...(event.content === undefined
            ? {}
            : { content: event.card ? event.content : redactFields(event.content, context.paths) }),
        },
      }
    case "note": {
      const { note } = event
      const filled = redactFields(note.filled, [...context.paths, note.path])
      return {
        dispatchMessageId: undefined,
        message: {
          content: `${note.opening}${filled}${note.closing}`,
          eventKind: "notice",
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
                content: [{ text: event.text, type: "text" }, ...(event.images ?? [])],
                role: "user",
                streamId: event.id,
                timestamp,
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
      let args: unknown = event.arguments
      try {
        args = JSON.parse(event.arguments)
      } catch {}
      return {
        dispatchMessageId: undefined,
        message: {
          content: [{ arguments: args, id: event.callId, name: event.name, type: "toolCall" }],
          role: "assistant",
          streamId: event.id,
          timestamp,
        },
      }
    }
    case "tool-result":
      return {
        dispatchMessageId: undefined,
        message: {
          content: [{ text: event.output, type: "text" }, ...(event.images ?? [])],
          isError: failed,
          role: "toolResult",
          timestamp,
          toolCallId: event.callId,
          toolName: toolName ?? "tool",
        },
      }
    case "item-call": {
      const { arguments: args, name } = event.call
      const call = { arguments: args, at: timestamp, callId: event.callId, id: event.callId, name }
      return codexRow({ ...call, kind: "tool-call" }, timestamp, context)
    }
    case "item-result": {
      const result = { at: timestamp, callId: event.callId, output: event.call.output }
      return codexRow(
        { ...result, kind: "tool-result" },
        timestamp,
        context,
        event.call.name,
        event.call.failed,
      )
    }
  }
}

interface Taken<T extends CodexTranscriptEvent = CodexTranscriptEvent> {
  readonly event: T
  readonly read: RolloutRead | undefined
}

export interface CodexRowDrawing {
  event(event: CodexTranscriptEvent, read: RolloutRead | undefined): void
  model(): string | undefined
  forget(): void
}

function withSizedPictures(event: CodexTranscriptEvent): CodexTranscriptEvent {
  return (event.kind === "user" || event.kind === "tool-result") && event.images !== undefined
    ? { ...event, images: event.images.map(sizedImage) }
    : event
}

export function codexRowDrawing(
  draw: (row: CodexRow, source: CodexRowSource | undefined, place?: number) => void,
  settings: () => void = () => undefined,
  nested: (event: CodexNestedCall) => void = () => undefined,
  ended: (callId: string, resultAt: number) => void = () => undefined,
): CodexRowDrawing {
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
  const resultPlaces = new Map<string, number>()
  const failedCalls = new Set<string>()
  const unfailedResults = new Map<
    string,
    {
      readonly event: Extract<CodexTranscriptEvent, { kind: "tool-result" }>
      readonly read: RolloutRead | undefined
      readonly context: CodexRowContext
      readonly place: number
      readonly toolName: string | undefined
    }
  >()
  let held:
    | {
        readonly message: Taken<Extract<CodexTranscriptEvent, { kind: "attachment-notes" }>>
        readonly later: Taken[]
      }
    | undefined
  let opening: Taken[] | undefined

  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const sourceOf = (
    pick: RowPick,
    read: RolloutRead | undefined,
    drawnContext: CodexRowContext,
    toolName: string | undefined,
    failed: boolean,
  ): CodexRowSource | undefined =>
    read === undefined
      ? undefined
      : {
          context: drawnContext,
          pick,
          read,
          ...(toolName === undefined ? {} : { toolName }),
          ...(failed ? { failed: true } : {}),
        }

  const apply = ({ event, read }: Taken): void => {
    switch (event.kind) {
      case "paths":
        learn(event.values)
        return
      case "settings":
        if (event.model !== context.model) {
          context = { ...context, model: event.model }
          settings()
        }
        return
      case "event":
      case "user":
      case "assistant":
      case "reasoning":
      case "tool-call":
      case "tool-result": {
        if (event.kind === "event" && event.paths !== undefined) learn(event.paths)
        if (event.kind === "tool-call") toolNames.set(event.callId, event.name)
        const toolName = event.kind === "tool-result" ? toolNames.get(event.callId) : undefined
        const failed = event.kind === "tool-result" && failedCalls.has(event.callId)
        const place = event.kind === "tool-result" ? resultPlaces.get(event.callId) : undefined
        const timestamp = place ?? at(event.at)
        const id = event.kind === "tool-result" ? event.callId : event.id
        if (event.kind === "tool-result") resultPlaces.set(id, timestamp)
        draw(
          codexRow(event, timestamp, context, toolName, failed),
          sourceOf({ id, kind: event.kind }, read, context, toolName, failed),
          place,
        )
        if (event.kind === "tool-result" && !failed && !PROCESS_RUNNING.test(event.output)) {
          const kept = { ...event, output: retainedOutput(event.output) }
          const drawnResult = { context, event: kept, place: timestamp, read, toolName }
          unfailedResults.delete(id)
          rememberBoundedEntry(unfailedResults, id, drawnResult, WAITING_RESULTS_KEPT)
        }
        return
      }
      case "tool-item": {
        const { call, callId } = event
        if (call === undefined || toolNames.has(callId)) return
        nested({ ...event, call })
        for (const kind of ["item-call", "item-result"] as const) {
          draw(
            codexRow({ call, callId, kind }, at(event.at), context),
            sourceOf({ id: callId, kind }, read, context, undefined, false),
          )
        }
        return
      }
      default:
        return
    }
  }
  const failLate = (callId: string): void => {
    const drawn = unfailedResults.get(callId)
    if (drawn === undefined) return
    unfailedResults.delete(callId)
    draw(
      codexRow(drawn.event, drawn.place, drawn.context, drawn.toolName, true),
      sourceOf(
        { id: callId, kind: "tool-result" },
        drawn.read,
        drawn.context,
        drawn.toolName,
        true,
      ),
      drawn.place,
    )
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
        message.read === undefined || user.read === undefined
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

  return {
    event(event, read) {
      if (event.kind === "subagent") return
      if (event.kind === "tool-item" && (event.call === undefined || toolNames.has(event.callId))) {
        const place = resultPlaces.get(event.callId)
        if (place !== undefined) ended(event.callId, place)
        return
      }
      if (event.kind === "tool-failed") {
        failedCalls.add(event.callId)
        failLate(event.callId)
        return
      }
      const taken: Taken = { event: withSizedPictures(event), read }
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
      if (event.kind === "turn-started") opening = []
    },
    model: () => context.model,
    forget() {
      toolNames.clear()
      resultPlaces.clear()
      failedCalls.clear()
      unfailedResults.clear()
      allocated = 0
      context = { model: context.model, paths: [] }
      held = undefined
      opening = undefined
    },
  }
}
