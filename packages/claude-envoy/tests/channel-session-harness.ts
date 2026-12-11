/**
 * The fakes every channel-session test file drives `startChannelSession` with: a
 * NATS connection, an MCP notifier, an Envoy listener client that records its
 * calls, and the scratch state directory and session options that bind them.
 * Shared so the session's concerns can live in their own files
 * (`envoy-channel-server`, `envoy-channel-handoff`, `envoy-channel-registry`) as
 * the rest of this package's tests do, rather than one file per entry point.
 */
import { randomBytes } from "node:crypto"
import { mkdir, mkdtemp, realpath } from "node:fs/promises"
import { tmpdir } from "node:os"
import { isAbsolute, join, relative, sep } from "node:path"
import type { DeliveryCapability } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { RelayHeader } from "@legion/envoy-client/relay-frame"
import { sessionConfigFile } from "@legion/envoy-client/session-settings"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import type { EnvoyClient, SubscribeResult } from "@legion/envoy-client/transport"
import {
  type TemporaryDirectoryMaker,
  temporaryDirectories,
} from "@legion/test-fixtures/temporary-directories"
import type { ModEvent } from "../hooks/mod-protocol"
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
import type { SessionIdentity } from "../src/session-identity"

/** Direct queue tests have no relay to close. */
export const openDelivery = {
  isOpen: () => true,
  started: () => undefined,
  replyOnClose: () => undefined,
} satisfies Parameters<ChannelDelivery["enqueue"]>[1]

type DeliveryLifetime = Parameters<ChannelDelivery["enqueue"]>[1]

/** A relay a direct queue test closes: open until `close()`. */
export interface ClosableDelivery {
  readonly lifetime: DeliveryLifetime
  /** Closes the relay, so `lifetime.isOpen()` answers false from then on. */
  close(): void
  /** The reply a frame on this relay registered to settle when it closes (`replyOnClose`),
   *  undefined until one did. */
  readonly closeReply: Parameters<DeliveryLifetime["replyOnClose"]>[0] | undefined
}

export function closableDelivery(): ClosableDelivery {
  let open = true
  let closeReply: ClosableDelivery["closeReply"]
  return {
    lifetime: {
      isOpen: () => open,
      started: () => undefined,
      replyOnClose: (reply) => {
        closeReply = reply
      },
    },
    close: () => {
      open = false
    },
    get closeReply() {
      return closeReply
    },
  }
}

interface Queue {
  readonly subject: string
  readonly messages: ChannelBrokerMessage[]
  waiter: PromiseWithResolvers<ChannelBrokerMessage | null> | undefined
  closed: boolean
  failed: Error | undefined
  refusal: Error | undefined
}

/** nats.js's error for a call on a connection closed for good, as `natsFailureReason` reads it. */
export function connectionClosedError(): Error {
  return Object.assign(new Error("CONNECTION_CLOSED"), {
    name: "NatsError",
    code: "CONNECTION_CLOSED",
  })
}

export class FakeNats implements ChannelConnection {
  readonly published: Array<{ readonly subject: string; readonly data: Uint8Array }> = []
  readonly order: string[] = []
  readonly unsubscribed: string[] = []
  readonly subscriptions = new Map<string, Queue>()
  /** Every subscription neither unsubscribed nor ended, whichever subscribe of a subject made it:
   *  a second subscribe to a subject keys over the first in `subscriptions`, as nats.js keeps
   *  both, so a subscription the session left behind still counts here. */
  private readonly live = new Set<Queue>()
  closedForGood = false
  private readonly statuses: ChannelConnectionStatus[] = []
  private statusWaiter: PromiseWithResolvers<void> | undefined
  private readonly ended = Promise.withResolvers<Error | undefined>()

  constructor(readonly calls: string[] = []) {}

  subscribes = 0

  /** Throws on a connection closed for good, as nats.js does. */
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

  /** Throws on a connection closed for good, as nats.js does. */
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

  /** Settles with the answer that ends the relay frame whose inbox is `subject` (`done` or
   *  `nak`), when the channel publishes it, or at once if it already has. The channel answers a
   *  frame only after it is through with it (a rejected frame's reply posted, a card written), so
   *  a row reads what the channel did with the frame from this event, not after a wait. */
  settled(subject: string): Promise<string> {
    const ended = this.repliesOn(subject).find((body) => body === "done" || body === "nak")
    if (ended !== undefined) return Promise.resolve(ended)
    const waiter = Promise.withResolvers<string>()
    this.settledWaiters.push({ subject, resolve: waiter.resolve })
    return waiter.promise
  }

