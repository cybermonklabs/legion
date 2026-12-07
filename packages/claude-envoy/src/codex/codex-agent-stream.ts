import {
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
  comparableLines,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ChannelConnection } from "../channel-topics"
import { redactFields } from "../claude-transcript-events"
import { controlSubscription } from "../control-subscription"
import { attachmentNote, type CodexTranscriptEvent } from "./codex-transcript"

/**
 * The Agents page's live view of a Codex session.
 *
 * Every conversation row comes from the session's rollout (`./codex-transcript`), including
 * runtime context, hook deliveries, Envoy cards, other agents' words and Codex's own notes for a
 * local picture or sound it could not attach. Both a live read and a restart use the rollout's
 * identities and order. The shared publisher turns these rows into the version-1 frames the page
 * already draws, only while a viewer watches. The viewer's control subject is answered as the
 * Claude Code and Oh My Pi sessions answer it.
 */
export interface CodexAgentStream {
  event(event: CodexTranscriptEvent): void
  /** Expects the user message a person's message is about to become through `codex queue`, so
   *  its row is tagged with the Dispatch message it is and the page shows it once. */
  expect(text: string, dispatchMessageId: string): void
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

const EXPECTED_MAX = 16
/** Codex's models, as the page names a model: `provider/id`. */
const CODEX_PROVIDER = "openai"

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
  })
  let order = 0
  const publisher = new AgentStreamPublisher({
    now,
    nextOrder: () => ++order,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  let model: string | undefined
  /** Preserve rollout order even when two rows share a timestamp or a timestamp moves back. */
  let allocated = 0
  /** Every directory and workspace root the session has named, in the order first named: a path
   *  stays hidden after the session leaves it, as Claude Code's live view keeps a changed
   *  directory's old value. */
  const paths: string[] = []
  const learn = (values: readonly unknown[]): void => {
    for (const value of values) {
      if (typeof value === "string" && !paths.includes(value)) paths.push(value)
    }
  }
  const expected: { key: string; dispatchMessageId: string }[] = []
  const toolNames = new Map<string, string>()
  /** A person's message with an item shaped as Codex's note for a local file, and every event
   *  after it, held until the UserMessage that tells the note apart, so that each row keeps its
   *  place in the rollout. */
  let held:
    | {
        readonly message: Extract<CodexTranscriptEvent, { kind: "attachment-notes" }>
        readonly later: CodexTranscriptEvent[]
      }
    | undefined
  /** A turn's rows from its start until it writes anything else, held so that each is hidden with
   *  every path the turn names. Codex writes a turn's context before its `turn_context`
   *  (core/src/session/mod.rs:4340-4355), and a developer message, such as the permissions one
   *  that lists the writable roots, before the environment item that names them
   *  (core/src/context_manager/updates.rs:32-60, core/src/session/world_state.rs:161-241). */
  let opening: CodexTranscriptEvent[] | undefined

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const record = (message: Record<string, unknown>, dispatchMessageId?: string): void => {
    publisher.record(framesSubject(), message, false, dispatchMessageId)
  }
  const tagFor = (text: string): string | undefined => {
    const key = comparableLines(text).join("\n")
    const index = expected.findIndex((entry) => entry.key === key)
    if (index < 0) return undefined
    const [entry] = expected.splice(index, 1)
    return entry?.dispatchMessageId
  }
  const recordEvent = (event: Extract<CodexTranscriptEvent, { kind: "event" }>): void => {
    // A row outside a turn's opening, such as one of a world-state change Codex writes mid-turn
    // (core/src/session/mod.rs:3416-3448), may be the first to name a path; so may an opening row
    // of a turn that writes no `turn_context`.
    if (event.paths !== undefined) learn(event.paths)
    record({
      id: event.id,
      origin: event.origin,
      role: "event",
      timestamp: at(event.at),
      ...(event.content === undefined
        ? {}
        : { content: event.card ? event.content : redactFields(event.content, paths) }),
    })
  }

  const publishSettings = (): void => {
    if (model === undefined) {
      publisher.setSettings(framesSubject(), { reported: false })
      return
    }
    const id = `${CODEX_PROVIDER}/${model}`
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

  const apply = (event: CodexTranscriptEvent): void => {
    switch (event.kind) {
      case "paths":
        learn(event.values)
        return
      case "event":
        recordEvent(event)
        return
      case "settings":
        if (event.model !== model) {
          model = event.model
          publishSettings()
        }
        return
      case "user": {
        // A Dispatch message the hook delivered drops its `expect` entry, so a later terminal
        // message with the same words is not tagged with it.
        if (event.dispatchMessageId !== undefined) {
          const index = expected.findIndex(
            (entry) => entry.dispatchMessageId === event.dispatchMessageId,
          )
          if (index >= 0) expected.splice(index, 1)
        }
        record(
          {
            content: [{ text: event.text, type: "text" }],
            role: "user",
            streamId: event.id,
            timestamp: at(event.at),
          },
          event.dispatchMessageId ?? tagFor(event.text),
        )
        return
      }
      case "assistant":
        record({
          content: [{ text: event.text, type: "text" }],
          ...(model === undefined ? {} : { model, provider: CODEX_PROVIDER }),
          role: "assistant",
          streamId: event.id,
          timestamp: at(event.at),
        })
        return
      case "reasoning":
        record({
          content: [{ thinking: event.text, type: "thinking" }],
          role: "assistant",
          streamId: event.id,
          timestamp: at(event.at),
        })
        return
      case "tool-call": {
        toolNames.set(event.callId, event.name)
        let args: unknown = event.arguments
        try {
          args = JSON.parse(event.arguments)
        } catch {
          // Arguments that are not JSON are shown as the text they are.
        }
        record({
          content: [{ arguments: args, id: event.callId, name: event.name, type: "toolCall" }],
          role: "assistant",
          streamId: event.id,
          timestamp: at(event.at),
        })
        return
      }
      case "tool-result":
        record({
          content: [{ text: event.output, type: "text" }],
          role: "toolResult",
          timestamp: at(event.at),
          toolCallId: event.callId,
          toolName: toolNames.get(event.callId) ?? "tool",
        })
        return
      default:
        return
    }
  }
  /** Shows the held message's rows in item order, each candidate as Codex's note where the
   *  UserMessage `user` shows it is one and dropped where not or where no UserMessage came, then
   *  applies the events held after it in the order they came. */
  const release = (user: Extract<CodexTranscriptEvent, { kind: "user" }> | undefined): void => {
    if (held === undefined) return
    const { message, later } = held
    held = undefined
    for (const item of message.items) {
      if (item.kind !== "note") {
        apply(item)
        continue
      }
      const note = user === undefined ? undefined : attachmentNote(item, user)
      if (note === undefined) continue
      // The path's own place shows `[local path]` already; what Codex filled in may name it too.
      const filled = redactFields(note.filled, [...paths, note.path])
      record({
        content: `${note.opening}${filled}${note.closing}`,
        id: note.id,
        origin: "Codex context",
        role: "event",
        timestamp: at(message.at),
      })
    }
    for (const event of later) apply(event)
  }

  /** Applies `event` in its place in the rollout, the rows of a turn's opening once they are let
   *  go among them, holding a person's message that may hold Codex's note for a local file until
   *  its UserMessage (`held`). */
  const take = (event: CodexTranscriptEvent): void => {
    if (held !== undefined) {
      switch (event.kind) {
        case "user":
          release(event)
          break
        // A message's UserMessage follows it within its turn, before any newer message.
        case "turn-started":
        case "turn-ended":
        case "attachment-notes":
          release(undefined)
          break
        default:
          held.later.push(event)
          return
      }
    }
    if (event.kind === "attachment-notes") held = { later: [], message: event }
    else apply(event)
  }

  return {
    event(event) {
      if (control.stopped) return
      if (opening !== undefined) {
        if (event.kind === "event" || event.kind === "attachment-notes") {
          opening.push(event)
          return
        }
        const rows = opening
        opening = undefined
        // Each opening row is hidden with every path the turn names: its `turn_context`'s, and
        // those its context items name, for a turn that writes none.
        if (event.kind === "paths") learn(event.values)
        for (const row of rows)
          if (row.kind === "event" && row.paths !== undefined) learn(row.paths)
        for (const row of rows) take(row)
      }
      take(event)
      if (event.kind === "turn-started") opening = []
    },
    expect(text, dispatchMessageId) {
      expected.push({ dispatchMessageId, key: comparableLines(text).join("\n") })
      while (expected.length > EXPECTED_MAX) expected.shift()
    },
    rebind(next) {
      if (control.stopped || next === session) return
      session = next
      publisher.reset()
      expected.length = 0
      toolNames.clear()
      allocated = 0
      paths.length = 0
      held = undefined
      opening = undefined
      order = 0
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
