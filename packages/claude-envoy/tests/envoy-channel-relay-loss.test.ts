import { afterEach, expect, jest, spyOn, test } from "bun:test"
import { readFile } from "node:fs/promises"
import { join } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import type { SubscribeInput } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled } from "@legion/test-fixtures/wait"
import { ProtocolHandler } from "@nats-io/nats-core/internal"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { codexSessionsBefore } from "../src/codex/codex-sessions-before"
import {
  type ChannelSession,
  type HandoffWatch,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import * as sessionIdentity from "../src/session-identity"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  connectionClosedError,
  type FakeClient,
  FakeNats,
  FakeNotifier,
  noInterest,
  optionsWithRecords,
  recordingClient,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()
afterEach(() => {
  jest.useRealTimers()
})

function serverRefusal(text: string): Error {
  return ProtocolHandler.toError(text)
}

function notices(notifier: FakeNotifier, heading: string): string[] {
  return notifier.notifications
    .filter((written) => written.eventId === undefined && written.content.includes(heading))
    .map((written) => written.content)
}

class AnsweredNats extends FakeNats {
  private readonly flushed: FakeNats["subscriptions"] = new Map()
  repliedSubscribes = 0

  override async flush(): Promise<void> {
    const subscribes = this.subscribes
    const subscriptions = [...this.subscriptions]
    await super.flush()
    for (const [subject, subscription] of subscriptions) this.flushed.set(subject, subscription)
    this.repliedSubscribes = Math.max(this.repliedSubscribes, subscribes)
  }

  hasFlushed(subject: string): boolean {
    const subscription = this.subscriptions.get(subject)
    return subscription !== undefined && this.flushed.get(subject) === subscription
  }
}

function handoffTrigger() {
  let asked: (() => Promise<void>) | undefined
  const watchHandoff: HandoffWatch = (_handoffFile, changed) => {
    asked = changed
    return () => {
      asked = undefined
    }
  }
  return {
    watchHandoff,
    changed: (): Promise<void> => {
      if (asked === undefined) throw new Error("the session watches no handoff file")
      return asked()
    },
  }
}

// If this test fails because it is brittle, delete it.
test("a relay subscription the server ends with an error is told as an outage naming why, and the next heartbeat takes it again at a new epoch", async () => {
  useRowGuard(30_000)
  const SESSION = "ses_relay_lost"
  const RELAY = deliverSubject(SESSION)
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const relaySubscribes = (): number =>
    nats.calls.filter((call) => call === `nats.subscribe ${RELAY}`).length
  const registrations: { readonly input: SubscribeInput; readonly relaySubscribes: number }[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      heartbeatMs: 25,
      client: recordingClient([], {
        subscribe: async (input) => {
          registrations.push({ input, relaySubscribes: relaySubscribes() })
          return noInterest(input.sessionID)
        },
      }),
    }),
  )
  try {
    const firstEpoch = registrations.at(-1)?.input.delivery?.epoch
    const failedAt = registrations.length
    nats.failSubscription(
      RELAY,
      serverRefusal(`Permissions Violation for Subscription to "${RELAY}"`),
    )
    await waitFor(
      async () => notices(notifier, "Envoy inbound restored").length === 1,
      "the outage told and then its end",
      () => JSON.stringify(notifier.notifications),
    )
    const told = notices(notifier, "Envoy inbound unavailable")
    expect(told).toHaveLength(1)
    expect(told[0]).toContain(
      "because its relay subject could not be opened: the server refused a permission (its text is withheld)",
    )
    expect(relaySubscribes()).toBe(2)
    expect(nats.liveSubscriptions(RELAY)).toBe(1)
    const after = registrations.slice(failedAt)
    expect(after.length).toBeGreaterThan(0)
    for (const registration of after) expect(registration.relaySubscribes).toBe(2)
    expect(after[0]?.input.delivery?.epoch).not.toBe(firstEpoch)
    nats.emitRelay(SESSION, {
      subject: `notifications.agent.${SESSION}`,
      seq: 4,
      raw: JSON.stringify({
        event_id: "evt-after-relay-loss",
        source: "agent",
        source_session: "ses_peer",
        topic: `notifications.agent.${SESSION}`,
        dedupe_key: "delivery-after-relay-loss",
        issued_at: 1_760_000_000_000,
        payload_summary: "peer message after the relay came back",
      }),
      reply: "_INBOX.after-relay-loss",
    })
    await waitFor(
      async () => nats.repliesOn("_INBOX.after-relay-loss").includes("done"),
      "the frame on the relay taken again",
    )
    expect(
      notifier.notifications.filter((written) => written.eventId === "evt-after-relay-loss"),
    ).toHaveLength(1)
  } finally {
    await session.shutdown()
  }
}, 30_000)

