import { expect, onTestFinished, setSystemTime, spyOn, test } from "bun:test"
import { readFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { FOLLOW_NOT_SAVED } from "@legion/envoy-client/delivery-ledger"
import type { DispatchClient, UnsubscribeRequest } from "@legion/envoy-client/dispatch-http"
import { type HostRecord, hostRecord, type Unavailable } from "@legion/envoy-client/host/records"
import { createEnvoyClient, EnvoyApiError, type EnvoyClient } from "@legion/envoy-client/transport"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { takeOverClaudeRecords } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import {
  type ChannelSession,
  executeEnvoyTool,
  type OpenHostRecords,
  startChannelSession,
} from "../src/envoy-channel-server"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import {
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  type FakeClient,
  FakeNats,
  FakeNotifier,
  noInterest,
  type OptionsOn,
  optionsWithoutRecords,
  recordingClient,
  sessionOptions,
  settled,
  testOnBothPaths,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()
const SESSION = "ses_follows"
const DIRECT = legacyAgentSubject(SESSION)
const NEXT = "ses_next"
const TEAM = "notifications.team.deploys"
const OTHER_TEAM = "notifications.team.reviews"
const CONTROLLER = "legion-ACME-controller"
const CONTROLLER_TOPIC = "notifications.legion.ACME.controller"
const minutesFromNow = (minutes: number): number => Date.now() + minutes * 60_000

interface Registration {
  readonly sessionID: string
  readonly topics: readonly string[]
}

function listener(rows: Readonly<Record<string, readonly string[]>> = {}) {
  const held = new Map(Object.entries(rows).map(([id, topics]) => [id, new Set(topics)]))
  const row = (sessionID: string): Set<string> => {
    const topics = held.get(sessionID) ?? new Set<string>()
    held.set(sessionID, topics)
    return topics
  }
  const registrations: Registration[] = []
  const releases: (readonly string[])[] = []
  let readable = true
  let releasable = true
  const register = ({ sessionID, topics }: Registration) => {
    registrations.push({ sessionID, topics: [...topics] })
    for (const topic of topics) row(sessionID).add(topic)
    return { ...noInterest(sessionID), topics: [...row(sessionID)] }
  }
  const client = recordingClient([], {
    subscribe: async (input) => register(input),
    unsubscribe: async (input) => {
      releases.push([...input.topics])
      if (!releasable) throw new Error("listener unavailable")
      for (const topic of input.topics) row(input.sessionID).delete(topic)
    },
    getInterest: async (sessionID) => {
      if (!readable) throw new Error("listener unavailable")
      return { ...noInterest(sessionID), topics: [...row(sessionID)] }
    },
  })
  return {
    client,
    register,
    registrations,
    releases,
    readable: (next: boolean) => {
      readable = next
    },
    releasable: (next: boolean) => {
      releasable = next
    },
    lateSubscribe: (sessionID: string, topic: string) => row(sessionID).add(topic),
    holds: (sessionID: string) => [...row(sessionID)],
    of: (sessionID: string) => registrations.filter((each) => each.sessionID === sessionID),
  }
}

async function delivered(
  nats: FakeNats,
  notifier: FakeNotifier,
  post: {
    readonly session: string
    readonly topic: string
    readonly seq: number
    readonly at: number
    readonly gap?: boolean
  },
): Promise<{ readonly answer: string; readonly shown: number }> {
  const eventId = `evt-${post.topic}-${post.seq}`
  const reply = `_INBOX.${post.seq}`
  nats.emitRelay(post.session, {
    subject: post.topic,
    seq: post.seq,
    raw: JSON.stringify({
      event_id: eventId,
      source: "agent",
      source_session: "ses_peer",
      topic: post.topic,
      issued_at: post.at,
      payload_summary: `post ${post.seq}`,
    }),
    reply,
    storedAt: new Date(post.at).toISOString(),
    gap: post.gap === true,
  })
  const answer = await nats.settled(reply)
  return {
    answer,
    shown: notifier.notifications.filter((each) => each.eventId === eventId).length,
  }
}

testOnBothPaths(
  "an empty topic in a subscribe is refused by name, and the session still gets its mail",
  async (optionsOn) => {
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const { client, registrations } = listener()
    const identity = new SessionIdentity(SESSION, "/tmp")
    const session = await startChannelSession(
      optionsOn(identity, scratchState(), { connection: nats, notifier, client }),
    )
    try {
      const answer = await executeEnvoyTool(
        {
          identity,
          client: client as unknown as EnvoyClient,
          session,
          clientInstanceID: "x",
        },
        "envoy_subscribe",
        { topics: ["", TEAM] },
      )
      expect(answer).toEqual({
        added: [TEAM],
        already: [],
        refused: [],
        warnings: ['Envoy refused the empty topic ""'],
      })
      expect(registrations.at(-1)?.topics).toEqual([DIRECT, TEAM])
      expect(
        await delivered(nats, notifier, {
          session: SESSION,
          topic: TEAM,
          seq: 1,
          at: minutesFromNow(1),
        }),
      ).toEqual({ answer: "done", shown: 1 })
    } finally {
      await session.shutdown()
    }
  },
)

const ISSUE = "notifications.dispatch.issue.CORE-2"
const ISSUE_WIDE = `${ISSUE}.>`
const ISSUE_TOPICS = [ISSUE, ISSUE_WIDE]
const REQUEST: UnsubscribeRequest = {
  event_id: "dispatch-7",
  topics: [ISSUE_WIDE],
  requested_at: "2026-12-30T12:00:00Z",
}
const ALICE = { kind: "user", id: "alice" }
const removalMail = (
  eventId: string,
  seq: number,
  topics: readonly string[],
  askedAt = Date.now(),
) => ({
  subject: DIRECT,
  seq,
  raw: JSON.stringify({
    event_id: eventId,
    source: "dispatch",
    source_event_id: String(seq),
    topic: DIRECT,
    dedupe_key: eventId,
    issued_at: Date.now(),
    payload_summary: "CORE-2 subscription removed",
    payload: JSON.stringify({
      issue_key: "CORE-2",
      type: "subscription.removed",
      created_at: new Date(askedAt).toISOString(),
      actor: ALICE,
      payload: { session_id: SESSION, by: ALICE, topics },
    }),
  }),
  reply: `_INBOX.${eventId}`,
})
const removalAt = (askedAt: number) => removalMail(REQUEST.event_id, 1, REQUEST.topics, askedAt)
const REMOVAL_REPLY = `_INBOX.${REQUEST.event_id}`

const issueTopics = (topics: readonly string[] = []): readonly string[] =>
  ISSUE_TOPICS.filter((topic) => topics.includes(topic))

function unsubscribing(
  listed: (session: string, reports: readonly string[]) => Promise<readonly UnsubscribeRequest[]>,
) {
  const directory = scratchState()
  const registry = listener({ [SESSION]: [legacyAgentSubject(SESSION), ...ISSUE_TOPICS] })
  const reports: string[] = []
  const lists: string[] = []
  const dispatch = async () =>
    ({
      unsubscribeRequests: async (session: string) => {
        lists.push(session)
        return await listed(session, reports)
      },
      reportUnsubscribeRequest: async (_session: string, eventId: string) => {
        reports.push(eventId)
      },
    }) as unknown as DispatchClient
  const options = (nats: FakeNats, extra: Parameters<typeof sessionOptions>[2] = {}) =>
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: new FakeNotifier(),
      client: registry.client,
      dispatch,
      ...extra,
    })
  const open = async (...args: Parameters<typeof options>) =>
    await startChannelSession(options(...args))
  const isSavedAs = async (state: string) => {
    const lines = completeLines(await readFile(claudeHostRecordsFile(directory, SESSION), "utf8"))
    return lines.some((line) => {
      const { kind, payload } = JSON.parse(line)
      return kind === "removal" && payload.state === state
    })
  }
  const reported = () =>
    waitFor(
      async () => reports.length > 0 && (await isSavedAs("reported")),
      "the report and its save",
    )
  return { directory, registry, reports, lists, options, open, isSavedAs, reported }
}

