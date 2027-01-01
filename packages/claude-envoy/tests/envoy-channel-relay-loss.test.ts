import { afterEach, expect, jest, onTestFinished, spyOn, test } from "bun:test"
import { unwatchFile } from "node:fs"
import { mkdir, readFile, rmdir } from "node:fs/promises"
import { join } from "node:path"
import { BUS_UNANSWERED_PREFIX } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import type { SubscribeAnswer } from "@legion/envoy-client/host/follow-answers"
import { type HostRecord, projectRecords } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import { projectRefusal } from "@legion/envoy-client/test/subscribe-answer"
import {
  EnvoyApiError,
  EnvoyStoppingError,
  EnvoyUnansweredError,
  EnvoyUnreachedError,
  type SubscribeInput,
} from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settledInRealTime, turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { settled } from "@legion/test-fixtures/wait"
import { ProtocolHandler } from "@nats-io/nats-core/internal"
import type { ChannelConnectionStatus } from "../src/channel-topics"
import * as channelTopics from "../src/channel-topics"
import type { DeliveryRecords } from "../src/claude-record-delivery"
import { createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { codexSessionsBefore } from "../src/codex/codex-sessions-before"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import * as channelServer from "../src/envoy-channel-server"
import {
  type ChannelSession,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import { withHostFileLock } from "../src/host-file-records"
import { INBOUND_RESTORED_LINES } from "../src/inbound-outage-lines"
import * as sessionIdentity from "../src/session-identity"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import * as turnState from "../src/user-turn-state"
import {
  connectionClosedError,
  type FakeClient,
  FakeNats,
  FakeNotifier,
  handoffTrigger,
  noInterest,
  optionsWithoutRecords,
  optionsWithRecords,
  recordingClient,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { isolatePaneEnvironment } from "./pane-environment"
import { recordedTakes } from "./recorded-takes"

isolatePaneEnvironment()

const scratchState = useScratchState()
afterEach(() => {
  jest.useRealTimers()
})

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
        state: () =>
          JSON.stringify({
            moves,
            registrations: registered.length,
            isNextRegistered: registered.includes(NEXT),
            nextSubscriptions: second.liveSubscriptions(deliverSubject(NEXT)),
            notices: noticeNames(notifier),
          }),
      },
    )
    expect(moves).toEqual(["second"])
    expect(notices(notifier, "Envoy inbound unavailable")).toHaveLength(1)
    expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
  } finally {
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
    jest.useFakeTimers()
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
    const passes = (what: string, isOver: () => boolean) =>
      turnsUntil(what, isOver, {
        each: () => jest.advanceTimersByTime(1),
        state: () => JSON.stringify({ told: told(), registered }),
      })
    const registersAgain = async (): Promise<void> => {
      const before = registered.length
      await passes("two more registrations", () => registered.length >= before + 2)
    }
    try {
      refused.add(SESSION)
      if (isTouched) refused.add(NEXT)
      await passes("the first session to hear of the outage", () => told()[0] === 1)
      await writeSessionHandoff(handoff, NEXT)
      await passes("the next session's registration", () => registered.includes(NEXT))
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
        // No heartbeat of the interval comes within the row. One could be between its handoff read
        // and its registration when the write is held, and the retry's heartbeat would then not
        // start: the row would open no window. The handoff file's watch starts the others.
        heartbeatMs: 2 * WINDOW_ROW_MS,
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
      await writeSessionHandoff(handoff, NEXT)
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
      : optionsWithoutRecords(identity, directory, options),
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
    optionsWithoutRecords(identity, directory, {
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
        already: [],
        refused: [],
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

// Records in memory, one store for each session. A row whose fake clock moves on each turn would
// count the turns of a real file read as seconds, and the records' silence timers would then tell an
// outage of their own.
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

function pass(): void {
  jest.advanceTimersByTime(1_000)
}

interface RefusingStoreRig {
  readonly session: ChannelSession
  readonly left: SavingStore
  readonly next: SavingStore
  readonly told: (heading: "unavailable" | "restored") => readonly string[]
  readonly hasRelay: (sessionId: string) => boolean
  readonly passes: (seconds: number) => Promise<void>
  readonly until: (what: string, done: () => boolean) => Promise<void>
  readonly betweenHeartbeats: () => Promise<void>
  readonly goTo: (sessionId: string, isFork?: boolean) => Promise<void>
  readonly openRelayOf: (sessionId: string, each?: () => void) => Promise<void>
  readonly messageWaits: (sessionId: string) => Promise<void>
  readonly leaveAsMessageWaits: (sessionId: string, next: string) => Promise<void>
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
      heartbeatMs: HEARTBEAT_MS,
      scheduleRetry: () => () => undefined,
      handoffPid: process.pid,
      hostRecords: {
        file: (sessionId) => join(directory, `${sessionId}.records`),
        open: (request) => storeOf(request.binding.sessionId).open(request),
      },
    }),
  )
  unwatchFile(handoff)
  const fileTurn = async (): Promise<void> => {
    await readFile(handoff)
  }
  const passes = async (seconds: number): Promise<void> => {
    for (let passed = 0; passed < seconds; passed += 1) {
      pass()
      await fileTurn()
    }
  }
  const state = (): string =>
    `in ${identity.id}; refused saves: ${left.refusals} in ${LEFT}, ${next.refusals} in ${NEXT}; ` +
    `the store of ${NEXT} was ${next.isOpened ? "opened" : "not opened"}`
  const until = (what: string, done: () => boolean): Promise<void> =>
    turnsUntil(what, done, { state, each: pass, turn: fileTurn })
  const betweenHeartbeats = (): Promise<void> =>
    until(
      "the middle between two heartbeats",
      () => (Date.now() - startedAt) % HEARTBEAT_MS === HEARTBEAT_MS / 2,
    )
  const hasRelay = (sessionId: string): boolean => nats.subscriptions.has(deliverSubject(sessionId))
  const openRelayOf = (sessionId: string, each = pass): Promise<void> =>
    turnsUntil(`the relay of ${sessionId}`, () => hasRelay(sessionId), {
      state,
      each,
      turn: fileTurn,
    })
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
  // The clock stands from the message's send until the session is the next one. A turn of the
  // switch can be one of real file work, and a second for each such turn could make the message
  // wait a minute in the left session while it is still the session, which is then told there.
  const leaveAsMessageWaits = async (sessionId: string, next: string): Promise<void> => {
    let isSent = false
    atLeave = async (left) => {
      if (left !== sessionId) return
      atLeave = undefined
      isSent = true
      await turnsUntil(`the message taken by ${sessionId}`, sendMessage(sessionId), { state })
    }
    await goTo(next)
    await openRelayOf(next, () => {
      if (!isSent || identity.id === next) pass()
    })
  }
  const end = async (): Promise<void> => {
    let isOver = false
    const ending = session.shutdown().finally(() => {
      isOver = true
    })
    await until("the session's end", () => isOver)
    await ending
  }
  try {
    void session.follow([FOLLOWED])
    await until("a refused save of the first session", () => left.refusals > 0)
    await run({
      session,
      left,
      next,
      told: (heading) => notices(notifier, `Envoy inbound ${heading}`, true),
      hasRelay,
      passes,
      until,
      betweenHeartbeats,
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
  await inSessionOfRefusingStore({ nextAnswers: false }, async (rig) => {
    const { session, next, goTo, messageWaits, repliesTo, told, until, passes } = rig
    await rig.leaveAsMessageWaits(LEFT, NEXT)
    expect(repliesTo(LEFT)).toContain("received")
    void session.follow([FOLLOWED_LATER])
    await until("a refused save of the next session", () => next.refusals > 0)
    await passes(62)
    expect(told("unavailable")).toEqual([])

    await goTo(LEFT)
    await messageWaits(LEFT)
    await passes(62)
    expect(told("unavailable")).toHaveLength(1)
    expect(told("unavailable")[0]).toContain(`the store of ${LEFT} is full`)
  })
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
    { nextAnswers: false },
    async ({ next, goTo, hasRelay, openRelayOf, told, until, betweenHeartbeats, passes }) => {
      await goTo(NEXT, true)
      await until("a refused save of the fork", () => next.refusals > 0)
      await passes(62)
      expect(told("unavailable")).toHaveLength(1)
      expect(told("unavailable")[0]).toContain(`the store of ${NEXT} is full`)
      expect(hasRelay(NEXT)).toBe(false)

      await betweenHeartbeats()
      next.answers = true
      jest.advanceTimersByTime(250)
      await openRelayOf(NEXT, () => undefined)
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
      async ({ session, next, goTo, openRelayOf, until }) => {
        if (sessionId === NEXT) {
          await goTo(NEXT, true)
          await until("a refused save of the fork", () => next.refusals > 0)
        } else {
          void session.unfollow([FOLLOWED])
        }
        await goTo(LATER)
        await openRelayOf(LATER)
      },
    )
  },
  30_000,
)

const deleteAnswers = [
  "deleted",
  "kept",
  "unreached",
  400,
  408,
  503,
  "unanswered",
  "then 403",
  "then closed",
] as const

test.each(
  deleteAnswers.flatMap((answer) => ([true, false] as const).map((relay) => ({ answer, relay }))),
)("N2 /clear handles DELETE $answer with the old relay open=$relay", async ({ answer, relay }) => {
  const old = "ses_delete_table_old"
  const next = "ses_delete_table_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 819)
  const identity = new SessionIdentity(old, "/tmp")
  const watched = handoffTrigger()
  const connection = new FakeNats()
  const replacement = new FakeNats()
  const dial = Promise.withResolvers<void>()
  const sent: string[] = []
  const attempts: string[] = []
  const registered = new Set(relay || answer === "kept" ? [old] : [])
  const refusal = (status: number) =>
    new EnvoyApiError({
      method: "DELETE",
      url: "https://listener.example",
      status,
      responseBody: "{}",
    })
  let first = true
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      connection,
      handoffPid: 819,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      reopen: async () => {
        await dial.promise
        return { connection: replacement }
      },
      hostRecords: {
        file: (id) => join(directory, `${id}.records`),
        open: (input) =>
          !relay && input.binding.sessionId === old
            ? Promise.resolve({ kind: "unavailable", reason: "the old store is unavailable" })
            : new SavingStore(input.binding.sessionId, true).open(input),
      },
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          sent.push(sessionID)
          registered.add(sessionID)
          return noInterest(sessionID)
        },
        unregisterSession: async (input) => {
          const { sessionID, fenced, mayHaveLanded } = input as typeof input & {
            fenced?: () => boolean
            mayHaveLanded?: () => void
          }
          attempts.push(sessionID)
          if (!first) {
            registered.delete(sessionID)
            return
          }
          first = false
          if (answer === "kept") return
          if (answer === "unreached") throw new EnvoyUnreachedError("DELETE reached no listener")
          if (answer === 400) throw refusal(answer)
          registered.delete(sessionID)
          if (answer === "deleted") return
          mayHaveLanded?.()
          if (typeof answer === "number") throw refusal(answer)
          if (answer === "unanswered") throw new EnvoyUnansweredError("DELETE lost its answer")
          if (answer === "then closed") {
            await connection.closeForGood()
            if (fenced?.()) throw refusal(503)
          }
          attempts.push(sessionID)
          throw refusal(403)
        },
      }),
    }),
  )
  try {
    await settled("the startup heartbeat", watched.changed())
    sent.length = 0
    await writeSessionHandoff(handoff, next)
    await settled("the first DELETE and any restoration", watched.changed())
    const committed = answer === "deleted" || answer === "kept"
    const restore =
      relay && !committed && answer !== "unreached" && answer !== 400 && answer !== "then closed"
    expect({ id: identity.id, attempts, sent, registrations: [...registered] }).toEqual({
      id: committed ? next : old,
      attempts: answer === "then 403" ? [old, old] : [old],
      sent: committed ? [next] : restore ? [old] : [],
      registrations:
        answer === "kept"
          ? [old, next]
          : committed
            ? [next]
            : restore || (relay && (answer === 400 || answer === "unreached"))
              ? [old]
              : [],
    })
    if (answer === "then closed") {
      dial.resolve()
      await turnsUntil("the replacement has flushed", () => replacement.flushes > 0)
      await settled("the replacement registration", watched.changed())
    }
    await settled("the next eligible heartbeat", watched.changed())
    expect(identity.id).toBe(next)
    expect(registered.has(next)).toBe(true)
  } finally {
    dial.resolve()
    await session.shutdown(async () => true)
  }
})

