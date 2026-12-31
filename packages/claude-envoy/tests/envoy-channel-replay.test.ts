import { expect, it, spyOn } from "bun:test"
import { mkdir, open, readdir, readFile, rm, stat } from "node:fs/promises"
import { basename, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import {
  createEnvoyClient,
  type Interest,
  type SubscribeResult,
} from "@legion/envoy-client/transport"
import { settled } from "@legion/test-fixtures/wait"
import type { ModCallArguments } from "../hooks/mod-protocol"
import * as hostRecords from "../src/claude-host-records"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { claudeRecordReplay } from "../src/claude-record-takeover"
import { claudeHostRecordsFile } from "../src/claude-session"
import {
  type ChannelNotification,
  type ChannelSession,
  claudeSessionNotifier,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"
import { type ReplayStateFile, replayStateFile, writeReplayState } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import * as sessionState from "../src/session-state"
import {
  type FakeClient,
  FakeNats,
  noInterest,
  type OptionsOn,
  openDelivery,
  optionsWithoutRecords,
  optionsWithRecords,
  PATHS,
  recordingClient,
  testOnBothPaths as test,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()

const SESSION = "ses_replay"
const DIRECT = legacyAgentSubject(SESSION)
const ISSUE = "DSP-7"
const ISSUE_TOPIC = `notifications.dispatch.issue.${ISSUE}.>`
const ISSUE_BASE = `notifications.dispatch.issue.${ISSUE}`

interface Shown {
  readonly eventId: string | undefined
  readonly content: string
}

function channelSink(refuse: (shown: Shown) => boolean = () => false) {
  const shown: Shown[] = []
  return {
    shown,
    notifier: {
      notification: async (notification: ChannelNotification) => {
        const entry = { eventId: notification.eventId, content: notification.content }
        if (refuse(entry)) throw new Error("the session refused the write")
        shown.push(entry)
      },
    },
  }
}

const NOTICE = "message not shown"
const cards = (shown: readonly Shown[], eventId: string) =>
  shown.filter((entry) => entry.eventId === eventId && !entry.content.includes(NOTICE))
const notices = (shown: readonly Shown[], eventId: string) =>
  shown.filter((entry) => entry.content.includes(NOTICE) && entry.content.includes(eventId))

function peerMessage(sessionID: string, label: string): { raw: string; eventId: string } {
  const eventId = `evt-${label}`
  return {
    eventId,
    raw: JSON.stringify({
      event_id: eventId,
      source: "agent",
      source_session: "ses_peer",
      topic: legacyAgentSubject(sessionID),
      dedupe_key: `agent.ses_peer.${label}`,
      issued_at: 1,
      payload_summary: `peer message ${label}`,
    }),
  }
}

function removalFrame(sessionID: string, topic: string): string {
  return JSON.stringify({
    event_id: "dispatch-remove-1",
    source: "dispatch",
    source_event_id: "remove-1",
    topic: legacyAgentSubject(sessionID),
    dedupe_key: "dispatch-remove-1",
    issued_at: 1,
    payload_summary: `${ISSUE} subscription removed`,
    payload: JSON.stringify({
      issue_key: ISSUE,
      type: "subscription.removed",
      actor: { kind: "user", id: "alice" },
      payload: { session_id: sessionID, by: { kind: "user", id: "alice" }, topics: [topic] },
    }),
  })
}

interface Registry {
  readonly client: FakeClient
  topicsOf(sessionID: string): string[]
  replaceTopics(sessionID: string, topics: readonly string[]): void
  readonly releases: string[][]
  refusing: boolean
  refusingRegistration: boolean
}

function registryClient(topics: readonly string[] = []): Registry {
  const entries = new Map([[SESSION, new Set(topics)]])
  const entry = (sessionID: string): Set<string> => {
    const held = entries.get(sessionID) ?? new Set<string>()
    entries.set(sessionID, held)
    return held
  }
  const registry: Registry = {
    client: recordingClient([], {
      subscribe: async (input): Promise<SubscribeResult> => {
        if (registry.refusingRegistration) throw new Error("registration failed before writing")
        for (const topic of input.topics) entry(input.sessionID).add(topic)
        return { ...noInterest(input.sessionID), topics: [...entry(input.sessionID)] }
      },
      unsubscribe: async (input) => {
        registry.releases.push([...input.topics])
        if (registry.refusing) throw new Error("the listener is down")
        for (const topic of input.topics) entry(input.sessionID).delete(topic)
      },
      getInterest: async (sessionID): Promise<Interest> => ({
        session_id: sessionID,
        machine_id: "devbox",
        dir: "/tmp",
        topics: [...entry(sessionID)],
      }),
    }),
    topicsOf: (sessionID: string) => [...entry(sessionID)],
    replaceTopics: (sessionID, topics) => {
      entries.set(sessionID, new Set(topics))
    },
    releases: [],
    refusing: false,
    refusingRegistration: false,
  }
  return registry
}

async function followsOf(
  optionsOn: OptionsOn,
  directory: string,
): Promise<ReplayStateFile["state"]> {
  if (optionsOn === optionsWithoutRecords) return (await stateOf(directory, SESSION)).state
  const binding = { sessionId: SESSION, journalId: SESSION }
  const read = await createClaudeHostRecords({ binding, configDir: directory }).read(binding)
  if (read.kind !== "found") throw new Error(`no records: ${JSON.stringify(read)}`)
  return claudeRecordReplay(read.value).state
}

async function stateOf(directory: string, sessionID: string): Promise<ReplayStateFile> {
  return JSON.parse(
    await readFile(replayStateFile(directory, sessionID), "utf8"),
  ) as ReplayStateFile
}

test("a frame the channel never takes is named in one notice on its third delivery, and never shown after a restart", async (optionsOn) => {
  const directory = scratchState()
  const frame = peerMessage(SESSION, "refused")
  let attempts = 0
  const sink = channelSink((shown) => {
    if (shown.eventId !== frame.eventId) return false
    attempts += 1
    return true
  })
  const nats = new FakeNats()
  const first = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: sink.notifier,
      client: registryClient().client,
    }),
  )
  try {
    for (const delivered of [1, 2]) {
      const reply = `_INBOX.try-${delivered}`
      nats.emitRelay(SESSION, { subject: DIRECT, seq: 9, raw: frame.raw, reply, delivered })
      await waitFor(async () => nats.repliesOn(reply).includes("nak"), `the ${delivered}. nak`)
      expect(notices(sink.shown, frame.eventId)).toHaveLength(0)
    }
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 9,
      raw: frame.raw,
      reply: "_INBOX.try-3",
      delivered: 3,
    })
    await waitFor(
      async () => notices(sink.shown, frame.eventId).length === 1,
      "the failure notice",
      () => `attempts ${attempts}`,
    )
    await waitFor(
      async () => nats.repliesOn("_INBOX.try-3").includes("done"),
      "the answer the notice settles",
    )
    expect(nats.repliesOn("_INBOX.try-3")).toEqual(["received", "done"])
    expect(attempts).toBe(3)
    expect(notices(sink.shown, frame.eventId)[0]?.content).toContain("envoy_inbox")
    expect(cards(sink.shown, frame.eventId)).toHaveLength(0)
  } finally {
    await first.shutdown()
  }

  const laterNats = new FakeNats()
  const second = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: laterNats,
      notifier: sink.notifier,
      client: registryClient().client,
    }),
  )
  try {
    laterNats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 9,
      raw: frame.raw,
      reply: "_INBOX.after",
      delivered: 4,
    })
    await waitFor(async () => laterNats.repliesOn("_INBOX.after").includes("done"), "done")
    expect(notices(sink.shown, frame.eventId)).toHaveLength(1)
    expect(cards(sink.shown, frame.eventId)).toHaveLength(0)
  } finally {
    await second.shutdown()
  }
})

