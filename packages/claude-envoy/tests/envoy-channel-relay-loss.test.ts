import { expect, spyOn, test } from "bun:test"
import { unwatchFile } from "node:fs"
import { join } from "node:path"
import { setImmediate as turn } from "node:timers/promises"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import { type ManualClock, manualClock } from "@legion/envoy-client/test/manual-clock"
import type { SubscribeInput } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settled } from "@legion/test-fixtures/wait"
import { ProtocolHandler } from "@nats-io/nats-core/internal"
import { type DeliveryRecords, RECORDS_CLOSE_MS } from "../src/claude-record-delivery"
import { createCodexHostRecords } from "../src/codex/codex-host-records"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import {
  type ChannelSession,
  type OpenHostRecords,
  STOP_ANSWERS_WAIT_MS,
  startChannelSession,
} from "../src/envoy-channel-server"
import { INBOUND_RESTORED_LINES } from "../src/inbound-outage-lines"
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

function serverRefusal(text: string): Error {
  return ProtocolHandler.toError(text)
}

function notices(notifier: FakeNotifier, heading: string, isOfRecords = false): string[] {
  return notifier.notifications
    .filter(
      ({ content, eventId, line }) =>
        eventId === undefined &&
        (line?.of === "records") === isOfRecords &&
        content.includes(heading),
    )
    .map((written) => written.content)
}

function noticeNames(notifier: FakeNotifier): string[] {
  return notifier.notifications.map(
    ({ content }) => /notice: (.+)/.exec(content)?.[1] ?? content.slice(0, 80),
  )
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
      hostRecords: recordsInMemory(directory),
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
  let handoffReads = 0
  const readHandoff = sessionIdentity.readSessionHandoff
  const reads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    const read = await readHandoff(file)
    if (file === handoff && read === NEXT) handoffReads += 1
    return read
  })
  try {
    await writeSessionHandoff(handoff, NEXT)
    await waitFor(
      async () => notices(notifier, "Envoy inbound unavailable").length === 1,
      "the outage told",
      () => JSON.stringify({ moves, registered }),
    )
    expect(notices(notifier, "Envoy inbound unavailable")[0]).toContain(
      "because its relay subject could not be opened: Authorization Violation",
    )
    const callsBefore = first.flushes + first.subscribes
    const readsBefore = handoffReads
    await waitFor(
      async () => handoffReads >= readsBefore + 8,
      "eight more reads of the new session's handoff while the connection is closed",
      () => JSON.stringify({ handoffReads, moves, registered }),
    )
    expect(moves).toEqual([])
    expect(first.flushes + first.subscribes).toBe(callsBefore)
    expect(registered).not.toContain(NEXT)

    reopened.resolve()
    await waitFor(
      async () =>
        registered.includes(NEXT) &&
        second.subscriptions.has(deliverSubject(NEXT)) &&
        notices(notifier, "Envoy inbound restored").length === 1,
      "the /clear completed on the new connection, and the end told",
      () =>
        JSON.stringify({
          moves,
          registrations: registered.length,
          isNextRegistered: registered.includes(NEXT),
          nextSubscriptions: second.liveSubscriptions(deliverSubject(NEXT)),
          notices: noticeNames(notifier),
        }),
    )
    expect(moves).toEqual(["second"])
    expect(notices(notifier, "Envoy inbound unavailable")).toHaveLength(1)
    expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
  } finally {
    reads.mockRestore()
    await session.shutdown()
  }
}, 30_000)

const MOVED_FROM = "019c0000-1234-7000-8000-000000000001"
const MOVED_TO = "019c0000-1234-7000-8000-000000000002"
const MOVED_RELAY = deliverSubject(MOVED_TO)

type SessionOverrides = NonNullable<Parameters<typeof sessionOptions>[2]>
type OverridesIn = (directory: string) => SessionOverrides