function heldFollowSaves(configDir: string) {
  const refused: Unavailable = { kind: "unavailable", reason: "the store refuses the held save" }
  const held: PromiseWithResolvers<Unavailable | undefined>[] = []
  let isHolding = false
  let isOpen = false
  const turnOf = async (batch: readonly HostRecord[]): Promise<Unavailable | undefined> => {
    isHolding ||= batch.some(({ kind }) => kind === "removal")
    if (!isHolding || isOpen || !batch.some(({ kind }) => kind === "follow-change")) return
    const turn = Promise.withResolvers<Unavailable | undefined>()
    held.push(turn)
    return await turn.promise
  }
  const open: OpenHostRecords = async ({ binding, listenerTopics, steps }) => {
    const records = createClaudeHostRecords({ binding, configDir, steps })
    const view = await takeOverClaudeRecords({
      binding,
      records,
      stateDirectory: configDir,
      listenerTopics,
    })
    if (view.kind !== "found") return view
    const heldRecords: typeof records = {
      ...records,
      async append(address, batch) {
        return (await turnOf(batch)) ?? (await records.append(address, batch))
      },
      async appendIf(address, batch, may) {
        return (await turnOf(batch)) ?? (await records.appendIf(address, batch, may))
      },
    }
    return { kind: "found", value: { records: heldRecords, view: view.value } }
  }
  return {
    hostRecords: {
      open,
      file: (sessionId: string) => claudeHostRecordsFile(configDir, sessionId),
    },
    hold: () => {
      isHolding = true
    },
    reached: (save: string) => waitFor(async () => held.length > 0, save),
    letThrough: () => held.shift()?.resolve(undefined),
    refuse: () => {
      for (const turn of held.splice(0)) turn.resolve(refused)
    },
    open: () => {
      isOpen = true
      for (const turn of held.splice(0)) turn.resolve(undefined)
    },
  }
}

const UNTIL_SAVED = { savesAtStopMs: 600_000 } as const

async function listBehindTheClaim(extra: Parameters<typeof sessionOptions>[2] = {}) {
  const { directory, registry, options, open } = unsubscribing(async () => [])
  registry.releasable(false)
  const saves = heldFollowSaves(directory)
  const nats = new FakeNats()
  const session = await startChannelSession({
    ...options(nats, extra),
    hostRecords: saves.hostRecords,
  })
  const end = async () => {
    saves.open()
    await session.shutdown()
  }
  const topicsAtTheNextStart = async (): Promise<readonly string[]> => {
    const before = registry.registrations.length
    const next = await open(new FakeNats())
    try {
      return registry.registrations.slice(before).flatMap(({ topics }) => topics)
    } finally {
      await next.shutdown()
    }
  }
  try {
    nats.emitRelay(SESSION, removalAt(Date.now()))
    await saves.reached("the save of the claim")
    const other = session.follow([TEAM])
    await settled()
    return { registry, saves, session, other, topicsAtTheNextStart, end }
  } catch (error) {
    await end()
    throw error
  }
}

async function listMadeBeforeTheClaim() {
  const behind = await listBehindTheClaim()
  const { registry, saves, end } = behind
  try {
    saves.letThrough()
    await saves.reached("the save of the list")
    await waitFor(async () => registry.releases.length > 0, "the unsubscribe at the listener")
    return behind
  } catch (error) {
    await end()
    throw error
  }
}

const CHANGES = ["follow", "unfollow"] as const

async function changeBehindASave(
  change: (typeof CHANGES)[number],
  ending: Parameters<typeof sessionOptions>[2] = {},
) {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 7704)
  await writeSessionHandoff(handoff, SESSION)
  const saves = heldFollowSaves(directory)
  const nats = new FakeNats()
  const stopping = new AbortController()
  const start = (
    { client }: ReturnType<typeof listener>,
    extra: Parameters<typeof sessionOptions>[2] = {},
  ) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        notifier: new FakeNotifier(),
        client,
        hostRecords: saves.hostRecords,
        ...extra,
      }),
    )
  const first = listener()
  const session = await start(first, {
    connection: nats,
    handoffPid: 7704,
    heartbeatMs: 25,
    startSignal: stopping.signal,
    ...ending,
  })
  const stop = async (): Promise<void> => {
    stopping.abort()
    await session.shutdown()
  }
  try {
    if (change === "unfollow") await session.follow([TEAM])
    saves.hold()
    void session.follow([OTHER_TEAM])
    await saves.reached("the save of the earlier follow")
    const waiting = change === "follow" ? session.follow([TEAM]) : session.unfollow([TEAM])
    return {
      saves,
      stop,
      waiting,
      async clear() {
        if (change === "unfollow") {
          await waitFor(
            async () => first.releases.some((topics) => topics.includes(TEAM)),
            "the release of the unfollow at the listener",
          )
        }
        await writeSessionHandoff(handoff, NEXT)
        if (change === "unfollow") saves.refuse()
        await waitFor(
          async () => nats.subscriptions.has(deliverSubject(NEXT)),
          "the relay of the next session",
        )
      },
      async topicsAtTheNextStart(): Promise<readonly string[]> {
        const registry = listener()
        const next = await start(registry, { connection: new FakeNats() })
        await next.shutdown()
        return registry.of(SESSION).flatMap(({ topics }) => topics)
      },
    }
  } catch (error) {
    saves.open()
    await stop()
    throw error
  }
}

