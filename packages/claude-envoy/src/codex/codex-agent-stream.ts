import {
  AGENT_STREAM_LIMITS,
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
  capAgentStreamText,
  type TranscriptSources,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { WorkHold } from "../agent-work"
import { rememberBoundedEntry } from "../bounded-set"
import type { ChannelConnection } from "../channel-topics"
import { type ChildFollower, ChildFollowers } from "../child-followers"
import { redactFields } from "../claude-transcript-events"
import { controlSubscription } from "../control-subscription"
import { type CodexChildOptions, followCodexChild } from "./codex-child-rollouts"
import type { CodexRollout, CodexRowSource, RolloutRead, RowPick } from "./codex-history"
import {
  attachmentNote,
  type CodexAttachmentNote,
  type CodexTranscriptEvent,
} from "./codex-transcript"
import { CodexWork } from "./codex-work"

export interface CodexAgentStream {
  event(event: CodexTranscriptEvent, read?: RolloutRead, owner?: CodexRollout): void
  attachRollout(rollout: CodexRollout, codexHome?: string): () => void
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
  readonly startedAt?: number
  readonly followChild?: (id: string, options: CodexChildOptions) => ChildFollower
  readonly transcriptSources: (session: string, rollout?: string) => TranscriptSources
}

const CODEX_PROVIDER = "openai"
const UNFAILED_RESULTS_MAX = 512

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
                content: [{ text: event.text, type: "text" }],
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
          isError: failed,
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
    answered: (forSession) => publisher.publishWork(agentStreamFramesSubject(forSession)),
    history: async (request, forSession) => {
      const page = await publisher.history(forSession, request.before)
      return page === undefined ? undefined : JSON.stringify(page)
    },
  })
  const publisher = new AgentStreamPublisher({
    now,
    publish: (subject, payload) => control.publish(subject, payload),
    transcriptSources: () => options.transcriptSources(session, rollout?.path),
  })
  const hold = new WorkHold((plan, subagents) => {
    publisher.setPlan(framesSubject(), plan)
    publisher.setSubagents(framesSubject(), subagents)
  })
  const hostStarted = now()
  const work = new CodexWork({ publish: hold.publish, startedAt: options.startedAt ?? hostStarted })
  let children: ChildFollowers | undefined
  let firstRead: (() => void) | undefined
  const childEvent = (id: string, event: CodexTranscriptEvent): void => {
    if (control.stopped) return
    try {
      work.child(id, event)
    } catch (error) {
      warn(`the live view could not read a subagent's turn — ${messageFor(error)}`)
    }
  }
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

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const draw = (row: CodexRow, source: CodexRowSource | undefined, place?: number): void => {
    const position = place === undefined ? undefined : { at: place }
    if (!publisher.record(framesSubject(), row.message, false, row.dispatchMessageId, position)) {
      return
    }
    rollout?.drawn(row, source)
  }
  const sourceOf = (
    pick: RowPick,
    read: RolloutRead | undefined,
    drawnContext: CodexRowContext,
    toolName: string | undefined,
    failed: boolean,
  ): CodexRowSource | undefined =>
    rollout === undefined || read === undefined
      ? undefined
      : {
          context: drawnContext,
          pick,
          read,
          ...(toolName === undefined ? {} : { toolName }),
          ...(failed ? { failed: true } : {}),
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
  work.publish()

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
        if (event.kind === "tool-result" && !failed) {
          const shown = { ...event, output: retainedOutput(event.output) }
          const drawnResult = { context, event: shown, place: timestamp, read, toolName }
          unfailedResults.delete(id)
          rememberBoundedEntry(unfailedResults, id, drawnResult, UNFAILED_RESULTS_MAX)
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
    children?.follow([])
    children = undefined
    firstRead = undefined
    toolNames.clear()
    resultPlaces.clear()
    failedCalls.clear()
    unfailedResults.clear()
    allocated = 0
    context = { model: context.model, paths: [] }
    held = undefined
    opening = undefined
    rollout = undefined
  }

  return {
    event(event, read, owner) {
      if (control.stopped || (owner !== undefined && owner !== rollout)) return
      try {
        work.event(event)
      } catch (error) {
        warn(`the live view could not read a work event — ${messageFor(error)}`)
      }
      if (firstRead === undefined) children?.follow(work.listed())
      if (event.kind === "subagent") return
      if (event.kind === "tool-failed") {
        failedCalls.add(event.callId)
        failLate(event.callId)
        return
      }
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
    attachRollout(next, codexHome) {
      if (control.stopped) return () => undefined
      work.reset()
      hold.release()
      const read = hold.hold()
      forget()
      firstRead = read
      publisher.resetConversation()
      if (codexHome !== undefined) {
        const follow = options.followChild ?? followCodexChild
        children = new ChildFollowers((id) => {
          let heard = false
          return follow(id, {
            event: (event) => {
              heard = true
              childEvent(id, event)
            },
            hold: () => {
              if (firstRead !== read) return () => undefined
              const release = hold.hold()
              return () => {
                if (!heard) work.unheard(id, hostStarted)
                release()
              }
            },
            home: codexHome,
            warn,
          })
        })
      }
      rollout = next
      publisher.attachHistory(session, next)
      publisher.publishSources(framesSubject())
      return () => {
        if (rollout !== next) return
        children?.follow(work.listed())
        firstRead = undefined
        read()
      }
    },
    rebind(next) {
      if (control.stopped || next === session) return
      work.stop(now())
      hold.release()
      session = next
      publisher.reset()
      forget()
      publishSettings()
      work.reset()
      control.moved()
    },
    useConnection(next) {
      control.useConnection(next)
    },
    stop() {
      if (!control.stopped) {
        work.stop(now())
        hold.release()
      }
      children?.follow([])
      control.stop()
    },
  }
}
