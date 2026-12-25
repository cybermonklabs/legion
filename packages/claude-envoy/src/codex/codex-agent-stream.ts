import { type AgentStreamControlMessage, agentStreamFramesSubject } from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ChannelConnection } from "../channel-topics"
import { redactFields } from "../claude-transcript-events"
import { controlSubscription } from "../control-subscription"
import type { CodexRollout, CodexRowSource, RolloutRead } from "./codex-history"
import { messageIdsOf, withoutDispatchMarker } from "./codex-message-id"
import {
  attachmentNote,
  type CodexAttachmentNote,
  type CodexTranscriptEvent,
} from "./codex-transcript"

export type CodexExpectedReceipt =
  | { readonly receipt: "legacy" }
  | { readonly receipt: "unwritten"; readonly confirmWrite: (row: string) => Promise<void> }

export interface CodexAgentStream {
  event(event: CodexTranscriptEvent, read?: RolloutRead): void
  expect(text: string, dispatchMessageId: string, receipt: CodexExpectedReceipt): () => void
  hasWritten(messageId: string): boolean
  attachRollout(rollout: CodexRollout): void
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
}

const CODEX_PROVIDER = "openai"

export interface CodexRowContext {
  readonly paths: readonly string[]
  readonly model: string | undefined
}

export type CodexRowTranscriptEvent = Extract<
  CodexTranscriptEvent,
  { kind: "event" | "user" | "assistant" | "reasoning" | "tool-call" | "tool-result" }
>

export type CodexRowEvent =
  | CodexRowTranscriptEvent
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
        message:
          event.card === undefined
            ? {
                content: [{ text: withoutDispatchMarker(event.text), type: "text" }],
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
          content: [{ text: event.output, type: "text" }],
          role: "toolResult",
          timestamp,
          toolCallId: event.callId,
          toolName: toolName ?? "tool",
        },
      }
  }
}

interface Taken<T extends CodexTranscriptEvent = CodexTranscriptEvent> {
  readonly event: T
  readonly read: RolloutRead | undefined
}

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
      const page = await publisher.history(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
  })
  const publisher = new AgentStreamPublisher({
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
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
  const expected: {
    readonly dispatchMessageId: string
    readonly confirmWrite: (row: string) => Promise<void>
  }[] = []
  const nativeByMessage = new Map<string, string>()
  const confirmed = (confirmWrite: (row: string) => Promise<void>, row: string): void => {
    void confirmWrite(row).catch((error: unknown) =>
      warn(`could not confirm a Codex native write: ${String(error)}`),
    )
  }
  const confirm = (messageId: string, row: string): void => {
    nativeByMessage.set(messageId, row)
    const index = expected.findIndex((entry) => entry.dispatchMessageId === messageId)
    if (index < 0) return
    const [entry] = expected.splice(index, 1)
    if (entry !== undefined) confirmed(entry.confirmWrite, row)
  }
  let held:
    | {
        readonly message: Taken<Extract<CodexTranscriptEvent, { kind: "attachment-notes" }>>
        readonly later: Taken[]
      }
    | undefined
  let opening: Taken[] | undefined

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const draw = (row: CodexRow, source: CodexRowSource | undefined): void => {
    if (!publisher.record(framesSubject(), row.message, false, row.dispatchMessageId)) return
    rollout?.drawn(row, source)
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
        ? JSON.stringify(publisher.replay(forSession))
        : undefined
    const arming = !publisher.watched
    publisher.noteViewer()
    if (arming) publisher.publishState(agentStreamFramesSubject(forSession))
    return answer
  }
  control.start()
  publishSettings()

  const apply = ({ event, read }: Taken): void => {
    switch (event.kind) {
      case "paths":
        learn(event.values)
        return
      case "settings":
        if (event.model !== context.model) {
          context = { ...context, model: event.model }
          publishSettings()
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
        const row = codexRow(event, at(event.at), context, toolName)
        const id = event.kind === "tool-result" ? event.callId : event.id
        draw(
          row,
          rollout === undefined || read === undefined
            ? undefined
            : {
                context,
                pick: { id, kind: event.kind },
                read,
                ...(toolName === undefined ? {} : { toolName }),
              },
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

  const forget = (): void => {
    toolNames.clear()
    allocated = 0
    context = { model: context.model, paths: [] }
    held = undefined
    opening = undefined
    rollout = undefined
  }

  return {
    event(event, read) {
      if (control.stopped) return
      if ("id" in event) {
        for (const messageId of messageIdsOf(event)) confirm(messageId, event.id)
      }
      if (event.kind === "native-user" || event.kind === "hook-context") return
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
      if (event.kind === "turn-started") opening = []
    },
    expect(_text, dispatchMessageId, receipt) {
      if (receipt.receipt === "legacy") return () => undefined
      const known = nativeByMessage.get(dispatchMessageId)
      if (known !== undefined) {
        confirmed(receipt.confirmWrite, known)
        return () => undefined
      }
      const prior = expected.findIndex((entry) => entry.dispatchMessageId === dispatchMessageId)
      if (prior >= 0) expected.splice(prior, 1)
      const entry = { confirmWrite: receipt.confirmWrite, dispatchMessageId }
      expected.push(entry)
      return () => {
        const index = expected.indexOf(entry)
        if (index >= 0) expected.splice(index, 1)
      }
    },
    hasWritten: (messageId) => nativeByMessage.has(messageId),
    attachRollout(next) {
      if (control.stopped) return
      forget()
      publisher.resetConversation()
      rollout = next
      publisher.attachHistory(session, next)
    },
    rebind(next) {
      if (control.stopped || next === session) return
      session = next
      publisher.reset()
      expected.length = 0
      nativeByMessage.clear()
      forget()
      publishSettings()
      control.moved()
    },
    useConnection(next) {
      control.useConnection(next)
    },
    stop() {
      control.stop()
    },
  }
}