test.each(
  CHANGES.flatMap((change) => (["/clear", "stop"] as const).map((end) => ({ change, end }))),
)(
  "$change that waits behind a running save as a $end comes holds at the next start",
  async ({ change, end }) => {
    const { saves, clear, stop, topicsAtTheNextStart } = await changeBehindASave(
      change,
      UNTIL_SAVED,
    )
    try {
      if (end === "/clear") await clear()
    } finally {
      const stopped = stop()
      saves.open()
      await stopped
    }
    const topics = await topicsAtTheNextStart()
    expect([OTHER_TEAM, TEAM].filter((topic) => topics.includes(topic))).toEqual(
      change === "follow" ? [OTHER_TEAM, TEAM] : [OTHER_TEAM],
    )
  },
)

test.each(CHANGES)("%s whose save a stop cuts off is told as not saved", async (change) => {
  const { saves, stop, waiting } = await changeBehindASave(change)
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  try {
    await stop()
    expect((await waiting).warnings).toContain(FOLLOW_NOT_SAVED)
    expect(written.filter((line) => line.includes(SESSION))).toHaveLength(1)
  } finally {
    stderr.mockRestore()
    saves.open()
  }
})

test.each(["as a message", "in Dispatch's list at the start"] as const)(
  "an unsubscribe that comes %s ends the follow, is reported once, and holds after a restart",
  async (how) => {
    const isListed = how !== "as a message"
    const { registry, reports, open, reported } = unsubscribing(async (_session, earlier) =>
      isListed && earlier.length === 0 ? [REQUEST] : [],
    )
    const nats = new FakeNats()
    const session = await open(nats)
    try {
      if (!isListed) {
        expect(issueTopics(registry.registrations.at(-1)?.topics)).toEqual(ISSUE_TOPICS)
        nats.emitRelay(SESSION, removalAt(Date.now()))
        expect(await nats.settled(REMOVAL_REPLY)).toBe("done")
      }
      await reported()
      expect(issueTopics(registry.holds(SESSION))).toEqual([])
    } finally {
      await session.shutdown()
    }

    const before = registry.registrations.length
    const next = await open(new FakeNats())
    try {
      expect(registry.registrations.length).toBeGreaterThan(before)
      expect(issueTopics(registry.registrations.at(-1)?.topics)).toEqual([])
      expect(issueTopics(registry.holds(SESSION))).toEqual([])
      expect(reports).toEqual([REQUEST.event_id])
    } finally {
      await next.shutdown()
    }
  },
)

test("an unsubscribe ends a follow in the other spelling of its topic, also after a restart", async () => {
  const { registry, open, reported } = unsubscribing(async () => [])
  const other = "notifications.dispatch.issue.CORE.CORE-2"
  const nats = new FakeNats()
  const session = await open(nats)
  try {
    await session.follow([`${other}.>`])
    expect(session.topics()).toEqual(expect.arrayContaining([other, `${other}.>`]))
    nats.emitRelay(SESSION, removalAt(Date.now()))
    await reported()
    expect(session.topics()).toEqual([legacyAgentSubject(SESSION)])
  } finally {
    await session.shutdown()
  }

  const next = await open(new FakeNats())
  try {
    expect(next.topics()).toEqual([legacyAgentSubject(SESSION)])
    expect(registry.holds(SESSION)).toEqual([legacyAgentSubject(SESSION)])
  } finally {
    await next.shutdown()
  }
})

test("an unfollow stays owed when an older one of the same topic is answered after it was asked", async () => {
  const directory = scratchState()
  const registry = listener()
  const olderAnswer = Promise.withResolvers<void>()
  let calls = 0
  const client: FakeClient = {
    ...registry.client,
    unsubscribe: async (input) => {
      calls += 1
      if (calls > 1) throw new Error("listener unavailable")
      await registry.client.unsubscribe(input)
      await olderAnswer.promise
    },
  }
  const start = (at: FakeClient) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: new FakeNats(),
        notifier: new FakeNotifier(),
        client: at,
      }),
    )
  const session = await start(client)
  try {
    await session.follow([TEAM])
    const older = session.unfollow([TEAM])
    await waitFor(async () => calls === 1, "the older unfollow at the listener")
    const again = session.follow([TEAM])
    const newer = session.unfollow([TEAM])
    registry.lateSubscribe(SESSION, TEAM)
    olderAnswer.resolve()
    await Promise.all([older, again])
    expect((await newer).registration_error).toBe("listener unavailable")
  } finally {
    await session.shutdown()
  }
  expect(registry.holds(SESSION)).toContain(TEAM)

  const next = await start(registry.client)
  try {
    await waitFor(async () => !registry.holds(SESSION).includes(TEAM), "the owed release")
    expect(next.topics()).toEqual([legacyAgentSubject(SESSION)])
  } finally {
    await next.shutdown()
  }
})

test("a refused unsubscribe whose notice could not be shown is told at the next start", async () => {
  const { registry, open, isSavedAs } = unsubscribing(async () => [])
  const told: string[] = []
  const start = (nats: FakeNats, isShown: boolean) =>
    open(nats, {
      client: {
        ...registry.client,
        unsubscribe: async () => {
          const url = "http://listener/v1/interests/unsubscribe"
          throw new EnvoyApiError({ method: "POST", url, status: 400, responseBody: "" })
        },
      },
      notifier: {
        async notification({ content }) {
          if (!content.includes("refused it")) return
          told.push(content)
          if (!isShown) throw new Error("the terminal is gone")
        },
      },
    })
  const nats = new FakeNats()
  const session = await start(nats, false)
  try {
    nats.emitRelay(SESSION, removalAt(Date.now()))
    await waitFor(async () => told.length > 0, "the notice of the refusal")
  } finally {
    await session.shutdown()
  }

  const next = await start(new FakeNats(), true)
  try {
    await waitFor(() => isSavedAs("refused"), "the refusal to be saved")
    expect(told).toHaveLength(2)
  } finally {
    await next.shutdown()
  }
})