interface MovedRig {
  readonly session: ChannelSession
  readonly notifier: FakeNotifier
  readonly registered: readonly string[]
  readonly told: () => { readonly unavailable: number; readonly restored: number }
  readonly failedHeartbeat: () => Promise<void>
  readonly nextHeartbeat: () => void
}

async function inSessionMovedAtStart<Result>(
  overridesIn: OverridesIn,
  run: (rig: MovedRig) => Promise<Result>,
): Promise<Result> {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, process.pid)
  await writeSessionHandoff(handoff, MOVED_TO)
  const notifier = new FakeNotifier()
  const registered: string[] = []
  const retries: (() => void)[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(MOVED_FROM, "/tmp"), directory, {
      notifier,
      handoffPid: process.pid,
      scheduleRetry: (retry) => {
        retries.push(retry)
        return () => undefined
      },
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          registered.push(sessionID)
          return noInterest(sessionID)
        },
      }),
      ...overridesIn(directory),
    }),
  )
  unwatchFile(handoff)
  const told = () => ({
    unavailable: notices(notifier, "Envoy inbound unavailable").length,
    restored: notices(notifier, "Envoy inbound restored").length,
  })
  try {
    return await run({
      session,
      notifier,
      registered,
      told,
      failedHeartbeat: () =>
        waitFor(
          async () => retries.length > 0 && told().unavailable > 0,
          "a failed heartbeat and its outage told",
          () => JSON.stringify({ registered, told: told() }),
        ),
      nextHeartbeat: () => {
        retries.at(-1)?.()
      },
    })
  } finally {
    await session.shutdown()
  }
}

function refusesOnce(nats: FakeNats, subject: string): FakeNats {
  const subscribe = nats.subscribe.bind(nats)
  let isRefused = false
  nats.subscribe = (asked) => {
    if (asked !== subject || isRefused) return subscribe(asked)
    isRefused = true
    throw new Error("the connection takes no subscription")
  }
  return nats
}

const PEER_EVENT = "evt-after-the-subscription"

function sendPeerMessage(nats: FakeNats, sessionId: string): string {
  const reply = `_INBOX.${sessionId}`
  nats.emitRelay(sessionId, {
    subject: `notifications.agent.${sessionId}`,
    seq: 4,
    raw: JSON.stringify({
      event_id: PEER_EVENT,
      source: "agent",
      source_session: "ses_peer",
      topic: `notifications.agent.${sessionId}`,
      dedupe_key: "delivery-after-the-subscription",
      issued_at: 1_760_000_000_000,
      payload_summary: "peer message after the subscription",
    }),
    reply,
  })
  return reply
}

function shownPeerMessages(notifier: FakeNotifier): number {
  return notifier.notifications.filter(({ eventId }) => eventId === PEER_EVENT).length
}

function codexRecords(directory: string) {
  const open: OpenHostRecords = async ({ binding, listenerTopics, steps }) => {
    const records = createCodexHostRecords({
      binding,
      codexHome: directory,
      stateDirectory: directory,
      steps,
    })
    const opened = await takeOverCodexRecords({
      binding,
      records,
      stateDirectory: directory,
      listenerTopics,
    })
    return opened.kind === "found"
      ? { kind: "found", value: { records, view: opened.value } }
      : opened
  }
  return { open, file: (sessionId: string) => codexHostRecordsFile(directory, sessionId) }
}

interface MoveEnd {
  readonly answersAfterTurns: number
  readonly subscriptions: number
  readonly shown: number
  readonly unavailable: number
  readonly restored: number
}

