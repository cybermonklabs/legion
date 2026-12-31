import { afterEach, expect, jest, onTestFinished, spyOn, test } from "bun:test"
import { mkdir, readFile, rmdir } from "node:fs/promises"
import { join } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import {
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  type SubscribeInput,
} from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled } from "@legion/test-fixtures/wait"
import { ProtocolHandler } from "@nats-io/nats-core/internal"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { codexSessionsBefore } from "../src/codex/codex-sessions-before"
import {
  type ChannelSession,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import { withHostFileLock } from "../src/host-file-records"
import * as sessionIdentity from "../src/session-identity"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  connectionClosedError,
  type FakeClient,
  FakeNats,
  FakeNotifier,
  handoffTrigger,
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

type HandoffStep =
  | "session ID read"
  | "fork metadata read"
  | "Codex departure note"
  | "handoff flush"
  | "deregistration"

function holdHandoffRead(
  heldAt: HandoffStep,
  next: string,
  hold: () => Promise<void>,
): { readonly forkReads: () => number } {
  const readHandoff = sessionIdentity.readSessionHandoff
  const readFork = sessionIdentity.readForkedFrom
  let forkReads = 0
  const handoffReads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(
    async (file) => {
      const id = await readHandoff(file)
      if (heldAt === "session ID read" && id === next) await hold()
      return id
    },
  )
  onTestFinished(() => handoffReads.mockRestore())
  const forkMetadataReads = spyOn(sessionIdentity, "readForkedFrom").mockImplementation(
    async (file, id) => {
      if (id === next) forkReads += 1
      const sources = await readFork(file, id)
      if (heldAt === "fork metadata read" && id === next) await hold()
      return sources
    },
  )
  onTestFinished(() => forkMetadataReads.mockRestore())
  return { forkReads: () => forkReads }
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
  const confirmedRegistrations: string[] = []
  const isSetUp = (): boolean => confirmedRegistrations.includes(session)
  const atReport: {
    readonly registered: boolean
    readonly relayConfirmedAtRegistration: boolean
    readonly relay: boolean
  }[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    const text = String(chunk)
    written.push(text)
    for (const line of text.split("\n")) {
      if (!line.includes(report)) continue
      atReport.push({
        registered: registered.includes(next),
        relayConfirmedAtRegistration: confirmedRegistrations.includes(next),
        relay: replacement.subscriptions.has(deliverSubject(next)),
      })
    }
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  const state = (): string =>
    JSON.stringify({
      registered,
      confirmedRegistrations,
      deregistered,
      atReport,
      stderr: written.join(""),
    })
  return {
    registered,
    deregistered,
    atReport,
    state,
    isSetUp,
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
          }
          return noInterest(input.sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          deregistered.push({ sessionID, afterSetUp: isSetUp() })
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
    onTestFinished(() => reads.mockRestore())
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
        await settled("the replacement connection's reopen callback", reopenAsked.promise)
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
    onTestFinished(() => reads.mockRestore())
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

class AnswerHeldNats extends FakeNats {
  holdAnswer: (() => Promise<void>) | undefined

  override async flush(): Promise<void> {
    const hold = this.holdAnswer
    this.holdAnswer = undefined
    await super.flush()
    await hold?.()
  }
}

async function clearAcrossReplacementClose(
  heldAt: "session ID read" | "fork metadata read" | "Codex departure note",
): Promise<void> {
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
  const openReplacement = async (): Promise<void> => {
    armed = false
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await settledInRealTime(
      "the replacement connection's reopen callback",
      reopenAsked.promise,
      state,
    )
    reopened.resolve()
    await turnsUntil(
      "the replacement connection taken before the handoff resumes",
      () => second.subscriptions.has(deliverSubject(SESSION)),
      { state },
    )
    second.closesAfterNextFlush = true
    spanned += 1
  }
  const reads = holdHandoffRead(heldAt, NEXT, async () => {
    if (armed) await openReplacement()
  })
  const options = {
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
  }
  const before = codexSessionsBefore(directory)
  const session = await startChannelSession(
    heldAt === "Codex departure note"
      ? optionsWithRecords(identity, directory, {
          ...options,
          hostRecords: {
            file: (sessionId) => join(directory, `${sessionId}.records`),
            open: new SavingStore(SESSION, true).open,
            leaves: (previous, next, move) =>
              before.note(previous, next, async (publish) => {
                if (armed && next === NEXT) await openReplacement()
                return move(publish)
              }),
          },
        })
      : sessionOptions(identity, directory, options),
  )
  try {
    armed = true
    await writeSessionHandoff(handoff, NEXT)
    const heartbeat = watched.changed()
    await settledInRealTime(
      "the replacement connection's reopen callback",
      reopenAsked.promise,
      state,
    )
    await settledInRealTime(
      "the end of the heartbeat that the /clear's write asked for",
      heartbeat,
      state,
    )
    await turnsUntil("a third connection asked for and held", () => isThirdAsked, { state })
    expect({
      id: identity.id,
      deregistered: row.deregistered,
      forkMetadataReads: reads.forkReads(),
    }).toEqual({
      id: SESSION,
      deregistered: [],
      forkMetadataReads: heldAt === "session ID read" ? 0 : 1,
    })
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
    expect(spanned).toBe(1)
    expect(row.atReport).toEqual([
      { registered: true, relayConfirmedAtRegistration: true, relay: true },
    ])
    expect(row.deregistered).toEqual([{ sessionID: SESSION, afterSetUp: true }])
  } finally {
    reopened.resolve()
    thirdGiven.resolve()
    jest.useRealTimers()
    await session.shutdown()
  }
}

test.each(["session ID read", "fork metadata read", "Codex departure note"] as const)(
  "a /clear whose %s spans a reconnect waits for a replacement that stays open",
  clearAcrossReplacementClose,
)

test("a /clear whose handoff flush is followed by a final close waits for the replacement's set-up", async () => {
  jest.useFakeTimers()
  const SESSION = "ses_clear_flush_closed"
  const NEXT = "ses_clear_flush_closed_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 789)
  await writeSessionHandoff(handoff, SESSION)
  const first = new ClosedAfterItsNextFlush()
  const replacement = new AnsweredNats()
  const reopening = Promise.withResolvers<void>()
  const replacementGiven = Promise.withResolvers<void>()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const row = windowRow(SESSION, NEXT, replacement)
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: first,
      handoffPid: 789,
      watchHandoff: watched.watchHandoff,
      reopen: async () => {
        reopening.resolve()
        await replacementGiven.promise
        return { connection: replacement }
      },
      client: row.client(),
    }),
  )
  try {
    await settledInRealTime("the initial heartbeat", watched.changed(), row.state)
    first.closesAfterNextFlush = true
    await writeSessionHandoff(handoff, NEXT)
    await settledInRealTime(
      "the heartbeat across the flush and close",
      watched.changed(),
      row.state,
    )
    await settledInRealTime("a replacement connection asked for", reopening.promise, row.state)
    expect({
      id: identity.id,
      deregistered: row.deregistered,
      followedForNext: session.topics().filter((topic) => topic.includes(NEXT)),
    }).toEqual({ id: SESSION, deregistered: [], followedForNext: [] })

    replacementGiven.resolve()
    await turnsUntil("the old id registered on the replacement", row.isSetUp, { state: row.state })
    await settledInRealTime("the next heartbeat", watched.changed(), row.state)
    expect(row.deregistered).toEqual([{ sessionID: SESSION, afterSetUp: true }])
    expect(row.atReport).toEqual([
      { registered: true, relayConfirmedAtRegistration: true, relay: true },
    ])
  } finally {
    replacementGiven.resolve()
    jest.useRealTimers()
    await session.shutdown()
  }
})

class FlushFailingNats extends AnsweredNats {
  readonly failingFlushAsked = Promise.withResolvers<void>()
  readonly failFlush = Promise.withResolvers<void>()
  isFailing = true

  override async flush(): Promise<void> {
    if (!this.isFailing) return super.flush()
    this.failingFlushAsked.resolve()
    await this.failFlush.promise
    throw new Error("the replacement connection's flush timed out")
  }
}

test("a /clear read while a replacement connection's flush fails moves only after the listener accepts the old id with its relay confirmed on that connection", async () => {
  const SESSION = "ses_clear_unconfirmed"
  const NEXT = "ses_clear_unconfirmed_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 795)
  await writeSessionHandoff(handoff, SESSION)
  const first = new FakeNats()
  const replacement = new FlushFailingNats()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const accepted: { readonly sessionID: string; readonly relayConfirmed: boolean }[] = []
  const deregistered: { readonly sessionID: string; readonly afterAccepted: boolean }[] = []
  let rejecting = false
  const isOldAccepted = (): boolean =>
    accepted.some(({ sessionID, relayConfirmed }) => sessionID === SESSION && relayConfirmed)
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: first,
      handoffPid: 795,
      registrationSettleMs: 20,
      watchHandoff: watched.watchHandoff,
      reopen: async () => ({ connection: replacement }),
      client: recordingClient([], {
        subscribe: async (input) => {
          if (rejecting && input.sessionID === SESSION) {
            throw new Error("the listener rejected this registration")
          }
          accepted.push({
            sessionID: input.sessionID,
            relayConfirmed:
              input.delivery !== undefined &&
              replacement.hasFlushed(deliverSubject(input.sessionID)),
          })
          return noInterest(input.sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          deregistered.push({ sessionID, afterAccepted: isOldAccepted() })
        },
      }),
    }),
  )
  const moved = (): { readonly id: string; readonly deregistered: typeof deregistered } => ({
    id: identity.id,
    deregistered: [...deregistered],
  })
  try {
    await settled("the initial heartbeat", watched.changed())
    const acceptedBeforeClose = accepted.length
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await settled("the replacement connection's first flush", replacement.failingFlushAsked.promise)
    await writeSessionHandoff(handoff, NEXT)
    const queued = watched.changed()
    replacement.failFlush.resolve()
    await settled("the heartbeat queued behind the failed flush", queued)
    const afterFailedFlush = moved()
    await settled("a heartbeat whose flush fails again", watched.changed())
    const afterUnconfirmed = moved()
    const acceptedUnconfirmed = accepted.slice(acceptedBeforeClose)

    replacement.isFailing = false
    rejecting = true
    await settled("a heartbeat whose registration of the old id is rejected", watched.changed())
    expect({
      afterFailedFlush,
      afterUnconfirmed,
      acceptedUnconfirmed,
      afterRejection: moved(),
    }).toEqual({
      afterFailedFlush: { id: SESSION, deregistered: [] },
      afterUnconfirmed: { id: SESSION, deregistered: [] },
      acceptedUnconfirmed: [],
      afterRejection: { id: SESSION, deregistered: [] },
    })

    rejecting = false
    await settled("a heartbeat whose registration of the old id is accepted", watched.changed())
    await settled("the heartbeat after that acceptance", watched.changed())
    expect(moved()).toEqual({
      id: NEXT,
      deregistered: [{ sessionID: SESSION, afterAccepted: true }],
    })
  } finally {
    replacement.failFlush.resolve()
    await session.shutdown()
  }
})

