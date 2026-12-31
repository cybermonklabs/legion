import { type DedupeIdentity, DedupeIdentitySchema } from "@legion/envoy-client/delivery"
import { natsFailureReason } from "@legion/envoy-client/errors"
import type {
  InboundConnection,
  InboundMessage,
  InboundStatus,
  InboundSubscription,
} from "@legion/envoy-client/inbound-connection"
import { expandSubscriptionTopics } from "@legion/envoy-client/transport"
import { z } from "zod"

export type ChannelBrokerMessage = InboundMessage

export type ChannelTopicSubscription = InboundSubscription

export type ChannelConnectionStatus = InboundStatus

export interface ChannelConnection extends InboundConnection {
  readonly carriesUnanswered?: true
}

export interface ChannelTopics {
  follow(topic: string): void
  unfollow(topics: readonly string[], named?: "widened" | "exact"): void
  topics(): readonly string[]
  isClosed(): boolean
  close(): Promise<void>
}

export interface ChannelTopicsOptions {
  readonly drainTimeoutMs?: number
}

const DeliveryIdentity = DedupeIdentitySchema.extend({
  event_id: DedupeIdentitySchema.shape.event_id.catch(undefined),
  dedupe_key: DedupeIdentitySchema.shape.dedupe_key.catch(undefined),
  source: DedupeIdentitySchema.shape.source.catch(undefined),
  source_event_id: DedupeIdentitySchema.shape.source_event_id.catch(undefined),
  topic: z.string().min(1).optional().catch(undefined),
})

const DEFAULT_DRAIN_TIMEOUT_MS = 1_000

export function deliveryIdentity(raw: string): z.infer<typeof DeliveryIdentity> | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return undefined
  }
  const identity = DeliveryIdentity.safeParse(parsed)
  return identity.success ? identity.data : undefined
}

export function relayDeliveryKey(
  identity: DedupeIdentity | undefined,
  subject: string,
): string | undefined {
  const key = identity?.dedupe_key
  return key !== undefined && identity?.source === "program"
    ? `envoy.program.${subject} ${key}`
    : key
}

function report(what: string, error: unknown): void {
  process.stderr.write(`envoy-channel: ${what} — ${natsFailureReason(error)}\n`)
}

export function createChannelTopics(
  connection: () => ChannelConnection,
  options: ChannelTopicsOptions = {},
): ChannelTopics {
  const following = new Set<string>()
  const drainTimeoutMs = options.drainTimeoutMs ?? DEFAULT_DRAIN_TIMEOUT_MS

  return {
    follow(topic) {
      for (const subject of expandSubscriptionTopics([topic])) following.add(subject)
    },
    unfollow(topics, named = "widened") {
      if (topics.length === 0) {
        following.clear()
        return
      }
      const subjects = named === "exact" ? topics : expandSubscriptionTopics(topics)
      for (const subject of subjects) following.delete(subject)
    },
    topics() {
      return [...following]
    },
    isClosed() {
      return connection().isClosed()
    },
    async close() {
      following.clear()
      const held = connection()
      if (held.isClosed()) return
      const timeout = Promise.withResolvers<void>()
      const timer = setTimeout(timeout.resolve, drainTimeoutMs)
      try {
        await Promise.race([held.drain(), timeout.promise])
      } catch (error) {
        report("draining the broker connection failed", error)
      }
      clearTimeout(timer)
      if (held.isClosed()) return
      try {
        await held.close()
      } catch (error) {
        report("closing the broker connection failed", error)
      }
    },
  }
}