test("an unsubscribe that a stop cuts off before the listener's answer brings the topic back at no later start", async () => {
  const { registry, reports, open, reported } = unsubscribing(async () => [])
  registry.releasable(false)
  const nats = new FakeNats()
  const session = await open(nats)
  try {
    nats.emitRelay(SESSION, removalAt(Date.now()))
    await waitFor(async () => registry.releases.length > 0, "the unsubscribe at the listener")
  } finally {
    await session.shutdown()
  }
  expect(reports).toEqual([])

  registry.releasable(true)
  for (const start of ["the next start", "the start after it"]) {
    const before = registry.registrations.length
    const next = await open(new FakeNats())
    try {
      await reported()
      const since = registry.registrations.slice(before)
      expect(since.length).toBeGreaterThan(0)
      expect(issueTopics(since.flatMap(({ topics }) => topics)), start).toEqual([])
      expect(issueTopics(registry.holds(SESSION))).toEqual([])
    } finally {
      await next.shutdown()
    }
  }
})

test("an unsubscribe that a stop cuts off leaves a follow made since, also at the listener", async () => {
  const { registry, open, reported } = unsubscribing(async () => [])
  registry.releasable(false)
  const nats = new FakeNats()
  const session = await open(nats)
  try {
    nats.emitRelay(SESSION, removalAt(Date.now()))
    await waitFor(async () => registry.releases.length > 0, "the unsubscribe at the listener")
    await session.follow(REQUEST.topics)
  } finally {
    await session.shutdown()
  }

  registry.releasable(true)
  const released = registry.releases.length
  const next = await open(new FakeNats())
  try {
    await reported()
    expect(registry.releases.slice(released)).toEqual([])
    expect(issueTopics(registry.registrations.at(-1)?.topics)).toEqual(ISSUE_TOPICS)
    expect(issueTopics(registry.holds(SESSION))).toEqual(ISSUE_TOPICS)
  } finally {
    await next.shutdown()
  }
})

test.each([
  { does: "leaves a follow made a minute after it", offset: -60_000, left: ISSUE_TOPICS },
  { does: "ends a follow made a second before it", offset: 1000, left: [] },
])(
  "an unsubscribe $does, where a stop had cut off an earlier one before that follow",
  async ({ offset, left }) => {
    onTestFinished(() => {
      setSystemTime()
    })
    const { registry, open } = unsubscribing(async () => [])
    registry.releasable(false)
    const startedAt = Date.now()
    const followedAgainAt = startedAt + 5 * 60_000
    const nats = new FakeNats()
    const session = await open(nats)
    try {
      await session.follow(REQUEST.topics)
      nats.emitRelay(SESSION, removalMail("dispatch-6", 1, REQUEST.topics, startedAt + 10_000))
      await waitFor(async () => registry.releases.length > 0, "the unsubscribe at the listener")
      setSystemTime(new Date(followedAgainAt))
      await session.follow(REQUEST.topics)
    } finally {
      await session.shutdown()
    }

    registry.releasable(true)
    setSystemTime(new Date(startedAt + 15 * 60_000))
    const again = new FakeNats()
    const next = await open(again)
    try {
      again.emitRelay(
        SESSION,
        removalMail(REQUEST.event_id, 2, REQUEST.topics, followedAgainAt + offset),
      )
      await again.settled(REMOVAL_REPLY)
      await settled()
      expect(issueTopics(registry.holds(SESSION))).toEqual(left)
    } finally {
      await next.shutdown()
    }
  },
)

test("a list of follows that waited behind the save of an unsubscribe brings the topic back at no start before the next save", async () => {
  const { registry, saves, topicsAtTheNextStart, end } = await listMadeBeforeTheClaim()
  try {
    saves.letThrough()
    await waitFor(
      async () => registry.registrations.at(-1)?.topics.includes(TEAM) === true,
      "the registration that follows the save of the list",
    )
    const topics = await topicsAtTheNextStart()
    expect(topics).toContain(TEAM)
    expect(issueTopics(topics)).toEqual([])
  } finally {
    await end()
  }
})

test("a list of follows that a stop saves behind the save of an unsubscribe brings the topic back at no later start", async () => {
  const { topicsAtTheNextStart, end } = await listBehindTheClaim(UNTIL_SAVED)
  await end()
  const topics = await topicsAtTheNextStart()
  expect(topics).toContain(TEAM)
  expect(issueTopics(topics)).toEqual([])
})

test("a follow made again while such a list is in its save is there at the next start", async () => {
  const { saves, session, other, topicsAtTheNextStart, end } = await listMadeBeforeTheClaim()
  try {
    const again = session.follow(REQUEST.topics)
    await settled()
    saves.open()
    await Promise.all([other, again])
    const topics = await topicsAtTheNextStart()
    expect(topics).toContain(TEAM)
    expect(issueTopics(topics)).toEqual(ISSUE_TOPICS)
  } finally {
    await end()
  }
})

test("a topic whose own name waits behind another save stays when a person removes its wide form", async () => {
  const { directory, registry, options } = unsubscribing(async () => [])
  const saves = heldFollowSaves(directory)
  const nats = new FakeNats()
  const session = await startChannelSession({ ...options(nats), hostRecords: saves.hostRecords })
  try {
    expect(issueTopics(session.topics())).toEqual(ISSUE_TOPICS)
    saves.hold()
    const other = session.follow([TEAM])
    await saves.reached("the save of the other follow")
    const named = session.follow([ISSUE])
    nats.emitRelay(SESSION, removalAt(Date.now()))
    await settled()
    saves.open()
    await Promise.all([other, named])
    expect(await nats.settled(REMOVAL_REPLY)).toBe("done")
    expect(issueTopics(session.topics())).toEqual([ISSUE])
    await waitFor(
      async () => !registry.holds(SESSION).includes(ISSUE_WIDE),
      "the removal to reach the listener's record",
    )
    expect(issueTopics(registry.holds(SESSION))).toEqual([ISSUE])
  } finally {
    saves.open()
    await session.shutdown()
  }
})

test("a terminal that hears late of an unsubscribe keeps the narrower follow that another one made since", async () => {
  const { registry, open, reported } = unsubscribing(async () => [])
  const nats = new FakeNats()
  const lateNats = new FakeNats()
  const notifier = new FakeNotifier()
  const session = await open(nats)
  const late = await open(lateNats, { notifier })
  try {
    nats.emitRelay(SESSION, removalAt(Date.now()))
    expect(await nats.settled(REMOVAL_REPLY)).toBe("done")
    await reported()
    await session.follow([ISSUE])

    lateNats.emitRelay(SESSION, removalAt(Date.now()))
    expect(await lateNats.settled(REMOVAL_REPLY)).toBe("done")
    await late.follow([TEAM])
    const topics = registry.registrations.at(-1)?.topics
    expect(topics).toContain(TEAM)
    expect(issueTopics(topics)).toEqual([ISSUE])
    const post = { session: SESSION, topic: ISSUE, seq: 2, at: minutesFromNow(0) }
    expect(await delivered(lateNats, notifier, post)).toEqual({ answer: "done", shown: 1 })
  } finally {
    await Promise.all([session.shutdown(), late.shutdown()])
  }
})

