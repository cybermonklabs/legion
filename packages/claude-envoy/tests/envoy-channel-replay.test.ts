import { expect, spyOn, test } from "bun:test"
import { mkdir, open, readdir, readFile, rm, stat } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import {
  createEnvoyClient,
  type Interest,
  type SubscribeResult,
} from "@legion/envoy-client/transport"
import { settled } from "@legion/test-fixtures/wait"
import type { ModCallArguments } from "../hooks/mod-protocol"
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
import {
  type FakeClient,
  FakeNats,
  noInterest,
  openDelivery,
  recordingClient,
  sessionOptions,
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

async function stateOf(directory: string, sessionID: string): Promise<ReplayStateFile> {
  return JSON.parse(
    await readFile(replayStateFile(directory, sessionID), "utf8"),
  ) as ReplayStateFile
}

test("a frame the channel never takes is named in one notice on its third delivery, and never shown after a restart", async () => {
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
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a session the listener reaped follows its remembered topics again and registers them", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    state: { topics: [DIRECT, ISSUE_BASE, ISSUE_TOPIC] },
  })
  const registry = registryClient()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a short pull request follow restored from the replay file can be removed by name", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    state: { topics: [DIRECT, `${SHORT_PR}.>`] },
  })
  const registry = registryClient()
  const session = await startOn(directory, registry)
  try {
    expect(session.topics()).toEqual([DIRECT, FULL_PR, `${FULL_PR}.>`])
    expect(await session.unfollow([`${FULL_PR}.>`])).toEqual({ removed: [FULL_PR, `${FULL_PR}.>`] })
    expect(registry.topicsOf(SESSION)).toEqual([DIRECT])
  } finally {
    await session.shutdown()
  }
})

test("unsubscribe all does not release the inbox or a role saved under a short name", async () => {
  const directory = scratchState()
  await writeReplayState(replayStateFile(directory, SESSION), {
    ledger: [],
    state: { topics: [`agent.${SESSION}`, "role.release-captain", "team.deploys"] },
  })
  const registry = registryClient()
  const session = await startOn(directory, registry)
  try {
    expect(await session.unfollow(undefined)).toEqual({ removed: ["notifications.team.deploys"] })
    expect(session.topics()).toEqual([DIRECT])
    expect(registry.topicsOf(SESSION)).toEqual([DIRECT])
  } finally {
    await session.shutdown()
  }
})