test("a late registration reply from a closed replacement does not settle a second connection loss", async () => {
  const SESSION = "ses_clear_second_loss"
  const NEXT = "ses_clear_second_loss_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 799)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const first = new FakeNats()
  const second = new AnsweredNats()
  const third = new AnsweredNats()
  const notifier = new FakeNotifier()
  const secondRegistration = Promise.withResolvers<void>()
  const replyToSecond = Promise.withResolvers<void>()
  const thirdDial = Promise.withResolvers<void>()
  const giveThird = Promise.withResolvers<void>()
  const thirdRegistration = Promise.withResolvers<void>()
  const deleted: string[] = []
  let dials = 0
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: first,
      notifier,
      handoffPid: 799,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      reopen: async () => {
        dials += 1
        if (dials === 1) return { connection: second }
        thirdDial.resolve()
        await giveThird.promise
        return { connection: third }
      },
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          if (sessionID === SESSION && second.hasFlushed(deliverSubject(SESSION))) {
            secondRegistration.resolve()
            await replyToSecond.promise
          }
          if (sessionID === SESSION && third.hasFlushed(deliverSubject(SESSION))) {
            thirdRegistration.resolve()
          }
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          deleted.push(sessionID)
        },
      }),
    }),
  )
  try {
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await settled("the second connection's registration request", secondRegistration.promise)
    await second.closeForGood(serverRefusal("Authorization Violation"))
    await writeSessionHandoff(handoff, NEXT)
    const heartbeat = watched.changed()
    replyToSecond.resolve()
    await settled("the late reply and the heartbeat after it", heartbeat)
    await settled("the third dial", thirdDial.promise)
    expect({ id: identity.id, deleted }).toEqual({ id: SESSION, deleted: [] })
    expect(notices(notifier, "Envoy inbound restored")).toEqual([])

    giveThird.resolve()
    await settled("the third connection registering the old session", thirdRegistration.promise)
    await settled("a heartbeat after the third connection's reply", watched.changed())
    await settled("the heartbeat after settlement", watched.changed())
    expect({ id: identity.id, deleted }).toEqual({ id: NEXT, deleted: [SESSION] })
    expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
  } finally {
    replyToSecond.resolve()
    giveThird.resolve()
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

test("a /clear uses the replacement connection when the old session never opened a relay", async () => {
  const SESSION = "ses_clear_without_relay"
  const NEXT = "ses_clear_without_relay_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 796)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const first = new FakeNats()
  const replacement = new AnsweredNats()
  const openedReplacement = Promise.withResolvers<void>()
  const before = codexSessionsBefore(directory)
  const departure = join(codexInboxDirectory(directory, NEXT), "before.json")
  const deleted: string[] = []
  const registered: string[] = []
  const nextStore = new SavingStore(NEXT, true)
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      connection: first,
      handoffPid: 796,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      reopen: async () => {
        openedReplacement.resolve()
        return { connection: replacement }
      },
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          registered.push(sessionID)
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          deleted.push(sessionID)
        },
      }),
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: async (input) =>
          input.binding.sessionId === SESSION
            ? { kind: "unavailable", reason: "the old session's store is offline" }
            : nextStore.open(input),
        leaves: before.note,
      },
    }),
  )
  try {
    expect(registered).toEqual([])
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await settled("the replacement dial", openedReplacement.promise)
    await settled("a heartbeat after the replacement dial", watched.changed())
    await writeSessionHandoff(handoff, NEXT)
    await withHostFileLock(departure, async () => {
      await settled("the handoff that encounters the publication lock", watched.changed())
      expect({ id: identity.id, registered, deleted }).toEqual({
        id: SESSION,
        registered: [],
        deleted: [SESSION],
      })
    })
    await settled("the handoff after releasing the lock", watched.changed())
    expect({ id: identity.id, registered }).toEqual({ id: NEXT, registered: [NEXT] })
  } finally {
    await session.shutdown()
  }
})

