import { afterEach, jest, test } from "bun:test"
import { randomBytes } from "node:crypto"
import { appendFile, mkdir } from "node:fs/promises"
import { join } from "node:path"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import type { EnvoyClient, Interest } from "@legion/envoy-client/transport"
import { wallNow } from "@legion/test-fixtures/deadline"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import { until, settled as waitSettled } from "@legion/test-fixtures/wait"
import { errors } from "@nats-io/nats-core"
import { claudeMailHarness } from "../src/claude-mail-harness"
import type {
  ChannelBrokerMessage,
  ChannelConnection,
  ChannelConnectionStatus,
  ChannelTopicSubscription,
} from "../src/channel-topics"
import type {
  ChannelDelivery,
  ChannelNotification,
  ChannelNotifier,
  ChannelSessionOptions,
} from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import type { SessionIdentity } from "../src/session-identity"
import { StandInEnvoy } from "./stand-in-envoy"

export const openDelivery = {
  isOpen: () => true,
  started: () => undefined,
  replyOnClose: () => undefined,
} satisfies Parameters<ChannelDelivery["enqueue"]>[1]

interface Queue {
  readonly subject: string
  readonly messages: ChannelBrokerMessage[]
  waiter: PromiseWithResolvers<ChannelBrokerMessage | null> | undefined
  closed: boolean
  failed: Error | undefined
  refusal: Error | undefined
}

export function connectionClosedError(): Error {
  return new errors.ClosedConnectionError()
}

export class FakeNats implements ChannelConnection {
  readonly published: Array<{ readonly subject: string; readonly data: Uint8Array }> = []
  readonly order: string[] = []
  readonly unsubscribed: string[] = []
  readonly subscriptions = new Map<string, Queue>()
  private readonly live = new Set<Queue>()
  closedForGood = false
  private readonly statuses: ChannelConnectionStatus[] = []
  private statusWaiter: PromiseWithResolvers<void> | undefined
  private readonly ended = Promise.withResolvers<Error | undefined>()

  constructor(readonly calls: string[] = []) {}

  subscribes = 0

  subscribe(subject: string): ChannelTopicSubscription {
    this.calls.push(`nats.subscribe ${subject}`)
    this.subscribes += 1
    if (this.closedForGood) throw connectionClosedError()
    const queue: Queue = {
      subject,
      messages: [],
      waiter: undefined,
      closed: false,
      failed: undefined,
      refusal: this.refused.get(subject),
    }
    this.subscriptions.set(subject, queue)
    this.live.add(queue)
    return {
      unsubscribe: () => {
        this.calls.push(`nats.unsubscribe ${subject}`)
        this.unsubscribed.push(subject)
        this.subscriptions.delete(subject)
        this.live.delete(queue)
        queue.closed = true
        queue.waiter?.resolve(null)
      },
      async *[Symbol.asyncIterator]() {
        for (;;) {
          if (queue.failed !== undefined) throw queue.failed
          if (queue.closed) return
          const message = queue.messages.shift()
          if (message !== undefined) {
            yield message
            continue
          }
          const waiter = Promise.withResolvers<ChannelBrokerMessage | null>()
          queue.waiter = waiter
          const next = await waiter.promise
          queue.waiter = undefined
          if (queue.failed !== undefined) throw queue.failed
          if (next === null) return
          yield next
        }
      },
    }
  }

  publish(subject: string, data: Uint8Array): void {
    if (this.closedForGood) throw connectionClosedError()
    this.order.push("publish")
    this.published.push({ subject, data })
    const body = new TextDecoder().decode(data)
    if (body !== "done" && body !== "nak") return
    for (const waiter of this.settledWaiters.filter((one) => one.subject === subject)) {
      this.settledWaiters.splice(this.settledWaiters.indexOf(waiter), 1)
      waiter.resolve(body)
    }
  }

  private readonly settledWaiters: Array<{
    readonly subject: string
    readonly resolve: (body: string) => void
  }> = []

  settled(subject: string): Promise<string> {
    const ended = this.repliesOn(subject).find((body) => body === "done" || body === "nak")
    if (ended !== undefined) return Promise.resolve(ended)
    const waiter = Promise.withResolvers<string>()
    this.settledWaiters.push({ subject, resolve: waiter.resolve })
    waitSettled(`the relay frame on ${subject} to end in done or nak`, waiter.promise).catch(
      waiter.reject,
    )
    return waiter.promise
  }

  failSubscription(subject: string, error: Error): void {
    const queue = this.subscriptions.get(subject)
    if (queue === undefined) throw new Error(`no subscription for ${subject}`)
    this.end(queue, error)
  }

  private end(queue: Queue, error: Error): void {
    this.closeQueue(queue)
    this.endIterator(queue, error)
  }