test.each([
  ["saved follow", "succeeds"],
  ["saved follow", "restart"],
  ["registry only", "succeeds"],
  ["registry only", "canonical succeeds"],
  ["registry only", "restart"],
  ["registry only", "heartbeat"],
  ["registry only", "canonical alongside raw"],
  ["registry only", "canonical after prune"],
] as const)(
  "unsubscribing an actual short registry key after failed registration (%s, %s)",
  async (source, outcome) => {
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
        sessionOptions(identity, directory, {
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
        const state = (await stateOf(directory, SESSION)).state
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
      const state = (await stateOf(directory, SESSION)).state
      expect(state?.unfollowed).toBeUndefined()
      expect(state).not.toHaveProperty("unreleasedShortKeys")
    } finally {
      await resumed.shutdown()
    }
  },
  150_000,
)

test.each(["superseded", "ordinary failure"] as const)(
  "a registry-only second removal after an ordinary failure keeps canonical recovery correct (%s)",
  async (outcome) => {
    const directory = scratchState()
    await writeReplayState(replayStateFile(directory, SESSION), {
      ledger: [],
      state: { topics: [`${SHORT_PR}.>`] },
    })
    const canonical = [FULL_PR, `${FULL_PR}.>`]
    const exact = [SHORT_PR, `${SHORT_PR}.>`]
    const registry = registryClient([DIRECT, ...exact])
    const wire: string[][] = []
    let secondAnswered = false
    let registrations = 0
    let afterSecond = 0
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (url, init) => {
        const request =
          url instanceof Request ? new Request(url, init) : new Request(String(url), init)
        const body = (await request.json()) as { session_id: string; topics: string[] }
        wire.push(body.topics)
        if (!secondAnswered && body.topics.join() === exact.join()) {
          secondAnswered = true
          afterSecond = wire.length
          return outcome === "superseded"
            ? Response.json(
                {
                  error: "envoy: this session's interest record stores a newer interest order",
                  reason: "interest_order_superseded",
                },
                { status: 409 },
              )
            : Response.json({ error: "the listener is down" }, { status: 400 })
        }
        if (!secondAnswered) {
          return Response.json({ error: "the listener is down" }, { status: 400 })
        }
        await registry.client.unsubscribe({ sessionID: body.session_id, topics: body.topics })
        return Response.json({ removed: body.topics })
      },
    })
    const identity = new SessionIdentity(SESSION, "/tmp")
    const start = () =>
      startChannelSession(
        sessionOptions(identity, directory, {
          connection: new FakeNats(),
          heartbeatMs: 20,
          client: {
            ...registry.client,
            subscribe: (input) => {
              registrations += 1
              return registry.client.subscribe(input)
            },
            unsubscribe: client.unsubscribe,
          },
        }),
      )
    const first = await start()
    let refused: unknown
    let followed: readonly string[] = []
    try {
      expect(first.topics()).toEqual([DIRECT, ...canonical])
      const runtime = { identity, client, session: first, clientInstanceID: "x" }
      const failed = await executeEnvoyTool(runtime, "envoy_unsubscribe", {
        topics: [`${FULL_PR}.>`],
      })
      expect(failed).toMatchObject({ removed: canonical, registrationError: expect.any(String) })
      refused = await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [`${FULL_PR}.>`] })
      followed = first.topics()
      const before = registrations
      await waitFor(
        async () => registrations >= before + 2,
        "two heartbeats after the registry-only removal",
      )
    } finally {
      await first.shutdown()
    }
    const afterHeartbeats = wire.length
    const replays = wire.slice(afterSecond)
    const registered = registry.topicsOf(SESSION)
    const resumed = await start()
    try {
      expect({
        refused,
        followed,
        replays,
        registryKeeps: [...canonical, ...exact].every((topic) => registered.includes(topic)),
        atResume: wire.slice(afterHeartbeats),
        resumed: resumed.topics(),
      }).toEqual(
        outcome === "superseded"
          ? {
              refused: {
                removed: [],
                kept: [],
                refused: canonical,
                registrationError: expect.stringContaining("interest_order_superseded"),
              },
              followed: [DIRECT, ...canonical],
              replays: [],
              registryKeeps: true,
              atResume: [],
              resumed: [DIRECT, ...canonical],
            }
          : {
              refused: { removed: [], kept: [], registrationError: expect.any(String) },
              followed: [DIRECT],
              replays: [[...canonical, ...exact]],
              registryKeeps: false,
              atResume: [],
              resumed: [DIRECT],
            },
      )
    } finally {
      await resumed.shutdown()
    }
  },
)

test("a short registry key without a replay-file follow is not adopted", async () => {
  const registry = registryClient([DIRECT, `${SHORT_PR}.>`])
  registry.refusingRegistration = true
  const session = await startOn(scratchState(), registry)
  try {
    expect(session.topics()).toEqual([DIRECT])
    expect(await session.unfollow(undefined)).toEqual({ removed: [] })
    expect(registry.releases).toEqual([])
    expect(registry.topicsOf(SESSION)).toEqual([DIRECT, `${SHORT_PR}.>`])
  } finally {
    await session.shutdown()
  }
})

test("a removal the relay delivers after a restart re-registered the topic takes it out of the registry, so a later restart does not follow it", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const start = async (connection: FakeNats) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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

function startOn(directory: string, registry: Registry): Promise<ChannelSession> {
  return startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a restart releases a topic the person unfollowed whose release failed, and does not follow it again", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const first = await startOn(directory, registry)
  try {
    await first.follow([ISSUE_TOPIC])
    await unfollowRefused(first, registry, [ISSUE_TOPIC])
  } finally {
    await first.shutdown()
  }
  expect(registry.topicsOf(SESSION)).toEqual(expect.arrayContaining([ISSUE_TOPIC, ISSUE_BASE]))

  const second = await startOn(directory, registry)
  try {
    expect(second.topics()).not.toContain(ISSUE_TOPIC)
    expect(second.topics()).not.toContain(ISSUE_BASE)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_TOPIC)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_BASE)
    expect((await stateOf(directory, SESSION)).state?.unfollowed).toBeUndefined()
  } finally {
    await second.shutdown()
  }
})