async function stopDuringHandoff(
  heldAt: Exclude<HandoffStep, "Codex departure note">,
): Promise<void> {
  const SESSION = "ses_clear_stop"
  const NEXT = "ses_clear_stop_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 784)
  const before = codexSessionsBefore(directory)
  const watched = handoffTrigger()
  const store = new SavingStore(SESSION, true)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const connection = new AnswerHeldNats()
  const unregistered: string[] = []
  let notesStarted = 0
  const stepStarted = Promise.withResolvers<void>()
  const releaseStep = Promise.withResolvers<void>()
  const hold = async (): Promise<void> => {
    stepStarted.resolve()
    await releaseStep.promise
  }
  const read = holdHandoffRead(heldAt, NEXT, hold)
  await writeSessionHandoff(handoff, SESSION)
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      connection,
      handoffPid: 784,
      registrationSettleMs: 20,
      watchHandoff: watched.watchHandoff,
      client: recordingClient([], {
        unregisterSession: async ({ sessionID }) => {
          unregistered.push(sessionID)
          if (heldAt === "deregistration" && unregistered.length === 1) await hold()
        },
      }),
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: store.open,
        leaves: (previous, next, move) => {
          notesStarted += 1
          return before.note(previous, next, move)
        },
      },
    }),
  )
  try {
    await settled("the initial heartbeat", watched.changed())
    if (heldAt === "handoff flush") connection.holdAnswer = hold
    await writeSessionHandoff(handoff, NEXT)
    const heartbeat = watched.changed()
    await settled(`the heartbeat's ${heldAt}, held`, stepStarted.promise)
    await settled(
      "a shutdown that keeps the registration, while the heartbeat's step is held",
      session.shutdown(async () => true),
    )
    releaseStep.resolve()
    await settled("the heartbeat returning from its held step", heartbeat)
    expect({
      id: identity.id,
      codexNote: await before.of(NEXT),
      forkMetadataReads: read.forkReads(),
      notesStarted,
      unregistered,
    }).toEqual({
      id: SESSION,
      codexNote: [],
      forkMetadataReads: heldAt === "session ID read" ? 0 : 1,
      notesStarted: heldAt === "handoff flush" || heldAt === "deregistration" ? 1 : 0,
      unregistered: heldAt === "deregistration" ? [SESSION] : [],
    })
  } finally {
    releaseStep.resolve()
    await session.shutdown()
  }
}