test("a session the listener reaped follows its remembered topics again and registers them", async (optionsOn) => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    state: { topics: [DIRECT, ISSUE_BASE, ISSUE_TOPIC] },
  })
  const registry = registryClient()
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: new FakeNats(),
      client: registry.client,
    }),
  )
  try {
    expect(session.topics()).toEqual(expect.arrayContaining([DIRECT, ISSUE_BASE, ISSUE_TOPIC]))
    expect(registry.topicsOf(SESSION)).toEqual(
      expect.arrayContaining([DIRECT, ISSUE_BASE, ISSUE_TOPIC]),
    )
  } finally {
    await session.shutdown()
  }
})

const SHORT_PR = "github.acme.widgets.pr.7"
const FULL_PR = "notifications.github.acme.widgets.pr.7"

test("a short pull request follow restored from the replay file can be removed by name", async (optionsOn) => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    state: { topics: [DIRECT, `${SHORT_PR}.>`] },
  })
  const registry = registryClient()
  const session = await startOn(optionsOn, directory, registry)
  try {
    expect(session.topics()).toEqual([DIRECT, FULL_PR, `${FULL_PR}.>`])
    expect(await session.unfollow([`${FULL_PR}.>`])).toEqual({ removed: [FULL_PR, `${FULL_PR}.>`] })
    expect(registry.topicsOf(SESSION)).toEqual([DIRECT])
  } finally {
    await session.shutdown()
  }
})

test("unsubscribe all does not release the inbox or a role saved under a short name", async (optionsOn) => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    state: { topics: [`agent.${SESSION}`, "role.release-captain", "team.deploys"] },
  })
  const registry = registryClient()
  const session = await startOn(optionsOn, directory, registry)
  try {
    expect(await session.unfollow(undefined)).toEqual({ removed: ["notifications.team.deploys"] })
    expect(session.topics()).toEqual([DIRECT])
    expect(registry.topicsOf(SESSION)).toEqual([DIRECT])
  } finally {
    await session.shutdown()
  }
})

const SHORT_KEY_CASES = [
  ["saved follow", "succeeds"],
  ["saved follow", "restart"],
  ["registry only", "succeeds"],
  ["registry only", "canonical succeeds"],
  ["registry only", "restart"],
  ["registry only", "heartbeat"],
  ["registry only", "canonical alongside raw"],
  ["registry only", "canonical after prune"],
] as const