test("N5 publication failure restores the old registration and schedules the next move", async () => {
  const old = "ses_publication_retry_old"
  const next = "ses_publication_retry_next"
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 820)
  const destination = join(codexInboxDirectory(directory, next), "before.json")
  const before = codexSessionsBefore(directory)
  const identity = new SessionIdentity(old, "/tmp")
  const watched = handoffTrigger()
  const retry = Promise.withResolvers<() => void>()
  const moved = Promise.withResolvers<void>()
  const registered = new Set<string>()
  const errors: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((line) => {
    errors.push(String(line))
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      handoffPid: 820,
      watchHandoff: watched.watchHandoff,
      scheduleRetry(run) {
        retry.resolve(run)
        return () => undefined
      },
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          registered.add(sessionID)
          if (sessionID === next) moved.resolve()
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          registered.delete(sessionID)
        },
      }),
      hostRecords: {
        file: (id) => join(directory, `${id}.records`),
        open: (input) => new SavingStore(input.binding.sessionId, true).open(input),
        leaves: before.note,
      },
    }),
  )
  try {
    await settled("the startup heartbeat", watched.changed())
    await writeSessionHandoff(handoff, next)
    await withHostFileLock(destination, async () => {
      await settled("the heartbeat that cannot publish", watched.changed())
      expect([...registered]).toEqual([old])
      expect(errors.filter((line) => line.includes("registry heartbeat failed"))).toEqual([
        expect.stringContaining("for publication"),
      ])
      expect(await before.of(next)).toEqual([])
    })
    const run = await settled("the scheduled retry callback", retry.promise)
    run()
    await settled("the scheduled retry registers the new id", moved.promise)
    expect(identity.id).toBe(next)
    expect((await before.of(next)).map(({ sessionId }) => sessionId)).toEqual([old])
  } finally {
    await session.shutdown(async () => true)
  }
})

type WriterState = Parameters<typeof channelServer.handoffPhases>[0]

function writerFixture(watchesHandoff = true) {
  const identity = new SessionIdentity("ses_writer_old", "/tmp")
  const connection = new FakeNats()
  const subscription = connection.subscribe(deliverSubject(identity.id))
  const vars: WriterState = {
    handoff: { kind: "steady" },
    connection,
    relay: { sessionID: identity.id, subscription } as NonNullable<WriterState["relay"]>,
    connectionLost: undefined,
    shuttingDown: false,
    inboundEpoch: 0,
    reconnecting: false,
    confirmed: undefined,
  }
  const effects: string[] = []
  const io = {
    flush: () => Promise.resolve(),
    delete: (_fenced: () => boolean, _landed: () => undefined) => Promise.resolve(),
  }
  const phases = channelServer.handoffPhases(vars, identity, watchesHandoff, {
    flush: () => io.flush(),
    followNext: (next) => {
      effects.push(`follow:${next}`)
    },
    deleteOld: (id, fenced, landed) => {
      effects.push(`delete:${id}:${fenced()}`)
      return io.delete(fenced, landed)
    },
    switchTo: (move) => {
      effects.push(`switch:${vars.handoff.kind}`)
      identity.set(move.to)
    },
  })
  const begin = () => {
    const move = phases.begin("ses_writer_next")
    if (move === undefined) throw new Error("expected a valid move")
    return move
  }
  return { vars, phases, begin, identity, effects, io }
}

test.each([
  "steady",
  "recovering",
  "moving",
  "reconnecting",
  "closed",
  "lost",
  "stopping",
] as const)("N7 move admission checks %s", (at) => {
  const { vars, phases, begin } = writerFixture()
  if (at === "recovering") phases.lost()
  if (at === "moving") begin()
  if (at === "reconnecting") vars.reconnecting = true
  if (at === "closed") void vars.connection.close()
  if (at === "lost") vars.connectionLost = { closeError: undefined, dialError: undefined }
  if (at === "stopping") vars.shuttingDown = true
  const prior = vars.handoff
  const move = phases.begin("ses_writer_next")
  expect(move !== undefined).toBe(at === "steady")
  expect(vars.handoff).toBe(move ?? prior)
})

test.each([
  "confirmed",
  "unconfirmed",
  "failed flush",
  "epoch",
  "subscription",
  "relay",
  "connection",
  "reconnecting",
  "stopping",
] as const)("N7 a recovery ticket on a %s path", async (at) => {
  const { vars, phases, io } = writerFixture()
  phases.lost()
  const ticket = phases.ticket()
  if (at === "failed flush") io.flush = () => Promise.reject(new Error("flush refused"))
  if (at !== "unconfirmed") await phases.confirm()
  if (at === "epoch") vars.inboundEpoch++
  if (at === "subscription" && vars.relay !== undefined) vars.relay.subscription = undefined
  if (at === "relay" && vars.relay !== undefined) vars.relay = { ...vars.relay }
  if (at === "connection") vars.connection = new FakeNats()
  if (at === "reconnecting") vars.reconnecting = true
  if (at === "stopping") vars.shuttingDown = true
  expect(phases.eligible(ticket)).toBe(at === "confirmed")
  if (at !== "reconnecting" && at !== "stopping") {
    phases.settle(ticket)
    expect(vars.handoff.kind).toBe(at === "confirmed" ? "steady" : "recovering")
  }
})

test.each(["unchanged", "changed path", "ambiguous DELETE", "no relay", "no handoff"] as const)(
  "N7 abort classifies debt with %s",
  async (at) => {
    const { vars, phases, begin, io } = writerFixture(at !== "no handoff")
    if (at === "no relay") vars.relay = undefined
    const move = begin()
    if (at === "changed path" || at === "no relay" || at === "no handoff") vars.inboundEpoch++
    if (at === "ambiguous DELETE") {
      io.delete = (_fenced, landed) => {
        landed()
        return Promise.reject(new Error("unanswered"))
      }
      await expect(phases.complete(move)).rejects.toThrow("unanswered")
    }
    expect(phases.interrupted(move)).toBe(
      at === "changed path" || at === "no relay" || at === "no handoff",
    )
    expect(phases.abort(move)).toBe(at !== "unchanged")
    expect(vars.handoff.kind).toBe(
      at === "changed path" || at === "ambiguous DELETE" ? "recovering" : "steady",
    )
    const phase = vars.handoff
    phases.abort(move)
    expect(vars.handoff).toBe(phase)
  },
)

test("N7 publication runs with the valid move and the switch starts in steady", async () => {
  const { vars, phases, begin, effects, identity } = writerFixture()
  const move = begin()
  const fork = Promise.resolve(true)
  await phases.step(move, fork, (yes) => {
    expect(phases.interrupted(move)).toBe(false)
    expect(yes).toBe(true)
    return phases.complete(move, () => {
      expect(vars.handoff).toBe(move)
      expect(phases.interrupted(move)).toBe(false)
      effects.push(`publish:${identity.id}`)
    })
  })
  expect(effects).toEqual([
    "follow:ses_writer_next",
    "delete:ses_writer_old:false",
    "publish:ses_writer_old",
    "switch:steady",
  ])
  expect(identity.id).toBe("ses_writer_next")
  expect(phases.interrupted(move)).toBe(true)
  await expect(phases.complete(move)).rejects.toHaveProperty(
    "constructor.name",
    "HandoffInterrupted",
  )
  expect(effects).toHaveLength(4)
})

test.each(
  ["step", "flush", "delete"].flatMap((step) =>
    [false, true].map((rejects) => ({ step, rejects })),
  ),
)("N7 $step respects its move across microtasks, rejection=$rejects", async ({ step, rejects }) => {
  for (let offset = 0; offset <= 12; offset++) {
    const { vars, phases, begin, effects, io } = writerFixture()
    const move = begin()
    const entered = Promise.withResolvers<void>()
    const gate = Promise.withResolvers<void>()
    const hold = (): Promise<void> => {
      entered.resolve()
      return gate.promise
    }
    if (step === "flush") io.flush = hold
    if (step === "delete") io.delete = hold
    const running =
      step === "step"
        ? phases.step(move, hold(), () => {
            effects.push("step")
          })
        : phases.complete(move, () => {
            effects.push("publish")
          })
    const error = new Error(`${step} failed`)
    const result = running.catch((failure: unknown) => failure)
    await settled("the writer's held effect", entered.promise)
    if (rejects) gate.reject(error)
    else gate.resolve()
    for (let turn = 0; turn < offset; turn++) await Promise.resolve()
    const earlier = [...effects]
    vars.inboundEpoch++
    const outcome = await settled("the interrupted writer", result)
    expect(effects).toEqual(earlier)
    if (offset === 0) expect(outcome).toHaveProperty("constructor.name", "HandoffInterrupted")
  }
})

test("N17 a failed queued heartbeat fulfils and reports the failure once", async () => {
  const old = "ses_queued_failure"
  const directory = scratchState()
  const watched = handoffTrigger()
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const errors: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((line) => {
    errors.push(String(line))
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  let send = 0
  let heldAt = Number.POSITIVE_INFINITY
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(old, "/tmp"), directory, {
      handoffPid: 821,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          send++
          if (send === heldAt) {
            entered.resolve()
            await release.promise
          }
          if (send === heldAt + 1) throw new Error("queued registration refused")
          return noInterest(sessionID)
        },
      }),
    }),
  )
  try {
    await settled("the startup heartbeat", watched.changed())
    heldAt = send + 1
    const first = watched.changed()
    await settled("the first heartbeat registration", entered.promise)
    const queued = watched.changed()
    release.resolve()
    await settled(
      "the active and refused queued heartbeats both fulfil",
      Promise.all([first, queued]),
    )
    expect(send).toBe(heldAt + 1)
    expect(errors.filter((line) => line.includes("registry heartbeat failed"))).toEqual([
      expect.stringContaining("queued registration refused"),
    ])
  } finally {
    release.resolve()
    await session.shutdown(async () => true)
  }
})

const preDeleteFailures = [
  "handoff file read",
  "handoff file read during recovery",
  "fork metadata read",
  "departure staging",
  "flush",
] as const