async function movedAsItsConnectionCloses(
  answersAfterTurns: number,
  overridesIn: OverridesIn = () => ({}),
): Promise<MoveEnd> {
  const first = new FakeNats()
  const second = new FakeNats()
  const dialled = Promise.withResolvers<void>()
  const dial = Promise.withResolvers<{ readonly connection: FakeNats }>()
  const answerDial = async (): Promise<void> => {
    for (let turns = 0; turns < answersAfterTurns; turns += 1) await Promise.resolve()
    dial.resolve({ connection: second })
  }
  const isClosed = first.isClosed.bind(first)
  let opensNext = false
  first.isClosed = () => {
    if (opensNext) {
      opensNext = false
      void answerDial()
    }
    return isClosed()
  }
  return await inSessionMovedAtStart(
    (directory) => ({
      connection: first,
      followSession: async () => {
        await first.closeForGood(serverRefusal("Authorization Violation"))
        await settled("the dial of a new connection", dialled.promise)
        opensNext = true
      },
      reopen: () => {
        dialled.resolve()
        return dial.promise
      },
      ...overridesIn(directory),
    }),
    async ({ notifier, told }) => {
      await waitFor(async () => second.flushes > 0, "the new connection in use")
      const subscriptions = second.liveSubscriptions(MOVED_RELAY)
      if (subscriptions === 0) return { answersAfterTurns, subscriptions, shown: 0, ...told() }
      await waitFor(
        async () => told().restored > 0,
        "the end of the outage told",
        () => JSON.stringify({ answersAfterTurns, ...told() }),
      )
      sendPeerMessage(second, MOVED_TO)
      await waitFor(async () => shownPeerMessages(notifier) > 0, "the message on the new relay")
      return { answersAfterTurns, subscriptions, shown: shownPeerMessages(notifier), ...told() }
    },
  )
}

const RECEIVES = { subscriptions: 1, shown: 1, unavailable: 1, restored: 1 }

test("a session whose connection closes as a move opens its relay is subscribed before any heartbeat, at whichever turn the new connection answers", async () => {
  useRowGuard(30_000)
  const turns = [0, 1, 2, 3, 4, 5, 6, 7]
  const ends: MoveEnd[] = []
  for (const answersAfterTurns of turns) {
    ends.push(await movedAsItsConnectionCloses(answersAfterTurns))
  }
  expect(ends).toEqual(turns.map((answersAfterTurns) => ({ answersAfterTurns, ...RECEIVES })))
}, 30_000)

test("a Codex session whose connection closes as a move opens its relay is subscribed before any heartbeat", async () => {
  useRowGuard(30_000)
  const end = await movedAsItsConnectionCloses(0, (directory) => ({
    hostRecords: codexRecords(directory),
  }))
  expect(end).toEqual({ answersAfterTurns: 0, ...RECEIVES })
}, 30_000)

test("a session whose subscription the connection refused once is subscribed at the next heartbeat, and its outage is told once and ended once", async () => {
  useRowGuard(30_000)
  const nats = refusesOnce(new FakeNats(), MOVED_RELAY)
  await inSessionMovedAtStart(
    () => ({ connection: nats }),
    async ({ session, notifier, told, failedHeartbeat, nextHeartbeat }) => {
      await failedHeartbeat()
      expect(nats.liveSubscriptions(MOVED_RELAY)).toBe(0)

      nextHeartbeat()
      await session.follow([FOLLOWED])
      expect(nats.liveSubscriptions(MOVED_RELAY)).toBe(1)
      await waitFor(
        async () => told().restored > 0,
        "the end of the outage told",
        () => JSON.stringify(told()),
      )
      expect(told()).toEqual({ unavailable: 1, restored: 1 })
      expect(await nats.settled(sendPeerMessage(nats, MOVED_TO))).toBe("done")
      expect(shownPeerMessages(notifier)).toBe(1)
    },
  )
}, 30_000)