test.each(["session ID read", "fork metadata read", "handoff flush", "deregistration"] as const)(
  "a %s that finishes after a shutdown that keeps the registration starts no later step of the move",
  stopDuringHandoff,
)

test("a /clear registration answered after shutdown writes no success report", async () => {
  const SESSION = "ses_clear_late_answer"
  const NEXT = "ses_clear_late_answer_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 792)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const registry = rejectingRegistry(identity, (sessionID) =>
    sessionID === NEXT ? "hold" : "accept",
  )
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      handoffPid: 792,
      registrationSettleMs: 20,
      watchHandoff: watched.watchHandoff,
      client: registry.client,
    }),
  )
  try {
    await writeSessionHandoff(handoff, NEXT)
    const heartbeat = watched.changed()
    await settled("the new id's held registration reply", registry.replyAsked)
    await settled("the session shutting down before the reply", session.shutdown())
    registry.releaseReply()
    await settled("the heartbeat receiving the late reply", heartbeat)

    expect({
      id: identity.id,
      newRegistrations: registry.registrationsOf(NEXT),
      deregistered: registry.deregistered,
      changes: registry.changes(),
    }).toEqual({
      id: NEXT,
      newRegistrations: [NEXT],
      deregistered: [SESSION, NEXT],
      changes: [],
    })
  } finally {
    registry.releaseReply()
    await session.shutdown()
  }
})

test("a /clear restores the old registration when the Codex departure note cannot be published", async () => {
  const SESSION = "ses_clear_publish_failure"
  const NEXT = "ses_clear_publish_failure_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 793)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const before = codexSessionsBefore(directory)
  const destination = join(codexInboxDirectory(directory, NEXT), "before.json")
  const nextSubject = `notifications.agent.${NEXT}`
  const registered = new Set<string>()
  let obstructPublish = true
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      handoffPid: 793,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          registered.add(sessionID)
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          if (sessionID === SESSION && obstructPublish) {
            await mkdir(destination)
            obstructPublish = false
          }
          registered.delete(sessionID)
        },
      }),
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: new SavingStore(SESSION, true).open,
        leaves: before.note,
      },
    }),
  )
  try {
    expect([...registered]).toEqual([SESSION])
    expect((await session.follow([nextSubject])).added).toContain(nextSubject)
    expect(session.topics()).toContain(nextSubject)
    await writeSessionHandoff(handoff, NEXT)
    await settled("the heartbeat whose departure file could not be placed", watched.changed())
    expect({ id: identity.id, obstructPublish, registered: [...registered] }).toEqual({
      id: SESSION,
      obstructPublish: false,
      registered: [SESSION],
    })
    expect(session.topics()).toContain(nextSubject)

    await rmdir(destination)
    expect(await before.of(NEXT)).toEqual([])
    await settled("the handoff after restoring the path", watched.changed())
    expect({ id: identity.id, registered: [...registered], before: await before.of(NEXT) }).toEqual(
      {
        id: NEXT,
        registered: [NEXT],
        before: [{ sessionId: SESSION, leftAt: expect.any(Number) }],
      },
    )
  } finally {
    await session.shutdown()
  }
})

