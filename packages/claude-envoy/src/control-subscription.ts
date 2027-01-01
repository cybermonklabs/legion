import {
  type AgentStreamControlMessage,
  type AgentStreamHistoryRequest,
  type AgentStreamInterrupt,
  type AgentStreamInterruptAnswer,
  agentStreamControlSubject,
  parseAgentStreamHistoryRequest,
  parseAgentStreamInterrupt,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { type NativeClock, wallClock } from "@legion/envoy-client/native/clock"
import type { ChannelConnection, ChannelTopicSubscription } from "./channel-topics"

const encoder = new TextEncoder()
const decoder = new TextDecoder()

const RESUBSCRIBE_MS = 1_000

export interface ControlSubscriptionOptions {
  readonly connection: ChannelConnection
  readonly session: () => string
  readonly admitted?: (session: string) => Promise<void>
  readonly clock?: NativeClock
  readonly liveView?: boolean
  readonly warn: (text: string) => void
  readonly answer: (
    request: AgentStreamControlMessage,
    replying: boolean,
    forSession: string,
  ) => string | undefined | Promise<string | undefined>
  readonly answered?: (forSession: string) => void
  readonly history?: (
    request: AgentStreamHistoryRequest,
    forSession: string,
  ) => Promise<string | undefined>
  readonly interrupt?: (request: AgentStreamInterrupt) => Promise<AgentStreamInterruptAnswer>
}

export interface ControlSubscription {
  readonly stopped: boolean
  publish(subject: string, payload: string): void
  start(): void
  moved(): void
  useConnection(connection: ChannelConnection): void
  stop(): void
}

export function controlSubscription(options: ControlSubscriptionOptions): ControlSubscription {
  const clock = options.clock ?? wallClock
  let connection = options.connection
  let subscription: ChannelTopicSubscription | undefined
  let cancelRetry: (() => void) | undefined
  let stopped = false
  let sessionEpoch = 0

  const cancelResubscribe = (): void => {
    cancelRetry?.()
    cancelRetry = undefined
  }

  const publish = (subject: string, payload: string): void => {
    if (!stopped && !connection.isClosed()) connection.publish(subject, encoder.encode(payload))
  }
  const warnControl = (error: unknown): void => {
    options.warn(`a live view control message failed — ${messageFor(error)}`)
  }

  const pump = async (
    taken: ChannelTopicSubscription,
    forSession: string,
    on: ChannelConnection,
  ): Promise<void> => {
    const current = (): boolean =>
      !stopped && subscription === taken && connection === on && options.session() === forSession
    const send = (reply: string, answer: string | undefined, answered?: () => void): void => {
      if (answer !== undefined && current() && !on.isClosed()) {
        on.publish(reply, encoder.encode(answer))
        answered?.()
      }
    }
    try {
      for await (const message of taken) {
        if (!current() || on.isClosed()) break
        try {
          const parsed: unknown = JSON.parse(decoder.decode(message.data))
          if (typeof parsed !== "object" || parsed === null) continue
          const request = parsed as AgentStreamControlMessage | AgentStreamInterrupt
          const reply = message.reply
          if (request.type === "interrupt") {
            if (options.interrupt === undefined || reply === undefined || reply === "") continue
            const interrupt = parseAgentStreamInterrupt(parsed)
            if (interrupt === null) continue
            const epoch = sessionEpoch
            void options
              .interrupt(interrupt)
              .then((answer) => {
                if (sessionEpoch === epoch) publish(reply, JSON.stringify(answer))
              })
              .catch(warnControl)
            continue
          }
          if (options.history !== undefined && reply !== undefined && reply !== "") {
            const history = parseAgentStreamHistoryRequest(parsed)
            if (history !== null) {
              void options
                .history(history, forSession)
                .then((answer) => send(reply, answer))
                .catch(warnControl)
              continue
            }
          }
          if (request.type !== "replay" && request.type !== "watch") continue
          const answer = options.answer(request, reply !== undefined, forSession)
          if (reply === undefined || answer === undefined) continue
          const answered = (): void => options.answered?.(forSession)
          if (typeof answer === "string") send(reply, answer, answered)
          else void answer.then((value) => send(reply, value, answered)).catch(warnControl)
        } catch (error) {
          warnControl(error)
        }
      }
    } catch {}
    if (stopped || subscription !== taken || options.session() !== forSession) return
    subscription = undefined
    cancelRetry = clock.setTimer(
      RESUBSCRIBE_MS,
      () => {
        cancelRetry = undefined
        if (stopped || options.session() !== forSession || subscription !== undefined) return
        subscribeWhenAdmitted(forSession)
      },
      { keepsAlive: false, name: "control resubscribe", owner: `control:${forSession}` },
    )
  }

  function subscribe(): void {
    if (stopped || options.liveView === false || connection.isClosed()) return
    cancelResubscribe()
    subscription?.unsubscribe()
    const forSession = options.session()
    const taken = connection.subscribe(agentStreamControlSubject(forSession))
    subscription = taken
    void pump(taken, forSession, connection)
  }

  function subscribeWhenAdmitted(forSession: string): void {
    const admitted = options.admitted?.(forSession)
    if (admitted === undefined) {
      subscribe()
      return
    }
    void admitted.then(() => {
      if (!stopped && options.session() === forSession && subscription === undefined) subscribe()
    })
  }

  return {
    get stopped(): boolean {
      return stopped
    },
    publish,
    start(): void {
      subscribeWhenAdmitted(options.session())
    },
    moved(): void {
      sessionEpoch += 1
      cancelResubscribe()
      subscription?.unsubscribe()
      subscription = undefined
      subscribeWhenAdmitted(options.session())
    },
    useConnection(next: ChannelConnection): void {
      connection = next
      if (stopped) return
      cancelResubscribe()
      subscription?.unsubscribe()
      subscription = undefined
      subscribeWhenAdmitted(options.session())
    },
    stop(): void {
      if (stopped) return
      stopped = true
      cancelResubscribe()
      subscription?.unsubscribe()
      subscription = undefined
    },
  }
}