it.each(
  PATHS.flatMap(([path, optionsOn]) =>
    SHORT_KEY_CASES.map(([source, outcome]) => ({ source, outcome, path, optionsOn })),
  ),
)(
  "unsubscribing an actual short registry key after failed registration ($source, $outcome, $path)",
  async ({ source, outcome, optionsOn }) => {
    const competing = outcome === "canonical alongside raw" || outcome === "canonical after prune"
    const pruned = outcome === "canonical after prune"
    const directory = scratchState()
    const saved = source === "saved follow"
    if (saved) {
      await writeReplayState(replayStateFile(directory, SESSION), {
        ledger: [],
        state: { topics: [`${SHORT_PR}.>`] },
      })
    }
    const keep = "notifications.team.deploys"
    const keptRow = [DIRECT, keep, `agent.${SESSION}`, "role.release-captain"]
    const followedAfterRemoval = keptRow.slice(0, 2)
    const rawRow = [...keptRow, SHORT_PR, `${SHORT_PR}.>`]
    const registry = registryClient(rawRow)
    registry.refusingRegistration = true
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (url, init) => {
        const request =
          url instanceof Request ? new Request(url, init) : new Request(String(url), init)
        expect(new URL(request.url).pathname).toBe("/v1/interests/unsubscribe")
        const body = (await request.json()) as { session_id: string; topics: string[] }
        try {
          await registry.client.unsubscribe({ sessionID: body.session_id, topics: body.topics })
          return Response.json({ removed: body.topics })
        } catch {
          return Response.json({ error: "the listener is down" }, { status: 400 })
        }
      },
    })
    const identity = new SessionIdentity(SESSION, "/tmp")
    const start = () =>
      startChannelSession(
        optionsOn(identity, directory, {
          connection: new FakeNats(),
          ...(outcome === "heartbeat" ? { heartbeatMs: 20 } : {}),
          client: { ...registry.client, unsubscribe: client.unsubscribe },
        }),
      )
    const first = await start()
    const exactKeys = [SHORT_PR, `${SHORT_PR}.>`]
    const canonical = [FULL_PR, `${FULL_PR}.>`]
    const firstWire = saved ? [...canonical, ...exactKeys] : exactKeys
    try {
      expect(registry.topicsOf(SESSION)).toEqual(rawRow)
      expect(first.topics()).toEqual(
        saved ? [DIRECT, FULL_PR, `${FULL_PR}.>`, keep] : followedAfterRemoval,
      )
      const runtime = { identity, client, session: first, clientInstanceID: "x" }
      expect(
        await executeEnvoyTool(runtime, "envoy_unsubscribe", {
          topics: [`agent.${SESSION}`, "role.release-captain", "github.acme.widgets.pr.8.>"],
        }),
      ).toEqual({ removed: [], kept: [] })
      expect(registry.releases).toEqual([])
      registry.refusing = outcome === "restart" || outcome === "heartbeat" || competing
      const topics = [`${outcome === "succeeds" ? SHORT_PR : FULL_PR}.>`]
      const result = await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics })
      expect(registry.releases).toEqual([firstWire])
      expect(first.topics()).toEqual(followedAfterRemoval)
      if (registry.refusing) {
        expect(result).toHaveProperty("registrationError")
        expect(result).toMatchObject({ removed: saved ? [FULL_PR, `${FULL_PR}.>`] : [], kept: [] })
        expect(registry.topicsOf(SESSION)).toEqual(rawRow)
        const state = await followsOf(optionsOn, directory)
        if (saved) {
          expect(state?.unfollowed).toEqual(canonical)
        } else {
          expect(state?.unfollowed).toBeUndefined()
          expect(state).toHaveProperty("unreleasedShortKeys", exactKeys)
        }
      } else {
        expect(result).toEqual({ removed: [FULL_PR, `${FULL_PR}.>`], kept: [] })
        expect(registry.topicsOf(SESSION)).toEqual(keptRow)
        expect(await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics })).toEqual({
          removed: [],
          kept: [],
        })
        expect(registry.releases).toHaveLength(1)
      }
      if (outcome === "heartbeat") {
        registry.refusing = false
        registry.refusingRegistration = false
        await waitFor(
          async () => !registry.topicsOf(SESSION).includes(SHORT_PR),
          "the heartbeat to remove the raw keys",
        )
        expect(registry.topicsOf(SESSION)).toEqual(keptRow)
      }
    } finally {
      await first.shutdown()
    }

    registry.refusing = false
    const competingTopics = competing ? [FULL_PR, `${FULL_PR}.>`] : []
    if (competing) {
      registry.replaceTopics(SESSION, [...(pruned ? keptRow : rawRow), ...competingTopics])
    }
    const resumed = await start()
    try {
      expect(resumed.topics()).toEqual([...followedAfterRemoval, ...competingTopics])
      expect(registry.topicsOf(SESSION)).toEqual([...keptRow, ...competingTopics])
      expect(registry.releases.slice(1)).toEqual(
        pruned || outcome.endsWith("succeeds") ? [] : [firstWire],
      )
      const state = await followsOf(optionsOn, directory)
      expect(state?.unfollowed).toBeUndefined()
      expect(state).not.toHaveProperty("unreleasedShortKeys")
    } finally {
      await resumed.shutdown()
    }
  },
  60_000,
)

test("a short registry key without a replay-file follow is not adopted", async (optionsOn) => {
  const registry = registryClient([DIRECT, `${SHORT_PR}.>`])
  registry.refusingRegistration = true
  const session = await startOn(optionsOn, scratchState(), registry)
  try {
    expect(session.topics()).toEqual([DIRECT])
    expect(await session.unfollow(undefined)).toEqual({ removed: [] })
    expect(registry.releases).toEqual([])
    expect(registry.topicsOf(SESSION)).toEqual([DIRECT, `${SHORT_PR}.>`])
  } finally {
    await session.shutdown()
  }
})