for (const lost of [
  { name: "rejected by a redial", flushTimeoutMs: undefined },
  { name: "timed out", flushTimeoutMs: 50 },
] as const) {
  test(`a relay subscription taken again behind a flush ${lost.name} is not confirmed: nothing asks for it until a flush confirms it`, async () => {
    useRowGuard(30_000)
    const SESSION = "ses_relay_unconfirmed"
    const RELAY = deliverSubject(SESSION)
    const nats = new AnsweredNats()
    const notifier = new FakeNotifier()
    const relaySubscribes = (): number =>
      nats.calls.filter((call) => call === `nats.subscribe ${RELAY}`).length
    const registrations: SubscribeInput[] = []
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
        connection: nats,
        notifier,
        heartbeatMs: 25,
        ...(lost.flushTimeoutMs === undefined
          ? {}
          : { handoffFlushTimeoutMs: lost.flushTimeoutMs }),
        client: recordingClient([], {
          subscribe: async (input) => {
            registrations.push(input)
            return noInterest(input.sessionID)
          },
        }),
      }),
    )
    const refusal = serverRefusal(`Permissions Violation for Subscription to "${RELAY}"`)
    let sentAt = registrations.length
    const counts = () => ({
      restored: notices(notifier, "Envoy inbound restored").length,
      sentWhileRefused: registrations.length - sentAt,
      unavailable: notices(notifier, "Envoy inbound unavailable").length,
    })
    try {
      const firstEpoch = registrations.at(-1)?.delivery?.epoch
      nats.refuse(RELAY, refusal)
      if (lost.flushTimeoutMs === undefined) nats.failFlushes = Number.POSITIVE_INFINITY
      else nats.stallFlush = true
      nats.failSubscription(RELAY, refusal)
      await waitFor(
        async () => notices(notifier, "Envoy inbound unavailable").length === 1,
        "the outage told",
      )
      sentAt = registrations.length
      const lostAt = relaySubscribes()
      await waitFor(
        async () => relaySubscribes() >= lostAt + 3 || counts().sentWhileRefused > 0,
        "three attempts behind flushes that never came back",
        () => JSON.stringify(counts()),
      )
      nats.failFlushes = 0
      nats.stallFlush = false
      nats.deliverRefusals()
      const backAt = relaySubscribes()
      await waitFor(
        async () => relaySubscribes() >= backAt + 3 && nats.repliedSubscribes === nats.subscribes,
        "at least three more relay subscriptions, and the server's answer to a flush sent after the latest subscription",
        () => JSON.stringify(counts()),
      )
      expect(counts()).toEqual({ restored: 0, sentWhileRefused: 0, unavailable: 1 })
      expect(nats.liveSubscriptions(RELAY)).toBe(0)

      nats.refuse(RELAY, undefined)
      await waitFor(
        async () => notices(notifier, "Envoy inbound restored").length === 1,
        "the end of the outage told",
        () => JSON.stringify(counts()),
      )
      expect(nats.liveSubscriptions(RELAY)).toBe(1)
      expect(registrations.at(-1)?.delivery?.epoch).not.toBe(firstEpoch)
      expect(notices(notifier, "Envoy inbound unavailable")).toHaveLength(1)
    } finally {
      await session.shutdown()
    }
  }, 30_000)
}

test("a connection closed for good between a /clear's deregistration and its registration tells the outage once, and the /clear completes on the new connection", async () => {
  useRowGuard(30_000)
  jest.useFakeTimers()
  const SESSION = "ses_clear_closed"
  const NEXT = "ses_clear_closed_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 779)
  await writeSessionHandoff(handoff, SESSION)
  const first = new FakeNats()
  const second = new FakeNats()
  const notifier = new FakeNotifier()
  const moves: string[] = []
  const follow = (connection: FakeNats, name: string) => async (): Promise<void> => {
    moves.push(name)
    if (connection.isClosed()) throw connectionClosedError()
  }
  const reopened = Promise.withResolvers<void>()
  const registered: string[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: first,
      followSession: follow(first, "first"),
      notifier,
      heartbeatMs: 25,
      handoffPid: 779,
      reopen: async () => {
        await reopened.promise
        return { connection: second, followSession: follow(second, "second") }
      },
      client: recordingClient([], {
        subscribe: async (input) => {
          registered.push(input.sessionID)
          return noInterest(input.sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          if (sessionID === SESSION) {
            await first.closeForGood(serverRefusal("Authorization Violation"))
          }
        },
      }),
    }),
  )
  try {
    await writeSessionHandoff(handoff, NEXT)
    await turnsUntil(
      "the outage told",
      () => notices(notifier, "Envoy inbound unavailable").length === 1,
      {
        each: () => jest.advanceTimersByTime(1),
        state: () => JSON.stringify({ moves, registered }),
      },
    )
    expect(notices(notifier, "Envoy inbound unavailable")[0]).toContain(
      "because its relay subject could not be opened: Authorization Violation",
    )
    const callsBefore = first.flushes + first.subscribes
    for (let ms = 0; ms < 200; ms += 1) {
      jest.advanceTimersByTime(1)
      await turn()
    }
    expect(moves).toEqual([])
    expect(first.flushes + first.subscribes).toBe(callsBefore)
    expect(registered).not.toContain(NEXT)

    reopened.resolve()
    await turnsUntil(
      "the /clear completed on the new connection, and the end told",
      () =>
        registered.includes(NEXT) &&
        second.subscriptions.has(deliverSubject(NEXT)) &&
        notices(notifier, "Envoy inbound restored").length === 1,
      {
        each: () => jest.advanceTimersByTime(1),
        state: () => JSON.stringify({ moves, registered }),
      },
    )
    expect(moves).toEqual(["second"])
    expect(notices(notifier, "Envoy inbound unavailable")).toHaveLength(1)
    expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
  } finally {
    await session.shutdown()
  }
}, 30_000)

