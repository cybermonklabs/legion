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
 */
export interface CodexAgentStream {
  /** Takes the session's next event, in rollout order, with where the rollout's reader read it
   *  (`read`), which a history page reads the row's words from again. An event that names a
   *  Dispatch message by its marker (`messageIdsOf`) confirms that message's write; a
   *  `native-user` or `hook-context` event does only that (`receiptEvents`). */
  event(event: CodexTranscriptEvent, read?: RolloutRead): void
  /** Expects the native write of a person's Send: an `unwritten` receipt confirms it once a row
   *  names the Send's Dispatch message by its marker, at once where such a row already was. A
   *  `legacy` receipt is a tag alone, which the inbox's record of the delivery already gives the
   *  row (`transcriptReader`), so it keeps nothing. A message has one expectation, which a later
   *  one replaces. Returns the undo of this expectation, which withdraws it while it still waits
   *  (a `codex queue` that failed) and does nothing once it was met or replaced. */
  expect(text: string, dispatchMessageId: string, receipt: CodexExpectedReceipt): () => void
  /** Whether a row of this session named the Dispatch message `messageId` by its marker. */
  hasWritten(messageId: string): boolean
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

/** What a row shows: an event of the rollout, or Codex's note for a local file that the
 *  UserMessage after it told apart (`attachmentNote`). */
export type CodexRowEvent =
  | CodexRowTranscriptEvent
  | { readonly kind: "note"; readonly note: CodexAttachmentNote }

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

/**
 * The row `event` draws at `timestamp`, its place, with what the session knew then (`context`),
 * and for a tool result the tool its call named (`toolName`). This is the one projection of a
 * rollout's rows: the live view records what it gives, and a history page draws a row again with
 * it from the row's line and what the live view kept (`./codex-history`).
 */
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
      } catch {
        // Arguments that are not JSON are shown as the text they are.
      }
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

/** An event of the rollout, with where the rollout's reader read it. */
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
  /** The `unwritten` receipts still waiting for a row of their Send. */
  const expected: {
    readonly dispatchMessageId: string
    readonly confirmWrite: (row: string) => Promise<void>
  }[] = []
  /** The latest row that named each Dispatch message of this session by its marker. */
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
        // A row outside a turn's opening, such as one of a world-state change Codex writes
        // mid-turn (core/src/session/mod.rs:3416-3448), may be the first to name a path; so may
        // an opening row of a turn that writes no `turn_context`.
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

  /** Forgets the conversation drawn so far: its places, the paths and tools it named, the rows it
   *  holds and the rollout it was drawn from. */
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
      // Every row of the rollout comes through the ring, from its first line on, so a row is
      // outside the ring only once the ring evicted it, which the publisher keeps track of.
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
