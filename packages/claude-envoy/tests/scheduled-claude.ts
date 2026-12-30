import { afterEach } from "bun:test"
import { basename } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import {
  type Choice,
  createScheduler,
  type ScheduledProcess,
  type Scheduler,
} from "@legion/envoy-client/test/harness-scheduler"
import type { ListenerModel } from "@legion/envoy-client/test/listener-model"
import {
  createEnvoyClient,
  createInterestScope,
  type EnvoyClient,
  newClientInstanceID,
} from "@legion/envoy-client/transport"
import type { ChannelConnectionStatus, ChannelTopicSubscription } from "../src/channel-topics"
import type { ChannelSession, ChannelSessionOptions } from "../src/envoy-channel-server"
import type { SessionIdentity } from "../src/session-identity"
import { FakeNats, sessionOptions } from "./channel-session-harness"

export interface ClaudeProduct {
  readonly startChannelSession: (options: ChannelSessionOptions) => Promise<ChannelSession>
  readonly identity: (sessionID: string) => SessionIdentity
}

export interface RelayFrame {
  readonly subject: string
  readonly seq: number
  readonly raw: string
  readonly reply: string
  readonly storedAt?: string
}

export interface ClaudeProcess {
  readonly process: ScheduledProcess
  readonly connection: ScheduledNats
  readonly client: EnvoyClient
  readonly start: (
    stateDirectory: string,
    sessionID: string,
    extra?: Partial<ChannelSessionOptions>,
  ) => Promise<ChannelSession>
  readonly relay: (sessionID: string, frame: RelayFrame) => void
  readonly status: (type: ChannelConnectionStatus["type"]) => void
}

export interface ScheduledClaude {
  readonly scheduler: Scheduler
  readonly start: (name: string, options?: { readonly offset?: number }) => ClaudeProcess
  readonly kill: (process: ClaudeProcess) => void
}

function never<T>(): Promise<T> {
  return Promise.withResolvers<T>().promise
}

export function replayStateCommit(name: string, args: readonly unknown[]): string | undefined {
  if (name !== "rename") return undefined
  const file = basename(String(args[1]))
  return file.startsWith("replay-") ? `replay state ${file}` : undefined
}

export function choicesOf(
  process: string,
  ...kinds: readonly Choice["kind"][]
): (choice: Choice) => boolean {
  return (choice) => choice.process === process && kinds.includes(choice.kind)
}

export class ScheduledNats extends FakeNats {
  private frozen = false

  constructor(private readonly owner: ScheduledProcess) {
    super()
    owner.onKill(() => {
      this.frozen = true
    })
  }

  override subscribe(subject: string): ChannelTopicSubscription {
    const inner = super.subscribe(subject)
    const isFrozen = () => this.frozen
    return {
      unsubscribe: () => inner.unsubscribe(),
      async *[Symbol.asyncIterator]() {
        for await (const message of inner) {
          if (isFrozen()) await never<void>()
          yield message
        }
      },
    }
  }

  override flush(): Promise<void> {
    return this.frozen ? never<void>() : super.flush()
  }

  override publish(subject: string, data: Uint8Array): void {
    if (!this.frozen) super.publish(subject, data)
  }

  scheduledRelay(sessionID: string, frame: RelayFrame): void {
    this.owner.frame(
      deliverSubject(sessionID),
      `relay frame ${frame.seq} on ${frame.subject}`,
      () => this.emitRelay(sessionID, frame),
    )
  }

  scheduledStatus(type: ChannelConnectionStatus["type"]): void {
    this.owner.frame("status", `a ${type} status`, () => this.emitStatus(type))
  }
}

export function useScheduledClaude(): (
  listener: ListenerModel,
  options: { readonly seed: number; readonly product: ClaudeProduct },
) => ScheduledClaude {
  let current: Scheduler | undefined
  afterEach(() => {
    current?.uninstall()
    current = undefined
  })
  return (listener, { seed, product }) => {
    const scheduler = createScheduler({ seed, listener })
    current = scheduler
    const start: ScheduledClaude["start"] = (name, options = {}) => {
      const process = scheduler.start(name, options)
      const connection = new ScheduledNats(process)
      const client = createEnvoyClient({
        baseUrl: "http://listener",
        interestScope: createInterestScope(process.now),
        retryDraw: process.random,
        fetch: scheduler.fetchFor(process, async (input) => {
          const path = new URL(input instanceof Request ? input.url : String(input)).pathname
          return path.startsWith("/v1/roles/")
            ? Response.json({ error: "no holder" }, { status: 404 })
            : Response.json({})
        }),
      })
      const clientInstanceID = process.run(() => newClientInstanceID())
      return {
        process,
        connection,
        client,
        start: (stateDirectory, sessionID, extra = {}) =>
          process.run(() =>
            product.startChannelSession(
              sessionOptions(product.identity(sessionID), stateDirectory, {
                client,
                connection,
                clientInstanceID,
                scheduleRetry: (run, delayMs) =>
                  process.timer(run, delayMs, { source: "scheduleRetry" }).clear,
                ...extra,
              }),
            ),
          ),
        relay: (sessionID, frame) => connection.scheduledRelay(sessionID, frame),
        status: (type) => connection.scheduledStatus(type),
      }
    }
    return { scheduler, start, kill: ({ process }) => scheduler.kill(process) }
  }
}