test("a removal the relay delivers after a restart re-registered the topic takes it out of the registry, so a later restart does not follow it", async (optionsOn) => {
  const directory = scratchState()
  const registry = registryClient()
  const start = async (connection: FakeNats) =>
    startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection,
        client: registry.client,
      }),
    )

  const firstNats = new FakeNats()
  const first = await start(firstNats)
  await first.follow([ISSUE_TOPIC])
  await first.shutdown()
  expect(registry.topicsOf(SESSION)).toContain(ISSUE_TOPIC)

  const secondNats = new FakeNats()
  const second = await start(secondNats)
  try {
    expect(second.topics()).toContain(ISSUE_TOPIC)
    secondNats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 11,
      raw: removalFrame(SESSION, ISSUE_TOPIC),
      reply: "_INBOX.removal",
    })
    expect(await secondNats.settled("_INBOX.removal")).toBe("done")
    await waitFor(
      async () =>
        !second.topics().includes(ISSUE_TOPIC) && !registry.topicsOf(SESSION).includes(ISSUE_TOPIC),
      "the relayed removal",
    )
  } finally {
    await second.shutdown()
  }

  const third = await start(new FakeNats())
  try {
    expect(third.topics()).not.toContain(ISSUE_TOPIC)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_TOPIC)
  } finally {
    await third.shutdown()
  }
})

const TEAM_TOPIC = "notifications.team.deploys"
const UNFOLLOWED = "notifications.team.alpha"

function startOn(
  optionsOn: OptionsOn,
  directory: string,
  registry: Registry,
): Promise<ChannelSession> {
  return startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: new FakeNats(),
      client: registry.client,
    }),
  )
}

async function unfollowRefused(
  session: ChannelSession,
  registry: Registry,
  topics: readonly string[],
): Promise<void> {
  registry.refusing = true
  const answer = await session.unfollow(topics)
  registry.refusing = false
  expect(answer.registrationError).toBe("the listener is down")
}

test("a restart releases a topic the person unfollowed whose release failed, and does not follow it again", async (optionsOn) => {
  const directory = scratchState()
  const registry = registryClient()
  const first = await startOn(optionsOn, directory, registry)
  try {
    await first.follow([ISSUE_TOPIC])
    await unfollowRefused(first, registry, [ISSUE_TOPIC])
  } finally {
    await first.shutdown()
  }
  expect(registry.topicsOf(SESSION)).toEqual(expect.arrayContaining([ISSUE_TOPIC, ISSUE_BASE]))

  const second = await startOn(optionsOn, directory, registry)
  try {
    expect(second.topics()).not.toContain(ISSUE_TOPIC)
    expect(second.topics()).not.toContain(ISSUE_BASE)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_TOPIC)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_BASE)
    expect((await followsOf(optionsOn, directory))?.unfollowed).toBeUndefined()
  } finally {
    await second.shutdown()
  }
})

test("a restart follows again a topic that only the listener's row holds, and releases the person's unfollow", async (optionsOn) => {
  const directory = scratchState()
  const registry = registryClient()
  const first = await startOn(optionsOn, directory, registry)
  try {
    await first.follow([UNFOLLOWED])
    await unfollowRefused(first, registry, [UNFOLLOWED])
  } finally {
    await first.shutdown()
  }
  registry.replaceTopics(SESSION, [...registry.topicsOf(SESSION), TEAM_TOPIC])

  const releasesBefore = registry.releases.length
  const second = await startOn(optionsOn, directory, registry)
  try {
    expect(second.topics()).toContain(TEAM_TOPIC)
    expect(second.topics()).not.toContain(UNFOLLOWED)
    expect(registry.topicsOf(SESSION)).not.toContain(UNFOLLOWED)
    expect(registry.releases.slice(releasesBefore).flat()).toEqual([UNFOLLOWED])
  } finally {
    await second.shutdown()
  }
})

it("a restart follows again a topic whose follow the state file never took, and releases the person's unfollow", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const file = replayStateFile(directory, SESSION)
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  let lastWritten: ReplayStateFile = { ledger: [] }
  try {
    const first = await startOn(optionsWithoutRecords, directory, registry)
    try {
      await first.follow([UNFOLLOWED])
      await unfollowRefused(first, registry, [UNFOLLOWED])
      lastWritten = await stateOf(directory, SESSION)
      await rm(file)
      await mkdir(file)
      await first.follow([TEAM_TOPIC])
      expect(registry.topicsOf(SESSION)).toContain(TEAM_TOPIC)
      expect(written.some((line) => line.includes("could not persist"))).toBe(true)
    } finally {
      await first.shutdown()
    }
  } finally {
    stderr.mockRestore()
  }
  await rm(file, { recursive: true })
  await writeReplayState(file, lastWritten)
  expect(lastWritten.state?.topics).not.toContain(TEAM_TOPIC)

  const releasesBefore = registry.releases.length
  const second = await startOn(optionsWithoutRecords, directory, registry)
  try {
    expect(second.topics()).toContain(TEAM_TOPIC)
    expect(registry.topicsOf(SESSION)).toContain(TEAM_TOPIC)
    expect(second.topics()).not.toContain(UNFOLLOWED)
    expect(registry.topicsOf(SESSION)).not.toContain(UNFOLLOWED)
    expect(registry.releases.slice(releasesBefore).flat()).toEqual([UNFOLLOWED])
  } finally {
    await second.shutdown()
  }
})