test.each(preDeleteFailures)(
  "N10 a failed %s before DELETE preserves the old registration and the next heartbeat moves",
  async (failure) => {
    const old = "ses_n10_old"
    const next = "ses_n10_next"
    const nextSubject = `notifications.agent.${next}`
    const relay = deliverSubject(old)
    const directory = scratchState()
    const handoff = sessionHandoffFile(directory, 810)
    const identity = new SessionIdentity(old, "/tmp")
    const before = codexSessionsBefore(directory)
    const watched = handoffTrigger()
    const connection = new AnsweredNats()
    const notifier = new FakeNotifier()
    const registrations: SubscribeInput[] = []
    const registered = new Set<string>()
    const deleted: string[] = []
    const adopted: string[] = []
    const written: string[] = []
    const recovering = failure === "handoff file read during recovery"
    const readFailed = recovering || failure === "handoff file read"
    const error = new Error(`N10 injected failure during ${failure}`)
    let failing = false
    let forkReads = 0
    let stages = 0
    const readHandoff = sessionIdentity.readSessionHandoff
    const readFork = sessionIdentity.readForkedFrom
    const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
      written.push(String(chunk))
      return true
    })
    onTestFinished(() => stderr.mockRestore())
    const handoffReads = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(
      async (file) => {
        if (failing && readFailed) throw error
        return readHandoff(file)
      },
    )
    onTestFinished(() => handoffReads.mockRestore())
    const metadataReads = spyOn(sessionIdentity, "readForkedFrom").mockImplementation(
      async (file, id) => {
        if (id === next) {
          forkReads += 1
          if (failing && failure === "fork metadata read") throw error
        }
        return readFork(file, id)
      },
    )
    onTestFinished(() => metadataReads.mockRestore())
    const flush = connection.flush.bind(connection)
    const flushes = spyOn(connection, "flush").mockImplementation(() => {
      if (failing && failure === "flush") return Promise.reject(error)
      return flush()
    })
    onTestFinished(() => flushes.mockRestore())
    await writeSessionHandoff(handoff, old)
    const session = await startChannelSession(
      optionsWithRecords(identity, directory, {
        connection,
        notifier,
        handoffPid: 810,
        watchHandoff: watched.watchHandoff,
        scheduleRetry: () => () => undefined,
        adopted: (_old, id) => {
          adopted.push(id)
        },
        client: recordingClient([], {
          subscribe: async (input) => {
            registrations.push(input)
            registered.add(input.sessionID)
            return noInterest(input.sessionID)
          },
          unregisterSession: async ({ sessionID }) => {
            deleted.push(sessionID)
            registered.delete(sessionID)
          },
        }),
        hostRecords: {
          file: (id) => join(directory, `${id}.records`),
          open: new SavingStore(old, true).open,
          leaves: async (previous, id, move) => {
            stages += 1
            if (failing && failure === "departure staging") throw error
            return before.note(previous, id, move)
          },
        },
      }),
    )
    try {
      await settled("the initial heartbeat before the N10 failure", watched.changed())
      expect([...registered]).toEqual([old])
      expect(connection.hasFlushed(relay)).toBe(true)
      if (recovering) {
        connection.failSubscription(
          relay,
          serverRefusal(`Permissions Violation for Subscription to "${relay}"`),
        )
        await turnsUntil(
          "the channel to report the ended relay subscription",
          () => notices(notifier, "Envoy inbound unavailable").length === 1,
        )
        expect(connection.liveSubscriptions(relay)).toBe(0)
      }
      const registrationsBeforeFailure = registrations.length
      await writeSessionHandoff(handoff, next)
      failing = true
      await settled("the heartbeat with a failed handoff step", watched.changed())
      failing = false

      expect(written.filter((line) => line.includes("registry heartbeat failed"))).toEqual([
        expect.stringContaining(error.message),
      ])
      expect(forkReads).toBe(readFailed ? 0 : 1)
      expect(stages).toBe(failure === "departure staging" || failure === "flush" ? 1 : 0)
      const restored = recovering ? [old] : []
      expect(
        registrations.slice(registrationsBeforeFailure).map(({ sessionID }) => sessionID),
      ).toEqual(restored)
      expect({ id: identity.id, registered: [...registered], deleted, adopted }).toEqual({
        id: old,
        registered: [old],
        deleted: [],
        adopted: [],
      })
      const departure = join(codexInboxDirectory(directory, next), "before.json")
      await expect(readFile(departure)).rejects.toMatchObject({ code: "ENOENT" })
      expect(session.topics()).not.toContain(nextSubject)
      expect(connection.hasFlushed(relay)).toBe(true)
      expect(connection.liveSubscriptions(relay)).toBe(1)

      await settled("the next registration of the old ID", session.follow([]))
      const registrationsAfterFailure = registrations.slice(registrationsBeforeFailure)
      expect(registrationsAfterFailure.map(({ sessionID }) => sessionID)).toEqual([
        ...restored,
        old,
      ])
      for (const registration of registrationsAfterFailure)
        expect(registration.topics).not.toContain(nextSubject)

      await settled("the heartbeat after the handoff step recovers", watched.changed())
      expect({ id: identity.id, registered: [...registered], deleted, adopted }).toEqual({
        id: next,
        registered: [next],
        deleted: [old],
        adopted: [next],
      })
      expect(
        registrations.slice(registrationsBeforeFailure).map(({ sessionID }) => sessionID),
      ).toEqual([...restored, old, next])
      expect(session.topics()).toContain(nextSubject)
      expect(await before.of(next)).toEqual([{ sessionId: old, leftAt: expect.any(Number) }])
    } finally {
      await settled(
        "shutdown after the N10 handoff",
        session.shutdown(async () => true),
      )
    }
  },
)

const moveSweepWork = ["fork read", "Codex staging", "flush", "DELETE"] as const
const moveSweepInterruptions = [
  "close for good",
  "isClosed before callback",
  "disconnect",
  "shutdown",
] as const
const moveSweepCases = moveSweepWork.flatMap((work) =>
  moveSweepInterruptions.map((interruption) => ({ work, interruption })),
)

class MoveSweepNats extends AnswerHeldNats {
  closedBeforeCallback = false
  private statusReply = Promise.withResolvers<IteratorResult<ChannelConnectionStatus>>()

  override isClosed(): boolean {
    return this.closedBeforeCallback || super.isClosed()
  }

  override status(): AsyncIterable<ChannelConnectionStatus> {
    return {
      [Symbol.asyncIterator]: () => ({
        next: () => this.statusReply.promise,
      }),
    }
  }

  disconnect(observed: () => void): void {
    const reply = this.statusReply
    this.statusReply = Promise.withResolvers<IteratorResult<ChannelConnectionStatus>>()
    reply.resolve({
      done: false,
      value: {
        get type() {
          observed()
          return "disconnect" as const
        },
      },
    })
  }

  override closeForGood(error?: Error): Promise<void> {
    this.statusReply.resolve({ done: true, value: undefined })
    return super.closeForGood(error)
  }
}

type MoveSweepCase = (typeof moveSweepCases)[number]
type MoveSweepTiming =
  | { readonly turnsAfterRelease: number }
  | { readonly whileHeld: true }
  | { readonly uninterrupted: true }

async function runMoveSweep(
  work: MoveSweepCase["work"],
  outcome: "fulfils" | "rejects",
  interruption: MoveSweepCase["interruption"],
  timing: MoveSweepTiming,
): Promise<void> {
  const old = "ses_n1_old"
  const next = "ses_n1_next"
  const nextSubject = `notifications.agent.${next}`
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 809)
  const identity = new SessionIdentity(old, "/tmp")
  const watched = handoffTrigger()
  const connection = new MoveSweepNats()
  const before = codexSessionsBefore(directory)
  const events: string[] = []
  const written: string[] = []
  const stepEntered = Promise.withResolvers<void>()
  const step = Promise.withResolvers<void>()
  const interruptionObserved = Promise.withResolvers<number>()
  const error = new EnvoyUnreachedError(`N1 injected ${work} rejection`)
  const state = (): string =>
    JSON.stringify({ work, outcome, interruption, timing, id: identity.id, events, written })
  const hold = (): Promise<void> => {
    stepEntered.resolve()
    return step.promise
  }
  const release = (): void => {
    if (outcome === "fulfils") step.resolve()
    else step.reject(error)
  }
  const readFork = sessionIdentity.readForkedFrom
  const createTopics = channelTopics.createChannelTopics
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  const metadataReads = spyOn(sessionIdentity, "readForkedFrom").mockImplementation(
    async (file, id) => {
      const sources = await readFork(file, id)
      if (work === "fork read" && id === next) await hold()
      return sources
    },
  )
  onTestFinished(() => metadataReads.mockRestore())
  const topicFollows = spyOn(channelTopics, "createChannelTopics").mockImplementation((...args) => {
    const topics = createTopics(...args)
    return {
      ...topics,
      follow(topic) {
        if (topic === nextSubject && !events.includes("followed next subject")) {
          events.push("followed next subject")
        }
        topics.follow(topic)
      },
    }
  })
  onTestFinished(() => topicFollows.mockRestore())
  let session: ChannelSession | undefined
  let shutdown: Promise<void> | undefined
  try {
    await writeSessionHandoff(handoff, old)
    const running = await startChannelSession(
      optionsWithRecords(identity, directory, {
        connection,
        handoffPid: 809,
        watchHandoff: watched.watchHandoff,
        scheduleRetry: () => () => undefined,
        adopted: () => {
          events.push("adopted")
        },
        client: recordingClient([], {
          unregisterSession: async (input) => {
            const { fenced } = input as typeof input & { readonly fenced?: () => boolean }
            if (fenced?.()) {
              throw new EnvoyStoppingError(
                "unregisterSession",
                "DELETE",
                `https://listener.example/v1/sessions/${old}`,
              )
            }
            events.push("first DELETE attempt")
            if (work !== "DELETE") return
            try {
              await hold()
            } catch (failure) {
              if (!fenced?.()) events.push("DELETE retry")
              throw failure
            }
          },
        }),
        hostRecords: {
          file: (id) => join(directory, `${id}.records`),
          open: new SavingStore(old, true).open,
          leaves: (previous, id, move) => {
            events.push("staging started")
            return before.note(previous, id, async (publish) => {
              if (work === "Codex staging") await hold()
              return move(() => {
                publish()
                events.push("published departure")
                return undefined
              })
            })
          },
        },
      }),
    )
    session = running
    await settledInRealTime("the initial heartbeat before the N1 move", watched.changed(), state)
    if (work === "flush") connection.holdAnswer = hold
    await writeSessionHandoff(handoff, next)
    const heartbeat = watched.changed()
    await settledInRealTime(`the move to reach its held ${work}`, stepEntered.promise, state)

    if ("uninterrupted" in timing) {
      release()
      await settledInRealTime("the uninterrupted move to finish", heartbeat, state)
      expect(events).toEqual([
        "staging started",
        "followed next subject",
        "first DELETE attempt",
        "published departure",
        "adopted",
      ])
      expect(identity.id).toBe(next)
      expect(await before.of(next)).toEqual([{ sessionId: old, leftAt: expect.any(Number) }])
      return
    }

    const recordInterruption = (): void => {
      if (events.includes("interrupted")) return
      interruptionObserved.resolve(events.length)
      events.push("interrupted")
    }
    if ("turnsAfterRelease" in timing) {
      release()
      for (let turn = 0; turn < timing.turnsAfterRelease; turn += 1) await Promise.resolve()
    }
    if (interruption === "disconnect") {
      connection.disconnect(recordInterruption)
    } else {
      recordInterruption()
      if (interruption === "close for good") void connection.closeForGood()
      else if (interruption === "isClosed before callback") connection.closedBeforeCallback = true
      else shutdown = running.shutdown(async () => true)
    }
    const interruptedAt = await settledInRealTime(
      `the interruption to take effect (${interruption})`,
      interruptionObserved.promise,
      state,
    )
    if ("whileHeld" in timing) release()
    await settledInRealTime("the heartbeat after the interruption", heartbeat, state)

    const beforeInterruption = events.slice(0, interruptedAt)
    const committed = beforeInterruption.includes("adopted")
    const afterInterruption = events.slice(interruptedAt + 1)
    expect(afterInterruption, state()).toEqual([])
    expect(identity.id, state()).toBe(committed ? next : old)
    const departure = join(codexInboxDirectory(directory, next), "before.json")
    if (committed) {
      expect(await before.of(next)).toEqual([{ sessionId: old, leftAt: expect.any(Number) }])
    } else {
      await expect(readFile(departure)).rejects.toMatchObject({ code: "ENOENT" })
    }
    if ("whileHeld" in timing) {
      expect(
        written.filter(
          (line) => line.includes("registry heartbeat failed") && line.includes(error.message),
        ),
      ).toEqual([])
    }
  } finally {
    step.resolve()
    interruptionObserved.resolve(-1)
    connection.closedBeforeCallback = false
    try {
      const ended = shutdown ?? session?.shutdown(async () => true)
      if (ended !== undefined) await settledInRealTime("shutdown after the N1 move", ended, state)
    } finally {
      await connection.closeForGood()
      topicFollows.mockRestore()
      metadataReads.mockRestore()
      stderr.mockRestore()
    }
  }
}

test("N1 an uninterrupted handoff produces each effect through adoption", async () => {
  jest.useFakeTimers()
  await runMoveSweep("DELETE", "fulfils", "close for good", { uninterrupted: true })
})

test.each(
  moveSweepCases.flatMap((row) =>
    (["fulfils", "rejects"] as const).map((outcome) => ({ ...row, outcome })),
  ),
)(
  "N1 $interruption from 0 to 12 microtask turns after $work $outcome prevents unstarted effects",
  async ({ work, outcome, interruption }) => {
    jest.useFakeTimers()
    for (let turnsAfterRelease = 0; turnsAfterRelease <= 12; turnsAfterRelease += 1) {
      await runMoveSweep(work, outcome, interruption, { turnsAfterRelease })
    }
  },
)

test.each(moveSweepCases)(
  "N1 a held $work rejection after $interruption emits no heartbeat failure for that work",
  async ({ work, interruption }) => {
    jest.useFakeTimers()
    await runMoveSweep(work, "rejects", interruption, { whileHeld: true })
  },
)

function registrationBoundaryError(status: number, topics?: readonly string[]): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener.example/v1/interests/subscribe",
    status,
    responseBody: JSON.stringify(
      topics === undefined ? { error: "listener unavailable" } : projectRefusal(topics),
    ),
  })
}