const WINDOW_ROW_MS = 30_000

function windowRow(session: string, next: string, replacement: AnsweredNats) {
  const report = `envoy: session id changed ${session} -> ${next}; re-registered`
  const written: string[] = []
  const registered: string[] = []
  const deregistered: { readonly sessionID: string; readonly afterSetUp: boolean }[] = []
  let isSetUp = false
  const confirmedRegistrations: string[] = []
  const atReport: {
    readonly registered: boolean
    readonly relayConfirmedAtRegistration: boolean
    readonly relay: boolean
  }[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    const text = String(chunk)
    written.push(text)
    if (text.includes(report)) {
      atReport.push({
        registered: registered.includes(next),
        relayConfirmedAtRegistration: confirmedRegistrations.includes(next),
        relay: replacement.subscriptions.has(deliverSubject(next)),
      })
    }
    return true
  })
  const state = (): string =>
    JSON.stringify({ registered, deregistered, atReport, stderr: written.join("") })
  return {
    registered,
    deregistered,
    atReport,
    stderr,
    state,
    isSetUp: (): boolean => isSetUp,
    client: (
      overrides: Partial<Omit<FakeClient, "subscribe" | "unregisterSession">> = {},
    ): FakeClient =>
      recordingClient([], {
        subscribe: async (input) => {
          registered.push(input.sessionID)
          if (
            input.delivery !== undefined &&
            replacement.hasFlushed(deliverSubject(input.sessionID))
          ) {
            confirmedRegistrations.push(input.sessionID)
            if (input.sessionID === session) isSetUp = true
          }
          return noInterest(input.sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          deregistered.push({ sessionID, afterSetUp: isSetUp })
        },
        ...overrides,
      }),
    completed: (): Promise<void> =>
      waitFor(
        async () =>
          registered.includes(next) &&
          replacement.subscriptions.has(deliverSubject(next)) &&
          atReport.length > 0,
        "the /clear's report, with the new id registered and its relay subscribed",
        state,
      ),
  }
}

test(
  "a /clear read by a heartbeat held behind a registry write as the new connection opens waits for that connection's set-up, then completes and is reported once",
  async () => {
    useRowGuard(WINDOW_ROW_MS)
    jest.useFakeTimers()
    const SESSION = "ses_clear_window"
    const NEXT = "ses_clear_window_next"
    const TOPIC = "notifications.dispatch.issue.DSP-1"
    const directory = scratchState()
    const handoff = sessionHandoffFile(directory, 781)
    await writeSessionHandoff(handoff, SESSION)
    const first = new FakeNats()
    const second = new AnsweredNats()
    const reopened = Promise.withResolvers<void>()
    const reopenAsked = Promise.withResolvers<void>()
    let held: PromiseWithResolvers<void> | undefined
    const heldAsked = Promise.withResolvers<void>()
    const retries: (() => void)[] = []
    const watched = handoffTrigger()
    let handoffReads = 0
    let windowReads = 0
    let nextReads = 0
    const row = windowRow(SESSION, NEXT, second)
    const readHandoff = sessionIdentity.readSessionHandoff
    const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
      handoffReads += 1
      const read = await readHandoff(file)
      if (read === NEXT) {
        nextReads += 1
        if (second.subscriptions.has(deliverSubject(SESSION)) && second.flushes === 0) {
          windowReads += 1
        }
      }
      return read
    })
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: first,
        notifier: new FakeNotifier(),
        heartbeatMs: 25,
        handoffPid: 781,
        scheduleRetry: (run) => {
          retries.push(run)
          return () => undefined
        },
        watchHandoff: watched.watchHandoff,
        reopen: async () => {
          reopenAsked.resolve()
          await reopened.promise
          return { connection: second }
        },
        client: row.client({
          unsubscribe: async () => {
            if (held === undefined) return
            heldAsked.resolve()
            await held.promise
          },
        }),
      }),
    )
    try {
      expect((await session.follow([TOPIC])).added).toEqual([TOPIC])
      await first.closeForGood(serverRefusal("Authorization Violation"))
      await settledInRealTime("the replacement connection's reopen callback", reopenAsked.promise)
      await writeSessionHandoff(handoff, NEXT)
      await settledInRealTime(
        "the end of the heartbeat that the /clear's write asked for",
        watched.changed(),
        row.state,
      )
      expect(nextReads).toBeGreaterThan(0)
      expect(retries.length).toBeGreaterThan(0)
      held = Promise.withResolvers<void>()
      const unfollowed = session.unfollow([TOPIC])
      await settledInRealTime(
        "the unsubscribe entering the held registry callback",
        heldAsked.promise,
      )
      const readsBeforeRetry = handoffReads
      retries.at(-1)?.()
      reopened.resolve()
      await turnsUntil(
        "the replacement connection taken",
        () => second.subscriptions.has(deliverSubject(SESSION)),
        { state: row.state },
      )
      expect(handoffReads).toBe(readsBeforeRetry)
      expect(second.flushes).toBe(0)
      expect(row.registered).not.toContain(NEXT)
      held.resolve()
      expect((await unfollowed).removed).toEqual([TOPIC])
      await settledInRealTime(
        "the end of the heartbeat that takes the /clear",
        watched.changed(),
        row.state,
      )
      if (windowReads === 0) {
        throw new Error("no heartbeat read the /clear in the window: the row opened no window")
      }
      expect(row.atReport).toEqual([
        { registered: true, relayConfirmedAtRegistration: true, relay: true },
      ])
      expect(row.deregistered).toEqual([{ sessionID: SESSION, afterSetUp: true }])
    } finally {
      held?.resolve()
      jest.useRealTimers()
      reads.mockRestore()
      row.stderr.mockRestore()
      await session.shutdown()
    }
  },
  WINDOW_ROW_MS,
)

