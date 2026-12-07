import {
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
  comparableLines,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ChannelConnection } from "../channel-topics"
import { redactFields } from "../claude-transcript-events"
import { controlSubscription } from "../control-subscription"
import type { CodexTranscriptEvent } from "./codex-transcript"

/**
 * The Agents page's live view of a Codex session.
 *
 * Every conversation row comes from the session's rollout (`./codex-transcript`), including
 * runtime context, hook deliveries, Envoy cards and other agents' words. Both a live read and a
 * restart use the rollout's identities and order. The shared publisher turns these rows into the
 * version-1 frames the page already draws, only while a viewer watches. The viewer's control
 * subject is answered as the Claude Code and Oh My Pi sessions answer it.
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
  let paths: readonly unknown[] = []
  const expected: { key: string; dispatchMessageId: string }[] = []
  const toolNames = new Map<string, string>()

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

  return {
    event(event) {
      if (control.stopped) return
      switch (event.kind) {
        case "paths":
          paths = event.values
          return
        case "event":
          record({
            id: event.id,
            origin: event.origin,
            role: "event",
            timestamp: at(event.at),
            ...(event.content === undefined
              ? {}
              : {
                  content: event.card ? event.content : redactFields(event.content, paths),
                }),
          })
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
      paths = []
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