function registrationBoundaryOutput(): () => string {
  const chunks: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    chunks.push(String(chunk))
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  return () => chunks.join("")
}

async function registrationBoundaryReconnect(nats: FakeNats): Promise<void> {
  nats.emitStatus("disconnect")
  nats.emitStatus("reconnect")
  await turn()
}

function registrationBoundaryAnswer(id: string, start: number) {
  const answer = noInterest(id)
  return { ...answer, delivery: { ...answer.delivery, consumer_start: start } }
}

test.each(["with a handoff file", "without a handoff file"] as const)(
  "N19 a project refusal held across a reconnect during startup does not count %s",
  async (mode) => {
    const id = "ses_n19_start"
    const topic = "notifications.github.acme.private"
    const nats = new FakeNats()
    const watched = handoffTrigger()
    const notifier = new FakeNotifier()
    const first = Promise.withResolvers<void>()
    const reply = Promise.withResolvers<void>()
    const requests: SubscribeInput[] = []
    const started = startChannelSession(
      optionsWithoutRecords(new SessionIdentity(id, "/tmp"), scratchState(), {
        connection: nats,
        notifier,
        ...(mode === "with a handoff file"
          ? { handoffPid: 1919, watchHandoff: watched.watchHandoff }
          : {}),
        client: recordingClient([], {
          getInterest: async () => ({
            ...noInterest(id),
            topics: [`notifications.agent.${id}`, topic],
          }),
          subscribe: async (input) => {
            requests.push(input)
            if (requests.length === 1) {
              first.resolve()
              await reply.promise
              throw registrationBoundaryError(403, [topic])
            }
            return registrationBoundaryAnswer(id, 61)
          },
        }),
      }),
    )
    void started.catch(() => undefined)
    let session: ChannelSession | undefined
    try {
      await settled("the startup registration on the wire", first.promise)
      expect(requests[0]?.topics).toContain(topic)
      await registrationBoundaryReconnect(nats)
      reply.resolve()
      session = await settled("startup after the held refusal", started)
      await turnsUntil("registration for the reconnected epoch", () => requests.length >= 2)
      expect(requests[1]?.delivery?.epoch).not.toBe(requests[0]?.delivery?.epoch)
      expect(requests[1]?.topics).toContain(topic)
      if (mode === "with a handoff file") {
        await settled("the startup heartbeat and its follow-up", watched.changed())
      }
      expect(requests.every((input) => input.topics.includes(topic))).toBe(true)
      expect(session.topics()).toContain(topic)
      expect(notices(notifier, "Envoy topics refused")).toEqual([])
      await settled("a registration after the reconnect answer", session.follow([]))
      expect(requests.at(-1)?.delivery?.resume).toEqual({ stream_id: "stream-1", seq: 60 })
    } finally {
      reply.resolve()
      session ??= await started.catch(() => undefined)
      await session?.shutdown()
      await nats.closeForGood()
    }
  },
)

test.each(["flush succeeds", "startup aborts"] as const)(
  "N19 startup flush gates reconnect registration when %s",
  async (outcome) => {
    const id = "ses_n19_flush"
    const nats = new AnswerHeldNats()
    const stopping = new AbortController()
    const flushing = Promise.withResolvers<void>()
    const flushAnswer = Promise.withResolvers<void>()
    const events: string[] = []
    nats.holdAnswer = async () => {
      flushing.resolve()
      await flushAnswer.promise
      events.push("flush answered")
    }
    const started = startChannelSession(
      optionsWithoutRecords(new SessionIdentity(id, "/tmp"), scratchState(), {
        connection: nats,
        startSignal: stopping.signal,
        client: recordingClient([], {
          subscribe: async (input) => {
            events.push(`register ${input.sessionID}`)
            return noInterest(input.sessionID)
          },
        }),
      }),
    )
    void started.catch(() => undefined)
    let session: ChannelSession | undefined
    try {
      await settled("the startup flush waiting for its answer", flushing.promise)
      expect(nats.liveSubscriptions(deliverSubject(id))).toBe(1)
      await registrationBoundaryReconnect(nats)
      if (outcome === "startup aborts") {
        stopping.abort()
        await expect(settled("the aborted start", started)).rejects.toThrow(
          "the channel server stopped before its NATS subscriptions reached the server",
        )
        flushAnswer.resolve()
        await turn()
        expect(events).toEqual(["flush answered"])
      } else {
        expect(events).toEqual([])
        flushAnswer.resolve()
        session = await settled("the session started after the flush", started)
        expect(events).toEqual(["flush answered", `register ${id}`])
      }
    } finally {
      flushAnswer.resolve()
      session ??= await started.catch(() => undefined)
      await session?.shutdown()
      await nats.closeForGood()
    }
  },
)

test("N18 held hook makes an active follow report that its registration stopped", async () => {
  const id = "ses_n18_hook_old"
  const next = "ses_n18_hook_new"
  const directory = scratchState()
  const watched = handoffTrigger()
  const nats = new FakeNats()
  const hookStarted = Promise.withResolvers<void>()
  const hookRelease = Promise.withResolvers<void>()
  const following = Promise.withResolvers<SubscribeAnswer>()
  const calls: string[] = []
  const output = registrationBoundaryOutput()
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(id, "/tmp"), directory, {
      connection: nats,
      handoffPid: 1881,
      watchHandoff: watched.watchHandoff,
      adopted: () => following.resolve(session.follow([])),
      followSession: () => {
        hookStarted.resolve()
        return hookRelease.promise
      },
      client: recordingClient(calls),
    }),
  )
  try {
    await settled("the startup heartbeat and its follow-up", watched.changed())
    const before = calls.length
    await writeSessionHandoff(sessionHandoffFile(directory, 1881), next)
    const beat = watched.changed()
    await settled("the new session's follow hook before the listener call", hookStarted.promise)
    const stop = session.shutdown(async () => true)
    expect(session.stopping()).toBe(true)
    hookRelease.resolve()
    expect(await settled("the active follow's registration outcome", following.promise)).toEqual({
      added: [],
      already: [],
      refused: [],
      warnings: [],
      registration_error: "this session is stopping, so it registers nothing",
    })
    await settled("shutdown and the interrupted heartbeat", Promise.all([stop, beat]))
    expect(calls.slice(before).filter((call) => call.startsWith("subscribe "))).toEqual([])
    expect(output()).not.toContain("session id changed")
    expect(output()).not.toContain("registry heartbeat failed")
  } finally {
    hookRelease.resolve()
    await session.shutdown(async () => true)
    await nats.closeForGood()
  }
})

const registrationBoundaryLosses = ["a short reconnect", "the relay subscription ends"] as const

for (const loss of registrationBoundaryLosses) {
  test.each(["an acceptance", "a project refusal"] as const)(
    `N3 ${loss} makes %s from the previous registration stale`,
    async (answer) => {
      const id = "ses_n3_old"
      const next = "ses_n3_new"
      const topic = "notifications.github.acme.private"
      const relay = deliverSubject(next)
      const directory = scratchState()
      const handoff = sessionHandoffFile(directory, process.pid)
      const nats = new FakeNats()
      const notifier = new FakeNotifier()
      const watched = handoffTrigger()
      const seen = Promise.withResolvers<void>()
      const reply = Promise.withResolvers<void>()
      const freshSeen = Promise.withResolvers<void>()
      const freshReply = Promise.withResolvers<void>()
      const requests: SubscribeInput[] = []
      const roleWork: string[] = []
      const output = registrationBoundaryOutput()
      let tellOutage = (): void => {
        throw new Error("the channel did not install its outage reporter")
      }
      await writeSessionHandoff(handoff, id)
      const session = await startChannelSession(
        optionsWithoutRecords(new SessionIdentity(id, "/tmp"), directory, {
          connection: nats,
          notifier,
          handoffPid: process.pid,
          watchHandoff: watched.watchHandoff,
          reportOutagesTo: (outage) => {
            tellOutage = () => outage.refused(registrationBoundaryError(503))
          },
          client: recordingClient([], {
            subscribe: async (input) => {
              if (input.sessionID !== next) return noInterest(input.sessionID)
              requests.push(input)
              if (requests.length === 1) {
                seen.resolve()
                await reply.promise
                if (answer === "a project refusal") throw registrationBoundaryError(403, [topic])
                return registrationBoundaryAnswer(next, 901)
              }
              freshSeen.resolve()
              await freshReply.promise
              return registrationBoundaryAnswer(next, 31)
            },
            getRole: async (role) => {
              roleWork.push(`get ${role}`)
              return { role, holder: next, last_seen: 1, state: "live" }
            },
            setRole: async (input) => {
              roleWork.push(`set ${input.role}`)
              return { claimed: true, interest: noInterest(input.sessionID), warnings: [] }
            },
          }),
        }),
      )
      try {
        await settled("the startup heartbeat and its follow-up", watched.changed())
        await session.rememberRole("reviewer")
        await session.follow([topic])
        await writeSessionHandoff(handoff, next, true)
        const beat = watched.changed()
        await settled("the switched session's registration on the wire", seen.promise)
        expect(requests[0]?.topics).toContain(topic)
        tellOutage()
        await turnsUntil(
          "the existing outage to become visible",
          () => notices(notifier, "Envoy inbound unavailable").length > 0,
        )
        const subscription = nats.subscriptions.get(relay)
        expect(subscription).toBeDefined()
        if (loss === "a short reconnect") {
          await registrationBoundaryReconnect(nats)
          expect(nats.subscriptions.get(relay)).toBe(subscription)
        } else {
          nats.failSubscription(
            relay,
            serverRefusal(`Permissions Violation for Subscription to "${relay}"`),
          )
          await turnsUntil("the stopped relay pump", () => output().includes("relay subscription"))
        }
        reply.resolve()
        if (loss === "a short reconnect") {
          await settled("the reconnect registration starting", freshSeen.promise)
        } else {
          await settled(
            "the stale heartbeat finishing or issuing an unexpected retry",
            Promise.race([beat, freshSeen.promise]),
          )
          expect(requests).toHaveLength(1)
          expect(roleWork).toEqual([])
        }
        expect(notices(notifier, "Envoy inbound restored")).toEqual([])
        expect(notices(notifier, "Envoy topics refused")).toEqual([])
        expect(output()).not.toContain("session id changed")
        expect(session.topics()).toContain(topic)

        const resubscribed = loss === "the relay subscription ends" ? watched.changed() : undefined
        await settled("the live relay's registration on the wire", freshSeen.promise)
        expect(requests).toHaveLength(2)
        expect(requests[1]?.topics).toContain(topic)
        expect(requests[1]?.delivery?.epoch).not.toBe(requests[0]?.delivery?.epoch)
        expect(requests[1]?.delivery?.resume).not.toEqual({ stream_id: "stream-1", seq: 900 })
        freshReply.resolve()
        await settled("the heartbeat with the stale answer", beat)
        if (resubscribed !== undefined) {
          await settled("the heartbeat with a replacement subscription", resubscribed)
        }
        expect(roleWork).toEqual(resubscribed === undefined ? [] : ["set reviewer", "get reviewer"])
        await turnsUntil(
          "restored inbound delivery after a current answer",
          () => notices(notifier, "Envoy inbound restored").length > 0,
        )
        expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
        expect(
          output()
            .split("\n")
            .filter((line) => line.includes("session id changed")),
        ).toEqual([`envoy: session id changed ${id} -> ${next}; re-registered`])
        expect(output()).not.toContain("registry heartbeat failed")
      } finally {
        reply.resolve()
        freshReply.resolve()
        await session.shutdown()
        await nats.closeForGood()
      }
    },
  )
}