test(
  "a /clear whose handoff read spans a close for good and the replacement's connect waits for that connection's set-up, then completes and is reported once",
  async () => {
    useRowGuard(WINDOW_ROW_MS)
    const SESSION = "ses_clear_read"
    const NEXT = "ses_clear_read_next"
    const directory = scratchState()
    const handoff = sessionHandoffFile(directory, 782)
    await writeSessionHandoff(handoff, SESSION)
    const first = new FakeNats()
    const second = new AnsweredNats()
    const reopened = Promise.withResolvers<void>()
    const reopenAsked = Promise.withResolvers<void>()
    const row = windowRow(SESSION, NEXT, second)
    let armed = false
    let spanned = 0
    const readHandoff = sessionIdentity.readSessionHandoff
    const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
      const read = await readHandoff(file)
      if (armed && read === NEXT) {
        armed = false
        await first.closeForGood(serverRefusal("Authorization Violation"))
        await reopenAsked.promise
        reopened.resolve()
        await waitFor(
          async () => second.subscriptions.has(deliverSubject(SESSION)),
          "the replacement connection taken during the handoff read",
          () => JSON.stringify({ registered: row.registered }),
        )
        spanned += 1
      }
      return read
    })
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: first,
        notifier: new FakeNotifier(),
        heartbeatMs: 25,
        handoffPid: 782,
        reopen: async () => {
          reopenAsked.resolve()
          await reopened.promise
          return { connection: second }
        },
        client: row.client(),
      }),
    )
    try {
      armed = true
      await writeSessionHandoff(handoff, NEXT)
      await row.completed()
      if (spanned !== 1) {
        throw new Error(
          `the close and the replacement's connect spanned ${spanned} handoff reads, not 1`,
        )
      }
      expect(row.atReport).toEqual([
        { registered: true, relayConfirmedAtRegistration: true, relay: true },
      ])
      expect(row.deregistered).toEqual([{ sessionID: SESSION, afterSetUp: true }])
    } finally {
      reads.mockRestore()
      row.stderr.mockRestore()
      await session.shutdown()
    }
  },
  WINDOW_ROW_MS,
)

class ClosedAfterItsNextFlush extends FakeNats {
  closesAfterNextFlush = false

  override async flush(): Promise<void> {
    await super.flush()
    if (!this.closesAfterNextFlush) return
    this.closesAfterNextFlush = false
    await this.closeForGood(serverRefusal("Authorization Violation"))
  }
}