test("a restart follows again a topic whose follow the state file never took, and releases the person's unfollow", async () => {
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
    const first = await startOn(directory, registry)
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
  const second = await startOn(directory, registry)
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

test("a restart follows again the base an X.> follow derived after the person unfollowed it, and releases the person's unfollow", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const first = await startOn(directory, registry)
  try {
    await first.follow([ISSUE_BASE, UNFOLLOWED])
    await unfollowRefused(first, registry, [ISSUE_BASE, UNFOLLOWED])
    await first.follow([ISSUE_TOPIC])
    expect(first.topics()).toEqual(expect.arrayContaining([ISSUE_BASE, ISSUE_TOPIC]))
  } finally {
    await first.shutdown()
  }

  const releasesBefore = registry.releases.length
  const second = await startOn(directory, registry)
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

test("a followed topic reaching a private stream subject is followed and never registered", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("a notice of a new stream that only Claude Code's memory holds leaves the old stream saved, so the process after a kill tells it", async () => {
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
      sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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

test("the delivery state file is private to its user and replaced whole by each write", async () => {
  const directory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: new FakeNats(),
      client: registryClient().client,
    }),
  )
  const file = replayStateFile(directory, SESSION)
  try {
    await session.follow([ISSUE_TOPIC])
    await waitFor(async () => (await stat(file).catch(() => undefined)) !== undefined, "the file")
    expect((await stat(file)).mode & 0o777).toBe(0o600)
    const firstText = await readFile(file, "utf8")
    const held = await open(file, "r")
    try {
      await session.follow(["notifications.team.deploy"])
      await waitFor(async () => (await readFile(file, "utf8")) !== firstText, "the next write")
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

test("a state file that cannot be written is logged, and what the session was shown stays shown", async () => {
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
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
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
test("a /clear handoff to a new session id starts a fresh delivery state in a file of its own", async () => {
  const directory = scratchState()
  const registry = registryClient()
  const handoff = sessionHandoffFile(directory, 931)
  await writeSessionHandoff(handoff, "ses_old")
  const sink = channelSink()
  const nats = new FakeNats()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, directory, {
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
    await waitFor(
      async () =>
        (await stat(replayStateFile(directory, "ses_new")).catch(() => undefined)) !== undefined,
      "the new id's state file",
    )
    expect((await stateOf(directory, "ses_new")).ledger).toEqual([])
    const old = await stateOf(directory, "ses_old")
    expect(old.ledger.map((entry) => entry.event_id)).toEqual([before.eventId])
    expect(old.state?.topics).toEqual(
      expect.arrayContaining([legacyAgentSubject("ses_old"), ISSUE_TOPIC]),
    )

    const taken = peerMessage("ses_new", "taken")
    nats.emitRelay("ses_new", {
      subject: legacyAgentSubject("ses_new"),
      seq: 2,
      raw: taken.raw,
      reply: "_INBOX.new",
    })
    await waitFor(async () => cards(sink.shown, taken.eventId).length === 1, "the new id's frame")
  } finally {
    await session.shutdown()
  }
})

test("shows the id a /clear moved to nothing of a frame whose notice was in flight", async () => {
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
    sessionOptions(new SessionIdentity("ses_old", "/tmp"), directory, {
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

test("an unsubscribe queued behind a /clear's handoff sends nothing for the session the handoff adopted, and its own session still owes it", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const pid = 993
  const identity = new SessionIdentity(SESSION, "/tmp")
  const topic = "notifications.team.claude-origin-removal"
  const removals: { readonly sessionID: string; readonly topics: readonly string[] }[] = []
  let holding = false
  const entered = Promise.withResolvers<void>()
  const flushed = Promise.withResolvers<void>()
  const flush = nats.flush.bind(nats)
  nats.flush = () => {
    if (!holding) return flush()
    holding = false
    entered.resolve()
    return flushed.promise
  }
  const client = recordingClient([], {
    unsubscribe: async (input) => {
      removals.push({ sessionID: input.sessionID, topics: [...input.topics] })
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { connection: nats, client, handoffPid: pid }),
  )
  try {
    await session.follow([topic])
    holding = true
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, pid), "ses_replay_cleared")
    await entered.promise
    const removing = session.unfollow([topic])
    const queued = Promise.withResolvers<void>()
    setImmediate(queued.resolve)
    await queued.promise
    flushed.resolve()
    const answer = await removing
    await waitFor(async () => identity.id === "ses_replay_cleared", "the handoff")
    const origin = JSON.parse(await readFile(replayStateFile(stateDirectory, SESSION), "utf8"))
    expect({ removals, answer, owed: origin.state?.unfollowed }).toEqual({
      removals: [],
      answer: {
        removed: [topic],
        registrationError: expect.stringContaining("the session changed"),
      },
      owed: [topic],
    })
  } finally {
    flushed.resolve()
    await session.shutdown()
  }
})