test("an unsubscribe that waits behind a registration ends no follow made in the meantime", async () => {
  const { registry, open, reported } = unsubscribing(async () => [])
  const nats = new FakeNats()
  const reached = Promise.withResolvers<void>()
  const registered = Promise.withResolvers<void>()
  let isHeld = false
  const session = await open(nats, {
    client: {
      ...registry.client,
      subscribe: async (input) => {
        if (isHeld) {
          reached.resolve()
          await registered.promise
        }
        return await registry.client.subscribe(input)
      },
    },
  })
  try {
    isHeld = true
    const other = session.follow([TEAM])
    await reached.promise
    nats.emitRelay(SESSION, removalAt(Date.now()))
    expect(await nats.settled(REMOVAL_REPLY)).toBe("done")
    const again = session.follow(REQUEST.topics)
    await settled()
    registered.resolve()
    await Promise.all([other, again])
    await reported()
    expect(registry.releases).toEqual([])
    expect(issueTopics(registry.holds(SESSION))).toEqual(ISSUE_TOPICS)
  } finally {
    registered.resolve()
    await session.shutdown()
  }
})

test("an unsubscribe that Dispatch names only after the session was left ends no follow of the next one", async () => {
  const listing = Promise.withResolvers<void>()
  const { directory, registry, lists, open } = unsubscribing(async (session) => {
    if (session !== SESSION) return []
    await listing.promise
    return [REQUEST]
  })
  const handoff = sessionHandoffFile(directory, 7703)
  await writeSessionHandoff(handoff, SESSION)
  const session = await open(new FakeNats(), { heartbeatMs: 25, handoffPid: 7703 })
  try {
    await waitFor(async () => lists.length > 0, "the question for open requests")
    await writeSessionHandoff(handoff, NEXT)
    await waitFor(
      async () => registry.of(NEXT).length >= 2,
      "two registrations of the next session",
    )
    await session.follow(REQUEST.topics)
    listing.resolve()
    await settled()
    await session.follow([TEAM])
    const topics = registry.of(NEXT).at(-1)?.topics
    expect(topics).toContain(TEAM)
    expect(issueTopics(topics)).toEqual(ISSUE_TOPICS)
    expect(issueTopics(registry.releases.flat())).toEqual([])
  } finally {
    listing.resolve()
    await session.shutdown()
  }
})

test("open unsubscribe requests are asked for again on a reconnect after three days", async () => {
  const { registry, lists, open } = unsubscribing(async () => [])
  const nats = new FakeNats()
  const session = await open(nats)
  try {
    await waitFor(async () => lists.length > 0, "the question for open requests")
    await settled()
    const before = registry.registrations.length
    setSystemTime(new Date(minutesFromNow(73 * 60)))
    nats.emitStatus("reconnect")
    await waitFor(
      async () => registry.registrations.length > before,
      "a registration after the reconnect",
    )
    await settled()
    expect(lists).toEqual([SESSION, SESSION])
  } finally {
    setSystemTime()
    await session.shutdown()
  }
})

test("open unsubscribe requests are asked for again after a gap that names no lost message", async () => {
  const { lists, open } = unsubscribing(async () => [])
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const session = await open(nats, { notifier })
  try {
    await waitFor(async () => lists.length > 0, "the question for open requests")
    await settled()
    const topic = legacyAgentSubject(SESSION)
    const post = { session: SESSION, topic, seq: 4, at: minutesFromNow(0), gap: true }
    expect(await delivered(nats, notifier, post)).toEqual({ answer: "done", shown: 1 })
    await settled()
    expect(lists).toEqual([SESSION, SESSION])
  } finally {
    await session.shutdown()
  }
})

test("a post owed on a topic that only the listener's row holds is shown after a start", async () => {
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const { client, registrations } = listener({ [SESSION]: [legacyAgentSubject(SESSION), TEAM] })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      client,
    }),
  )
  try {
    expect(registrations[0]?.topics).toContain(TEAM)
    expect(
      await delivered(nats, notifier, {
        session: SESSION,
        topic: TEAM,
        seq: 4,
        at: minutesFromNow(-60),
      }),
    ).toEqual({ answer: "done", shown: 1 })
  } finally {
    await session.shutdown()
  }
})

testOnBothPaths(
  "a start takes out a topic that a late call put back on the listener's row after the session left it",
  async (optionsOn) => {
    const directory = scratchState()
    const registry = listener()
    const start = () =>
      startChannelSession(
        optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
          connection: new FakeNats(),
          notifier: new FakeNotifier(),
          client: registry.client,
        }),
      )
    const first = await start()
    await first.follow([TEAM, OTHER_TEAM])
    await first.unfollow([TEAM])
    await first.shutdown()
    registry.lateSubscribe(SESSION, TEAM)

    const before = registry.registrations.length
    const second = await start()
    try {
      const registered = registry.registrations.slice(before).flatMap(({ topics }) => topics)
      expect(registered).toContain(OTHER_TEAM)
      expect(registered).not.toContain(TEAM)
      expect(second.topics()).not.toContain(TEAM)
      expect(registry.holds(SESSION)).not.toContain(TEAM)
    } finally {
      await second.shutdown()
    }
  },
)

testOnBothPaths(
  "the first start after an older plugin keeps a follow that only the listener's row holds, and the next start takes out what came there since",
  async (optionsOn) => {
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, SESSION), {
      ledger: [],
      state: { topics: [TEAM] },
    })
    const putBack = "notifications.team.put-back"
    const registry = listener({ [SESSION]: [legacyAgentSubject(SESSION), TEAM, OTHER_TEAM] })
    const start = () =>
      startChannelSession(
        optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
          connection: new FakeNats(),
          notifier: new FakeNotifier(),
          client: registry.client,
        }),
      )
    const first = await start()
    expect(first.topics()).toEqual(expect.arrayContaining([TEAM, OTHER_TEAM]))
    expect(registry.releases).toEqual([])
    await first.shutdown()
    registry.lateSubscribe(SESSION, putBack)

    const second = await start()
    try {
      expect(second.topics()).toEqual(expect.arrayContaining([TEAM, OTHER_TEAM]))
      expect(second.topics()).not.toContain(putBack)
      expect(registry.releases).toEqual([[putBack]])
      expect(registry.holds(SESSION)).toEqual(expect.arrayContaining([TEAM, OTHER_TEAM]))
    } finally {
      await second.shutdown()
    }
  },
)