test("a restart follows again the base an X.> follow derived after the person unfollowed it, and releases the person's unfollow", async (optionsOn) => {
  const directory = scratchState()
  const registry = registryClient()
  const first = await startOn(optionsOn, directory, registry)
  try {
    await first.follow([ISSUE_BASE, UNFOLLOWED])
    await unfollowRefused(first, registry, [ISSUE_BASE, UNFOLLOWED])
    await first.follow([ISSUE_TOPIC])
    expect(first.topics()).toEqual(expect.arrayContaining([ISSUE_BASE, ISSUE_TOPIC]))
  } finally {
    await first.shutdown()
  }

  const releasesBefore = registry.releases.length
  const second = await startOn(optionsOn, directory, registry)
  try {
    expect(second.topics()).toEqual(expect.arrayContaining([ISSUE_BASE, ISSUE_TOPIC]))
    expect(registry.topicsOf(SESSION)).toEqual(expect.arrayContaining([ISSUE_BASE, ISSUE_TOPIC]))
    expect(second.topics()).not.toContain(UNFOLLOWED)
    expect(registry.topicsOf(SESSION)).not.toContain(UNFOLLOWED)
    expect(registry.releases.slice(releasesBefore).flat()).toEqual([UNFOLLOWED])
  } finally {
    await second.shutdown()
  }
})

test("a followed topic reaching a private stream subject is followed and never registered", async (optionsOn) => {
  const directory = scratchState()
  const registry = registryClient()
  const session = await startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: new FakeNats(),
      client: registry.client,
    }),
  )
  const refused = [
    "notifications.*.x",
    "notifications.agent.*",
    legacyAgentSubject("ses_other"),
    `notifications.envoy.exceptions.${DIRECT}`,
    "notifications.legion.ACME.controller",
  ]
  try {
    await session.follow([...refused, ISSUE_TOPIC])

    expect(session.topics()).toEqual(expect.arrayContaining([...refused, ISSUE_TOPIC]))
    const registered = registry.topicsOf(SESSION)
    expect(registered).toEqual(expect.arrayContaining([DIRECT, ISSUE_TOPIC]))
    for (const topic of refused) expect(registered).not.toContain(topic)
  } finally {
    await session.shutdown()
  }
})

test("a session that lost a controller role gets no unseen mail of its private lane, and still what it follows itself, after a heartbeat and a restart", async (optionsOn) => {
  const directory = scratchState()
  const lane = "notifications.legion.ACME.controller"
  let holder = SESSION
  let registered: readonly string[] = []
  const client = recordingClient([], {
    subscribe: async ({ sessionID, topics }) => {
      registered = topics
      return noInterest(sessionID)
    },
    setRole: async () =>
      holder === SESSION
        ? { claimed: true, interest: noInterest(SESSION), warnings: [] }
        : { claimed: false, holder },
    getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
    getInterest: async () => ({ ...noInterest(SESSION), topics: [...registered] }),
  })
  const sink = channelSink()
  const start = async () => {
    const nats = new FakeNats()
    const session = await startChannelSession(
      optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        notifier: sink.notifier,
        client,
        heartbeatMs: 25,
      }),
    )
    return { nats, session }
  }
  let seq = 0
  const relayWhereRegistered = async (nats: FakeNats, subject: string, label: string) => {
    if (!registered.includes(subject)) return
    seq += 1
    const reply = `_INBOX.${label}`
    const raw = JSON.stringify({ ...JSON.parse(peerMessage(SESSION, label).raw), topic: subject })
    nats.emitRelay(SESSION, { subject, seq, raw, reply })
    expect(await nats.settled(reply)).toBe("done")
  }

  const first = await start()
  try {
    await first.session.rememberRole("legion-ACME-controller")
    await first.session.follow([lane, TEAM_TOPIC])
    expect(registered).toEqual(expect.arrayContaining([lane, TEAM_TOPIC]))

    holder = "ses_newer"
    await waitFor(async () => !registered.includes(lane), "a registration without the lost lane")
    await relayWhereRegistered(first.nats, lane, "lane-after-heartbeat")
    await relayWhereRegistered(first.nats, TEAM_TOPIC, "own-after-heartbeat")
  } finally {
    await first.session.shutdown()
  }

  const second = await start()
  try {
    await relayWhereRegistered(second.nats, lane, "lane-after-restart")
    await relayWhereRegistered(second.nats, TEAM_TOPIC, "own-after-restart")
  } finally {
    await second.session.shutdown()
  }
  expect(registered).not.toContain(lane)
  expect(sink.shown.map(({ eventId }) => eventId)).toEqual([
    "evt-own-after-heartbeat",
    "evt-own-after-restart",
  ])
})