  private closeQueue(queue: Queue): void {
    if (this.subscriptions.get(queue.subject) === queue) this.subscriptions.delete(queue.subject)
    this.live.delete(queue)
  }

  private endIterator(queue: Queue, error: Error): void {
    queue.refusal = undefined
    queue.failed = error
    queue.waiter?.resolve(null)
  }

  private readonly refused = new Map<string, Error>()

  refuse(subject: string, error: Error | undefined): void {
    if (error === undefined) this.refused.delete(subject)
    else this.refused.set(subject, error)
  }

  deliverRefusals(): void {
    for (const queue of [...this.subscriptions.values()]) {
      if (queue.refusal !== undefined) this.end(queue, queue.refusal)
    }
  }

  liveSubscriptions(subject: string): number {
    return [...this.live].filter((queue) => queue.subject === subject).length
  }

  stallFlush = false
  failFlushes = 0
  flushes = 0

  flush(): Promise<void> {
    this.flushes += 1
    if (this.closedForGood) return Promise.reject(connectionClosedError())
    if (this.failFlushes > 0) {
      this.failFlushes -= 1
      return Promise.reject(new errors.RequestError("connection disconnected"))
    }
    if (this.stallFlush) return new Promise<void>(() => undefined)
    const refused = [...this.subscriptions.values()].filter((queue) => queue.refusal !== undefined)
    for (const queue of refused) this.closeQueue(queue)
    if (refused.length > 0) {
      setImmediate(() => {
        for (const queue of refused) {
          if (queue.refusal !== undefined) this.endIterator(queue, queue.refusal)
        }
      })
    }
    return Promise.resolve()
  }

  isClosed(): boolean {
    return this.closedForGood
  }

  drain(): Promise<void> {
    return this.close()
  }

  close(): Promise<void> {
    return this.closeForGood()
  }

  closeForGood(error?: Error): Promise<void> {
    if (this.closedForGood) return Promise.resolve()
    this.closedForGood = true
    for (const queue of this.live) {
      queue.closed = true
      queue.waiter?.resolve(null)
    }
    this.subscriptions.clear()
    this.live.clear()
    this.ended.resolve(error)
    this.statusWaiter?.resolve()
    return Promise.resolve()
  }

  closed(): Promise<Error | undefined> {
    return this.ended.promise
  }

  emitStatus(type: ChannelConnectionStatus["type"]): void {
    this.statuses.push({ type })
    this.statusWaiter?.resolve()
  }

  async *status(): AsyncIterable<ChannelConnectionStatus> {
    while (!this.closedForGood) {
      const next = this.statuses.shift()
      if (next !== undefined) {
        yield next
        continue
      }
      this.statusWaiter = Promise.withResolvers<void>()
      await this.statusWaiter.promise
    }
  }

  emit(subject: string, raw: string, reply?: string): void {
    this.emitOn(subject, subject, raw, reply)
  }

  emitOn(pattern: string, subject: string, raw: string, reply?: string): void {
    this.enqueue(pattern, {
      subject,
      data: new TextEncoder().encode(raw),
      ...(reply === undefined ? {} : { reply }),
    })
  }

  private enqueue(subject: string, message: ChannelBrokerMessage): void {
    const queue = this.subscriptions.get(subject)
    if (queue === undefined) throw new Error(`no subscription for ${subject}`)
    this.deliver(queue, message)
  }

  private deliver(queue: Queue, message: ChannelBrokerMessage): void {
    if (queue.waiter === undefined) {
      queue.messages.push(message)
      return
    }
    const waiter = queue.waiter
    queue.waiter = undefined
    waiter.resolve(message)
  }

  repliesOn(subject: string): string[] {
    return this.published
      .filter((entry) => entry.subject === subject)
      .map((entry) => new TextDecoder().decode(entry.data))
  }
}

export class FakeNotifier implements ChannelNotifier {
  readonly notifications: ChannelNotification[] = []

  constructor(readonly order: string[] = []) {}

  notification(notification: ChannelNotification): Promise<void> {
    this.order.push("notification")
    this.notifications.push(notification)
    return Promise.resolve()
  }
}

export function heldNotifier() {
  const written: ChannelNotification[] = []
  const pending: PromiseWithResolvers<void>[] = []
  const notifier: ChannelNotifier = {
    notification(notification) {
      written.push(notification)
      const held = Promise.withResolvers<void>()
      pending.push(held)
      return held.promise
    },
  }
  return { notifier, written, pending }
}

export type FakeClient = Pick<EnvoyClient, "getRole" | "getInterest">

export function settled(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>()
  setImmediate(resolve)
  return promise
}

export async function waitFor(
  condition: () => Promise<boolean>,
  what: string,
  state?: () => string,
): Promise<void> {
  try {
    await until(what, condition)
  } catch (error) {
    if (state === undefined) throw error
    throw new Error(`${error instanceof Error ? error.message : String(error)} (${state()})`, {
      cause: error,
    })
  }
}