testOnBothPaths(
  "a remembered topic shows the posts it is owed: from its saved time, or from any time where none was saved",
  async (optionsOn) => {
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, SESSION), {
      ledger: [],
      state: { topics: [TEAM, OTHER_TEAM] },
      consumer: { follows: { [OTHER_TEAM]: minutesFromNow(-30) } },
    })
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier,
        client: listener().client,
      }),
    )
    try {
      const at = minutesFromNow(-60)
      expect(
        await delivered(nats, notifier, { session: SESSION, topic: TEAM, seq: 4, at }),
      ).toEqual({
        answer: "done",
        shown: 1,
      })
      expect(
        await delivered(nats, notifier, { session: SESSION, topic: OTHER_TEAM, seq: 5, at }),
      ).toEqual({ answer: "done", shown: 0 })
    } finally {
      await session.shutdown()
    }
  },
)

test("a start that cannot read the listener's row registers nothing until a read succeeds", async () => {
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const registry = listener({ [SESSION]: [legacyAgentSubject(SESSION), TEAM] })
  registry.readable(false)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), scratchState(), {
      connection: nats,
      notifier,
      client: registry.client,
      heartbeatMs: 25,
    }),
  )
  try {
    await settled()
    expect(registry.registrations).toEqual([])
    registry.readable(true)
    await waitFor(async () => registry.registrations.length > 0, "the first registration")
    expect(registry.registrations[0]?.topics).toContain(TEAM)
    expect(
      await delivered(nats, notifier, {
        session: SESSION,
        topic: TEAM,
        seq: 4,
        at: minutesFromNow(-60),
      }),
    ).toEqual({ answer: "done", shown: 1 })
  } finally {
    await session.shutdown()
  }
})

testOnBothPaths(
  "a session that takes this one's place gets its own follows back and none of the ones left",
  async (optionsOn) => {
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, SESSION), {
      ledger: [],
      state: { topics: [OTHER_TEAM] },
    })
    await writeReplayState(replayStateFile(directory, NEXT), {
      ledger: [],
      state: { topics: [TEAM] },
    })
    const handoff = sessionHandoffFile(directory, 7701)
    await writeSessionHandoff(handoff, SESSION)
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const registry = listener()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier,
        client: registry.client,
        heartbeatMs: 25,
        handoffPid: 7701,
      }),
    )
    try {
      await writeSessionHandoff(handoff, NEXT)
      await waitFor(
        async () => registry.of(NEXT).length >= 2,
        "two registrations of the next session",
      )
      for (const { topics } of registry.of(NEXT)) {
        expect(topics).toContain(TEAM)
        expect(topics).not.toContain(OTHER_TEAM)
      }
      expect(
        await delivered(nats, notifier, {
          session: NEXT,
          topic: TEAM,
          seq: 4,
          at: minutesFromNow(-60),
        }),
      ).toEqual({ answer: "done", shown: 1 })
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths(
  "a follow made while the session changes does not carry over to the next one",
  async (optionsOn) => {
    const directory = scratchState()
    const handoff = sessionHandoffFile(directory, 7702)
    await writeSessionHandoff(handoff, SESSION)
    const registry = listener()
    const leaving = Promise.withResolvers<void>()
    const left = Promise.withResolvers<void>()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        client: {
          ...registry.client,
          unregisterSession: async ({ sessionID }) => {
            if (sessionID !== SESSION) return
            leaving.resolve()
            await left.promise
          },
        },
        heartbeatMs: 25,
        handoffPid: 7702,
      }),
    )
    try {
      await writeSessionHandoff(handoff, NEXT)
      await leaving.promise
      const following = session.follow([TEAM])
      await settled()
      left.resolve()
      await following
      await waitFor(
        async () => registry.of(NEXT).length >= 2,
        "two registrations of the next session",
      )
      expect(registry.of(NEXT).flatMap(({ topics }) => topics)).not.toContain(TEAM)
    } finally {
      left.resolve()
      await session.shutdown()
    }
  },
)

async function formerController(optionsOn: OptionsOn, setRole: FakeClient["setRole"]) {
  const directory = scratchState()
  await writePersistedRole(roleStateFile(directory, SESSION), {
    session_id: SESSION,
    role: CONTROLLER,
  })
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const registry = listener({ [SESSION]: [legacyAgentSubject(SESSION), CONTROLLER_TOPIC] })
  let holder = SESSION
  const starting = startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier,
      heartbeatMs: 25,
      client: {
        ...registry.client,
        setRole: async (input) => {
          const answer = await setRole(input)
          holder = answer.claimed ? input.sessionID : answer.holder
          return answer
        },
        getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
      },
    }),
  )
  const post = (seq: number, minutes: number) =>
    delivered(nats, notifier, {
      session: SESSION,
      topic: CONTROLLER_TOPIC,
      seq,
      at: minutesFromNow(minutes),
    })
  const registered = () =>
    registry.registrations.some((each) => each.topics.includes(CONTROLLER_TOPIC))
  return { starting, post, registered }
}

test("a controller's owed notice is shown while its role is unsettled, and its topic is registered only once it holds the role", async () => {
  const asked = Promise.withResolvers<void>()
  const granted = Promise.withResolvers<void>()
  const { starting, post, registered } = await formerController(sessionOptions, async () => {
    asked.resolve()
    await granted.promise
    return { claimed: true, interest: noInterest(SESSION), warnings: [] }
  })
  try {
    await asked.promise
    expect(await post(4, -60)).toEqual({ answer: "done", shown: 1 })
    expect(registered()).toBe(false)
    granted.resolve()
    await waitFor(async () => registered(), "a registration that names the controller topic")
  } finally {
    granted.resolve()
    await (await starting).shutdown()
  }
})

test("a controller that lost its role shows the notices from before it learned so, and none from after", async () => {
  const { starting, post, registered } = await formerController(sessionOptions, async () => ({
    claimed: false,
    holder: "ses_other",
  }))
  const session = await starting
  try {
    expect(await post(4, -60)).toEqual({ answer: "done", shown: 1 })
    expect(await post(5, 60)).toEqual({ answer: "done", shown: 0 })
    expect(registered()).toBe(false)
  } finally {
    await session.shutdown()
  }
})

test("a controller that takes another role shows the notices from before the move, and none from after", async () => {
  const { starting, post } = await formerController(sessionOptions, async () => ({
    claimed: true,
    interest: noInterest(SESSION),
    warnings: [],
  }))
  const session = await starting
  try {
    await session.rememberRole("reviewer")
    expect(await post(4, -60)).toEqual({ answer: "done", shown: 1 })
    expect(await post(5, 60)).toEqual({ answer: "done", shown: 0 })
  } finally {
    await session.shutdown()
  }
})