it("a notice of a new stream that only Claude Code's memory holds leaves the old stream saved, so the process after a kill tells it", async () => {
  const directory = scratchState()
  const message = peerMessage(SESSION, "new-stream")
  const start = async (stream: string) => {
    const written: string[] = []
    const reading = new AbortController()
    const claude = modSession({
      link: {
        connected: () => true,
        request: async (_: unknown, args: unknown) => {
          const { message } = args as ModCallArguments["session.message"]
          const uuid = `row-${written.push((message as { text: string }).text)}`
          return { as: "row", uuid, waits: true } as never
        },
      },
      warn: () => undefined,
    })
    const nats = new FakeNats()
    const session = await startChannelSession(
      optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection: nats,
        client: recordingClient([], {
          subscribe: async () => ({
            ...noInterest(SESSION),
            delivery: consumerDelivery(SESSION, { streamID: stream }),
          }),
        }),
        notifier: claudeSessionNotifier({
          claude,
          configDir: directory,
          environment: {},
          sessionId: () => SESSION,
          signal: reading.signal,
        }),
      }),
    )
    return {
      nats,
      told: () => written.filter((text) => text.includes("stream was recreated")).length,
      shown: () => written.some((text) => text.includes("peer message new-stream")),
      stop: async () => {
        reading.abort()
        await session.shutdown()
      },
    }
  }
  const old = { ledger: [], consumer: { resume: { stream_id: "stream-1", seq: 9 }, follows: {} } }
  await writeReplayState(replayStateFile(directory, SESSION), old)
  const frame = { subject: DIRECT, seq: 1, raw: message.raw, streamID: "stream-2" }

  const killed = await start("stream-1")
  killed.nats.emitRelay(SESSION, { ...frame, reply: "_INBOX.killed" })
  await waitFor(async () => killed.shown(), "the message in the running turn")
  expect(killed.told()).toBe(1)
  expect(killed.nats.repliesOn("_INBOX.killed")).not.toContain("done")
  const atKill = await stateOf(directory, SESSION)
  expect(atKill.consumer?.resume).toEqual(old.consumer.resume)
  await killed.stop()
  await writeReplayState(replayStateFile(directory, SESSION), atKill)

  const next = await start("stream-2")
  try {
    next.nats.emitRelay(SESSION, { ...frame, reply: "_INBOX.next", delivered: 2 })
    await waitFor(async () => next.shown(), "the message again")
    expect(next.told()).toBe(1)
  } finally {
    await next.stop()
  }
})

it("the delivery state file is private to its user and replaced whole by each write", async () => {
  const directory = scratchState()
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: new FakeNats(),
      client: registryClient().client,
    }),
  )
  const file = replayStateFile(directory, SESSION)
  const holds = async (topic: string): Promise<boolean> => {
    const state = await stateOf(directory, SESSION).catch(() => undefined)
    return (
      state?.state?.topics?.includes(topic) === true && topic in (state.consumer?.follows ?? {})
    )
  }
  try {
    await session.follow([ISSUE_TOPIC])
    await waitFor(async () => await holds(ISSUE_TOPIC), "the file")
    expect((await stat(file)).mode & 0o777).toBe(0o600)
    const firstText = await readFile(file, "utf8")
    const held = await open(file, "r")
    try {
      await session.follow(["notifications.team.deploy"])
      await waitFor(async () => await holds("notifications.team.deploy"), "the next write")
      expect((await stat(file)).mode & 0o777).toBe(0o600)
      expect(await held.readFile("utf8")).toBe(firstText)
    } finally {
      await held.close()
    }
    expect((await readdir(directory)).filter((name) => name.endsWith(".tmp"))).toEqual([])
    const state = await stateOf(directory, SESSION)
    expect(state.state?.topics).toEqual([
      DIRECT,
      ISSUE_BASE,
      ISSUE_TOPIC,
      "notifications.team.deploy",
    ])
    expect(Object.keys(state.consumer?.follows ?? {})).toEqual([
      ISSUE_BASE,
      ISSUE_TOPIC,
      "notifications.team.deploy",
    ])
  } finally {
    await session.shutdown()
  }
})

it("the files of a session's records are private to their user", async () => {
  const directory = scratchState()
  const session = await startOn(optionsWithRecords, directory, registryClient())
  try {
    const records = basename(claudeHostRecordsFile(directory, SESSION))
    const files = (await readdir(directory)).filter((name) => name.startsWith(records))
    expect(files).toContain(records)
    for (const name of files) {
      expect([name, (await stat(join(directory, name))).mode & 0o777]).toEqual([name, 0o600])
    }
  } finally {
    await session.shutdown()
  }
})

it("a state file that cannot be written is logged, and what the session was shown stays shown", async () => {
  const directory = scratchState()
  await mkdir(replayStateFile(directory, SESSION))
  const sink = channelSink()
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const nats = new FakeNats()
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier: sink.notifier,
      client: registryClient().client,
    }),
  )
  try {
    const frame = peerMessage(SESSION, "unpersisted")
    nats.emitRelay(SESSION, { subject: DIRECT, seq: 4, raw: frame.raw, reply: "_INBOX.first" })
    await waitFor(async () => cards(sink.shown, frame.eventId).length === 1, "the frame")
    await waitFor(
      async () => written.some((line) => line.includes("could not persist")),
      "the failed write",
    )
    nats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 4,
      raw: frame.raw,
      reply: "_INBOX.again",
      delivered: 2,
    })
    await waitFor(async () => nats.repliesOn("_INBOX.again").includes("done"), "done")
    expect(cards(sink.shown, frame.eventId)).toHaveLength(1)
  } finally {
    await session.shutdown()
    stderr.mockRestore()
  }
})