test("a contended Codex departure retries restoring the old registration before another move", async () => {
  const SESSION = "ses_clear_publication_locked"
  const NEXT = "ses_clear_publication_locked_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 797)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const before = codexSessionsBefore(directory)
  const destination = join(codexInboxDirectory(directory, NEXT), "before.json")
  const registry: string[] = []
  const retries: (() => void)[] = []
  let rejectRestore = false
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      handoffPid: 797,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: (run) => {
        retries.push(run)
        return () => undefined
      },
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          if (sessionID === SESSION && rejectRestore) {
            registry.push(`refused ${sessionID}`)
            throw new Error("the listener refused the old registration")
          }
          registry.push(`registered ${sessionID}`)
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          registry.push(`deleted ${sessionID}`)
        },
      }),
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: new SavingStore(SESSION, true).open,
        leaves: before.note,
      },
    }),
  )
  try {
    await settled("startup registrations before the handoff", watched.changed())
    expect(registry.splice(0)).toContain(`registered ${SESSION}`)
    await writeSessionHandoff(handoff, NEXT)
    await withHostFileLock(destination, async () => {
      await settled("a contended publish with successful restoration", watched.changed())
      expect(registry.splice(0)).toEqual([`deleted ${SESSION}`, `registered ${SESSION}`])
      expect(await before.of(NEXT)).toEqual([])
      expect(retries).toHaveLength(1)

      rejectRestore = true
      const retry = retries[0]
      if (retry === undefined) throw new Error("publication failure scheduled no retry")
      retry()
      await settled("the scheduled retry and its queued heartbeat", watched.changed())
      expect(registry.splice(0)).toEqual([
        `deleted ${SESSION}`,
        `refused ${SESSION}`,
        `refused ${SESSION}`,
      ])
      expect(retries).toHaveLength(2)
    })

    rejectRestore = false
    await settled("restoration after the lock is released", watched.changed())
    expect({
      id: identity.id,
      operations: registry.splice(0),
      departures: await before.of(NEXT),
    }).toEqual({ id: SESSION, operations: [`registered ${SESSION}`], departures: [] })

    await settled("the move after restoration was accepted", watched.changed())
    expect({
      id: identity.id,
      operations: registry,
      departures: await before.of(NEXT),
    }).toEqual({
      id: NEXT,
      operations: [`deleted ${SESSION}`, `registered ${NEXT}`],
      departures: [{ sessionId: SESSION, leftAt: expect.any(Number) }],
    })
  } finally {
    await session.shutdown()
  }
})

test("a /clear restores the old registration when the listener applied the DELETE but lost its reply", async () => {
  const SESSION = "ses_clear_delete_unanswered"
  const NEXT = "ses_clear_delete_unanswered_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 798)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const registered = new Set<string>()
  let loseReply = true
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      handoffPid: 798,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          registered.add(sessionID)
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          registered.delete(sessionID)
          if (loseReply) {
            loseReply = false
            throw new EnvoyUnansweredError("the DELETE lost its reply")
          }
        },
      }),
    }),
  )
  try {
    expect([...registered]).toEqual([SESSION])
    await writeSessionHandoff(handoff, NEXT)
    await settled("the heartbeat whose DELETE lost its reply", watched.changed())
    expect({ id: identity.id, registered: [...registered] }).toEqual({
      id: SESSION,
      registered: [SESSION],
    })
    await settled("the handoff after restoring the old registration", watched.changed())
    expect({ id: identity.id, registered: [...registered] }).toEqual({
      id: NEXT,
      registered: [NEXT],
    })
  } finally {
    await session.shutdown()
  }
})