test("a /clear read as the replacement connects is not taken before that connection's set-up, so a replacement closed for good before its set-up leaves the /clear to the next connection, which completes and reports it once", async () => {
  jest.useFakeTimers()
  const SESSION = "ses_clear_reclosed"
  const NEXT = "ses_clear_reclosed_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 783)
  await writeSessionHandoff(handoff, SESSION)
  const first = new FakeNats()
  const second = new ClosedAfterItsNextFlush()
  const third = new AnsweredNats()
  const reopened = Promise.withResolvers<void>()
  const reopenAsked = Promise.withResolvers<void>()
  const thirdGiven = Promise.withResolvers<void>()
  let isThirdAsked = false
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const row = windowRow(SESSION, NEXT, third)
  const state = (): string => `${JSON.stringify({ id: identity.id, isThirdAsked })} ${row.state()}`
  let armed = false
  let spanned = 0
  const readHandoff = sessionIdentity.readSessionHandoff
  const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    const read = await readHandoff(file)
    if (armed && read === NEXT) {
      armed = false
      await first.closeForGood(serverRefusal("Authorization Violation"))
      await reopenAsked.promise
      reopened.resolve()
      await turnsUntil(
        "the replacement connection taken during the handoff read",
        () => second.subscriptions.has(deliverSubject(SESSION)),
        { state },
      )
      second.closesAfterNextFlush = true
      spanned += 1
    }
    return read
  })
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: first,
      notifier: new FakeNotifier(),
      heartbeatMs: 25,
      handoffPid: 783,
      watchHandoff: watched.watchHandoff,
      reopen: async () => {
        if (!second.isClosed()) {
          reopenAsked.resolve()
          await reopened.promise
          return { connection: second }
        }
        isThirdAsked = true
        await thirdGiven.promise
        return { connection: third }
      },
      client: row.client(),
    }),
  )
  try {
    armed = true
    await writeSessionHandoff(handoff, NEXT)
    await settledInRealTime(
      "the end of the heartbeat that the /clear's write asked for",
      watched.changed(),
      state,
    )
    await turnsUntil("a third connection asked for and held", () => isThirdAsked, { state })
    expect(identity.id).toBe(SESSION)
    expect(row.deregistered).toEqual([])
    thirdGiven.resolve()
    await turnsUntil(
      "the third connection's set-up, which its first registration shows",
      row.isSetUp,
      { state },
    )
    await settledInRealTime(
      "the end of the heartbeat that takes the /clear",
      watched.changed(),
      state,
    )
    await settledInRealTime(
      "the end of a heartbeat after the new id's registration",
      watched.changed(),
      state,
    )
    if (spanned !== 1) {
      throw new Error(
        `the close and the replacement's connect spanned ${spanned} handoff reads, not 1`,
      )
    }
    expect(row.atReport).toEqual([
      { registered: true, relayConfirmedAtRegistration: true, relay: true },
    ])
    expect(row.deregistered).toEqual([{ sessionID: SESSION, afterSetUp: true }])
  } finally {
    thirdGiven.resolve()
    jest.useRealTimers()
    reads.mockRestore()
    row.stderr.mockRestore()
    await session.shutdown()
  }
})

test("a registration queued behind a held listener call as the session shuts down tells no outage and registers nothing after the DELETE", async () => {
  useRowGuard(30_000)
  const SESSION = "ses_relay_shutdown"
  const RELAY = deliverSubject(SESSION)
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const calls: string[] = []
  const held = Promise.withResolvers<void>()
  const heldAsked = Promise.withResolvers<void>()
  let registrations = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      heartbeatMs: 25,
      registrationSettleMs: 100,
      client: recordingClient(calls, {
        subscribe: async (input) => {
          calls.push(`subscribe ${input.sessionID}`)
          registrations += 1
          if (registrations > 1) {
            heldAsked.resolve()
            await held.promise
          }
          return noInterest(input.sessionID)
        },
      }),
    }),
  )
  try {
    await settled("the heartbeat's registration entering the held callback", heldAsked.promise)
    nats.failSubscription(
      RELAY,
      serverRefusal(`Permissions Violation for Subscription to "${RELAY}"`),
    )
    await waitFor(async () => nats.liveSubscriptions(RELAY) === 0, "the relay subscription ended")

    await session.shutdown()
    const deregisteredAt = calls.indexOf(`unregister ${SESSION}`)
    expect(deregisteredAt).toBeGreaterThan(-1)

    held.resolve()
    for (let turns = 0; turns < 5; turns += 1) await turn()
    expect(notices(notifier, "Envoy inbound unavailable")).toEqual([])
    expect(notices(notifier, "Envoy inbound restored")).toEqual([])
    expect(calls.slice(deregisteredAt + 1).filter((call) => call.startsWith("subscribe "))).toEqual(
      [],
    )
  } finally {
    held.resolve()
    await session.shutdown()
  }
}, 30_000)

const LEFT = "ses_store_left"
const NEXT = "ses_store_next"
const LATER = "ses_store_later"
const HEARTBEAT_MS = 10_000
const FOLLOWED = "notifications.dispatch.issue.DSP-1"
const FOLLOWED_LATER = "notifications.dispatch.issue.DSP-2"

class SavingStore {
  readonly saved: HostRecord[] = []
  refusals = 0

  constructor(
    readonly sessionId: string,
    public answers: boolean,
  ) {}