testOnBothPaths(
  "a controller that gets its role back is shown its notices again",
  async (optionsOn) => {
    let regained = false
    const { starting, post, registered } = await formerController(optionsOn, async () =>
      regained
        ? { claimed: true, interest: noInterest(SESSION), warnings: [] }
        : { claimed: false, holder: "ses_other" },
    )
    const session = await starting
    try {
      expect(await post(5, 60)).toEqual({ answer: "done", shown: 0 })
      regained = true
      await session.rememberRole(CONTROLLER)
      expect(await post(6, 60)).toEqual({ answer: "done", shown: 1 })
      await waitFor(async () => registered(), "a registration that names the controller topic")
    } finally {
      await session.shutdown()
    }
  },
)

testOnBothPaths(
  "a restart after a lost role shows the notices from before its end, and none from after",
  async (optionsOn) => {
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, SESSION), {
      ledger: [],
      state: { topics: [CONTROLLER_TOPIC] },
      consumer: {
        follows: { [CONTROLLER_TOPIC]: minutesFromNow(-90) },
        ended: { [CONTROLLER_TOPIC]: minutesFromNow(-30) },
      },
    })
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const registry = listener()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier,
        client: registry.client,
        heartbeatMs: 25,
      }),
    )
    const post = (seq: number, minutes: number) =>
      delivered(nats, notifier, {
        session: SESSION,
        topic: CONTROLLER_TOPIC,
        seq,
        at: minutesFromNow(minutes),
      })
    try {
      expect(await post(4, -60)).toEqual({ answer: "done", shown: 1 })
      expect(await post(5, -10)).toEqual({ answer: "done", shown: 0 })
      const before = registry.registrations.length
      await waitFor(
        async () => registry.registrations.length > before + 1,
        "two more registrations",
      )
      expect(await post(6, -5)).toEqual({ answer: "done", shown: 0 })
    } finally {
      await session.shutdown()
    }
  },
)

const WIDE = `${TEAM}.>`

function followingSession(optionsOn: OptionsOn, posted = TEAM) {
  const directory = scratchState()
  const { client, register, holds } = listener()
  const released: string[][] = []
  let refuses = false
  const wire = createEnvoyClient({
    baseUrl: "http://listener",
    fetch: async (url, init) => {
      const request =
        url instanceof Request ? new Request(url, init) : new Request(String(url), init)
      const body = (await request.json()) as { session_id: string; topics: string[] }
      const named = { sessionID: body.session_id, topics: body.topics }
      if (new URL(request.url).pathname === "/v1/interests/subscribe") {
        return Response.json(register(named))
      }
      released.push(body.topics)
      if (refuses) return Response.json({ error: "the listener is down" }, { status: 400 })
      await client.unsubscribe(named)
      return Response.json({ removed: body.topics })
    },
  })
  const run = async (
    use: (host: {
      readonly session: ChannelSession
      readonly post: (seq: number) => ReturnType<typeof delivered>
      readonly personRemoves: (seq: number, topics: readonly string[]) => Promise<void>
    }) => Promise<unknown>,
  ): Promise<void> => {
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier,
        client: { ...client, subscribe: wire.subscribe, unsubscribe: wire.unsubscribe },
      }),
    )
    try {
      await use({
        session,
        post: (seq) =>
          delivered(nats, notifier, { session: SESSION, topic: posted, seq, at: Date.now() }),
        personRemoves: async (seq, topics) => {
          const mail = removalMail(`dispatch-${seq}`, seq, topics)
          nats.emitRelay(SESSION, mail)
          expect(await nats.settled(mail.reply)).toBe("done")
          await waitFor(
            async () => !topics.some((topic) => holds(SESSION).includes(topic)),
            "the removal to reach the listener's record",
          )
        },
      })
    } finally {
      await session.shutdown()
    }
  }
  return {
    directory,
    listed: () => holds(SESSION),
    released,
    run,
    refuse: (next: boolean) => {
      refuses = next
    },
    withoutNames: async (added: readonly string[], removed: readonly string[]) => {
      const binding = { sessionId: SESSION, journalId: SESSION }
      const change = {
        operation: "change",
        added: { topics: added },
        removed: { topics: removed },
      } as const
      const records = createClaudeHostRecords({ binding, configDir: directory })
      const saved = await records.append(binding, [
        hostRecord(binding, "follow-change", change, Date.now()),
      ])
      expect(saved.kind).not.toBe("unavailable")
      await client.unsubscribe({ sessionID: SESSION, topics: removed })
    },
  }
}

test.each([
  ["before", [TEAM, WIDE]],
  ["after", [WIDE, TEAM]],
] as const)(
  "a topic asked for by its own name %s its wide form stays when that is removed, also through restarts",
  async (_, order) => {
    const { listed, released, refuse, run } = followingSession(sessionOptions)
    await run(async ({ session }) => {
      for (const topic of order) await session.follow([topic])
    })
    await run(async ({ session }) => {
      refuse(true)
      expect(await session.unfollow([WIDE])).toEqual({
        removed: [WIDE],
        kept: [],
        registration_error: expect.any(String),
      })
      refuse(false)
    })
    expect(released).toEqual([[WIDE]])
    await run(async ({ session, post }) => {
      expect(released).toEqual([[WIDE], [WIDE]])
      expect(session.topics()).toEqual([DIRECT, TEAM])
      expect(listed()).toEqual([DIRECT, TEAM])
      expect(await post(4)).toEqual({ answer: "done", shown: 1 })
      expect(await session.unfollow([TEAM])).toEqual({ removed: [TEAM], kept: [] })
    })
    expect(released.slice(2)).toEqual([[TEAM]])
    await run(async ({ session, post }) => {
      expect(session.topics()).toEqual([DIRECT])
      expect(await post(5)).toEqual({ answer: "done", shown: 0 })
    })
  },
)

testOnBothPaths(
  "a wide form that was asked for alone takes its topic with it, also after a restart",
  async (optionsOn) => {
    const { listed, released, run } = followingSession(optionsOn)
    await run(({ session }) => session.follow([WIDE]))
    await run(async ({ session, post }) => {
      expect(await session.unfollow([WIDE])).toEqual({ removed: [TEAM, WIDE], kept: [] })
      expect(released).toEqual([[TEAM, WIDE]])
      expect(listed()).toEqual([DIRECT])
      expect(session.topics()).toEqual([DIRECT])
      expect(await post(4)).toEqual({ answer: "done", shown: 0 })
    })
  },
)