test("a second Codex handoff waits for the staged departure and carries both old sessions", async () => {
  const OLD = "ses_staged_old"
  const NEXT = "ses_staged_next"
  const LATEST = "ses_staged_latest"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 795)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(OLD, "/tmp")
  const before = codexSessionsBefore(directory)
  const staged = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const moves: string[] = []
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      handoffPid: 795,
      watchHandoff: watched.watchHandoff,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: new SavingStore(OLD, true).open,
        leaves: (previous, next, move) =>
          before.note(previous, next, async (publish) => {
            moves.push(`${previous} -> ${next}`)
            if (next === NEXT) {
              staged.resolve()
              await release.promise
            }
            return move(publish)
          }),
      },
    }),
  )
  try {
    await writeSessionHandoff(handoff, NEXT)
    const first = watched.changed()
    await settled("the first departure note being staged", staged.promise)
    await writeSessionHandoff(handoff, LATEST)
    const second = watched.changed()
    expect({
      id: identity.id,
      intermediateHistory: await before.of(NEXT),
      finalHistory: await before.of(LATEST),
      moves,
    }).toEqual({
      id: OLD,
      intermediateHistory: [],
      finalHistory: [],
      moves: [`${OLD} -> ${NEXT}`],
    })
    release.resolve()
    await settled("both handoffs finishing", Promise.all([first, second]))
    expect({
      id: identity.id,
      history: (await before.of(LATEST)).map(({ sessionId }) => sessionId),
      moves,
    }).toEqual({
      id: LATEST,
      history: [NEXT, OLD],
      moves: [`${OLD} -> ${NEXT}`, `${NEXT} -> ${LATEST}`],
    })
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

test("a Codex departure note that a close for good interrupts before a replacement connection opens starts no flush of the closed connection", async () => {
  const SESSION = "ses_clear_unreplaced"
  const NEXT = "ses_clear_unreplaced_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 791)
  await writeSessionHandoff(handoff, SESSION)
  const first = new FakeNats()
  const identity = new SessionIdentity(SESSION, "/tmp")
  const before = codexSessionsBefore(directory)
  const watched = handoffTrigger()
  const reopenAsked = Promise.withResolvers<void>()
  const replacementGiven = Promise.withResolvers<void>()
  let flushesAtClose = Number.NaN
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      connection: first,
      handoffPid: 791,
      watchHandoff: watched.watchHandoff,
      reopen: async () => {
        reopenAsked.resolve()
        await replacementGiven.promise
        return { connection: new FakeNats() }
      },
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: new SavingStore(SESSION, true).open,
        leaves: (previous, next, move) =>
          before.note(previous, next, async (publish) => {
            await first.closeForGood(serverRefusal("Authorization Violation"))
            await settled("the replacement connection's reopen callback", reopenAsked.promise)
            flushesAtClose = first.flushes
            return move(publish)
          }),
      },
    }),
  )
  try {
    await settled("the initial heartbeat", watched.changed())
    await writeSessionHandoff(handoff, NEXT)
    await settled("the heartbeat that the /clear's write asked for", watched.changed())
    expect({ id: identity.id, flushesAfterClose: first.flushes - flushesAtClose }).toEqual({
      id: SESSION,
      flushesAfterClose: 0,
    })
  } finally {
    replacementGiven.resolve()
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
  const holdFirst = Promise.withResolvers<void>()
  const firstAsked = Promise.withResolvers<void>()
  const holdFollowUp = Promise.withResolvers<void>()
  const followUpAsked = Promise.withResolvers<void>()
  let isFirstHoldArmed = false
  let isFollowUpHeld = false
  type Request = "afterSkipped" | "afterLatest"
  const answers: Partial<Record<Request, "pending" | "fulfilled" | "rejected">> = {}
  const answered = (name: Request, asked: Promise<void>): Promise<void> => {
    answers[name] = "pending"
    asked.then(
      () => {
        answers[name] = "fulfilled"
      },
      () => {
        answers[name] = "rejected"
      },
    )
    return asked
  }
  let isRowWriting = false
  const state = (): string =>
    JSON.stringify({ id: identity.id, handoffReads, registered, deregistered, adopted, answers })
  const readHandoff = sessionIdentity.readSessionHandoff
  const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    const read = await readHandoff(file)
    if (!isRowWriting) handoffReads.push(read)
    return read
  })
  onTestFinished(() => reads.mockRestore())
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
          if (isFirstHoldArmed) {
            isFirstHoldArmed = false
            firstAsked.resolve()
            await holdFirst.promise
          } else if (input.sessionID === LATEST && !isFollowUpHeld) {
            isFollowUpHeld = true
            followUpAsked.resolve()
            await holdFollowUp.promise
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
    isFirstHoldArmed = true
    const heldHeartbeat = watched.changed()
    await settledInRealTime("the held heartbeat's registration", firstAsked.promise, state)
    const readsAtHold = handoffReads.length
    const registeredAtHold = registered.length
    await writeHandoff(SKIPPED)
    const afterSkipped = answered("afterSkipped", watched.changed())
    await writeHandoff(LATEST)
    const afterLatest = answered("afterLatest", watched.changed())
    holdFirst.resolve()
    await settledInRealTime("the end of the held heartbeat", heldHeartbeat, state)
    await settledInRealTime("the follow-up heartbeat's registration", followUpAsked.promise, state)
    expect(answers).toEqual({ afterSkipped: "pending", afterLatest: "pending" })
    holdFollowUp.resolve()
    await settledInRealTime(
      "the end of the follow-up heartbeat, which both requests wait for",
      Promise.all([afterSkipped, afterLatest]),
      state,
    )
    expect(answers).toEqual({ afterSkipped: "fulfilled", afterLatest: "fulfilled" })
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
    holdFirst.resolve()
    holdFollowUp.resolve()
    jest.useRealTimers()
    await session.shutdown()
  }
})

type RegistrationAnswer = "accept" | "reject" | "unreached" | "hold"

function answersInOrder(
  sessionID: string,
  ...answers: RegistrationAnswer[]
): (asked: string) => RegistrationAnswer {
  return (asked) => (asked === sessionID ? (answers.shift() ?? "accept") : "accept")
}

function rejectingRegistry(
  identity: SessionIdentity,
  answer: (sessionID: string) => RegistrationAnswer,
) {
  const written: string[] = []
  const registered: string[] = []
  const rejected: string[] = []
  const deregistered: string[] = []
  const replyAsked = Promise.withResolvers<void>()
  const reply = Promise.withResolvers<void>()
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  return {
    rejected,
    deregistered,
    replyAsked: replyAsked.promise,
    releaseReply: (): void => reply.resolve(),
    output: (): string => written.join(""),
    registrationsOf: (sessionID: string): string[] =>
      registered.filter((registeredID) => registeredID === sessionID),
    changes: (): string[] =>
      written
        .join("")
        .split("\n")
        .filter((line) => line.includes("session id changed")),
    state: (): string =>
      JSON.stringify({ id: identity.id, registered, deregistered, stderr: written.join("") }),
    client: recordingClient([], {
      subscribe: async (input) => {
        registered.push(input.sessionID)
        const given = answer(input.sessionID)
        if (given === "reject" || given === "unreached") {
          rejected.push(input.sessionID)
          if (given === "unreached") {
            throw new EnvoyUnreachedError("the registration never reached the listener")
          }
          throw new Error("the listener rejected this registration")
        }
        if (given === "hold") {
          replyAsked.resolve()
          await reply.promise
        }
        return noInterest(input.sessionID)
      },
      unregisterSession: async ({ sessionID }) => {
        deregistered.push(sessionID)
      },
    }),
  }
}

