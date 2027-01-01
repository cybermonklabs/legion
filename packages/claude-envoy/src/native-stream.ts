import { agentStreamControlSubject, agentStreamFramesSubject } from "@legion/contracts"
import type { SessionTransport } from "@legion/envoy-client/host/session-transport"
import { rememberBoundedEntry } from "./bounded-set"
import type { ChannelBrokerMessage, ChannelConnection } from "./channel-topics"

const OPEN_ORDERS_MAX = 256

const never = new Promise<never>(() => undefined)

export const NO_CONNECTION: ChannelConnection = {
  subscribe: () => ({
    unsubscribe: () => undefined,
    async *[Symbol.asyncIterator]() {},
  }),
  publish: () => undefined,
  flush: async () => undefined,
  isClosed: () => true,
  drain: async () => undefined,
  close: async () => undefined,
  async *status() {},
  closed: () => never,
}

export function nativeStreamConnection(
  sessionId: string,
  transport: Pick<SessionTransport, "onOrder" | "sendFrame">,
): ChannelConnection {
  const subject = agentStreamControlSubject(sessionId)
  const frames = agentStreamFramesSubject(sessionId)
  const answers = new Map<string, (answer: Uint8Array) => boolean>()
  const takers = new Set<(order: ChannelBrokerMessage) => void>()
  let orders = 0
  transport.onOrder((data, answer) => {
    if (takers.size === 0) return
    orders += 1
    const reply = `order.${orders}`
    if (answer !== undefined) rememberBoundedEntry(answers, reply, answer, OPEN_ORDERS_MAX)
    for (const take of takers) {
      take({ subject, data, ...(answer === undefined ? {} : { reply }) })
    }
  })
  return {
    ...NO_CONNECTION,
    carriesUnanswered: true,
    isClosed: () => false,
    publish(to, data = new Uint8Array()) {
      if (to === frames) {
        transport.sendFrame(data)
        return
      }
      const answer = answers.get(to)
      answers.delete(to)
      answer?.(data)
    },
    subscribe(asked) {
      if (asked !== subject) return NO_CONNECTION.subscribe(asked)
      const waiting: ChannelBrokerMessage[] = []
      let woken = Promise.withResolvers<void>()
      let isOver = false
      const take = (order: ChannelBrokerMessage): void => {
        waiting.push(order)
        woken.resolve()
      }
      takers.add(take)
      return {
        unsubscribe() {
          isOver = true
          takers.delete(take)
          woken.resolve()
        },
        async *[Symbol.asyncIterator]() {
          while (!isOver) {
            const order = waiting.shift()
            if (order !== undefined) {
              yield order
              continue
            }
            await woken.promise
            woken = Promise.withResolvers<void>()
          }
        },
      }
    },
  }
}