for (const mode of ["with a handoff file", "without a handoff file"] as const) {
  test.each(["a 2xx", "a 503"] as const)(
    `N16 a heartbeat ignores %s from a previous epoch ${mode}`,
    async (answer) => {
      jest.useFakeTimers()
      const id = "ses_n16_role"
      const nats = new FakeNats()
      const watched = handoffTrigger()
      const oldOnWire = Promise.withResolvers<void>()
      const oldReply = Promise.withResolvers<void>()
      const freshOnWire = Promise.withResolvers<void>()
      const freshReply = Promise.withResolvers<void>()
      const requests: SubscribeInput[] = []
      const roleCalls: string[] = []
      const retries: number[] = []
      const output = registrationBoundaryOutput()
      let heldAt: number | undefined
      const session = await startChannelSession(
        optionsWithoutRecords(new SessionIdentity(id, "/tmp"), scratchState(), {
          connection: nats,
          heartbeatMs: HEARTBEAT_MS,
          ...(mode === "with a handoff file"
            ? { handoffPid: 1616, watchHandoff: watched.watchHandoff }
            : {}),
          scheduleRetry: (_run, delay) => {
            retries.push(delay)
            return () => undefined
          },
          client: recordingClient([], {
            subscribe: async (input) => {
              requests.push(input)
              if (heldAt !== undefined && requests.length === heldAt + 1) {
                oldOnWire.resolve()
                await oldReply.promise
                if (answer === "a 503") throw registrationBoundaryError(503)
              }
              if (heldAt !== undefined && requests.length === heldAt + 2) {
                freshOnWire.resolve()
                await freshReply.promise
                return registrationBoundaryAnswer(id, 81)
              }
              return noInterest(id)
            },
            getRole: async (role) => {
              roleCalls.push(`get ${role}`)
              return { role, holder: id, last_seen: 1, state: "live" }
            },
            setRole: async (input) => {
              roleCalls.push(`set ${input.role}`)
              return { claimed: true, interest: noInterest(id), warnings: [] }
            },
          }),
        }),
      )
      const beat = (): Promise<void> => {
        if (mode === "with a handoff file") return watched.changed()
        jest.advanceTimersByTime(HEARTBEAT_MS)
        return Promise.resolve()
      }
      try {
        if (mode === "with a handoff file") {
          await settledInRealTime("the startup heartbeat and its follow-up", watched.changed())
        }
        await session.rememberRole("reviewer")
        expect(session.role()).toBe("held")
        heldAt = requests.length
        const firstBeat = beat()
        await settledInRealTime("the heartbeat registration on the wire", oldOnWire.promise)
        await registrationBoundaryReconnect(nats)
        oldReply.resolve()
        await settledInRealTime("the reconnect registration on the wire", freshOnWire.promise)
        expect(requests[heldAt + 1]?.delivery?.epoch).not.toBe(requests[heldAt]?.delivery?.epoch)
        await turn()
        freshReply.resolve()
        await settledInRealTime("the interrupted heartbeat", firstBeat)
        await settledInRealTime(
          "the registry writes after reconnect",
          session.rememberRole("reviewer"),
        )
        expect(roleCalls).toEqual([])
        expect(retries).toEqual([])
        expect(output()).not.toContain("registry heartbeat failed")

        const nextBeat = beat()
        await turnsUntil("role work after a current heartbeat", () => roleCalls.length > 0)
        await settledInRealTime("the heartbeat on the current epoch", nextBeat)
        expect(requests).toHaveLength(heldAt + 3)
        expect(requests[heldAt + 2]?.delivery?.resume).toEqual({ stream_id: "stream-1", seq: 80 })
        expect(roleCalls).toEqual(["get reviewer"])
        expect(retries).toEqual([])
        expect(output()).not.toContain("registry heartbeat failed")
      } finally {
        oldReply.resolve()
        freshReply.resolve()
        jest.useRealTimers()
        await session.shutdown()
        await nats.closeForGood()
      }
    },
  )
}

for (const admission of ["steady", "recovering"] as const) {
  test.each(["disconnect", "subscription end", "shutdown"] as const)(
    `N18 a ${admission} registration held in its credential wait across %s sends nothing`,
    async (interruption) => {
      const id = "ses_n18_credentials"
      const next = "ses_n18_credentials_next"
      const relay = deliverSubject(id)
      const directory = scratchState()
      const identity = new SessionIdentity(id, "/tmp")
      const nats = new AnsweredNats()
      const notifier = new FakeNotifier()
      const watched = handoffTrigger()
      const credentialsStarted = Promise.withResolvers<void>()
      const credentialsReady = Promise.withResolvers<void>()
      const recoveringAgain = Promise.withResolvers<void>()
      const fetched: SubscribeInput[] = []
      const output = registrationBoundaryOutput()
      let refuseNext = false
      let holdNext = false
      let credentialsReleased = false
      const session = await startChannelSession(
        optionsWithoutRecords(identity, directory, {
          connection: nats,
          notifier,
          handoffPid: 1818,
          watchHandoff: watched.watchHandoff,
          client: recordingClient([], {
            subscribe: async (input) => {
              if (holdNext) {
                holdNext = false
                credentialsStarted.resolve()
                await credentialsReady.promise
              }
              if (input.fenced?.() === true) {
                throw new EnvoyStoppingError(
                  "subscribe",
                  "POST",
                  "http://listener.example/v1/interests/subscribe",
                )
              }
              fetched.push(input)
              if (refuseNext) {
                refuseNext = false
                throw new EnvoyApiError({
                  method: "POST",
                  url: "http://listener.example/v1/interests/subscribe",
                  status: 503,
                  responseBody: JSON.stringify({
                    error: `${BUS_UNANSWERED_PREFIX}: the reconnect registration was not answered`,
                  }),
                })
              }
              if (credentialsReleased) {
                recoveringAgain.resolve()
              }
              return noInterest(input.sessionID)
            },
          }),
        }),
      )
      try {
        await settled("the startup heartbeat and its follow-up", watched.changed())
        const setupCount = fetched.length
        if (admission === "recovering") {
          refuseNext = true
          await registrationBoundaryReconnect(nats)
          await turnsUntil("the refused reconnect registration that leaves recovery owed", () =>
            output().includes("the reconnect registration was not answered"),
          )
          expect(fetched).toHaveLength(setupCount + 1)
          expect(nats.hasFlushed(relay)).toBe(true)
        }
        const before = fetched.length
        holdNext = true
        const following = session.follow([])
        await settled("registration waiting for HTTP credentials", credentialsStarted.promise)
        const stop = interruption === "shutdown" ? session.shutdown(async () => true) : undefined
        if (stop !== undefined) {
          expect(session.stopping()).toBe(true)
        } else if (interruption === "disconnect") {
          nats.emitStatus("disconnect")
          await turn()
        } else {
          nats.failSubscription(
            relay,
            serverRefusal(`Permissions Violation for Subscription to "${relay}"`),
          )
          await turnsUntil("the relay pump to observe the end", () =>
            output().includes("relay subscription"),
          )
        }
        credentialsReleased = true
        credentialsReady.resolve()
        const result = await settled("the fenced registration's outcome", following)
        expect(fetched).toHaveLength(before)
        expect(result.registration_error).toContain(
          interruption === "shutdown" ? "this session is stopping" : "does not count",
        )
        if (stop !== undefined) {
          await settled("the shutdown", stop)
          expect(notices(notifier, "Envoy inbound unavailable")).toEqual([])
          return
        }
        if (interruption === "disconnect") {
          expect(notices(notifier, "Envoy inbound unavailable")).toEqual([])
          nats.emitStatus("reconnect")
        } else {
          await turnsUntil(
            "the outage for an ended relay subscription",
            () => notices(notifier, "Envoy inbound unavailable").length > 0,
          )
          expect(notices(notifier, "Envoy inbound unavailable")).toHaveLength(1)
          await settled("the heartbeat taking the subscription again", watched.changed())
        }
        await settled("the next eligible registration", recoveringAgain.promise)
        expect(fetched.slice(before).map((input) => input.sessionID)).toEqual([id])
        await writeSessionHandoff(sessionHandoffFile(directory, 1818), next)
        await settled("the handoff after the eligible registration counted", watched.changed())
        expect(identity.id).toBe(next)
        expect(fetched.slice(before).map((input) => input.sessionID)).toEqual([id, next])
      } finally {
        credentialsReady.resolve()
        await session.shutdown(async () => true)
        await nats.closeForGood()
      }
    },
  )
}

class RecoveryFlushNats extends AnsweredNats {
  flushAttempts = 0
  beforeFlush: (() => Promise<void>) | undefined

  override async flush(): Promise<void> {
    this.flushAttempts += 1
    await this.beforeFlush?.()
    await super.flush()
  }
}

function recoveryStderr() {
  const lines: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    lines.push(String(chunk))
    return true
  })
  onTestFinished(() => stderr.mockRestore())
  return lines
}

test("N4 a registration confirmation times out before sending and the next heartbeat flushes again", async () => {
  jest.useFakeTimers()
  const old = "ses_n4_confirmation"
  const directory = scratchState()
  const watched = handoffTrigger()
  const nats = new RecoveryFlushNats()
  const lines = recoveryStderr()
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const registrations: SubscribeInput[] = []
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(old, "/tmp"), directory, {
      connection: nats,
      handoffPid: 904,
      handoffFlushTimeoutMs: 50,
      watchHandoff: watched.watchHandoff,
      client: recordingClient([], {
        subscribe: async (input) => {
          registrations.push(input)
          return noInterest(input.sessionID)
        },
      }),
    }),
  )
  try {
    await settledInRealTime("the startup heartbeat", watched.changed())
    const sentBefore = registrations.length
    const flushesBefore = nats.flushAttempts
    nats.beforeFlush = () => {
      nats.beforeFlush = undefined
      entered.resolve()
      return release.promise
    }
    nats.emitStatus("reconnect")
    await turnsUntil(
      "the reconnect registration starting its confirmation flush",
      () => nats.flushAttempts > flushesBefore || registrations.length > sentBefore,
    )
    expect(registrations).toHaveLength(sentBefore)
    await settledInRealTime("the held flush", entered.promise)
    jest.advanceTimersByTime(51)
    await turn()
    expect(lines.join("")).toMatch(/could not register again after a reconnect[^\n]*flushing NATS/)
    expect(registrations).toHaveLength(sentBefore)
    expect(nats.flushAttempts).toBe(flushesBefore + 1)

    await settledInRealTime(
      "the heartbeat confirming and registering without the held flush",
      watched.changed(),
    )
    expect(nats.flushAttempts).toBe(flushesBefore + 2)
    expect(registrations.slice(sentBefore).map(({ sessionID }) => sessionID)).toEqual([old])
  } finally {
    release.resolve()
    jest.useRealTimers()
    await session.shutdown()
  }
})

test("N6 a successful resubscription needs only one flush before registering the old id", async () => {
  jest.useFakeTimers()
  const old = "ses_n6_confirmation"
  const relay = deliverSubject(old)
  const watched = handoffTrigger()
  const nats = new RecoveryFlushNats()
  const notifier = new FakeNotifier()
  const registrations: { readonly flush: number; readonly confirmed: boolean }[] = []
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(old, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      handoffPid: 906,
      watchHandoff: watched.watchHandoff,
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          registrations.push({ flush: nats.flushAttempts, confirmed: nats.hasFlushed(relay) })
          return noInterest(sessionID)
        },
      }),
    }),
  )
  try {
    await settledInRealTime("the startup heartbeat", watched.changed())
    const sentBefore = registrations.length
    const flushesBefore = nats.flushAttempts
    const subscription = nats.subscriptions.get(relay)
    expect(nats.hasFlushed(relay)).toBe(true)
    nats.failSubscription(
      relay,
      serverRefusal(`Permissions Violation for Subscription to "${relay}"`),
    )
    await turnsUntil(
      "the ended subscription reported as unavailable",
      () => notices(notifier, "Envoy inbound unavailable").length === 1,
    )
    await settledInRealTime("the heartbeat that resubscribes and registers", watched.changed())
    expect(nats.subscriptions.get(relay)).toBeDefined()
    expect(nats.subscriptions.get(relay)).not.toBe(subscription)
    expect(registrations.slice(sentBefore)).toEqual([{ flush: flushesBefore + 1, confirmed: true }])
    expect(notices(notifier, "Envoy inbound restored")).toHaveLength(1)
  } finally {
    jest.useRealTimers()
    await session.shutdown()
  }
})

