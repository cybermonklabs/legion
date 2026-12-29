import { jest } from "bun:test"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { RelayHeader } from "@legion/envoy-client/relay-frame"
import {
  type FrameAnswer,
  type FrameSent,
  type Line,
  listenerAnswer,
  type OrderDispatch,
} from "@legion/pi-shared/test/delivery-orders"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { FakeNats } from "./channel-session-harness"
import { type Life, orderIo } from "./order-io"

const STREAM = "stream-orders"
const SETTLED_TURNS = 5
const SMALL_MS = 5
const NOTICE = /^envoy:\n(?: +mark: .*\n)? +notice: /

export const lineOf = (text: string): Line => ({ text, isNotice: NOTICE.test(text) })

/** A plugin that runs as a server beside its harness: its relay, its requests, its clock and its end. */
export abstract class PluginProgram {
  readonly ran: string[] = []
  readonly asked: string[] = []
  finished = 0
  protected life: Life | undefined
  protected nats = new FakeNats()
  /** Grows with each request that the plugin makes of anything but its files. */
  protected calls = 0
  protected failure: unknown
  readonly #session: string
  protected readonly dispatch: OrderDispatch
  readonly #inboxes = new Map<string, (answer: FrameAnswer) => void>()
  #read = 0
  #sent = 0
  #topics: readonly string[] = []
  #gate = Promise.withResolvers<void>()
  #isOpen = false

  constructor(session: string, dispatch: OrderDispatch) {
    this.#session = session
    this.dispatch = dispatch
  }

  /** How many lines all conversations of the harness have. */
  protected abstract lineCount(): number
  /** The harness does what is due by now. */
  protected harnessGoesOn(): void {}

  now(): number {
    return Date.now()
  }

  sleep(ms: number): void {
    jest.setSystemTime(this.now() + ms)
  }

  follows(): readonly string[] {
    return this.#topics
  }

  protected inside<T>(call: () => T): T {
    if (this.life === undefined) throw new Error("the plugin has not started")
    return orderIo.lifeOf.run(this.life, call)
  }

  /** Points the plugin at the listener and the Dispatch of this order. */
  protected serve(env: Readonly<Record<string, string>>): void {
    Object.assign(process.env, {
      ENVOY_NATS_URL: "nats://nats.test:4222",
      ENVOY_URL: "http://envoy.test",
      DISPATCH_URL: "http://dispatch.test",
      DISPATCH_TOKEN: fixtureSecret("orders"),
      ...env,
    })
    globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
      const life = orderIo.lifeOf.getStore()
      if (life?.isOver === true) return new Promise<Response>(() => undefined)
      this.calls += 1
      const url = new URL(input instanceof Request ? input.url : input)
      const registers = (session: string, topics: readonly string[]): void => {
        if (session === this.#session) this.#topics = topics
      }
      const answer = listenerAnswer(url, init, STREAM, this.dispatch.losses, registers) ?? this.dispatch.answer(url, init)
      return (await answer) ?? Response.json({ error: "not found" }, { status: 404 })
    }) as typeof fetch
  }

  /** The model's answer or a command's output, which comes once the order lets it finish. */
  protected async result<T>(value: T): Promise<T> {
    const { life } = this
    if (!this.#isOpen) await this.#gate.promise
    if (life?.isOver === true) await new Promise<never>(() => undefined)
    this.finished += 1
    return value
  }

  protected beginLife(): void {
    this.life = {
      isOver: false,
      files: new Set(),
      stops: new Set(),
      watchers: new Map(),
      watches: new Map(),
    }
    this.nats = new FakeNats()
    this.#read = 0
    orderIo.refusesWrite = () => false
  }

  protected async opened(): Promise<void> {
    const { life } = this
    await this.until("the plugin's relay to open", () => {
      if (this.failure !== undefined && life?.isOver === false) throw this.failure
      return this.relay() !== undefined
    })
  }

  protected async until(what: string, isSo: () => boolean): Promise<void> {
    await turnsUntil(what, isSo, {
      state: () => `open now: ${[...this.nats.subscriptions.keys()].join(", ") || "nothing"}`,
      each: () => this.inside(() => jest.advanceTimersByTime(SMALL_MS)),
      turn: () => this.quiet().then(() => undefined),
    })
  }

  #readPublished(): void {
    const { published } = this.nats
    for (; this.#read < published.length; this.#read += 1) {
      const packet = published[this.#read]
      if (packet === undefined) continue
      const answered = this.#inboxes.get(packet.subject)
      const text = new TextDecoder().decode(packet.data)
      if (answered === undefined || (text !== "done" && text !== "nak")) continue
      this.#inboxes.delete(packet.subject)
      answered(text)
    }
  }

  #mark(): string {
    const { length } = this.nats.published
    return [length, orderIo.changes, this.calls, this.asked.length, this.lineCount()].join()
  }

  /** Waits until the plugin waits for nothing but its clock, and says whether anything came of it. */
  protected async quiet(): Promise<boolean> {
    const before = this.#mark()
    let seen = before
    for (let still = 0; still < SETTLED_TURNS; ) {
      await turn()
      const now = this.#mark()
      still = orderIo.underWay === 0 && now === seen ? still + 1 : 0
      seen = now
    }
    this.#readPublished()
    return seen !== before
  }

  /** Small steps of the clock while something happens, and long ones once nothing does. */
  async pass(ms: number): Promise<void> {
    await this.quiet()
    let step = SMALL_MS
    for (let left = ms; left > 0; ) {
      const part = Math.min(step, left)
      left -= part
      this.inside(() => jest.advanceTimersByTime(part))
      this.harnessGoesOn()
      step = (await this.quiet()) ? SMALL_MS : step * 2
    }
  }

  relay(): object | undefined {
    return this.nats.subscriptions.get(deliverSubject(this.#session))
  }

  send(frame: FrameSent, answered: (answer: FrameAnswer) => void): void {
    const subject = deliverSubject(this.#session)
    const subscription = this.nats.subscriptions.get(subject)
    if (subscription === undefined) throw new Error("the relay is not open")
    this.#sent += 1
    const reply = `_INBOX.orders.${this.#sent}`
    this.#inboxes.set(reply, answered)
    const headers = new Map<string, string>([
      [RelayHeader.subject, `notifications.agent.${this.#session}`],
      [RelayHeader.streamSeq, String(frame.sequence)],
      [RelayHeader.streamID, STREAM],
      [RelayHeader.delivered, String(frame.delivered)],
      [RelayHeader.storedAt, new Date(frame.storedAt).toISOString()],
    ])
    if (frame.loss !== undefined) {
      headers.set(RelayHeader.gap, "true")
      headers.set(RelayHeader.gapStreamID, STREAM)
      headers.set(RelayHeader.gapStreamSeq, String(frame.loss))
    }
    const message = {
      subject,
      data: new TextEncoder().encode(frame.raw),
      reply,
      headers: { get: (name: string) => headers.get(name) },
    }
    const { waiter } = subscription
    subscription.waiter = undefined
    if (waiter === undefined) subscription.messages.push(message)
    else waiter.resolve(message)
  }

  async finish(): Promise<void> {
    this.#isOpen = true
    this.#gate.resolve()
    await this.quiet()
  }

  protected async die(): Promise<void> {
    const { life } = this
    if (life === undefined) return
    life.isOver = true
    this.#inboxes.clear()
    jest.clearAllTimers()
    while (orderIo.underWay > 0) await turn()
    for (const file of life.files) await file.close()
  }
}