  /** The server ends `subject`'s subscription with `error`, as nats.js ends one the server refused
   *  (a permissions violation): its iterator throws it, and the connection stays up. */
  failSubscription(subject: string, error: Error): void {
    const queue = this.subscriptions.get(subject)
    if (queue === undefined) throw new Error(`no subscription for ${subject}`)
    this.end(queue, error)
  }

  private end(queue: Queue, error: Error): void {
    this.closeQueue(queue)
    this.endIterator(queue, error)
  }

  /** The subscription is closed: no message reaches it, and it is no longer live. */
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

  /**
   * The server refuses every subscription to `subject` from now on, as it refuses one whose
   * subject the connection's user may not take: the refusal reaches the client with its next
   * flush, and ends the subscription a turn after that flush resolves (`flush`), or, where that
   * flush is lost to a redial, after the reconnect sends the `SUB` again (`deliverRefusals`).
   * `undefined` ends the refusals; a subscription already refused stays so.
   */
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
  /** How many flushes reject with nats.js's DISCONNECT, as every pending flush does each time the
   *  connection redials, before flushes succeed again. */
  failFlushes = 0
  flushes = 0

  /**
   * Rejects on a connection closed for good, as nats.js does. A flush that reaches the server
   * delivers its refusals (`refuse`), as nats.js delivers them: nats-server sends `-ERR` as it
   * reads the `SUB`, then the `PONG`, so a refused subscription is closed before the flush
   * resolves, and its iterator ends a turn of the event loop after it: a caller that looks at the
   * iterator's reader as the flush returns still finds it running.
   */
  flush(): Promise<void> {
    this.flushes += 1
    if (this.closedForGood) return Promise.reject(connectionClosedError())
    if (this.failFlushes > 0) {
      this.failFlushes -= 1
      return Promise.reject(new Error("DISCONNECT"))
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

  /** The connection closes for good, as nats.js closes one, with the error that closed it: every
   *  subscription ends, with no error, and every later subscribe, publish and flush fails. */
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

  /** nats.js reports a status event: `reconnect`, say. */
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

  /** `reply` is the live view's own: a control request on the agent stream's control subject is
   *  answered there (`src/agent-stream-runner.ts`). No Envoy frame is answered on a reply. */
  emit(subject: string, raw: string, reply?: string): void {
    this.emitOn(subject, subject, raw, reply)
  }

  /** A message published on `subject` reaches the subscription `pattern`, which matches it. */
  emitOn(pattern: string, subject: string, raw: string, reply?: string): void {
    this.enqueue(pattern, {
      subject,
      data: new TextEncoder().encode(raw),
      ...(reply === undefined ? {} : { reply }),
    })
  }

  /**
   * The owning listener relays a stored message to `sessionID`'s relay subject (consumer
   * delivery), with the relay headers and a reply inbox of its own.
   */
  emitRelay(
    sessionID: string,
    frame: {
      readonly subject: string
      readonly seq: number
      readonly raw: string
      readonly reply: string
      readonly delivered?: number
      readonly storedAt?: string
      readonly streamID?: string
      readonly gap?: boolean
    },
  ): void {
    const subject = deliverSubject(sessionID)
    const headers = new Map<string, string>([
      [RelayHeader.subject, frame.subject],
      [RelayHeader.streamSeq, String(frame.seq)],
      [RelayHeader.streamID, frame.streamID ?? "stream-1"],
      [RelayHeader.delivered, String(frame.delivered ?? 1)],
      [RelayHeader.storedAt, frame.storedAt ?? new Date().toISOString()],
      ...(frame.gap === true ? [[RelayHeader.gap, "true"] as [string, string]] : []),
    ])
    this.enqueue(subject, {
      subject,
      data: new TextEncoder().encode(frame.raw),
      reply: frame.reply,
      headers: { get: (name) => headers.get(name) },
    })
  }

  /** Hands `message` to the subscription `subject`, or queues it until that subscription pulls. */
  private enqueue(subject: string, message: ChannelBrokerMessage): void {
    const queue = this.subscriptions.get(subject)
    if (queue === undefined) throw new Error(`no subscription for ${subject}`)
    this.deliver(queue, message)
  }

  /**
   * The listener's connection probe on `sessionID`'s relay subject: a core request carrying
   * `Envoy-Probe: 1` and no body, never a frame's headers. Answers whether a subscription took
   * it; false is the no-responders a server answers for a subject nothing subscribes, which the
   * listener reads as stopped.
   */
  emitProbe(sessionID: string, reply: string): boolean {
    const subject = deliverSubject(sessionID)
    const queue = this.subscriptions.get(subject)
    if (queue === undefined) return false
    this.deliver(queue, {
      subject,
      data: new Uint8Array(),
      reply,
      headers: { get: (name) => (name === RelayHeader.probe ? "1" : undefined) },
    })
    return true
  }

  /** Hands `message` to the iterator parked on `queue`, or queues it for the next pull. */
  private deliver(queue: Queue, message: ChannelBrokerMessage): void {
    if (queue.waiter === undefined) {
      queue.messages.push(message)
      return
    }
    const waiter = queue.waiter
    queue.waiter = undefined
    waiter.resolve(message)
  }

  /** The bodies published on `subject` so far, decoded: a relay frame's replies on its inbox. */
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

export type FakeClient = Pick<
  EnvoyClient,
  "subscribe" | "unsubscribe" | "unregisterSession" | "setRole" | "getRole" | "getInterest"
>

export function settled(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>()
  setImmediate(resolve)
  return promise
}

/**
 * Polls `condition` every 5 ms until it holds; fails after `deadlineMs` (5 s by default) naming
 * `what`, followed by what `state` reports at that moment (an `observedClient`'s `describe`, the
 * test's own fakes). Real time on purpose: the awaited conditions are filesystem writes the
 * server's own heartbeat performs, which no fake clock can advance. The
 * deadline is read from the monotonic clock, which `setSystemTime` leaves alone.
 *
 * The package's `test` script gives each test 150 s (`--timeout=150000`), above the longest chain of
 * waits one test makes: a wait that succeeds can take up to its 5 s, so a stuck wait names its step
 * only once every wait before it has had its time. The longest is eleven, counting the waits of
 * `boot` and `reconnect` (envoy-channel-replay.test.ts, "a stored frame the channel never takes is
 * named in one notice…"): 11 × 5 s, and 5 s more covers startup and shutdown. A test that chains
 * more, or gives a wait a longer deadline (a whole server process, which a loaded machine starts
 * slowly), must still end before the command's wait deadline, the guard less 7.5 s: 142.5 s. The
 * guard is the claude-envoy job's room for one hang (the package's `"//"` note), so it is not
 * raised: a test that needs more takes a guard of its own (`useRowGuard`, docs/testing.md) only
 * where that guard also fits that room, and otherwise it runs where a room has space for it. Under
 * bun's default of 5 s its own timeout fired first, and a stuck wait never said which step it was.
 */
export async function waitFor(
  condition: () => Promise<boolean>,
  what: string,
  state?: () => string,
  deadlineMs = 5_000,
): Promise<void> {
  const deadline = performance.now() + deadlineMs
  while (!(await condition())) {
    if (performance.now() > deadline) {
      throw new Error(`timed out waiting for ${what}${state === undefined ? "" : ` (${state()})`}`)
    }
    await Bun.sleep(5)
  }
}

/**
 * `client` with a record of what the session asked of it, for a `waitFor` that times out to
 * report: how each role claim ended, the holder the last `getRole` answered, the calls still
 * awaited, and when the last registration began. The server keeps whether a heartbeat tick is in
 * flight to itself; from here a tick shows as its calls, since every tick starts by registering,
 * so a call still awaited is the tick stuck on it, and none awaited with no registration for
 * many heartbeats is a tick stuck between calls, or no tick starting at all.
 */
export function observedClient(client: FakeClient): {
  readonly client: FakeClient
  describe(): string
} {
  const claims: string[] = []
  let answeredHolder: string | undefined
  const awaited = new Set<{ readonly call: string; readonly at: number }>()
  let lastRegistration: number | undefined
  const observe = async <T>(call: string, run: () => Promise<T>): Promise<T> => {
    const entry = { call, at: Date.now() }
    awaited.add(entry)
    try {
      return await run()
    } finally {
      awaited.delete(entry)
    }
  }
  return {
    client: {
      subscribe: (input) => {
        lastRegistration = Date.now()
        return observe(`subscribe ${input.sessionID}`, () => client.subscribe(input))
      },
      unsubscribe: (input) =>
        observe(`unsubscribe ${input.sessionID}`, () => client.unsubscribe(input)),
      unregisterSession: (input) =>
        observe(`unregister ${input.sessionID}`, () => client.unregisterSession(input)),
      setRole: (input) =>
        observe(`setRole ${input.sessionID} ${input.role}`, async () => {
          try {
            const result = await client.setRole(input)
            claims.push(result.claimed ? "claimed" : "refused")
            return result
          } catch (error) {
            claims.push(`threw ${error instanceof Error ? error.message : String(error)}`)
            throw error
          }
        }),
      getRole: (role) =>
        observe(`getRole ${role}`, async () => {
          const info = await client.getRole(role)
          answeredHolder = info.holder
          return info
        }),
      getInterest: (sessionID) =>
        observe(`getInterest ${sessionID}`, () => client.getInterest(sessionID)),
    },
    describe: () =>
      [
        `claims [${claims.join(", ")}]`,
        `getRole last answered ${answeredHolder === undefined ? "never" : `holder "${answeredHolder}"`}`,
        `calls awaited [${[...awaited].map(({ call, at }) => `${call} for ${Date.now() - at} ms`).join(", ")}]`,
        `last registration ${lastRegistration === undefined ? "never" : `${Date.now() - lastRegistration} ms ago`}`,
      ].join("; "),
  }
}

/**
 * Returns the maker of this test file's scratch state directories: each is removed after the test
 * that made it, so no test writes a removal of its own.
 *
 * Every test file that needs one calls this once, at its own module scope, as
 * `const scratchState = useScratchState()`. The call cannot live in this module's body:
 * `temporaryDirectories` registers its removal hook where it is called, and Bun evaluates this
 * module once per process, so a hook here would land in the scope of whichever test file imported
 * it first and every later file would leave its directories behind.
 */
export function useScratchState(): TemporaryDirectoryMaker {
  return temporaryDirectories("claude-envoy-state")
}

/** `path` as one single-quoted shell word: each `'` in it closes the quote, is escaped, and
 * reopens it. */
export function shellQuote(path: string): string {
  return `'${path.replaceAll("'", "'\\''")}'`
}

/** This package's own base for `bunModuleDirectory`, git-ignored with every `.cache`. */
const bunModuleCache = join(import.meta.dir, "..", ".cache", "test-bun")
/** The repository this package is in, which `bunModuleDirectory` keeps out of when asked to. */
const repositoryRoot = join(import.meta.dir, "..", "..", "..")

/** Whether `path` is `root` or under it; both are real paths. */
function isInside(root: string, path: string): boolean {
  const fromRoot = relative(root, path)
  return !(fromRoot === ".." || fromRoot.startsWith(`..${sep}`) || isAbsolute(fromRoot))
}

/**
 * A fresh directory, `prefix` and six random characters, for files Bun loads as modules: a built
 * bundle, a `--preload` file, a plugin's dist/. Bun loads no module from a path that holds a '?',
 * in any form: it answers "Module not found"; it reads a '\' as a separator. So the directory is
 * made under the first base that holds neither and takes a directory, os.tmpdir() and then this
 * package's `.cache/test-bun`, and with neither it throws, naming what each base answered. The
 * caller removes it when its test ends.
 *
 * `outsideRepository` is for a check that a module runs with no node_modules to resolve from,
 * which any directory inside the repository has above it, so the check could not fail there: the
 * bases are then os.tmpdir() and /tmp, each taken only when it is outside the repository, and
 * never `.cache/test-bun`.
 */
export async function bunModuleDirectory(
  prefix: string,
  options: { readonly outsideRepository?: boolean } = {},
): Promise<string> {
  const outside = options.outsideRepository === true
  const answers: string[] = []
  for (const base of outside ? [tmpdir(), "/tmp"] : [tmpdir(), bunModuleCache]) {
    if (/[?\\]/.test(base)) {
      answers.push(`${base} holds a '?' or a '\\'`)
      continue
    }
    try {
      if (outside) {
        const [real, root] = await Promise.all([realpath(base), realpath(repositoryRoot)])
        if (isInside(root, real)) {
          answers.push(`${base} is inside the repository (${root})`)
          continue
        }
      }
      if (base === bunModuleCache) await mkdir(base, { recursive: true })
      return await mkdtemp(join(base, prefix))
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error)
      answers.push(`${base} took no directory: ${reason}`)
    }
  }
  const where = outside ? " outside the repository" : ""
  throw new Error(`no directory Bun can load a module from${where}: ${answers.join("; ")}`)
}

/**
 * A registration answer with no interest of its own and the session's own consumer, as the
 * listener answers every registration it accepts: the relay subject it serves that consumer on,
 * the stream it is on, and no gap. There is no other mode — a registration the listener can give
 * no consumer is refused, never answered.
 */
export function noInterest(sessionID = "ses_claude"): SubscribeResult {
  return {
    session_id: sessionID,
    machine_id: "devbox",
    dir: "/tmp",
    topics: [`notifications.agent.${sessionID}`],
    delivery: consumerDelivery(sessionID),
  }
}

export function recordingClient(calls: string[], overrides: Partial<FakeClient> = {}): FakeClient {
  return {
    subscribe: async (input) => {
      calls.push(`subscribe ${input.sessionID} [${input.capabilities?.join(",") ?? ""}]`)
      return noInterest(input.sessionID)
    },
    unsubscribe: async (input) => {
      calls.push(`unsubscribe ${input.sessionID} ${input.topics.join(",")}`)
    },
    unregisterSession: async ({ sessionID }) => {
      calls.push(`unregister ${sessionID}`)
    },
    setRole: async (input) => {
      calls.push(
        `setRole ${input.sessionID} ${input.role}${input.soft ? " soft" : ""}${input.previousSessionID === undefined ? "" : ` previous=${input.previousSessionID}`}`,
      )
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder: "ses_claude", last_seen: 1, state: "live" }),
    getInterest: async (sessionID) => {
      calls.push("getInterest")
      return {
        ...noInterest(),
        session_id: sessionID,
        topics: [`notifications.agent.${sessionID}`],
      }
    },
    ...overrides,
  }
}

/**
 * What a test session advertises. Which modes a real session advertises is
 * `runEnvoyChannelServer`'s own rule (nothing until the mod connects, the bridge's two in a
 * pane), and the tests that drive `startChannelSession` directly only need it to advertise
 * something.
 */
export function testCapabilities(): readonly DeliveryCapability[] {
  return ["aside", "steer"]
}

/** Options binding the fakes, with the envoy.json the test's environment picks as they are built:
 * `isolatePaneEnvironment`'s scratch file in a file that calls it. Each call mints its own client
 * instance id, as each channel-server process does; a test that asserts it reads it back from the
 * registration the session sent. */
export function sessionOptions(
  identity: SessionIdentity,
  stateDirectory: string,
  extra: Partial<ChannelSessionOptions> = {},
): ChannelSessionOptions {
  return {
    identity,
    connection: new FakeNats(),
    notifier: new FakeNotifier(),
    capabilities: testCapabilities,
    client: recordingClient([]),
    heartbeatMs: 60_000,
    configFile: sessionConfigFile("claude", process.env),
    stateDirectory,
    clientInstanceID: randomBytes(16).toString("hex"),
    pluginName: "@sjawhar/claude-envoy",
    pluginVersion: "source",
    ...extra,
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

/** A person's Send of attempt `attempt` of `messageId` to `ses_claude`, as the listener relays it. */
export function personSend(messageId: string, attempt: number) {
  return {
    subject: directSubject,
    raw: JSON.stringify({
      event_id: `evt-${messageId}-${attempt}`,
      source: "dispatch",
      source_event_id: `src-${messageId}`,
      topic: directSubject,
      dedupe_key: `agent.ses_claude.${messageId}:steer`,
      issued_at: 1_760_000_000_000,
      payload_summary: "frame words",
      payload: JSON.stringify({
        event: {
          actor: { id: "alice", kind: "user" },
          issue_key: null,
          payload: {
            author: { id: "alice", kind: "user" },
            body: "frame words",
            created_at: "2026-09-30T00:00:00Z",
            deliveries: [],
            id: messageId,
            in_reply_to: null,
            issue_key: null,
            target: "session:ses_claude",
          },
          type: "message.created",
        },
        delivery: { attempt, mode: "steer" },
      }),
      trace_id: "trace-send",
    }),
  }
}

/** Claude Code's transcript of the pane `ses_claude` whose state is in `directory`, under the
 *  `claude-config` directory a test reads it from (`readClaudeNativeUserRows`). */
export function transcriptOf(directory: string): string {
  return join(directory, "claude-config", "projects", "project", "ses_claude.jsonl")
}

/** The user row the Legion bridge writes under `uuid`, as Claude Code's transcript holds it. */
export function bridgeRow(uuid: string): string {
  return `${JSON.stringify({ type: "user", uuid, message: { role: "user" } })}\n`
}

/** The bridge's user row of a person's own message, appended to Claude Code's conversation live,
 *  under `uuid` and saying `text`, as the router hears it (`observe`). */
export function liveRow(
  uuid: string,
  text = "stored words",
): Extract<ModEvent, { kind: "append" }> {
  return {
    kind: "append",
    uuid,
    door: "prompt",
    origin: { kind: "user" },
    message: { type: "user", role: "user", content: [{ type: "text", text }] },
  }
}