test("N13 a session without a handoff file registers after a replacement confirmation failure", async () => {
  jest.useFakeTimers()
  const old = "ses_n13_replacement"
  const first = new FakeNats()
  const replacement = new AnsweredNats()
  const calls: { readonly sessionID: string; readonly confirmed: boolean }[] = []
  const registered = Promise.withResolvers<void>()
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(old, "/tmp"), scratchState(), {
      connection: first,
      reopen: async () => ({ connection: replacement }),
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          calls.push({ sessionID, confirmed: replacement.hasFlushed(deliverSubject(old)) })
          if (first.isClosed()) registered.resolve()
          return noInterest(sessionID)
        },
      }),
    }),
  )
  try {
    replacement.failFlushes = 100
    const sentBefore = calls.length
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await turnsUntil(
      "the replacement either registers or reports why it deferred",
      () => replacement.flushes > 1 || calls.length > sentBefore,
    )
    expect(replacement.flushes).toBe(1)
    await settledInRealTime("the registration on the replacement", registered.promise)
    expect(replacement.liveSubscriptions(deliverSubject(old))).toBe(1)
    expect(calls.slice(sentBefore)).toEqual([{ sessionID: old, confirmed: false }])
  } finally {
    jest.useRealTimers()
    await session.shutdown()
  }
})

test("N13 a session without a handoff file counts a short reconnect's registration without an outage", async () => {
  jest.useFakeTimers()
  const old = "ses_n13_reconnect"
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const calls: SubscribeInput[] = []
  const connected = Promise.withResolvers<void>()
  let afterReconnect = false
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(old, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      client: recordingClient([], {
        subscribe: async (input) => {
          calls.push(input)
          const answer = noInterest(input.sessionID)
          if (!afterReconnect) return answer
          connected.resolve()
          return { ...answer, delivery: { ...answer.delivery, consumer_start: 43 } }
        },
      }),
    }),
  )
  try {
    const initialEpoch = calls.at(-1)?.delivery?.epoch
    expect(initialEpoch).toBeDefined()
    nats.emitStatus("disconnect")
    await turn()
    afterReconnect = true
    nats.emitStatus("reconnect")
    await settledInRealTime("the reconnect registration answering", connected.promise)
    const reconnect = calls.at(-1)?.delivery
    expect(reconnect?.epoch).toBeDefined()
    expect(reconnect?.epoch).not.toBe(initialEpoch)
    expect(
      (await settledInRealTime("a follow after the reconnect answer", session.follow([])))
        .registration_error,
    ).toBeUndefined()
    expect(calls.at(-1)?.delivery?.resume).toEqual({ stream_id: "stream-1", seq: 42 })
    expect(notices(notifier, "Envoy inbound unavailable")).toEqual([])
    expect(notices(notifier, "Envoy inbound restored")).toEqual([])
  } finally {
    jest.useRealTimers()
    await session.shutdown()
  }
})

for (const reconnect of [false, true]) {
  test(`N13 a project refusal ${reconnect ? "held across a reconnect preserves" : "on the original path drops"} the followed topic without a handoff file`, async () => {
    jest.useFakeTimers()
    const old = "ses_n13_refusal"
    const topic = "notifications.dispatch.issue.DSP-2"
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const asked = Promise.withResolvers<SubscribeInput>()
    const answer = Promise.withResolvers<void>()
    const calls: SubscribeInput[] = []
    let refuse = false
    const session = await startChannelSession(
      optionsWithoutRecords(new SessionIdentity(old, "/tmp"), scratchState(), {
        connection: nats,
        notifier,
        scheduleRetry: () => () => undefined,
        client: recordingClient([], {
          subscribe: async (input) => {
            calls.push(input)
            if (refuse) {
              refuse = false
              asked.resolve(input)
              await answer.promise
              throw new EnvoyApiError({
                method: "POST",
                url: "https://envoy.example/api/subscribe",
                status: 403,
                responseBody: JSON.stringify({
                  error: "no project",
                  reason: "topic_not_in_project",
                  refused: [topic],
                }),
              })
            }
            return noInterest(input.sessionID)
          },
        }),
      }),
    )
    try {
      const sentBefore = calls.length
      refuse = true
      const follow = session.follow([topic])
      const held = await settledInRealTime(
        "the registration that includes the refused topic",
        asked.promise,
      )
      expect(held.topics).toContain(topic)
      if (reconnect) {
        nats.emitStatus("disconnect")
        nats.emitStatus("reconnect")
        await turn()
      }
      answer.resolve()
      await settledInRealTime("the follow processing its refusal", follow)
      await turnsUntil("the next request after the refusal", () => calls.length >= sentBefore + 2)
      expect(calls.slice(sentBefore)).toHaveLength(2)
      expect(calls.at(-1)?.topics?.includes(topic)).toBe(reconnect)
      expect(calls.at(-1)?.delivery?.epoch === held.delivery?.epoch).toBe(!reconnect)
      expect(session.topics().includes(topic)).toBe(reconnect)
      expect(notices(notifier, "Envoy topics refused")).toHaveLength(reconnect ? 0 : 1)
    } finally {
      answer.resolve()
      jest.useRealTimers()
      await session.shutdown()
    }
  })
}

test("N13 a resubscription still needs confirmation after the reconnect supersedes its flush", async () => {
  jest.useFakeTimers()
  const old = "ses_n13_resubscribe_generation"
  const relay = deliverSubject(old)
  const nats = new RecoveryFlushNats()
  const notifier = new FakeNotifier()
  const oldFlush = Promise.withResolvers<void>()
  const newFlush = Promise.withResolvers<void>()
  const firstAsked = Promise.withResolvers<void>()
  const nextAsked = Promise.withResolvers<void>()
  const calls: { readonly epoch: string | undefined; readonly confirmed: boolean }[] = []
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(old, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      heartbeatMs: 25,
      handoffFlushTimeoutMs: 1_000,
      scheduleRetry: () => () => undefined,
      client: recordingClient([], {
        subscribe: async (input) => {
          calls.push({ epoch: input.delivery?.epoch, confirmed: nats.hasFlushed(relay) })
          return noInterest(input.sessionID)
        },
      }),
    }),
  )
  try {
    const originalSubscription = nats.subscriptions.get(relay)
    const originalEpoch = calls.at(-1)?.epoch
    expect(originalEpoch).toBeDefined()
    const sentBefore = calls.length
    let confirmations = 0
    nats.beforeFlush = () => {
      confirmations += 1
      if (confirmations === 1) {
        firstAsked.resolve()
        return oldFlush.promise
      }
      nextAsked.resolve()
      return newFlush.promise
    }
    nats.failSubscription(
      relay,
      serverRefusal(`Permissions Violation for Subscription to "${relay}"`),
    )
    await turnsUntil(
      "the relay reported unavailable",
      () => notices(notifier, "Envoy inbound unavailable").length === 1,
    )
    jest.advanceTimersByTime(25)
    await settledInRealTime("the first resubscription's held confirmation", firstAsked.promise)
    const provisional = nats.subscriptions.get(relay)
    expect(provisional).toBeDefined()
    expect(provisional).not.toBe(originalSubscription)
    expect(nats.hasFlushed(relay)).toBe(false)

    nats.emitStatus("disconnect")
    nats.emitStatus("reconnect")
    await turn()
    expect(calls).toHaveLength(sentBefore)
    oldFlush.reject(new Error("the previous generation's PONG never arrived"))
    await turn()
    jest.advanceTimersByTime(25)
    await turnsUntil(
      "a current-generation flush or a premature registration",
      () => confirmations >= 2 || calls.length > sentBefore,
      { each: () => jest.advanceTimersByTime(25) },
    )
    expect(calls).toHaveLength(sentBefore)
    await settledInRealTime("the new generation's held confirmation", nextAsked.promise)
    expect(nats.liveSubscriptions(relay)).toBe(1)
    newFlush.resolve()
    await turnsUntil(
      "inbound restored after the new generation confirms",
      () => notices(notifier, "Envoy inbound restored").length === 1,
    )
    expect(calls[sentBefore]).toEqual({ epoch: expect.any(String), confirmed: true })
    expect(calls[sentBefore]?.epoch).not.toBe(originalEpoch)
  } finally {
    oldFlush.resolve()
    newFlush.resolve()
    jest.useRealTimers()
    await session.shutdown()
  }
})

const recoveryOldId = "ses_n11_old"
const recoveryNextId = "ses_n11_next"

async function startRecoveryHandoff(
  connection: RecoveryFlushNats,
  controls: {
    readonly current?: () => RecoveryFlushNats
    readonly reopen?: NonNullable<Parameters<typeof sessionOptions>[2]>["reopen"]
    readonly scheduleRetry?: NonNullable<Parameters<typeof sessionOptions>[2]>["scheduleRetry"]
  } = {},
) {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 911)
  const watched = handoffTrigger()
  const identity = new SessionIdentity(recoveryOldId, "/tmp")
  const before = codexSessionsBefore(directory)
  const notifier = new FakeNotifier()
  const lines = recoveryStderr()
  const operations: string[] = []
  const calls: SubscribeInput[] = []
  const effects: {
    register?: (input: SubscribeInput) => Promise<void>
    remove?: (input: Parameters<FakeClient["unregisterSession"]>[0]) => Promise<void>
  } = {}
  const relay = deliverSubject(recoveryOldId)
  const refusal = serverRefusal(`Permissions Violation for Subscription to "${relay}"`)
  const current = controls.current ?? (() => connection)
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      connection,
      notifier,
      handoffPid: 911,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: controls.scheduleRetry ?? (() => () => undefined),
      ...(controls.reopen === undefined ? {} : { reopen: controls.reopen }),
      client: recordingClient([], {
        subscribe: async (input) => {
          calls.push(input)
          operations.push(`send ${input.sessionID}`)
          await effects.register?.(input)
          operations.push(
            `answer ${input.sessionID}${current().hasFlushed(deliverSubject(input.sessionID)) ? " confirmed" : ""}`,
          )
          return noInterest(input.sessionID)
        },
        unregisterSession: async (input) => {
          operations.push(`delete ${input.sessionID}`)
          await effects.remove?.(input)
        },
      }),
      hostRecords: {
        file: (id) => join(directory, `${id}.records`),
        open: new SavingStore(recoveryOldId, true).open,
        leaves: before.note,
      },
    }),
  )
  const beat = (what: string): Promise<void> =>
    settledInRealTime(what, watched.changed(), () => JSON.stringify(operations))
  const writeNext = (): Promise<void> => writeSessionHandoff(handoff, recoveryNextId)
  const unchanged = async (deletes: number): Promise<void> => {
    expect(identity.id).toBe(recoveryOldId)
    expect(await before.of(recoveryNextId)).toEqual([])
    expect(operations.filter((op) => op === `delete ${recoveryOldId}`)).toHaveLength(deletes)
  }
  const movedAfterRecovery = async (previousDeletes = 0): Promise<void> => {
    expect(identity.id).toBe(recoveryNextId)
    expect(await before.of(recoveryNextId)).toEqual([
      { sessionId: recoveryOldId, leftAt: expect.any(Number) },
    ])
    expect(operations.filter((op) => op === `delete ${recoveryOldId}`)).toHaveLength(
      previousDeletes + 1,
    )
    const restored = operations.indexOf(`answer ${recoveryOldId} confirmed`)
    expect(restored).toBeGreaterThanOrEqual(0)
    expect(operations.lastIndexOf(`delete ${recoveryOldId}`)).toBeGreaterThan(restored)
    expect(operations).toContain(`answer ${recoveryNextId} confirmed`)
  }
  await beat("the startup heartbeat")
  operations.length = 0
  calls.length = 0
  return {
    beat,
    writeNext,
    unchanged,
    movedAfterRecovery,
    lines,
    operations,
    calls,
    effects,
    notifier,
    endRelay: () => current().failSubscription(relay, refusal),
    relayStopped: () =>
      turnsUntil("the relay subscription ending", () =>
        lines.some((line) => line.includes(`the relay subscription of ${recoveryOldId} stopped`)),
      ),
    shutdown: async () => {
      jest.useRealTimers()
      await session.shutdown(async () => true)
    },
  }
}