  follows(): readonly string[] | undefined {
    const view = projectRecords(
      { sessionId: this.sessionId, journalId: this.sessionId },
      this.saved,
    )
    return view.kind === "found" ? savedFollows(view.value).state?.topics : undefined
  }

  readonly open: OpenHostRecords = async ({ binding }) => {
    const view = projectRecords(binding, this.saved)
    if (view.kind !== "found") return view
    const absent = async () => ({ kind: "absent" }) as const
    const records: DeliveryRecords = {
      capability: "confirmed",
      read: absent,
      findRow: absent,
      findRepeat: absent,
      confirmRow: absent,
      prepareCard: async (_identity, content) => ({ kind: "found", value: content }),
      append: async (_binding, batch) => {
        if (!this.answers) {
          this.refusals += 1
          return { kind: "unavailable", reason: `the store of ${binding.sessionId} is full` }
        }
        this.saved.push(...batch)
        return {
          kind: "committed",
          receipt: {
            binding,
            journal: { journalId: binding.journalId, incarnation: "memory" },
            frontier: { kind: "entry", entryId: "entry", ordinal: this.saved.length },
            fence: { kind: "local" },
          },
        }
      },
    }
    return { kind: "found", value: { records, view: view.value } }
  }
}

test("a handoff read that finishes after shutdown leaves no record of a session move", async () => {
  const SESSION = "ses_clear_stop"
  const NEXT = "ses_clear_stop_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 784)
  const before = codexSessionsBefore(directory)
  const watched = handoffTrigger()
  const store = new SavingStore(SESSION, true)
  const readStarted = Promise.withResolvers<void>()
  const releaseRead = Promise.withResolvers<void>()
  const readHandoff = sessionIdentity.readSessionHandoff
  const read = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    const id = await readHandoff(file)
    if (id === NEXT) {
      readStarted.resolve()
      await releaseRead.promise
    }
    return id
  })
  await writeSessionHandoff(handoff, SESSION)
  const session = await startChannelSession(
    optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      handoffPid: 784,
      registrationSettleMs: 20,
      watchHandoff: watched.watchHandoff,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: store.open,
        leaves: before.note,
      },
    }),
  )
  try {
    await settledInRealTime("the initial heartbeat", watched.changed())
    await writeSessionHandoff(handoff, NEXT)
    const heartbeat = watched.changed()
    await settledInRealTime("the heartbeat reading the new session", readStarted.promise)
    await settledInRealTime("shutdown while the heartbeat's read is held", session.shutdown())
    releaseRead.resolve()
    await settledInRealTime("the heartbeat returning from its held read", heartbeat)
    expect(await before.of(NEXT)).toEqual([])
  } finally {
    releaseRead.resolve()
    read.mockRestore()
    await session.shutdown()
  }
})

test("a heartbeat held while the handoff file is written twice is followed by one heartbeat, which takes the latest id and registers it once", async () => {
  jest.useFakeTimers()
  const SESSION = "ses_clear_twice"
  const SKIPPED = "ses_clear_twice_skipped"
  const LATEST = "ses_clear_twice_latest"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 785)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const handoffReads: (string | undefined)[] = []
  const registered: string[] = []
  const deregistered: string[] = []
  const adopted: string[] = []
  const hold = Promise.withResolvers<void>()
  const heldAsked = Promise.withResolvers<void>()
  let isHoldArmed = false
  let isRowWriting = false
  const state = (): string =>
    JSON.stringify({ id: identity.id, handoffReads, registered, deregistered, adopted })
  const readHandoff = sessionIdentity.readSessionHandoff
  const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    const read = await readHandoff(file)
    if (!isRowWriting) handoffReads.push(read)
    return read
  })
  const writeHandoff = async (sessionId: string): Promise<void> => {
    isRowWriting = true
    try {
      await writeSessionHandoff(handoff, sessionId)
    } finally {
      isRowWriting = false
    }
  }
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      handoffPid: 785,
      watchHandoff: watched.watchHandoff,
      adopted: (previous, next) => {
        adopted.push(`${previous} -> ${next}`)
      },
      client: recordingClient([], {
        subscribe: async (input) => {
          registered.push(input.sessionID)
          if (isHoldArmed) {
            isHoldArmed = false
            heldAsked.resolve()
            await hold.promise
          }
          return noInterest(input.sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          deregistered.push(sessionID)
        },
      }),
    }),
  )
  try {
    await settledInRealTime("the end of the first heartbeat", watched.changed(), state)
    isHoldArmed = true
    const heldHeartbeat = watched.changed()
    await settledInRealTime("the held heartbeat's registration", heldAsked.promise, state)
    const readsAtHold = handoffReads.length
    const registeredAtHold = registered.length
    await writeHandoff(SKIPPED)
    const afterSkipped = watched.changed()
    await writeHandoff(LATEST)
    const afterLatest = watched.changed()
    hold.resolve()
    await settledInRealTime("the end of the held heartbeat", heldHeartbeat, state)
    await settledInRealTime(
      "the end of the heartbeat asked for after the first write",
      afterSkipped,
      state,
    )
    await settledInRealTime(
      "the end of the heartbeat asked for after the latest write",
      afterLatest,
      state,
    )
    expect(handoffReads.slice(readsAtHold)).toEqual([LATEST])
    expect(adopted).toEqual([`${SESSION} -> ${LATEST}`])
    expect(identity.id).toBe(LATEST)
    expect(deregistered).toEqual([SESSION])
    expect(registered.slice(registeredAtHold)).toEqual([LATEST])
    await settledInRealTime(
      "the end of a heartbeat asked for after that one",
      watched.changed(),
      state,
    )
    expect(handoffReads.slice(readsAtHold)).toEqual([LATEST, LATEST])
    expect(registered.slice(registeredAtHold)).toEqual([LATEST, LATEST])
  } finally {
    hold.resolve()
    jest.useRealTimers()
    reads.mockRestore()
    await session.shutdown()
  }
})