test("a session without a subscription registers nothing, and is told that it receives again only once it is subscribed", async () => {
  useRowGuard(30_000)
  const nats = refusesOnce(new FakeNats(), MOVED_RELAY)
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  try {
    await inSessionMovedAtStart(
      () => ({ connection: nats }),
      async ({ session, registered, told, failedHeartbeat, nextHeartbeat }) => {
        const state = () => ({
          subscriptions: nats.liveSubscriptions(MOVED_RELAY),
          isRegistered: registered.includes(MOVED_TO),
          lines: written.filter((line) => line === INBOUND_RESTORED_LINES.refused.line).length,
          notices: told().restored,
        })
        await failedHeartbeat()
        await session.follow([FOLLOWED])
        expect(state()).toEqual({ subscriptions: 0, isRegistered: false, lines: 0, notices: 0 })

        nextHeartbeat()
        await waitFor(
          async () => told().restored > 0,
          "the end of the outage told",
          () => JSON.stringify(state()),
        )
        expect(state()).toEqual({ subscriptions: 1, isRegistered: true, lines: 1, notices: 1 })
      },
    )
  } finally {
    stderr.mockRestore()
  }
}, 30_000)

test("a session whose subscription a new connection refused once is subscribed at the next heartbeat, and its outage is told once and ended once", async () => {
  useRowGuard(30_000)
  const SESSION = "ses_redial_refused"
  const RELAY = deliverSubject(SESSION)
  const first = new FakeNats()
  const second = refusesOnce(new FakeNats(), RELAY)
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: first,
      notifier,
      heartbeatMs: 25,
      reopen: async () => ({ connection: second }),
    }),
  )
  try {
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await waitFor(
      async () => notices(notifier, "Envoy inbound restored").length > 0,
      "the end of the outage told",
      () => JSON.stringify(notifier.notifications),
    )
    expect(second.liveSubscriptions(RELAY)).toBe(1)
    expect(notices(notifier, "Envoy inbound unavailable")).toHaveLength(1)
    expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
    expect(await second.settled(sendPeerMessage(second, SESSION))).toBe("done")
    expect(shownPeerMessages(notifier)).toBe(1)
  } finally {
    await session.shutdown()
  }
}, 30_000)

test.each([
  ["that it touches hears of it once, and once of its end", true],
  ["that it does not touch hears nothing of it", false],
] as const)(
  "after a /clear in an outage, a next session %s",
  async (_, isTouched) => {
    useRowGuard(30_000)
    const SESSION = "ses_outage_left"
    const NEXT = "ses_outage_next"
    const directory = scratchState()
    const handoff = sessionHandoffFile(directory, 783)
    await writeSessionHandoff(handoff, SESSION)
    const notifier = new FakeNotifier()
    const refused = new Set<string>()
    const registered: string[] = []
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: new FakeNats(),
        notifier,
        heartbeatMs: 25,
        handoffPid: 783,
        hostRecords: recordsInMemory(directory),
        client: recordingClient([], {
          subscribe: async ({ sessionID }) => {
            registered.push(sessionID)
            if (refused.has(sessionID)) throw new Error("the listener gives no consumer")
            return noInterest(sessionID)
          },
        }),
      }),
    )
    const told = () =>
      ["unavailable", "restored"].map((word) => notices(notifier, `Envoy inbound ${word}`).length)
    const until = (what: string, done: () => boolean) =>
      waitFor(
        async () => done(),
        what,
        () => JSON.stringify({ told: told(), registered }),
      )
    const registersAgain = async (): Promise<void> => {
      const before = registered.length
      await until("two more registrations", () => registered.length >= before + 2)
    }
    try {
      refused.add(SESSION)
      if (isTouched) refused.add(NEXT)
      await until("the first session to hear of the outage", () => told()[0] === 1)
      await writeSessionHandoff(handoff, NEXT)
      await until("the next session's registration", () => registered.includes(NEXT))
      await registersAgain()
      expect(told()).toEqual([isTouched ? 2 : 1, 0])

      refused.clear()
      await registersAgain()
      expect(told()).toEqual(isTouched ? [2, 1] : [1, 0])
    } finally {
      await session.shutdown()
    }
  },
  30_000,
)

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
        // No heartbeat of the interval comes within the row. One could be between its handoff read
        // and its registration when the write is held, and the retry's heartbeat would then not
        // start: the row would open no window. The handoff file's watch starts the others.
        heartbeatMs: 2 * WINDOW_ROW_MS,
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
      // A new write of the handoff starts the heartbeat that completes the /clear.
      await writeSessionHandoff(handoff, NEXT)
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
const LATER = "ses_store_later"
const HEARTBEAT_MS = 10_000
const FOLLOWED = "notifications.dispatch.issue.DSP-1"
const FOLLOWED_LATER = "notifications.dispatch.issue.DSP-2"