// If this test fails because it is brittle, delete it.
it("a /clear handoff to a new session id starts a fresh delivery state in a file of its own", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const handoff = sessionHandoffFile(directory, 931)
  await writeSessionHandoff(handoff, "ses_old")
  const sink = channelSink()
  const nats = new FakeNats()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const session = await startChannelSession(
    optionsWithoutRecords(identity, directory, {
      connection: nats,
      notifier: sink.notifier,
      client: registry.client,
      heartbeatMs: 20,
      handoffPid: 931,
    }),
  )
  try {
    await session.follow([ISSUE_TOPIC])
    const before = peerMessage("ses_old", "before")
    nats.emitRelay("ses_old", {
      subject: legacyAgentSubject("ses_old"),
      seq: 1,
      raw: before.raw,
      reply: "_INBOX.old",
    })
    await waitFor(async () => cards(sink.shown, before.eventId).length === 1, "the old id's frame")
    await waitFor(
      async () => (await stateOf(directory, "ses_old")).ledger.length === 1,
      "the old id's record",
    )

    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => nats.subscriptions.has("notifications.envoy.deliver.ses_new"),
      "the new id's relay subscription",
    )

    expect([...nats.subscriptions.keys()]).toEqual(["notifications.envoy.deliver.ses_new"])
    const taken = peerMessage("ses_new", "taken")
    nats.emitRelay("ses_new", {
      subject: legacyAgentSubject("ses_new"),
      seq: 2,
      raw: taken.raw,
      reply: "_INBOX.new",
    })
    await waitFor(async () => cards(sink.shown, taken.eventId).length === 1, "the new id's frame")
    const recorded = async (id: string): Promise<readonly (string | undefined)[]> =>
      (await stateOf(directory, id)).ledger.map((entry) => entry.event_id)
    await waitFor(
      async () => (await recorded("ses_new").catch(() => [])).length > 0,
      "the new id's record",
    )
    expect(await recorded("ses_new")).toEqual([taken.eventId])
    expect(await recorded("ses_old")).toEqual([before.eventId])
    expect((await stateOf(directory, "ses_old")).state?.topics).toEqual(
      expect.arrayContaining([legacyAgentSubject("ses_old"), ISSUE_TOPIC]),
    )
  } finally {
    await session.shutdown()
  }
})

interface LeftWhileSaving {
  readonly session: ChannelSession
  readonly nats: FakeNats
  readonly calls: readonly string[]
  readonly shown: readonly Shown[]
  readonly before: string
  readonly release: () => void
  readonly openAgain: () => Promise<void>
  readonly fileTurns: () => Promise<void>
  readonly recorded: () => Promise<readonly (string | undefined)[]>
}

async function leftWhileItSaves(run: (rig: LeftWhileSaving) => Promise<void>): Promise<void> {
  const directory = scratchState()
  const file = replayStateFile(directory, "ses_old")
  const handoff = sessionHandoffFile(directory, 933)
  await writeSessionHandoff(handoff, "ses_old")
  const before = peerMessage("ses_old", "before")
  const saving = Promise.withResolvers<void>()
  const held = Promise.withResolvers<void>()
  const { writeAtomicStateFile } = sessionState
  let isHeld = false
  using _saves = spyOn(sessionState, "writeAtomicStateFile").mockImplementation(
    async (target, contents) => {
      if (!isHeld && target === file && contents.includes(before.eventId)) {
        isHeld = true
        saving.resolve()
        await held.promise
      }
      await writeAtomicStateFile(target, contents)
    },
  )
  const calls: string[] = []
  const sink = channelSink()
  const nats = new FakeNats()
  const session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity("ses_old", "/tmp"), directory, {
      connection: nats,
      notifier: sink.notifier,
      client: recordingClient(calls),
      heartbeatMs: 20,
      handoffPid: 933,
    }),
  )
  const goTo = async (sessionId: string): Promise<void> => {
    await writeSessionHandoff(handoff, sessionId)
    await waitFor(
      async () => nats.subscriptions.has(`notifications.envoy.deliver.${sessionId}`),
      `the relay subscription of ${sessionId}`,
    )
  }
  try {
    await session.follow([ISSUE_TOPIC])
    nats.emitRelay("ses_old", {
      subject: legacyAgentSubject("ses_old"),
      seq: 1,
      raw: before.raw,
      reply: "_INBOX.before",
    })
    await settled("the save that names the shown message", saving.promise)
    expect(cards(sink.shown, before.eventId)).toHaveLength(1)
    await goTo("ses_new")
    await run({
      session,
      nats,
      calls,
      shown: sink.shown,
      before: before.eventId,
      release: held.resolve,
      openAgain: () => goTo("ses_old"),
      async fileTurns() {
        for (let turns = 0; turns < 200; turns += 1) await readFile(handoff)
      },
      recorded: async () =>
        (await stateOf(directory, "ses_old")).ledger.map((entry) => entry.event_id),
    })
  } finally {
    held.resolve()
    await session.shutdown()
  }
}

it("a stop ends only once the last save of a session that a /clear left has landed", async () => {
  await leftWhileItSaves(async ({ session, calls, before, release, fileTurns, recorded }) => {
    const atEnd = session.shutdown().then(recorded)
    await waitFor(async () => calls.includes("unregister ses_new"), "the stop's deregistration")
    await fileTurns()
    release()
    expect(await atEnd).toEqual([before])
  })
})

it("a session that is opened again while its last save still runs keeps what that save holds beside what it is shown next", async () => {
  await leftWhileItSaves(async (rig) => {
    const { session, nats, shown, before, release, openAgain, recorded } = rig
    await openAgain()
    const after = peerMessage("ses_old", "after")
    nats.emitRelay("ses_old", {
      subject: legacyAgentSubject("ses_old"),
      seq: 2,
      raw: after.raw,
      reply: "_INBOX.after",
    })
    await waitFor(async () => cards(shown, after.eventId).length === 1, "the next message")
    release()
    expect(await nats.settled("_INBOX.after")).toBe("done")
    await session.shutdown()
    expect(await recorded()).toEqual([before, after.eventId])
  })
})

