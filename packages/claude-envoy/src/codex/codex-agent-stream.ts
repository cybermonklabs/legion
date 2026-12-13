import {
  type AgentStreamControlMessage,
  agentStreamFramesSubject,
  comparableLines,
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import type { ChannelConnection } from "../channel-topics"
import { controlSubscription } from "../control-subscription"
import { messageIdsOf, withoutDispatchMarker } from "./codex-message-id"
import type { CodexTranscriptEvent } from "./codex-transcript"

/**
 * The Agents page's live view of a Codex session.
 *
 * The conversation comes from the session's transcript (`./codex-transcript`): what the person
 * typed, what the model wrote and its reasoning summaries, and each tool call with its output,
 * become messages on the publisher both other hosts use (`@legion/pi-shared/agent-stream`), which
 * turns them into the frames the page draws and publishes them only while a viewer watches. A
 * line the plugin's hook put into a running turn reaches the transcript as an instruction to the
 * model rather than a message of the conversation, so it is recorded here as the message it is
 * (`delivered`). The viewer's control subject is answered as the Claude Code and Oh My Pi
 * sessions answer it (`../agent-stream-runner`, `packages/pi-envoy`).
 */
export type CodexExpectedReceipt =
  | { readonly receipt: "legacy" }
  | { readonly receipt: "unwritten"; readonly confirmWrite: (row: string) => Promise<void> }

export interface CodexAgentStream {
  event(event: CodexTranscriptEvent): void
  /** Records a line the hook took into a running turn, as a message of the conversation, tagged
   *  with the Dispatch message it is where it is a person's own. */
  delivered(text: string, dispatchMessageId?: string): void
  /** Expects the user message a person's message is about to become through `codex queue`, so
   *  its row is tagged with the Dispatch message it is and the page shows it once. A `legacy`
   *  receipt is that tag alone; an `unwritten` one also confirms the Send's native write once its
   *  row is seen, at once where the row already was. A message has one expectation, which a later
   *  one replaces, except that a `legacy` tag never replaces an `unwritten` receipt. Returns the
   *  undo of this expectation, which withdraws it while it still waits (a `codex queue` that
   *  failed) and does nothing once it was met or replaced. */
  expect(text: string, dispatchMessageId: string, receipt: CodexExpectedReceipt): () => void
  hasWritten(messageId: string): boolean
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
  const publisher = new AgentStreamPublisher({
    now,
    publish: (subject, payload) => control.publish(subject, payload),
  })
  let model: string | undefined
  /** The last timestamp handed to a message: each gets one strictly past it, since the publisher
   *  keys an assistant message by its timestamp. */
  let allocated = 0
  const expected: ({
    key: string
    dispatchMessageId: string
  } & CodexExpectedReceipt)[] = []
  const toolNames = new Map<string, string>()
  const nativeByMessage = new Map<string, string>()

  const framesSubject = (): string => agentStreamFramesSubject(session)
  const at = (wanted: number): number => {
    allocated = Math.max(wanted, allocated + 1)
    return allocated
  }
  const record = (message: Record<string, unknown>, dispatchMessageId?: string): void => {
    publisher.record(framesSubject(), message, false, dispatchMessageId)
  }
  const confirm = (messageId: string, row: string): void => {
    nativeByMessage.set(messageId, row)
    const index = expected.findIndex((entry) => entry.dispatchMessageId === messageId)
    if (index < 0) return
    const [entry] = expected.splice(index, 1)
    if (entry?.receipt === "unwritten")
      void entry
        .confirmWrite(row)
        .catch((error: unknown) => warn(`could not confirm a Codex native write: ${String(error)}`))
  }
  const tagFor = (event: Extract<CodexTranscriptEvent, { kind: "user" }>): string | undefined => {
    const [messageId] = messageIdsOf(event)
    if (messageId !== undefined) {
      return messageId
    }
    // Equal text remains a legacy view-only tag. It must never confirm a modern reservation.
    const key = comparableLines(event.text).join("\n")
    const index = expected.findIndex((entry) => entry.receipt === "legacy" && entry.key === key)
    if (index < 0) return undefined
    return expected.splice(index, 1)[0]?.dispatchMessageId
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
      if ("id" in event) {
        for (const messageId of messageIdsOf(event)) confirm(messageId, event.id)
      }
      switch (event.kind) {
        case "native-user":
          return
        case "hook-context":
          return
        case "settings":
          if (event.model !== model) {
            model = event.model
            publishSettings()
          }
          return
        case "user":
          record(
            {
              content: [{ text: withoutDispatchMarker(event.text), type: "text" }],
              role: "user",
              tag: event.id,
              timestamp: at(event.at),
            },
            tagFor(event),
          )
          return
        case "assistant":
          record({
            content: [{ text: event.text, type: "text" }],
            ...(model === undefined ? {} : { model, provider: CODEX_PROVIDER }),
            role: "assistant",
            timestamp: at(event.at),
          })
          return
        case "reasoning":
          record({
            content: [{ thinking: event.text, type: "thinking" }],
            role: "assistant",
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
    delivered(text, dispatchMessageId) {
      if (control.stopped) return
      // A person's message the hook took never becomes a user row of the transcript, so the
      // tag kept for that row is dropped rather than left for a later message with the same words.
      if (dispatchMessageId !== undefined) {
        const index = expected.findIndex((entry) => entry.dispatchMessageId === dispatchMessageId)
        if (index >= 0 && expected[index]?.receipt === "legacy") expected.splice(index, 1)
      }
      record(
        { content: [{ text, type: "text" }], role: "user", timestamp: at(now()) },
        dispatchMessageId,
      )
    },
    expect(text, dispatchMessageId, receipt) {
      const known = nativeByMessage.get(dispatchMessageId)
      if (known !== undefined) {
        if (receipt.receipt === "unwritten")
          void receipt
            .confirmWrite(known)
            .catch((error: unknown) =>
              warn(`could not confirm a Codex native write: ${String(error)}`),
            )
        return () => undefined
      }
      const prior = expected.findIndex((entry) => entry.dispatchMessageId === dispatchMessageId)
      // The `codex queue` call's own tag (`codexTakes`) comes after the router's expectation of
      // the same Send, whose write receipt it must not drop.
      if (prior >= 0 && receipt.receipt === "legacy" && expected[prior]?.receipt === "unwritten") {
        return () => undefined
      }
      if (prior >= 0) expected.splice(prior, 1)
      const entry: (typeof expected)[number] = {
        dispatchMessageId,
        key: comparableLines(text).join("\n"),
        ...receipt,
      }
      expected.push(entry)
      while (expected.length > EXPECTED_MAX) {
        const removable = expected.findIndex((each) => each.receipt === "legacy")
        if (removable < 0) break
        expected.splice(removable, 1)
      }
      return () => {
        const index = expected.indexOf(entry)
        if (index >= 0) expected.splice(index, 1)
      }
    },
    hasWritten: (messageId) => nativeByMessage.has(messageId),
    rebind(next) {
      if (control.stopped || next === session) return
      session = next
      publisher.reset()
      expected.length = 0
      nativeByMessage.clear()
      toolNames.clear()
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