class SavingStore {
  readonly saved: HostRecord[] = []
  refusals = 0
  isOpened = false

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
    this.isOpened = true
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
      appendIf: async () => ({ kind: "refused" }),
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

function recordsInMemory(directory: string) {
  const stores = new Map<string, SavingStore>()
  return {
    file: (sessionId: string) => join(directory, `${sessionId}.records`),
    open: (request: Parameters<OpenHostRecords>[0]) => {
      const { sessionId } = request.binding
      const store = stores.get(sessionId) ?? new SavingStore(sessionId, true)
      stores.set(sessionId, store)
      return store.open(request)
    },
  }
}

const NOTICE_WINDOW_MS = 62_000
const STOP_BUDGET = STOP_ANSWERS_WAIT_MS + RECORDS_CLOSE_MS

interface RefusingStoreRig {
  readonly session: ChannelSession
  readonly clock: ManualClock
  readonly left: SavingStore
  readonly next: SavingStore
  readonly told: (heading: "unavailable" | "restored") => readonly string[]
  readonly hasRelay: (sessionId: string) => boolean
  readonly noticeWindow: (...stores: SavingStore[]) => Promise<void>
  readonly nextRefusal: (store: SavingStore) => Promise<void>
  readonly outageToldFor: (sessionId: string) => Promise<void>
  readonly until: (what: string, done: () => boolean) => Promise<void>
  readonly goTo: (sessionId: string, isFork?: boolean) => Promise<void>
  readonly openRelayOf: (sessionId: string) => Promise<void>
  readonly messageWaits: (sessionId: string) => Promise<void>
  readonly leaveAsMessageWaits: (sessionId: string, next: string) => Promise<void>
  readonly repliesTo: (sessionId: string) => readonly string[]
}

async function inSessionOfRefusingStore(
  {
    nextAnswers,
    heartbeatMs = HEARTBEAT_MS,
  }: {
    readonly nextAnswers: boolean
    readonly heartbeatMs?: number
  },
  run: (rig: RefusingStoreRig) => Promise<void>,
): Promise<void> {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, process.pid)
  await writeSessionHandoff(handoff, LEFT)
  const left = new SavingStore(LEFT, false)
  const next = new SavingStore(NEXT, nextAnswers)
  const later = new SavingStore(LATER, true)
  const storeOf = (id: string) => [left, next].find(({ sessionId }) => sessionId === id) ?? later
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const clock = manualClock({ start: Date.now() })
  const sessionClock = clock.scope("s")
  const identity = new SessionIdentity(LEFT, "/tmp")
  let atLeave: ((sessionId: string) => Promise<void>) | undefined
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      connection: nats,
      notifier,
      client: recordingClient([], {
        unregisterSession: async ({ sessionID }) => {
          await atLeave?.(sessionID)
        },
      }),
      heartbeatMs,
      clock: sessionClock,
      outageClock: sessionClock,
      heartbeatClock: sessionClock,
      scheduleRetry: () => () => undefined,
      handoffPid: process.pid,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: (request) => storeOf(request.binding.sessionId).open(request),
      },
    }),
  )
  const state = (): string =>
    `in ${identity.id}; refused saves: ${left.refusals} in ${LEFT}, ${next.refusals} in ${NEXT}; ` +
    `the store of ${NEXT} was ${next.isOpened ? "opened" : "not opened"}`
  const until = (what: string, done: () => boolean): Promise<void> =>
    waitFor(async () => done(), what, state)
  const nextRefusal = (store: SavingStore): Promise<void> => {
    const before = store.refusals
    return until(`another refused save of ${store.sessionId}`, () => store.refusals > before)
  }
  const noticeWindow = async (...stores: SavingStore[]): Promise<void> => {
    await Promise.all(stores.map(nextRefusal))
    await clock.advance(clock.now() + NOTICE_WINDOW_MS)
    await Promise.all(stores.map(nextRefusal))
  }
  const outageToldFor = (sessionId: string): Promise<void> =>
    clock.advanceUntil(
      `the records outage of ${sessionId} told`,
      () =>
        notifier.notifications.some(
          ({ line }) => line?.of === "records" && line.session === sessionId && !line.isOver,
        ),
      { within: NOTICE_WINDOW_MS, owner: `s/outage:${sessionId}` },
    )
  const hasRelay = (sessionId: string): boolean => nats.subscriptions.has(deliverSubject(sessionId))
  const openRelayOf = (sessionId: string): Promise<void> =>
    until(`the relay of ${sessionId}`, () => hasRelay(sessionId))
  const repliesTo = (sessionId: string) => nats.repliesOn(`_INBOX.${sessionId}`)
  const sendMessage = (sessionId: string): (() => boolean) => {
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
    return () => received() > receivedBefore
  }
  const messageWaits = async (sessionId: string): Promise<void> => {
    await openRelayOf(sessionId)
    await until(`the message taken by ${sessionId}`, sendMessage(sessionId))
  }
  const goTo = (sessionId: string, isFork?: boolean): Promise<void> =>
    writeSessionHandoff(handoff, sessionId, isFork)
  const leaveAsMessageWaits = async (sessionId: string, next: string): Promise<void> => {
    atLeave = async (left) => {
      if (left !== sessionId) return
      atLeave = undefined
      await until(`the message taken by ${sessionId}`, sendMessage(sessionId))
    }
    await goTo(next)
    await openRelayOf(next)
  }
  const end = async (): Promise<void> => {
    let isOver = false
    const ending = session.shutdown()
    const ended = (): void => {
      isOver = true
    }
    void ending.then(ended, ended)
    await clock.advanceUntil("the session's end", () => isOver, {
      within: STOP_BUDGET,
      owner: "s/stop",
    })
    await ending
  }
  try {
    void session.follow([FOLLOWED])
    await until("a refused save of the first session", () => left.refusals > 0)
    await run({
      session,
      clock,
      left,
      next,
      told: (heading) => notices(notifier, `Envoy inbound ${heading}`, true),
      hasRelay,
      noticeWindow,
      nextRefusal,
      outageToldFor,
      until,
      goTo,
      openRelayOf,
      messageWaits,
      leaveAsMessageWaits,
      repliesTo,
    })
  } catch (error) {
    await end().catch(() => undefined)
    throw error
  }
  await end()
}

