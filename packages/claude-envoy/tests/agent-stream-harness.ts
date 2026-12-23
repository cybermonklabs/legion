import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import {
  type AgentStreamOptions,
  type AgentStreamRunner,
  startAgentStream,
} from "../src/agent-stream-runner"
import type { ModLink } from "../src/mod-link"
import { FakeNats } from "./channel-session-harness"

export const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
export const CLEARED = "0c3b6f6e-0000-4000-8000-000000000002"

// Spelled out, not imported, so a change of the words a reader sees fails the rows that check it.
export const PANE_SENDER_NOT_RECORDED =
  "sender not recorded: Claude Code, Legion, a person, another session, Dispatch, a notice or a program the session runs"

export const PANE_SENDER_LEGION = "Legion"

export const MODEL_ROW = {
  isLocked: false,
  key: "model",
  kind: "choice",
  label: "Model",
  options: ["default", "sonnet", "opus"],
  provider: { plugin: "engine", tier: "core" },
  value: "Default (recommended)",
} as const

export async function settle(): Promise<void> {
  for (let pass = 0; pass < 50; pass += 1) await Promise.resolve()
}

interface LinkHarness {
  readonly link: ModLink
  readonly push: (...events: readonly ModEvent[]) => void
  readonly moveSession: (sessionId: string) => void
  readonly calls: ModCallName[]
  readonly close: () => void
  readonly setConnected: (next: boolean) => void
}

/** What the mod answers each of its calls with. */
export type ModAnswers = { readonly [N in ModCallName]?: ModCallResults[N] }

const ANSWERS: ModAnswers = {
  "command.list": [
    { description: "Compact the conversation", name: "compact", source: "builtin" },
    { description: "What Envoy knows", name: "claude-envoy:envoy", source: "plugin" },
  ],
  "config.list": [MODEL_ROW],
  "session.model": "claude-sonnet-5",
}

function fakeLink(answers: ModAnswers): LinkHarness {
  const queued: ModEvent[] = []
  const listeners: ((sessionId: string) => void)[] = []
  const connectedListeners: (() => void)[] = []
  const calls: ModCallName[] = []
  let waiter: PromiseWithResolvers<void> | undefined
  let ended = false
  let connected = true
  let sessionId: string | undefined = SESSION

  const events = (async function* (): AsyncGenerator<ModEvent> {
    for (;;) {
      const event = queued.shift()
      if (event !== undefined) {
        yield event
        continue
      }
      if (ended) return
      waiter = Promise.withResolvers<void>()
      await waiter.promise
    }
  })()

  const link: ModLink = {
    close: async () => {
      ended = true
      waiter?.resolve()
    },
    connected: () => connected && !ended,
    events,
    onSessionId: (listener) => void listeners.push(listener),
    onConnected: (listener) => void connectedListeners.push(listener),
    request: <N extends ModCallName>(
      call: N,
      _args: ModCallArguments[N],
    ): Promise<ModCallResults[N]> => {
      calls.push(call)
      const answer = answers[call]
      if (answer === undefined) return Promise.reject(new Error(`no answer for ${call}`))
      return Promise.resolve(answer)
    },
    sessionId: () => sessionId,
    socketPath: "/scratch/claude-envoy-test.sock",
  }

  return {
    calls,
    close: () => {
      ended = true
      waiter?.resolve()
    },
    link,
    moveSession: (next) => {
      sessionId = next
      for (const listener of listeners) listener(next)
      queued.push({ kind: "session-id", sessionId: next })
      waiter?.resolve()
    },
    push: (...events_) => {
      queued.push(...events_)
      waiter?.resolve()
    },
    setConnected: (next) => {
      const reconnected = next && !connected
      connected = next
      if (reconnected) for (const listener of connectedListeners) listener()
    },
  }
}

export interface Running {
  readonly nats: FakeNats
  readonly mod: LinkHarness
  readonly runner: AgentStreamRunner
  readonly warnings: string[]
  readonly observed: ModEvent[]
  readonly control: (session: string, body: unknown, reply?: string) => Promise<void>
  readonly answered: (reply: string) => AgentStreamReplay | AgentStreamHistoryPage | undefined
  readonly frames: (session: string) => AgentStreamFrame[]
}

const HELD_PAST_EVERY_ROW_MS = 60 * 60_000

export function running(
  admitted?: (session: string) => Promise<void>,
  sessionId = SESSION,
  options?: Partial<
    Pick<
      AgentStreamOptions,
      | "followsSessionId"
      | "heldRowMs"
      | "isPane"
      | "liveView"
      | "now"
      | "observe"
      | "paneCards"
      | "tagFor"
      | "transcript"
      | "turnStop"
    >
  >,
  answers: ModAnswers = ANSWERS,
): Running {
  const nats = new FakeNats()
  const mod = fakeLink(answers)
  const warnings: string[] = []
  const observed: ModEvent[] = []
  const runner = startAgentStream({
    connection: nats,
    followsSessionId: true,
    link: mod.link,
    sessionId,
    warn: (text) => void warnings.push(text),
    heldRowMs: HELD_PAST_EVERY_ROW_MS,
    ...(admitted === undefined ? {} : { admitted }),
    ...options,
    observe: (event) => {
      observed.push(event)
      options?.observe?.(event)
    },
  })
  return {
    answered: (reply) => {
      const sent = nats.published.filter((message) => message.subject === reply).at(-1)
      return sent === undefined
        ? undefined
        : (JSON.parse(new TextDecoder().decode(sent.data)) as
            | AgentStreamReplay
            | AgentStreamHistoryPage)
    },
    control: async (session, body, reply) => {
      nats.emit(agentStreamControlSubject(session), JSON.stringify(body), reply)
      await settle()
    },
    frames: (session) =>
      nats.published
        .filter((message) => message.subject === agentStreamFramesSubject(session))
        .map((message) => JSON.parse(new TextDecoder().decode(message.data)) as AgentStreamFrame),
    mod,
    nats,
    observed,
    runner,
    warnings,
  }
}

export const replayRequest = { type: "replay", v: AGENT_STREAM_PROTOCOL } as const
export const watchRequest = { type: "watch", v: AGENT_STREAM_PROTOCOL } as const

export function historyRequest(before: string) {
  return { before, type: "history", v: AGENT_STREAM_PROTOCOL } as const
}

export function conversationFrames(frames: readonly AgentStreamFrame[]) {
  return frames.filter(
    (frame): frame is Extract<AgentStreamFrame, { kind: "message" }> => frame.kind === "message",
  )
}

export function prompt(uuid: string, text: string): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "prompt",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid,
  }
}

export function taskNotificationText(
  id: string,
  outputFile: string,
  summary: string | undefined,
  after = "",
): string {
  return [
    "<task-notification>",
    `<task-id>${id}</task-id>`,
    `<output-file>${outputFile}</output-file>`,
    "<status>completed</status>",
    ...(summary === undefined ? [] : [`<summary>${summary}</summary>`]),
    `</task-notification>${after}`,
  ].join("\n")
}