test("a /clear whose first registration under the new id the listener rejects is reported once, when a later registration under the new id succeeds", async () => {
  jest.useFakeTimers()
  const SESSION = "ses_clear_rejected"
  const NEXT = "ses_clear_rejected_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 786)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const report = `envoy: session id changed ${SESSION} -> ${NEXT}; re-registered`
  const registry = rejectingRegistry(identity, answersInOrder(NEXT, "reject", "hold"))
  const { state } = registry
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      handoffPid: 786,
      watchHandoff: watched.watchHandoff,
      client: registry.client,
    }),
  )
  try {
    await settledInRealTime("the end of the first heartbeat", watched.changed(), state)
    await writeSessionHandoff(handoff, NEXT)
    await settledInRealTime(
      "the end of the heartbeat whose registration under the new id is rejected",
      watched.changed(),
      state,
    )
    expect({
      id: identity.id,
      deregistered: registry.deregistered,
      rejected: registry.rejected,
    }).toEqual({
      id: NEXT,
      deregistered: [SESSION],
      rejected: [NEXT],
    })
    expect(registry.registrationsOf(NEXT)).toEqual([NEXT])
    expect(registry.output()).toContain("envoy-channel: registry heartbeat failed")
    expect(registry.changes()).toEqual([])
    const later = watched.changed()
    await settledInRealTime(
      "the listener asked to register the new id again",
      registry.replyAsked,
      state,
    )
    expect(registry.changes()).toEqual([])
    registry.releaseReply()
    await settledInRealTime(
      "the end of a later heartbeat, whose registration under the new id succeeds",
      later,
      state,
    )
    expect(registry.registrationsOf(NEXT)).toEqual([NEXT, NEXT])
    expect(registry.changes()).toEqual([report])
    await settledInRealTime("the end of one more heartbeat", watched.changed(), state)
    expect(registry.registrationsOf(NEXT)).toEqual([NEXT, NEXT, NEXT])
    expect(registry.changes()).toEqual([report])
  } finally {
    registry.releaseReply()
    jest.useRealTimers()
    await session.shutdown()
  }
})

test("a /clear made after an earlier /clear's registration was rejected is reported once, from the id last registered to the newest id", async () => {
  jest.useFakeTimers()
  const SESSION = "ses_clear_rejected_first"
  const REJECTED = "ses_clear_rejected_first_b"
  const LATEST = "ses_clear_rejected_first_c"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 787)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const report = `envoy: session id changed ${SESSION} -> ${LATEST}; re-registered`
  const latestAnswers = answersInOrder(LATEST, "hold")
  const registry = rejectingRegistry(identity, (sessionID) =>
    sessionID === REJECTED ? "reject" : latestAnswers(sessionID),
  )
  const { registrationsOf, changes, state } = registry
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      handoffPid: 787,
      watchHandoff: watched.watchHandoff,
      client: registry.client,
    }),
  )
  try {
    await settledInRealTime("the end of the first heartbeat", watched.changed(), state)
    await writeSessionHandoff(handoff, REJECTED)
    await settledInRealTime(
      "the end of the heartbeat whose registration under the first new id is rejected",
      watched.changed(),
      state,
    )
    expect({ id: identity.id, registered: registrationsOf(REJECTED), changes: changes() }).toEqual({
      id: REJECTED,
      registered: [REJECTED],
      changes: [],
    })
    await writeSessionHandoff(handoff, LATEST)
    const latest = watched.changed()
    await settledInRealTime(
      "the listener asked to register the newest id",
      registry.replyAsked,
      state,
    )
    expect(changes()).toEqual([])
    registry.releaseReply()
    await settledInRealTime(
      "the end of the heartbeat whose registration under the second new id succeeds",
      latest,
      state,
    )
    expect({ id: identity.id, registered: registrationsOf(LATEST), changes: changes() }).toEqual({
      id: LATEST,
      registered: [LATEST],
      changes: [report],
    })
    await settledInRealTime("the end of one more heartbeat", watched.changed(), state)
    expect({ registered: registrationsOf(LATEST), changes: changes() }).toEqual({
      registered: [LATEST, LATEST],
      changes: [report],
    })
  } finally {
    registry.releaseReply()
    jest.useRealTimers()
    await session.shutdown()
  }
})