test("a save that the store of a left session still refuses is no outage of the next session", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, goTo, messageWaits, repliesTo, told, noticeWindow }) => {
      await goTo(NEXT)
      await messageWaits(NEXT)
      await noticeWindow(left)
      expect(repliesTo(NEXT)).not.toContain("done")
      expect(told("unavailable")).toEqual([])
    },
  )
}, 30_000)

test("a save that the store of a left session takes at last ends no outage of the next session", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: false },
    async ({
      session,
      left,
      next,
      goTo,
      messageWaits,
      told,
      until,
      noticeWindow,
      outageToldFor,
    }) => {
      await goTo(NEXT)
      await messageWaits(NEXT)
      void session.follow([FOLLOWED_LATER])
      await outageToldFor(NEXT)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)

      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      await noticeWindow(next)
      expect(told("restored")).toEqual([])
      expect(told("unavailable")).toHaveLength(1)

      next.answers = true
      await until("the next session's follow saved", () => next.saved.length > 0)
      expect(next.follows()).toEqual([FOLLOWED_LATER])
      await until("the end of the next session's outage told", () => told("restored").length > 0)
      expect(told("restored")).toHaveLength(1)
    },
  )
}, 30_000)

test("a message that waits in a left session is told of there once that session is open again, and not in the next one", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore({ nextAnswers: false }, async (rig) => {
    const { session, clock, left, next, goTo, messageWaits, repliesTo, told } = rig
    await rig.leaveAsMessageWaits(LEFT, NEXT)
    expect(repliesTo(LEFT)).toContain("received")
    void session.follow([FOLLOWED_LATER])
    await rig.noticeWindow(left, next)
    expect(told("unavailable")).toEqual([])

    await goTo(LEFT)
    await messageWaits(LEFT)
    const windowEnds = clock.now() + NOTICE_WINDOW_MS
    await rig.outageToldFor(LEFT)
    await clock.advance(windowEnds)
    await rig.nextRefusal(left)
    expect(told("unavailable")).toHaveLength(1)
    expect(told("unavailable")[0]).toContain(`the store of ${LEFT} is full`)
  })
}, 30_000)