function pass(): void {
  jest.advanceTimersByTime(1_000)
}

interface RefusingStoreRig {
  readonly session: ChannelSession
  readonly left: SavingStore
  readonly next: SavingStore
  readonly told: (heading: "unavailable" | "restored") => readonly string[]
  readonly hasRelay: (sessionId: string) => boolean
  readonly relayOpens: (sessionId: string, each?: () => void) => Promise<boolean>
  readonly passes: (seconds: number) => Promise<void>
  readonly until: (what: string, done: () => boolean) => Promise<void>
  readonly betweenHeartbeats: () => Promise<void>
  readonly goTo: (sessionId: string, isFork?: boolean) => Promise<void>
  readonly openRelayOf: (sessionId: string) => Promise<void>
  readonly messageWaits: (sessionId: string) => Promise<void>
  readonly repliesTo: (sessionId: string) => readonly string[]
}

async function inSessionOfRefusingStore(
  { nextAnswers }: { readonly nextAnswers: boolean },
  run: (rig: RefusingStoreRig) => Promise<void>,
): Promise<void> {
  jest.useFakeTimers()
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, process.pid)
  await writeSessionHandoff(handoff, LEFT)
  const left = new SavingStore(LEFT, false)
  const next = new SavingStore(NEXT, nextAnswers)
  const later = new SavingStore(LATER, true)
  const storeOf = (id: string) => [left, next].find(({ sessionId }) => sessionId === id) ?? later
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const startedAt = Date.now()
  const session = await startChannelSession(
    optionsWithRecords(new SessionIdentity(LEFT, "/tmp"), directory, {
      connection: nats,
      notifier,
      heartbeatMs: HEARTBEAT_MS,
      scheduleRetry: () => () => undefined,
      handoffPid: process.pid,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: (request) => storeOf(request.binding.sessionId).open(request),
      },
    }),
  )
  const fileTurn = async (): Promise<void> => {
    await readFile(handoff)
  }
  const passes = async (seconds: number): Promise<void> => {
    for (let passed = 0; passed < seconds; passed += 1) {
      pass()
      await fileTurn()
    }
  }
  const until = (what: string, done: () => boolean): Promise<void> =>
    turnsUntil(what, done, { each: pass, turn: fileTurn })
  const betweenHeartbeats = (): Promise<void> =>
    until(
      "the middle between two heartbeats",
      () => (Date.now() - startedAt) % HEARTBEAT_MS === HEARTBEAT_MS / 2,
    )
  const hasRelay = (sessionId: string): boolean => nats.subscriptions.has(deliverSubject(sessionId))
  const relayOpens = async (sessionId: string, each = pass): Promise<boolean> => {
    for (let turns = 0; turns < 500 && !hasRelay(sessionId); turns += 1) {
      each()
      await fileTurn()
    }
    return hasRelay(sessionId)
  }
  const openRelayOf = (sessionId: string): Promise<void> =>
    until(`the relay of ${sessionId}`, () => hasRelay(sessionId))
  const repliesTo = (sessionId: string) => nats.repliesOn(`_INBOX.${sessionId}`)
  const messageWaits = async (sessionId: string): Promise<void> => {
    await openRelayOf(sessionId)
    const received = () => repliesTo(sessionId).filter((reply) => reply === "received").length
    const receivedBefore = received()
    nats.emitRelay(sessionId, {
      subject: `notifications.agent.${sessionId}`,
      seq: 4,
      raw: JSON.stringify({
        event_id: `evt-${sessionId}`,
        source: "agent",
        source_session: "ses_peer",
        topic: `notifications.agent.${sessionId}`,
        dedupe_key: `delivery-${sessionId}`,
        issued_at: 1_760_000_000_000,
        payload_summary: "peer message",
      }),
      reply: `_INBOX.${sessionId}`,
    })
    await until(`the message taken by ${sessionId}`, () => received() > receivedBefore)
  }
  try {
    void session.follow([FOLLOWED])
    await until("a refused save of the first session", () => left.refusals > 0)
    await run({
      session,
      left,
      next,
      told: (heading) => notices(notifier, `Envoy inbound ${heading}`),
      hasRelay,
      relayOpens,
      passes,
      until,
      betweenHeartbeats,
      goTo: (sessionId, isFork) => writeSessionHandoff(handoff, sessionId, isFork),
      openRelayOf,
      messageWaits,
      repliesTo,
    })
  } finally {
    let isOver = false
    const ending = session.shutdown().finally(() => {
      isOver = true
    })
    await until("the session's end", () => isOver)
    await ending
  }
}

