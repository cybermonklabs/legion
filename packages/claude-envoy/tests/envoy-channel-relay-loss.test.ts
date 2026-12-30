import { afterEach, expect, jest, spyOn, test } from "bun:test"
import { join } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import type { SubscribeInput } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled } from "@legion/test-fixtures/wait"
import { ProtocolHandler } from "@nats-io/nats-core/internal"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import {
  type ChannelSession,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import * as sessionIdentity from "../src/session-identity"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  connectionClosedError,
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
    const nats = new FakeNats()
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
        async () => relaySubscribes() >= backAt + 3,
        "three attempts the server refused",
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

function windowRow(session: string, next: string, second: FakeNats, registered: readonly string[]) {
  const report = `envoy: session id changed ${session} -> ${next}; re-registered`
  const written: string[] = []
  const atReport: { readonly registered: boolean; readonly relay: boolean }[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    const text = String(chunk)
    written.push(text)
    if (text.includes(report)) {
      atReport.push({
        registered: registered.includes(next),
        relay: second.subscriptions.has(deliverSubject(next)),
      })
    }
    return true
  })
  return {
    atReport,
    stderr,
    completed: async (): Promise<void> => {
      await waitFor(
        async () =>
          registered.includes(next) &&
          second.subscriptions.has(deliverSubject(next)) &&
          atReport.length > 0,
        "the /clear's report, with the new id registered and its relay subscribed",
        () => JSON.stringify({ registered, atReport, stderr: written.join("") }),
      )
    },
  }
}

test(
  "a /clear read by a heartbeat held behind a registry write as the new connection opens waits for that connection's set-up, then completes and is reported once",
  async () => {
    useRowGuard(WINDOW_ROW_MS)
    const SESSION = "ses_clear_window"
    const NEXT = "ses_clear_window_next"
    const TOPIC = "notifications.dispatch.issue.DSP-1"
    const directory = scratchState()
    const handoff = sessionHandoffFile(directory, 781)
    await writeSessionHandoff(handoff, SESSION)
    const first = new FakeNats()
    const second = new FakeNats()
    const reopened = Promise.withResolvers<void>()
    const reopenAsked = Promise.withResolvers<void>()
    let held: PromiseWithResolvers<void> | undefined
    const heldAsked = Promise.withResolvers<void>()
    const retries: (() => void)[] = []
    const registered: string[] = []
    let registeredAtReopen: number | undefined
    let windowReads = 0
    const readHandoff = sessionIdentity.readSessionHandoff
    const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
      const read = await readHandoff(file)
      if (
        read === NEXT &&
        second.subscriptions.has(deliverSubject(SESSION)) &&
        registered.length === registeredAtReopen
      ) {
        windowReads += 1
      }
      return read
    })
    const row = windowRow(SESSION, NEXT, second, registered)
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
        reopen: async () => {
          reopenAsked.resolve()
          await reopened.promise
          return { connection: second }
        },
        client: recordingClient([], {
          subscribe: async (input) => {
            registered.push(input.sessionID)
            return noInterest(input.sessionID)
          },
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
      await settled("the replacement connection's reopen callback", reopenAsked.promise)
      await writeSessionHandoff(handoff, NEXT)
      await waitFor(
        async () => retries.length > 0,
        "a retry armed by a failed heartbeat",
        () => JSON.stringify({ registered }),
      )
      held = Promise.withResolvers<void>()
      const unfollowed = session.unfollow([TOPIC])
      await settled("the unsubscribe entering the held registry callback", heldAsked.promise)
      retries.at(-1)?.()
      registeredAtReopen = registered.length
      reopened.resolve()
      await waitFor(
        async () => second.subscriptions.has(deliverSubject(SESSION)),
        "the replacement connection taken",
        () => JSON.stringify({ registered }),
      )
      expect(registered).not.toContain(NEXT)
      held.resolve()
      expect((await unfollowed).removed).toEqual([TOPIC])
      await row.completed()
      if (windowReads === 0) {
        throw new Error("no heartbeat read the /clear in the window: the row opened no window")
      }
      expect(row.atReport).toEqual([{ registered: true, relay: true }])
    } finally {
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
    const second = new FakeNats()
    const reopened = Promise.withResolvers<void>()
    const reopenAsked = Promise.withResolvers<void>()
    const registered: string[] = []
    const row = windowRow(SESSION, NEXT, second, registered)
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
          () => JSON.stringify({ registered }),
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
        client: recordingClient([], {
          subscribe: async (input) => {
            registered.push(input.sessionID)
            return noInterest(input.sessionID)
          },
        }),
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
      expect(row.atReport).toEqual([{ registered: true, relay: true }])
    } finally {
      reads.mockRestore()
      row.stderr.mockRestore()
      await session.shutdown()
    }
  },
  WINDOW_ROW_MS,
)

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
    const view = projectRecords(binding, [])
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

function pass(): void {
  jest.advanceTimersByTime(1_000)
}