test("a session told that its records do not answer is told that they do once it is open again, and the next one is not", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, goTo, messageWaits, openRelayOf, told, until, outageToldFor }) => {
      await messageWaits(LEFT)
      await outageToldFor(LEFT)

      await goTo(NEXT)
      await messageWaits(NEXT)
      left.answers = true
      await until("the left session's follow saved", () => left.saved.length > 0)
      expect(told("restored")).toEqual([])

      await goTo(LEFT)
      await openRelayOf(LEFT)
      await until("the end of the first session's outage told", () => told("restored").length > 0)
      expect(told("restored")).toHaveLength(1)
      expect(told("unavailable")).toHaveLength(1)
    },
  )
}, 30_000)

test("a session opened again while its store still refuses the follow that it left keeps that follow, and saves its end at last", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ session, left, goTo, openRelayOf, until }) => {
      await goTo(NEXT)
      await openRelayOf(NEXT)
      expect(session.topics()).not.toContain(FOLLOWED)

      await goTo(LEFT)
      await openRelayOf(LEFT)
      expect(session.topics()).toContain(FOLLOWED)
      expect(left.saved).toEqual([])

      void session.unfollow([FOLLOWED])
      left.answers = true
      await until("the end of the follow saved", () => left.follows()?.length === 0)
    },
  )
}, 30_000)

test("a fork saves its follows and opens its relay while the store of the session that it left refuses", async () => {
  useRowGuard(30_000)
  await inSessionOfRefusingStore(
    { nextAnswers: true },
    async ({ left, next, goTo, openRelayOf, until }) => {
      await goTo(NEXT, true)
      await openRelayOf(NEXT)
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
    { nextAnswers: false, heartbeatMs: NOTICE_WINDOW_MS },
    async ({ clock, next, goTo, hasRelay, openRelayOf, told, until, outageToldFor }) => {
      await goTo(NEXT, true)
      await until("a refused save of the fork", () => next.refusals > 0)
      const refusedAt = clock.now()
      await clock.armed("records outage", { owner: `s/outage:${NEXT}` })
      await clock.advance(refusedAt + 60_000)
      expect(told("unavailable")).toEqual([])
      await outageToldFor(NEXT)
      expect(clock.now() - refusedAt).toBe(60_001)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)
      expect(hasRelay(NEXT)).toBe(false)

      const beforeRepair = clock.mark()
      next.answers = true
      await openRelayOf(NEXT)
      expect(clock.since(beforeRepair).fired).toEqual([])
      expect(next.follows()).toEqual([FOLLOWED])
      await until("the end of the fork's outage told", () => told("restored").length > 0)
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
      async ({ session, left, next, goTo, openRelayOf, until, nextRefusal }) => {
        if (sessionId === NEXT) {
          await goTo(NEXT, true)
          await until("a refused save of the fork", () => next.refusals > 0)
        } else {
          void session.unfollow([FOLLOWED])
          await nextRefusal(left)
        }
        await goTo(LATER)
        await openRelayOf(LATER)
      },
    )
  },
  30_000,
)