test("a save that the store of a left session still refuses is no outage of the next session", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, goTo, messageWaits, repliesTo, told, passes }) => {
      await goTo(NEXT)
      await messageWaits(NEXT)
      const refusedBefore = left.refusals
      await passes(62)
      expect(left.refusals).toBeGreaterThan(refusedBefore)
      expect(repliesTo(NEXT)).not.toContain("done")
      expect(told("unavailable")).toEqual([])
    },
  )
}, 30_000)

test("a save that the store of a left session takes at last ends no outage of the next session", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ session, left, next, goTo, messageWaits, told, until, passes }) => {
      await goTo(NEXT)
      await messageWaits(NEXT)
      void session.follow([FOLLOWED_LATER])
      await until("the next session's outage told", () => told("unavailable").length > 0)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)

      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      await passes(62)
      expect(told("restored")).toEqual([])
      expect(told("unavailable")).toHaveLength(1)

      next.answers = true
      await until("the next session's follow saved", () => next.saved.length > 0)
      expect(next.follows()).toEqual([FOLLOWED_LATER])
      expect(told("restored")).toHaveLength(1)
    },
  )
}, 30_000)

test("a message that waits in a left session is told of there once that session is open again, and not in the next one", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ session, next, goTo, messageWaits, openRelayOf, told, until, passes }) => {
      await messageWaits(LEFT)
      await goTo(NEXT)
      await openRelayOf(NEXT)
      void session.follow([FOLLOWED_LATER])
      await until("a refused save of the next session", () => next.refusals > 0)
      await passes(62)
      expect(told("unavailable")).toEqual([])

      await goTo(LEFT)
      await messageWaits(LEFT)
      await passes(62)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${LEFT} is full`)
    },
  )
}, 30_000)

test("a session told that its records do not answer is told that they do once it is open again, and the next one is not", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, goTo, messageWaits, openRelayOf, told, until }) => {
      await messageWaits(LEFT)
      await until("the first session's outage told", () => told("unavailable").length > 0)

      await goTo(NEXT)
      await messageWaits(NEXT)
      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      expect(told("restored")).toEqual([])

      await goTo(LEFT)
      await openRelayOf(LEFT)
      expect(told("restored")).toHaveLength(1)
      expect(told("unavailable")).toHaveLength(1)
    },
  )
}, 30_000)

test("a fork saves its follows and opens its relay while the store of the session that it left refuses", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, next, goTo, relayOpens, until }) => {
      await goTo(NEXT, true)
      expect(await relayOpens(NEXT)).toBe(true)
      expect(next.follows()).toEqual([FOLLOWED])
      expect(left.saved).toEqual([])

      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      expect(left.follows()).toEqual([FOLLOWED])
    },
  )
}, 30_000)

test("a fork whose own store refuses its first save is told so after a minute, and opens its relay as soon as that save goes through", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({ next, goTo, hasRelay, relayOpens, told, until, betweenHeartbeats, passes }) => {
      await goTo(NEXT, true)
      await until("a refused save of the fork", () => next.refusals > 0)
      await passes(62)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)
      expect(hasRelay(NEXT)).toBe(false)

      await betweenHeartbeats()
      next.answers = true
      jest.advanceTimersByTime(250)
      expect(await relayOpens(NEXT, () => undefined)).toBe(true)
      expect(next.follows()).toEqual([FOLLOWED])
      expect(told("restored")).toHaveLength(1)
      expect(told("unavailable")).toHaveLength(1)
    },
  )
}, 30_000)

test.each([
  ["a fork whose own store refuses its first save", NEXT],
  ["a session that gives up a follow while its store refuses", LEFT],
])(
  "%s does not hold back the session after it",
  async (_which, sessionId) => {
    useRowGuard(30_000)
    await inSessionOfRefusingStore(
      { nextAnswers: false },
      async ({ session, next, goTo, relayOpens, until }) => {
        if (sessionId === NEXT) {
          await goTo(NEXT, true)
          await until("a refused save of the fork", () => next.refusals > 0)
        } else {
          void session.unfollow([FOLLOWED])
        }
        await goTo(LATER)
        expect(await relayOpens(LATER)).toBe(true)
      },
    )
  },
  30_000,
)