for (const during of ["before /clear", "in the handoff flush", "in the DELETE"] as const) {
  test(`N11 a subscription ending ${during} requires a confirmed registration before /clear completes`, async () => {
    jest.useFakeTimers()
    const nats = new RecoveryFlushNats()
    const row = await startRecoveryHandoff(nats)
    const boundary = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const registering = Promise.withResolvers<void>()
    const accept = Promise.withResolvers<void>()
    const attempted = during === "in the DELETE" ? 1 : 0
    try {
      if (during === "before /clear") {
        row.endRelay()
        await row.relayStopped()
        await row.writeNext()
      } else {
        await row.writeNext()
        const hold = (): Promise<void> => {
          boundary.resolve()
          return release.promise
        }
        if (during === "in the handoff flush") {
          nats.beforeFlush = () => {
            nats.beforeFlush = undefined
            return hold()
          }
        } else {
          row.effects.remove = () => {
            delete row.effects.remove
            return hold()
          }
        }
      }
      row.effects.register = async ({ sessionID }) => {
        if (sessionID !== recoveryOldId) return
        registering.resolve()
        await accept.promise
      }
      const interrupted = row.beat("the heartbeat recovering the interrupted move")
      if (during !== "before /clear") {
        await settledInRealTime("the move reaching its held operation", boundary.promise)
        row.endRelay()
        await row.relayStopped()
        release.resolve()
      }
      await turnsUntil(
        "the recovery registration or an early move",
        () =>
          row.operations.includes(`send ${recoveryOldId}`) ||
          row.operations.includes(`send ${recoveryNextId}`),
      )
      await row.unchanged(attempted)
      await settledInRealTime("the old id waiting for its listener answer", registering.promise)
      expect(nats.hasFlushed(deliverSubject(recoveryOldId))).toBe(true)
      accept.resolve()
      await interrupted
      await row.beat("the move after the registration counted")
      await row.movedAfterRecovery(attempted)
    } finally {
      release.resolve()
      accept.resolve()
      await row.shutdown()
    }
  })
}

test("N11 a DELETE answered while disconnected cannot publish before the reconnect registration counts", async () => {
  jest.useFakeTimers()
  const nats = new RecoveryFlushNats()
  const row = await startRecoveryHandoff(nats)
  const deleting = Promise.withResolvers<(() => boolean) | undefined>()
  const answer = Promise.withResolvers<void>()
  try {
    row.effects.remove = (input) => {
      delete row.effects.remove
      const { fenced } = input as { readonly fenced?: () => boolean }
      deleting.resolve(fenced)
      return answer.promise
    }
    await row.writeNext()
    const interrupted = row.beat("the move whose DELETE answers while disconnected")
    const fenced = await settledInRealTime(
      "the move's DELETE entering the listener",
      deleting.promise,
    )
    expect(fenced?.()).toBe(false)
    const subscription = nats.subscriptions.get(deliverSubject(recoveryOldId))
    expect(subscription).toBeDefined()
    nats.emitStatus("disconnect")
    await turn()
    expect(nats.isClosed()).toBe(false)
    expect(nats.subscriptions.get(deliverSubject(recoveryOldId))).toBe(subscription)
    expect(fenced?.()).toBe(true)
    answer.resolve()
    await interrupted
    await row.unchanged(1)
    expect(row.operations).toEqual([`delete ${recoveryOldId}`])
    expect(notices(row.notifier, "Envoy inbound unavailable")).toEqual([])

    nats.emitStatus("reconnect")
    await turnsUntil("the confirmed registration on reconnect", () =>
      row.operations.includes(`answer ${recoveryOldId} confirmed`),
    )
    await row.beat("the move after the reconnect registration")
    await row.movedAfterRecovery(1)
    expect(notices(row.notifier, "Envoy inbound unavailable")).toEqual([])
  } finally {
    answer.resolve()
    await row.shutdown()
  }
})

for (const unreached of [false, true]) {
  test(`N11 a reconnect without a disconnect requires ${unreached ? "the lane's short retry" : "a counted registration"} before /clear`, async () => {
    jest.useFakeTimers()
    const nats = new RecoveryFlushNats()
    const retry = Promise.withResolvers<() => void>()
    const row = await startRecoveryHandoff(nats, {
      scheduleRetry: (run) => {
        retry.resolve(run)
        return () => undefined
      },
    })
    const requested = Promise.withResolvers<void>()
    const accept = Promise.withResolvers<void>()
    let readBeforeReply = false
    let replyReleased = false
    if (!unreached) {
      holdHandoffRead("session ID read", recoveryNextId, async () => {
        readBeforeReply ||= !replyReleased
      })
    }
    let reachable = !unreached
    try {
      row.effects.register = async ({ sessionID }) => {
        if (sessionID !== recoveryOldId) return
        requested.resolve()
        if (!reachable) throw new EnvoyUnreachedError("the listener could not be reached")
        await accept.promise
      }
      nats.emitStatus("reconnect")
      await settledInRealTime("the reconnect's registration", requested.promise)
      await row.writeNext()
      if (unreached) {
        const shortRetry = await settledInRealTime(
          "the lane scheduling a short retry",
          retry.promise,
        )
        await row.beat("a /clear while the listener is still unreachable")
        await row.unchanged(0)
        expect(row.operations).not.toContain(`answer ${recoveryOldId} confirmed`)
        reachable = true
        accept.resolve()
        const sentBefore = row.calls.length
        shortRetry()
        await turnsUntil("the short retry registering the old id", () =>
          row.operations.includes(`answer ${recoveryOldId} confirmed`),
        )
        expect(row.calls.slice(sentBefore).map(({ sessionID }) => sessionID)).toEqual([
          recoveryOldId,
        ])
      } else {
        const whileHeld = row.beat("a /clear while the reconnect registration is still held")
        await turn()
        await row.unchanged(0)
        replyReleased = true
        accept.resolve()
        await whileHeld
        expect(readBeforeReply).toBe(false)
        expect(notices(row.notifier, "Envoy inbound unavailable")).toEqual([])
      }
      await row.beat("the move after settling the reconnect registration")
      await row.movedAfterRecovery()
    } finally {
      accept.resolve()
      await row.shutdown()
    }
  })
}

test("N11 a replacement flush without a subscription cannot confirm the later subscription", async () => {
  jest.useFakeTimers()
  const first = new RecoveryFlushNats()
  const replacement = new RecoveryFlushNats()
  const relay = deliverSubject(recoveryOldId)
  const reading = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  let current = first
  let armed = false
  holdHandoffRead("session ID read", recoveryNextId, () => {
    if (!armed) return Promise.resolve()
    armed = false
    reading.resolve()
    return release.promise
  })
  const row = await startRecoveryHandoff(first, {
    current: () => current,
    reopen: async () => {
      current = replacement
      return { connection: replacement }
    },
  })
  const firstFlush = Promise.withResolvers<number>()
  const subscriptionsDuringFailedFlushes: number[] = []
  let allowConfirmation = false
  try {
    replacement.beforeFlush = async () => {
      if (replacement.flushAttempts === 1) {
        firstFlush.resolve(replacement.liveSubscriptions(relay))
        return
      }
      if (!allowConfirmation) {
        subscriptionsDuringFailedFlushes.push(replacement.liveSubscriptions(relay))
        throw new Error("the new subscription's PONG never arrived")
      }
    }
    await row.writeNext()
    armed = true
    const paused = row.beat("the heartbeat held while the replacement opens")
    await settledInRealTime("the held handoff-file read", reading.promise)
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await turnsUntil(
      "the replacement subscribing before its serialized confirmation",
      () => replacement.liveSubscriptions(relay) === 1,
    )
    row.endRelay()
    await row.relayStopped()
    release.resolve()
    await paused
    expect(
      await settledInRealTime("the replacement flush seeing no subscription", firstFlush.promise),
    ).toBe(0)
    await row.beat("the failed confirmation of the replacement's new subscription")
    expect(subscriptionsDuringFailedFlushes).toContain(1)
    await row.unchanged(0)
    expect(row.calls).toEqual([])

    allowConfirmation = true
    await row.beat("a flush and registration of the old id's new subscription")
    await row.unchanged(0)
    await row.beat("the move after that confirmed registration")
    await row.movedAfterRecovery()
  } finally {
    release.resolve()
    await row.shutdown()
  }
})

test("N11 a disconnect status from the closed connection changes neither the epoch nor the next move", async () => {
  jest.useFakeTimers()
  const late = Promise.withResolvers<"disconnect" | undefined>()
  const delivered = Promise.withResolvers<void>()
  const first = new (class extends RecoveryFlushNats {
    override async *status() {
      const type = await late.promise
      if (type === "disconnect") yield { type }
      delivered.resolve()
    }
  })()
  const replacement = new RecoveryFlushNats()
  let current: RecoveryFlushNats = first
  const row = await startRecoveryHandoff(first, {
    current: () => current,
    reopen: async () => {
      current = replacement
      return { connection: replacement }
    },
  })
  try {
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await turnsUntil("the replacement's confirmed registration", () =>
      row.operations.includes(`answer ${recoveryOldId} confirmed`),
    )
    const epoch = row.calls.at(-1)?.delivery?.epoch
    expect(epoch).toBeDefined()
    late.resolve("disconnect")
    await settledInRealTime("the retired connection yielding its delayed status", delivered.promise)
    await row.beat("the registration after the retired connection's status")
    expect(row.calls).toHaveLength(2)
    expect(row.calls.at(-1)?.delivery?.epoch).toBe(epoch)
    await row.writeNext()
    await row.beat("the move after the irrelevant status")
    await row.movedAfterRecovery()
  } finally {
    late.resolve(undefined)
    await row.shutdown()
  }
})

test("N11 a refused replacement dial keeps /clear pending until a second dial confirms the old id", async () => {
  jest.useFakeTimers()
  const first = new RecoveryFlushNats()
  const second = new RecoveryFlushNats()
  const firstDial = Promise.withResolvers<void>()
  const secondDial = Promise.withResolvers<void>()
  const giveReplacement = Promise.withResolvers<void>()
  let dials = 0
  let current = first
  const row = await startRecoveryHandoff(first, {
    current: () => current,
    reopen: async () => {
      dials += 1
      if (dials === 1) {
        firstDial.resolve()
        throw new Error("the first replacement dial was refused")
      }
      secondDial.resolve()
      await giveReplacement.promise
      current = second
      return { connection: second }
    },
  })
  try {
    first.emitStatus("disconnect")
    await turn()
    await first.closeForGood(serverRefusal("Authorization Violation"))
    await settledInRealTime("the first replacement dial refusing", firstDial.promise)
    await turnsUntil("the refused dial being reported", () =>
      row.lines.some((line) => line.includes("gave up opening a new NATS connection")),
    )
    await row.writeNext()
    await row.beat("the /clear while a replacement is still unavailable")
    await settledInRealTime("the next heartbeat's replacement dial", secondDial.promise)
    await row.unchanged(0)
    expect(row.calls).toEqual([])
    expect(notices(row.notifier, "Envoy inbound unavailable")).toHaveLength(1)

    giveReplacement.resolve()
    await turnsUntil("the confirmed registration after the second dial", () =>
      row.operations.includes(`answer ${recoveryOldId} confirmed`),
    )
    await row.beat("the move after restoring the old registration")
    await row.movedAfterRecovery()
    expect(dials).toBe(2)
    expect(notices(row.notifier, "Envoy inbound unavailable")).toHaveLength(1)
  } finally {
    giveReplacement.resolve()
    await row.shutdown()
  }
})

const emptyHandoffRouter = () => ({
  answersPosted: async () => undefined,
  prepare: async () => undefined,
  prepareRecorded: async () => undefined,
  observe: () => undefined,
  idle: async () => undefined,
})

test("N14 a turn-state read completed after shutdown installs no router and records no take", async () => {
  const old = "ses_turn_stop_old"
  const next = "ses_turn_stop_next"
  const directory = scratchState()
  const identity = new SessionIdentity(old, "/tmp")
  const handoff = sessionHandoffFile(directory, 822)
  const watched = handoffTrigger()
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const routers: string[] = []
  const read = turnState.readUserTurnState
  const reading = spyOn(turnState, "readUserTurnState").mockImplementation(async (file) => {
    if (file !== turnState.userTurnStateFile(directory, next)) return read(file)
    entered.resolve()
    await release.promise
    return { handled: [], commands: [], rows: [{ row: "old-row", message_id: "before-stop" }] }
  })
  onTestFinished(() => reading.mockRestore())
  const session = await startChannelSession(
    optionsWithoutRecords(identity, directory, {
      handoffPid: 822,
      watchHandoff: watched.watchHandoff,
      router: () => {
        routers.push(identity.id)
        return emptyHandoffRouter()
      },
    }),
  )
  try {
    await settled("the startup heartbeat", watched.changed())
    await writeSessionHandoff(handoff, next)
    const beat = watched.changed()
    await settled("the new session's turn-state read", entered.promise)
    expect(identity.id).toBe(next)
    expect(routers).toEqual([old])
    const stopping = session.shutdown(async () => true)
    release.resolve()
    await settled("the post-commit read and shutdown", Promise.all([stopping, beat]))
    expect(routers).toEqual([old])
    expect(await recordedTakes(directory, next)).toEqual(new Set())
  } finally {
    release.resolve()
    await session.shutdown(async () => true)
  }
})