export function settledWithState<T>(
  what: string,
  promise: Promise<T>,
  state: () => string,
): Promise<T> {
  return waitSettled(what, promise).catch((error: unknown) => {
    throw new Error(`${String(error)}; ${state()}`, { cause: error })
  })
}

const hostWrites = new Set<Promise<void>>()

export function useScratchState(): TemporaryDirectoryMaker {
  afterEach(async () => {
    await Promise.allSettled(hostWrites)
  })
  return temporaryDirectories("claude-envoy-state")
}

export function storeCalls() {
  let open = 0
  const during = async <T>(call: Promise<T>): Promise<T> => {
    open += 1
    try {
      return await call
    } finally {
      open -= 1
    }
  }
  return {
    areOver: () => open === 0,
    during,
    passTime(ms: number): () => void {
      let last = wallNow()
      return () => {
        const now = wallNow()
        if (open === 0) {
          last = now
          if (ms > 0) jest.advanceTimersByTime(ms)
          return
        }
        const gone = Math.floor(now - last)
        if (gone < 1) return
        last += gone
        jest.advanceTimersByTime(gone)
      }
    },
    of<Records extends object>(records: Records): Records {
      const watched = Object.entries(records).map(([name, member]) => [
        name,
        typeof member === "function" ? (...args: unknown[]) => during(member(...args)) : member,
      ])
      return { ...records, ...Object.fromEntries(watched) }
    },
  }
}

export function shellQuote(path: string): string {
  return `'${path.replaceAll("'", "'\\''")}'`
}

export function noInterest(sessionID = "ses_claude"): Interest {
  return {
    session_id: sessionID,
    machine_id: "devbox",
    dir: "/tmp",
    topics: [`notifications.agent.${sessionID}`],
  }
}

export function recordingClient(calls: string[], overrides: Partial<FakeClient> = {}): FakeClient {
  return {
    getRole: async (role) => ({ role, holder: "ses_claude", last_seen: 1, state: "live" }),
    getInterest: async (sessionID) => {
      calls.push("getInterest")
      return noInterest(sessionID)
    },
    ...overrides,
  }
}

export const noMod = () =>
  modSession({
    link: {
      connected: () => false,
      request: () => Promise.reject(new Error("no mod runs in this test")),
    },
    warn: () => undefined,
  })

function baseOptions(identity: SessionIdentity, stateDirectory: string) {
  return {
    identity,
    notifier: new FakeNotifier(),
    native: new StandInEnvoy().options(claudeMailHarness(noMod())),
    client: recordingClient([]),
    heartbeatMs: 60_000,
    configFile: sessionConfigFile("claude", process.env),
    stateDirectory,
    clientInstanceID: randomBytes(16).toString("hex"),
    pluginName: "@sjawhar/claude-envoy",
    pluginVersion: "source",
  }
}

function writesRows(
  notifier: ChannelNotifier,
  identity: SessionIdentity,
  configDir: string,
): ChannelNotifier {
  return {
    async notification(notification, deliveryKey) {
      const sessionId = identity.id
      const outcome = (await notifier.notification(notification, deliveryKey)) ?? "taken"
      if (outcome !== "taken" || notification.status === true) return outcome
      const project = join(configDir, "projects", "workspace")
      const row = {
        type: "user",
        sessionId,
        uuid: notification.inputUuid ?? crypto.randomUUID(),
        message: { role: "user", content: notification.content },
      }
      const write = (async () => {
        await mkdir(project, { recursive: true })
        await appendFile(join(project, `${sessionId}.jsonl`), `${JSON.stringify(row)}\n`)
      })()
      hostWrites.add(write)
      try {
        await write
      } finally {
        hostWrites.delete(write)
      }
      return outcome
    },
  }
}

export function sessionOptions(
  identity: SessionIdentity,
  stateDirectory: string,
  extra: Partial<ChannelSessionOptions> = {},
): ChannelSessionOptions {
  const options = { ...baseOptions(identity, stateDirectory), ...extra }
  if (options.hostRecords !== undefined) return { ...options, hostRecords: options.hostRecords }
  return {
    ...options,
    notifier: writesRows(options.notifier, identity, stateDirectory),
    hostRecords: { configDir: stateDirectory, requiresKeeper: false },
  }
}

export const directSubject = "notifications.agent.ses_claude"
export const deliveryRaw = JSON.stringify({
  event_id: "evt-42",
  dedupe_key: "delivery-42",
  source: "agent",
  source_session: "ses_sender",
  topic: directSubject,
  issued_at: 1_760_000_000_000,
  urgency: "high",
  payload_summary: "Use the channel",
})