it("shows the id a /clear moved to nothing of a frame whose notice was in flight", async () => {
  const directory = scratchState()
  const handoff = sessionHandoffFile(directory, 932)
  await writeSessionHandoff(handoff, "ses_old")
  const registry = registryClient()
  const old = peerMessage("ses_old", "moved-notice")
  const blocker = peerMessage("ses_old", "blocker")
  const held = Promise.withResolvers<void>()
  const holding = Promise.withResolvers<void>()
  let session: Awaited<ReturnType<typeof startChannelSession>> | undefined
  let refusedOfOld = 0
  const shown: Shown[] = []
  const notifier = {
    notification: async (notification: ChannelNotification) => {
      const entry = { eventId: notification.eventId, content: notification.content }
      if (entry.content.includes(NOTICE)) {
        shown.push(entry)
        return
      }
      if (entry.eventId === blocker.eventId) {
        holding.resolve()
        await held.promise
        throw new Error("the session refused the write")
      }
      if (entry.eventId === old.eventId && ++refusedOfOld === 3) {
        session?.delivery
          .enqueue({ subject: legacyAgentSubject("ses_old"), raw: blocker.raw }, openDelivery)
          .catch(() => undefined)
      }
      throw new Error("the session refused the write")
    },
  }
  const stderr = spyOn(process.stderr, "write")
  const logged = (line: string) => stderr.mock.calls.some(([chunk]) => String(chunk).includes(line))
  const nats = new FakeNats()
  session = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity("ses_old", "/tmp"), directory, {
      connection: nats,
      notifier,
      client: registry.client,
      heartbeatMs: 20,
      handoffPid: 932,
    }),
  )
  try {
    const deliver = (sessionID: string, frame: { raw: string }, seq: number, delivered: number) => {
      const reply = `_INBOX.${seq}-${delivered}`
      nats.emitRelay(sessionID, {
        subject: legacyAgentSubject(sessionID),
        seq,
        raw: frame.raw,
        reply,
        delivered,
      })
      return reply
    }
    for (const delivered of [1, 2]) {
      const reply = deliver("ses_old", old, 11, delivered)
      await waitFor(async () => nats.repliesOn(reply).length > 1, `delivery ${delivered}'s answer`)
    }
    deliver("ses_old", old, 11, 3)
    await settled("the replay entering the held notifier write", holding.promise)
    await waitFor(
      async () => logged("frame 11 failed and does not come again"),
      "the give-up of the old id's frame",
    )

    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => nats.subscriptions.has("notifications.envoy.deliver.ses_new"),
      "the new id's relay subscription",
    )
    held.resolve()

    const after = peerMessage("ses_new", "after-move")
    for (const delivered of [1, 2, 3]) {
      const reply = deliver("ses_new", after, 12, delivered)
      await waitFor(
        async () => nats.repliesOn(reply).length > 1,
        `the new id's delivery ${delivered}`,
      )
    }
    expect(notices(shown, after.eventId)).toHaveLength(1)

    expect(notices(shown, old.eventId)).toHaveLength(0)
  } finally {
    held.resolve()
    stderr.mockRestore()
    await session.shutdown()
  }
})

async function removedThenStopped(isAnswerAwaited: boolean): Promise<void> {
  const directory = scratchState()
  const registry = registryClient()
  let isStartingSecond = false
  let running: ChannelSession | undefined
  let lateSave: Promise<unknown> | undefined
  const createRecords = hostRecords.createClaudeHostRecords
  using _records = spyOn(hostRecords, "createClaudeHostRecords").mockImplementation((options) => {
    const records = createRecords(options)
    if (!isStartingSecond) return records
    return {
      ...records,
      append(binding, batch) {
        const isGone = running !== undefined && !running.topics().includes(ISSUE_TOPIC)
        if (!isGone || lateSave !== undefined) return records.append(binding, batch)
        const save = Bun.sleep(2_000).then(() => records.append(binding, batch))
        lateSave = save
        return save
      },
    }
  })
  const start = (connection: FakeNats) =>
    startChannelSession(
      optionsWithRecords(new SessionIdentity(SESSION, "/tmp"), directory, {
        connection,
        client: registry.client,
      }),
    )
  const first = await start(new FakeNats())
  await first.follow([ISSUE_TOPIC])
  await first.shutdown()

  const secondNats = new FakeNats()
  isStartingSecond = true
  const second = await start(secondNats)
  isStartingSecond = false
  running = second
  try {
    expect(second.topics()).toContain(ISSUE_TOPIC)
    secondNats.emitRelay(SESSION, {
      subject: DIRECT,
      seq: 11,
      raw: removalFrame(SESSION, ISSUE_TOPIC),
      reply: "_INBOX.removal",
    })
    if (isAnswerAwaited) expect(await secondNats.settled("_INBOX.removal")).toBe("done")
    await waitFor(
      async () =>
        !second.topics().includes(ISSUE_TOPIC) && !registry.topicsOf(SESSION).includes(ISSUE_TOPIC),
      "the relayed removal",
    )
  } finally {
    await second.shutdown()
  }

  const third = await start(new FakeNats())
  try {
    expect(third.topics()).not.toContain(ISSUE_TOPIC)
    expect(lateSave).toBeDefined()
  } finally {
    await third.shutdown()
    await Promise.allSettled([lateSave])
  }
}

it("proof: former row of a relayed removal, its save held", () => removedThenStopped(false))

it("proof: repaired row of a relayed removal, its save held", () => removedThenStopped(true))