test.each(["turn read", "router builder", "departure cleanup"] as const)(
  "N14 a failed %s after the switch still registers the new ID",
  async (which) => {
    const old = "ses_turn_error_old"
    const next = "ses_turn_error_next"
    const directory = scratchState()
    const identity = new SessionIdentity(old, "/tmp")
    const handoff = sessionHandoffFile(directory, 823)
    const watched = handoffTrigger()
    const before = codexSessionsBefore(directory)
    const calls: string[] = []
    const routers: string[] = []
    const observed: string[] = []
    const roleWork: string[] = []
    const errors: string[] = []
    const error = new Error(`failed ${which} in N14`)
    const read = turnState.readUserTurnState
    const reading = spyOn(turnState, "readUserTurnState").mockImplementation(async (file) => {
      if (which === "turn read" && file === turnState.userTurnStateFile(directory, next))
        throw error
      return read(file)
    })
    onTestFinished(() => reading.mockRestore())
    const stderr = spyOn(process.stderr, "write").mockImplementation((line) => {
      errors.push(String(line))
      return true
    })
    onTestFinished(() => stderr.mockRestore())
    const router = () => {
      if (identity.id === next && which === "router builder") throw error
      const id = identity.id
      routers.push(id)
      return {
        ...emptyHandoffRouter(),
        observe: () => {
          observed.push(id)
        },
      }
    }
    const common = {
      handoffPid: 823,
      watchHandoff: watched.watchHandoff,
      router,
      scheduleRetry: () => () => undefined,
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          calls.push(sessionID)
          return noInterest(sessionID)
        },
        setRole: async ({ sessionID, previousSessionID }) => {
          if (previousSessionID !== undefined) roleWork.push(`${previousSessionID} -> ${sessionID}`)
          return { claimed: true, interest: noInterest(sessionID), warnings: [] }
        },
      }),
    }
    const options =
      which === "departure cleanup"
        ? optionsWithRecords(identity, directory, {
            ...common,
            hostRecords: {
              file: (id) => join(directory, `${id}.records`),
              open: (input) => {
                if (input.binding.sessionId === next) {
                  session.observe({
                    kind: "append",
                    uuid: "row-during-record-opening",
                    door: "prompt",
                    origin: { kind: "user" },
                    message: {
                      type: "user",
                      content: [{ type: "text", text: "observed during records opening" }],
                    },
                  })
                }
                return new SavingStore(input.binding.sessionId, true).open(input)
              },
              leaves: async (previous, id, move) => {
                await before.note(previous, id, move)
                throw error
              },
            },
          })
        : optionsWithoutRecords(identity, directory, common)
    const session: ChannelSession = await startChannelSession(options)
    try {
      await settled("the startup heartbeat", watched.changed())
      await settled("the predecessor's role record", session.rememberRole("reviewer"))
      calls.length = 0
      roleWork.length = 0
      await writeSessionHandoff(handoff, next)
      await settled("the heartbeat with the post-commit failure", watched.changed())
      expect(identity.id).toBe(next)
      expect(calls).toEqual([next])
      if (which === "turn read") {
        expect(errors).toContainEqual(expect.stringContaining("its messages arrive as cards"))
        expect(errors.filter((line) => line.includes("registry heartbeat failed"))).toEqual([])
        expect(roleWork).toEqual([`${old} -> ${next}`])
      } else {
        expect(errors.filter((line) => line.includes("registry heartbeat failed"))).toEqual([
          expect.stringContaining(error.message),
        ])
        expect(roleWork).toEqual([])
      }
      expect(routers.includes(next)).toBe(which === "departure cleanup")
      expect(observed).toEqual([])
    } finally {
      await session.shutdown(async () => true)
    }
  },
)

test.each([{ stop: false }, { stop: true }])(
  "N14 quick return to a closing relay with shutdown=$stop",
  async ({ stop }) => {
    const old = "ses_turn_reuse_old"
    const next = "ses_turn_reuse_next"
    const directory = scratchState()
    const identity = new SessionIdentity(old, "/tmp")
    const handoff = sessionHandoffFile(directory, 824)
    const watched = handoffTrigger()
    const nats = new FakeNats()
    const entered = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const returned = Promise.withResolvers<void>()
    const states: { id: string; state: turnState.UserTurnState }[] = []
    let stopping: Promise<void> | undefined
    const session = await startChannelSession(
      optionsWithoutRecords(identity, directory, {
        connection: nats,
        handoffPid: 824,
        watchHandoff: watched.watchHandoff,
        adopted: (_from, id) => {
          if (id === old && stop) stopping = session.shutdown(async () => true)
        },
        router: (state) => {
          states.push({ id: identity.id, state })
          if (states.length > 2) returned.resolve()
          return {
            ...emptyHandoffRouter(),
            prepare: async () => {
              entered.resolve()
              await release.promise
              return undefined
            },
          }
        },
      }),
    )
    try {
      await settled("the startup heartbeat", watched.changed())
      const frame = "_INBOX.n14-closing"
      nats.emitRelay(old, {
        subject: `notifications.agent.${old}`,
        seq: 1,
        raw: personSendFrame({
          session: old,
          eventId: "evt-n14",
          messageId: "33333333-3333-4333-8333-333333333333",
          body: "A turn still being prepared",
        }),
        reply: frame,
      })
      await settled("the old router holding a relay frame", entered.promise)
      await writeSessionHandoff(handoff, next)
      await settled("the move that leaves the old relay closing", watched.changed())
      expect(nats.repliesOn(frame)).toEqual(["received"])
      expect(states.map(({ id }) => id)).toEqual([old, next])
      await writeSessionHandoff(handoff, old)
      const beat = watched.changed()
      if (stop) {
        await settled("the return interrupted by shutdown", beat)
        expect(session.stopping()).toBe(true)
        expect(states.map(({ id }) => id)).toEqual([old, next])
      } else {
        await settled("the closing relay's state reused before its frame settles", returned.promise)
        expect(states.map(({ id }) => id)).toEqual([old, next, old])
        expect(states[2]?.state).toBe(states[0]?.state)
      }
      expect(identity.id).toBe(old)
      release.resolve()
      await settled("the return and any pending shutdown", Promise.all([beat, stopping]))
    } finally {
      release.resolve()
      await (stopping ?? session.shutdown(async () => true))
    }
  },
)

test("N14 shutdown sends one bounded DELETE and fences the held move's retry", async () => {
  const old = "ses_delete_shutdown_old"
  const next = "ses_delete_shutdown_next"
  const directory = scratchState()
  const identity = new SessionIdentity(old, "/tmp")
  const handoff = sessionHandoffFile(directory, 825)
  const watched = handoffTrigger()
  const before = codexSessionsBefore(directory)
  const entered = Promise.withResolvers<void>()
  const release = Promise.withResolvers<void>()
  const calls: { id: string; timeout?: number }[] = []
  const session = await startChannelSession(
    optionsWithRecords(identity, directory, {
      handoffPid: 825,
      watchHandoff: watched.watchHandoff,
      registrationSettleMs: 10,
      hostRecords: {
        file: (id) => join(directory, `${id}.records`),
        open: new SavingStore(old, true).open,
        leaves: before.note,
      },
      client: recordingClient([], {
        unregisterSession: async (input) => {
          const { sessionID, timeoutMs } = input
          const { fenced } = input as typeof input & { readonly fenced?: () => boolean }
          if (timeoutMs !== undefined) {
            calls.push({ id: sessionID, timeout: timeoutMs })
            return
          }
          calls.push({ id: sessionID })
          entered.resolve()
          await release.promise
          if (!fenced?.()) calls.push({ id: sessionID })
          throw new EnvoyUnansweredError("the move DELETE lost its reply")
        },
      }),
    }),
  )
  try {
    await settled("the startup heartbeat", watched.changed())
    await writeSessionHandoff(handoff, next)
    const beat = watched.changed()
    await settled("the first move DELETE in flight", entered.promise)
    await settled("shutdown's own DELETE after its settling deadline", session.shutdown())
    expect(calls).toEqual([{ id: old }, { id: old, timeout: expect.any(Number) }])
    expect(calls[1]?.timeout).toBeGreaterThan(0)
    release.resolve()
    await settled("the move finishing after shutdown", beat)
    expect(calls).toHaveLength(2)
    expect(identity.id).toBe(old)
    expect(await before.of(next)).toEqual([])
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

test.each([{ retain: false }, { retain: true }])(
  "N14 shutdown handles DELETE refusal with retain=$retain",
  async ({ retain }) => {
    const id = "ses_shutdown_delete_refused"
    const attempts: string[] = []
    const errors: string[] = []
    const stderr = spyOn(process.stderr, "write").mockImplementation((line) => {
      errors.push(String(line))
      return true
    })
    onTestFinished(() => stderr.mockRestore())
    const session = await startChannelSession(
      optionsWithoutRecords(new SessionIdentity(id, "/tmp"), scratchState(), {
        client: recordingClient([], {
          unregisterSession: async ({ sessionID }) => {
            attempts.push(sessionID)
            throw new Error("shutdown DELETE refused")
          },
        }),
      }),
    )
    await settled(
      "shutdown keeping or removing the registration",
      session.shutdown(async () => retain),
    )
    expect(attempts).toEqual(retain ? [] : [id])
    expect(errors.filter((line) => line.includes("session deregistration failed"))).toEqual(
      retain ? [] : [expect.stringContaining("shutdown DELETE refused")],
    )
  },
)

test("N10 an unreadable handoff file does not stop restoration after a DELETE lost its reply", async () => {
  const old = "ses_handoff_file_unreadable_old"
  const next = "ses_handoff_file_unreadable_next"
  const directory = scratchState()
  const identity = new SessionIdentity(old, "/tmp")
  const watched = handoffTrigger()
  const handoff = sessionHandoffFile(directory, 826)
  const registered = new Set<string>()
  const writes: string[] = []
  let unreadable = false
  let refuseRestore = false
  let lostDeleteReply = false
  const read = sessionIdentity.readSessionHandoff
  const reading = spyOn(sessionIdentity, "readSessionHandoff").mockImplementation(async (file) => {
    if (unreadable && file === handoff) throw new Error("could not read the handoff file")
    return read(file)
  })
  onTestFinished(() => reading.mockRestore())
  const session = await startChannelSession(
    optionsWithoutRecords(identity, directory, {
      handoffPid: 826,
      watchHandoff: watched.watchHandoff,
      scheduleRetry: () => () => undefined,
      client: recordingClient([], {
        subscribe: async ({ sessionID }) => {
          writes.push(`register ${sessionID}`)
          if (refuseRestore) throw new Error("the listener is not ready to restore the old id")
          registered.add(sessionID)
          return noInterest(sessionID)
        },
        unregisterSession: async ({ sessionID }) => {
          writes.push(`delete ${sessionID}`)
          registered.delete(sessionID)
          if (lostDeleteReply) throw new EnvoyUnansweredError("the DELETE reply was lost")
        },
      }),
    }),
  )
  try {
    await settled("the startup heartbeat", watched.changed())
    expect([...registered]).toEqual([old])
    await writeSessionHandoff(handoff, next)
    writes.length = 0
    lostDeleteReply = true
    refuseRestore = true
    await settled("the lost DELETE reply and failed restore", watched.changed())
    expect(writes).toEqual([`delete ${old}`, `register ${old}`])
    expect([...registered]).toEqual([])
    expect(identity.id).toBe(old)

    unreadable = true
    lostDeleteReply = false
    refuseRestore = false
    await settled("restoration while the handoff file is unreadable", watched.changed())
    expect(writes).toEqual([`delete ${old}`, `register ${old}`, `register ${old}`])
    expect([...registered]).toEqual([old])
    expect(identity.id).toBe(old)

    unreadable = false
    await settled("the move after the handoff file is readable", watched.changed())
    expect([...registered]).toEqual([next])
    expect(identity.id).toBe(next)
  } finally {
    await session.shutdown(async () => true)
  }
})