testOnBothPaths(
  "a topic that the agent ended stays off the listener's row while its wide form is followed, and after that ends",
  async (optionsOn) => {
    const { listed, run } = followingSession(optionsOn)
    await run(async ({ session }) => {
      await session.follow([WIDE])
      expect(await session.unfollow([TEAM])).toEqual({ removed: [TEAM], kept: [] })
      await session.follow([OTHER_TEAM])
      expect(listed()).not.toContain(TEAM)
      expect(await session.unfollow([WIDE])).toEqual({ removed: [WIDE], kept: [] })
      expect(listed()).toEqual([DIRECT, OTHER_TEAM])
    })
  },
)

testOnBothPaths(
  "a topic followed in two spellings ends in both, here and at the listener, when the agent ends one",
  async (optionsOn) => {
    const full = "notifications.dispatch.issue.CORE.CORE-2"
    const { released, run } = followingSession(optionsOn)
    await run(async ({ session }) => {
      await session.follow([ISSUE, full])
      expect(await session.unfollow([ISSUE])).toEqual({ removed: [ISSUE, full], kept: [] })
      expect(released).toEqual([[ISSUE, full]])
      expect(await session.unfollow([full])).toEqual({ removed: [], kept: [] })
      expect(released).toEqual([[ISSUE, full]])
    })
  },
)

test("without records, a topic's own name holds while the process runs, and no file keeps it", async () => {
  const { directory, listed, released, run } = followingSession(optionsWithoutRecords)
  await run(async ({ session, personRemoves, post }) => {
    await session.follow([TEAM, WIDE])
    expect(await session.unfollow([WIDE])).toEqual({ removed: [WIDE], kept: [] })
    expect(listed()).toEqual([DIRECT, TEAM])
    expect(await post(4)).toEqual({ answer: "done", shown: 1 })
    await session.follow([WIDE])
    await personRemoves(5, [WIDE])
    expect(session.topics()).toEqual([DIRECT, TEAM])
    expect(listed()).toEqual([DIRECT, TEAM])
    await session.follow([WIDE])
  })
  expect(await readFile(replayStateFile(directory, SESSION), "utf8")).not.toContain('"asked"')
  await run(async ({ session }) => {
    expect(await session.unfollow([WIDE])).toEqual({ removed: [TEAM, WIDE], kept: [] })
  })
  expect(released).toEqual([[WIDE], [WIDE], [TEAM, WIDE]])
})

test.each([
  [
    "the wide form alone leaves a topic that was asked for",
    ISSUE_TOPICS,
    [ISSUE_WIDE],
    [ISSUE],
    [ISSUE_WIDE],
  ],
  [
    "the wide form alone takes a topic that was not asked for",
    [ISSUE_WIDE],
    [ISSUE_WIDE],
    [],
    ISSUE_TOPICS,
  ],
  ["the topic alone leaves its wide form", ISSUE_TOPICS, [ISSUE], [ISSUE_WIDE], ISSUE_TOPICS],
  ["both leaves neither", ISSUE_TOPICS, ISSUE_TOPICS, [], ISSUE_TOPICS],
] as const)(
  "a person's removal of %s, also for the names after a restart",
  async (_, asked, named, left, endedNext) => {
    const { listed, run } = followingSession(sessionOptions, ISSUE)
    await run(async ({ session, personRemoves, post }) => {
      await session.follow(asked)
      await personRemoves(4, named)
      expect(session.topics()).toEqual([DIRECT, ...left])
      expect(listed()).toEqual([DIRECT, ...left])
      expect(await post(5)).toEqual({ answer: "done", shown: left.length })
    })
    await run(async ({ session }) => {
      await session.follow([ISSUE_WIDE])
      expect(await session.unfollow([ISSUE_WIDE])).toEqual({ removed: [...endedNext], kept: [] })
    })
  },
)

test("a topic that a build without names removed is not followed again for its name", async () => {
  const { run, withoutNames } = followingSession(sessionOptions)
  await run(({ session }) => session.follow([TEAM, WIDE]))
  await withoutNames([], [TEAM, WIDE])
  await run(async ({ session, post }) => {
    expect(session.topics()).toEqual([DIRECT])
    expect(await post(4)).toEqual({ answer: "done", shown: 0 })
  })
})

test("a topic that a build without names removed and followed again goes with its wide form", async () => {
  const { run, withoutNames } = followingSession(sessionOptions)
  await run(({ session }) => session.follow([TEAM, WIDE]))
  await withoutNames([], [TEAM, WIDE])
  await withoutNames([TEAM, WIDE], [])
  await run(async ({ session }) => {
    expect(session.topics()).toEqual([DIRECT, TEAM, WIDE])
    expect(await session.unfollow([WIDE])).toEqual({ removed: [TEAM, WIDE], kept: [] })
  })
})

test.each([
  ["while the first save still runs", true],
  ["after the first save", false],
] as const)(
  "a follow made again %s keeps its own time, so a removal from before it does not end it after a restart",
  async (_, isHeld) => {
    const { directory, registry, options } = unsubscribing(async () => [])
    const saves = heldFollowSaves(directory)
    const real = Date.now
    let ahead = 0
    const clock = spyOn(Date, "now").mockImplementation(() => real() + ahead)
    try {
      const session = await startChannelSession({
        ...options(new FakeNats()),
        hostRecords: saves.hostRecords,
      })
      let removedAt = 0
      try {
        await session.unfollow([ISSUE, ISSUE_WIDE])
        if (isHeld) saves.hold()
        const first = session.follow([ISSUE_WIDE])
        if (isHeld) await saves.reached("the save of the first follow")
        else await first
        const ended = session.unfollow([ISSUE, ISSUE_WIDE])
        if (!isHeld) await ended
        ahead = 60_000
        removedAt = Date.now()
        ahead = 120_000
        const again = session.follow([ISSUE_WIDE])
        await settled()
        saves.open()
        await Promise.all([first, ended, again])
        expect(issueTopics(session.topics())).toEqual(ISSUE_TOPICS)
      } finally {
        saves.open()
        await session.shutdown()
      }
      const nats = new FakeNats()
      const next = await startChannelSession(options(nats))
      try {
        expect(issueTopics(next.topics())).toEqual(ISSUE_TOPICS)
        nats.emitRelay(SESSION, removalAt(removedAt))
        expect(await nats.settled(REMOVAL_REPLY)).toBe("done")
        await settled()
        expect(issueTopics(next.topics())).toEqual(ISSUE_TOPICS)
        expect(issueTopics(registry.holds(SESSION))).toEqual(ISSUE_TOPICS)
      } finally {
        await next.shutdown()
      }
    } finally {
      clock.mockRestore()
    }
  },
)