async function passes(most: number, until = () => false): Promise<void> {
  for (let passed = 0; passed < most && !until(); passed += 1) {
    pass()
    await turn()
  }
}

async function afterLeavingRefusingStore(
  { isFork, nextAnswers }: { readonly isFork: boolean; readonly nextAnswers: boolean },
  run: (rig: {
    readonly session: ChannelSession
    readonly nats: FakeNats
    readonly notifier: FakeNotifier
    readonly left: SavingStore
    readonly next: SavingStore
    readonly messageWaits: () => Promise<void>
  }) => Promise<void>,
): Promise<void> {
  jest.useFakeTimers()
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, process.pid)
  await writeSessionHandoff(handoff, LEFT)
  const left = new SavingStore(LEFT, false)
  const next = new SavingStore(NEXT, nextAnswers)
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    optionsWithRecords(new SessionIdentity(LEFT, "/tmp"), directory, {
      connection: nats,
      notifier,
      heartbeatMs: 1_000,
      handoffPid: process.pid,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: (request) => (request.binding.sessionId === LEFT ? left : next).open(request),
      },
    }),
  )
  const messageWaits = async (): Promise<void> => {
    await turnsUntil(
      "the next session's relay",
      () => nats.subscriptions.has(deliverSubject(NEXT)),
      { each: pass },
    )
    nats.emitRelay(NEXT, {
      subject: `notifications.agent.${NEXT}`,
      seq: 4,
      raw: JSON.stringify({
        event_id: "evt-after-leaving",
        source: "agent",
        source_session: "ses_peer",
        topic: `notifications.agent.${NEXT}`,
        dedupe_key: "delivery-after-leaving",
        issued_at: 1_760_000_000_000,
        payload_summary: "peer message to the next session",
      }),
      reply: "_INBOX.after-leaving",
    })
    await turnsUntil(
      "the message shown to the next session",
      () => notifier.notifications.some(({ eventId }) => eventId === "evt-after-leaving"),
      { each: pass },
    )
  }
  try {
    void session.follow([FOLLOWED])
    await turnsUntil("a refused save of the session to leave", () => left.refusals > 0, {
      each: pass,
    })
    await writeSessionHandoff(handoff, NEXT, isFork)
    await run({ session, nats, notifier, left, next, messageWaits })
  } finally {
    let isOver = false
    const ending = session.shutdown().finally(() => {
      isOver = true
    })
    await turnsUntil("the session's end", () => isOver, { each: pass })
    await ending
  }
}

test("a save that the store of a left session still refuses is no outage of the next session", async () => {
  useRowGuard(30_000)
  await afterLeavingRefusingStore(
    { isFork: false, nextAnswers: true },
    async ({ nats, notifier, left, messageWaits }) => {
      await messageWaits()
      const refusedBefore = left.refusals
      await passes(62)
      expect(left.refusals).toBeGreaterThan(refusedBefore)
      expect(nats.repliesOn("_INBOX.after-leaving")).not.toContain("done")
      expect(notices(notifier, "Envoy inbound unavailable")).toEqual([])
    },
  )
}, 30_000)

test("a save that the store of a left session takes at last ends no outage of the next session", async () => {
  useRowGuard(30_000)
  await afterLeavingRefusingStore(
    { isFork: false, nextAnswers: false },
    async ({ session, notifier, left, next, messageWaits }) => {
      const unavailable = () => notices(notifier, "Envoy inbound unavailable")
      const restored = () => notices(notifier, "Envoy inbound restored")
      await messageWaits()
      void session.follow([FOLLOWED_LATER])
      await turnsUntil("the next session's outage told", () => unavailable().length > 0, {
        each: pass,
      })
      expect(unavailable()[0]).toContain(`the store of ${NEXT} is full`)

      left.answers = true
      await turnsUntil("the left session's follow saved", () => left.saved.length > 0, {
        each: pass,
      })
      await passes(62)
      expect(restored()).toEqual([])
      expect(unavailable()).toHaveLength(1)

      next.answers = true
      await turnsUntil("the next session's follow saved", () => next.saved.length > 0, {
        each: pass,
      })
      expect(next.follows()).toEqual([FOLLOWED_LATER])
      expect(restored()).toHaveLength(1)
    },
  )
}, 30_000)

test("a fork saves its follows and opens its relay while the store of the session that it left refuses", async () => {
  useRowGuard(30_000)
  await afterLeavingRefusingStore(
    { isFork: true, nextAnswers: true },
    async ({ nats, left, next }) => {
      const hasRelay = () => nats.subscriptions.has(deliverSubject(NEXT))
      await passes(500, hasRelay)
      expect(hasRelay()).toBe(true)
      expect(next.follows()).toEqual([FOLLOWED])
      expect(left.saved).toEqual([])

      left.answers = true
      await turnsUntil("the left session's follow saved", () => left.saved.length > 0, {
        each: pass,
      })
      expect(left.follows()).toEqual([FOLLOWED])
    },
  )
}, 30_000)