test("a return to the registered id after a /clear whose registration the listener rejected writes no session id change", async () => {
  jest.useFakeTimers()
  const SESSION = "ses_clear_returned"
  const REJECTED = "ses_clear_returned_b"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 788)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const registry = rejectingRegistry(identity, (sessionID) =>
    sessionID === REJECTED ? "reject" : "accept",
  )
  const { registrationsOf, changes, state } = registry
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      handoffPid: 788,
      watchHandoff: watched.watchHandoff,
      client: registry.client,
    }),
  )
  try {
    await settledInRealTime("the end of the first heartbeat", watched.changed(), state)
    await writeSessionHandoff(handoff, REJECTED)
    await settledInRealTime(
      "the end of the heartbeat whose registration under the new id is rejected",
      watched.changed(),
      state,
    )
    expect({ id: identity.id, registered: registrationsOf(REJECTED), changes: changes() }).toEqual({
      id: REJECTED,
      registered: [REJECTED],
      changes: [],
    })
    const registeredBeforeReturn = registrationsOf(SESSION).length
    await writeSessionHandoff(handoff, SESSION)
    await settledInRealTime(
      "the end of the heartbeat that returns to the registered id",
      watched.changed(),
      state,
    )
    expect({
      id: identity.id,
      registeredOnReturn: registrationsOf(SESSION).length - registeredBeforeReturn,
      deregistered: registry.deregistered,
      changes: changes(),
    }).toEqual({
      id: SESSION,
      registeredOnReturn: 1,
      deregistered: [SESSION, REJECTED],
      changes: [],
    })
  } finally {
    jest.useRealTimers()
    await session.shutdown()
  }
})

async function clearRegisteredOutsideAHeartbeat(
  by: "a follow" | "a reconnect" | "a capabilities change" | "an automatic retry",
): Promise<void> {
  jest.useFakeTimers()
  const SESSION = "ses_clear_unbeaten"
  const NEXT = "ses_clear_unbeaten_b"
  const LATEST = "ses_clear_unbeaten_c"
  const TOPIC = "notifications.dispatch.issue.DSP-2"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 790)
  const identity = new SessionIdentity(SESSION, "/tmp")
  const watched = handoffTrigger()
  const first = new FakeNats()
  const replacement = new FakeNats()
  const registry = rejectingRegistry(
    identity,
    answersInOrder(NEXT, by === "an automatic retry" ? "unreached" : "reject", "hold"),
  )
  const retry = Promise.withResolvers<() => void>()
  const { changes } = registry
  let handoffReads = 0
  const readHandoff = sessionIdentity.readSessionHandoff
  const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    handoffReads += 1
    return readHandoff(file)
  })
  onTestFinished(() => reads.mockRestore())
  const state = (): string => `${JSON.stringify({ handoffReads })} ${registry.state()}`
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
      connection: first,
      handoffPid: 790,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: (run) => {
        retry.resolve(run)
        return () => undefined
      },
      reopen: async () => ({ connection: replacement }),
      client: registry.client,
    }),
  )
  try {
    await settledInRealTime("the end of the first heartbeat", watched.changed(), state)
    await writeSessionHandoff(handoff, NEXT)
    await settledInRealTime(
      "the end of the heartbeat whose registration under the new id is rejected",
      watched.changed(),
      state,
    )
    expect({ id: identity.id, rejected: registry.rejected, changes: changes() }).toEqual({
      id: NEXT,
      rejected: [NEXT],
      changes: [],
    })
    const readsAtRejection = handoffReads
    const following = by === "a follow" ? session.follow([TOPIC]) : undefined
    if (by === "a reconnect") await first.closeForGood(serverRefusal("Authorization Violation"))
    if (by === "a capabilities change") session.capabilitiesChanged()
    if (by === "an automatic retry") {
      const run = await settledInRealTime(
        "the registration lane's scheduled retry",
        retry.promise,
        state,
      )
      run()
    }
    await settledInRealTime(
      `${by}'s registration of the new id, asked of the listener`,
      registry.replyAsked,
      state,
    )
    expect(changes()).toEqual([])
    registry.releaseReply()
    await turnsUntil(
      "a session id change written once the listener accepted the new id",
      () => changes().length > 0,
      { state },
    )
    expect({ changes: changes(), heartbeatReads: handoffReads - readsAtRejection }).toEqual({
      changes: [`envoy: session id changed ${SESSION} -> ${NEXT}; re-registered`],
      heartbeatReads: 0,
    })
    if (following !== undefined) {
      expect(await settledInRealTime("the follow", following, state)).toEqual({
        added: [TOPIC],
        warnings: [],
      })
    }
    await writeSessionHandoff(handoff, LATEST)
    await settledInRealTime(
      "the end of the heartbeat that takes the next /clear",
      watched.changed(),
      state,
    )
    expect({ id: identity.id, changes: changes() }).toEqual({
      id: LATEST,
      changes: [
        `envoy: session id changed ${SESSION} -> ${NEXT}; re-registered`,
        `envoy: session id changed ${NEXT} -> ${LATEST}; re-registered`,
      ],
    })
  } finally {
    registry.releaseReply()
    jest.useRealTimers()
    await session.shutdown()
  }
}

test.each(["a follow", "a reconnect", "a capabilities change", "an automatic retry"] as const)(
  "a /clear whose registration the listener rejected is reported when %s registers the new id, before any heartbeat, and the next /clear is reported from that id",
  clearRegisteredOutsideAHeartbeat,
)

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
