/**
 * What a channel session keeps of its deliveries, end to end over its relay: the record in the
 * session id's state file (`src/replay-state.ts`), the topics it follows again at start, the
 * registry entry a stored removal closes, and the notice naming a frame it never took. The
 * ledger, the notice's wording and the relay's own rules are
 * `@legion/envoy-client/delivery-ledger` and `/consumer-delivery`, tested there; here they are
 * wired to this server.
 */
import { expect, spyOn, test } from "bun:test"
import { mkdir, open, readdir, readFile, rm, stat } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import {
  createEnvoyClient,
  type Interest,
  type SubscribeResult,
} from "@legion/envoy-client/transport"
import {
  type ChannelNotification,
  type ChannelSession,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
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
import { isolatePaneEnvironment, standInPodBroker } from "./pane-environment"

standInPodBroker()
isolatePaneEnvironment()

const scratchState = useScratchState()

const SESSION = "ses_replay"
const DIRECT = legacyAgentSubject(SESSION)
const ISSUE = "DSP-7"
const ISSUE_TOPIC = `notifications.dispatch.issue.${ISSUE}.>`
const ISSUE_BASE = `notifications.dispatch.issue.${ISSUE}`

/** What the session was shown: the event a card names, and its text. */
interface Shown {
  readonly eventId: string | undefined
  readonly content: string
}

/** The session's conversation, as the notifier writes a card into it; `refuse` makes a write
 *  fail, as a session that cannot take the card does. */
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

/** The listener's interest registry a row's sessions register with (`registryClient`). */
interface Registry {
  readonly client: FakeClient
  topicsOf(sessionID: string): string[]
  replaceTopics(sessionID: string, topics: readonly string[]): void
  /** The topics of every release a session asked for, landed or refused, in order. */
  readonly releases: string[][]
  /** While set, every release fails, as a listener that is down fails it, and the entry keeps
   *  the topics. */
  refusing: boolean
  refusingRegistration: boolean
}

/**
 * The listener's interest registry, as a session's registrations reach it: a registration merges
 * its topics into the entry and never removes one, and every one it accepts is answered with the
 * session's own consumer.
 */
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
  // Every card naming the frame fails; the notice naming it carries no event id of its own.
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
    // Given up on: the listener is told so, rather than sending it forever. The answer follows
    // the notice rather than racing it: the frame is settled on whether the notice reached
    // anybody (`failed`, packages/envoy-client/src/consumer-delivery.ts), so `done` is sent in
    // the turn after the notice was shown, and the wait above ends on the notice itself.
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
    // The notice recorded the frame, so the relay's next copy of it is passed over in silence.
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
  // The state a stopped session left: it followed the issue topic, and the listener has since
  // reaped its interests, so the registry holds nothing for it.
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
        // A listener predating the registration prune can accept a heartbeat and still hold the
        // short keys. There is no other registry write after enablement to remove them.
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

// A restart's first good read of the interests follows every topic the listener's entry holds but
// one the person unfollowed whose release at the listener failed, which it releases instead:
// `releasedOnResume` in @legion/envoy-client/delivery-ledger is the rule. Each row below holds
// one side of it. The person's unfollow is recorded in the state file; a topic the file does not
// name is no evidence, and it is followed again from the entry.
const TEAM_TOPIC = "notifications.team.deploys"
const UNFOLLOWED = "notifications.team.alpha"

/** Starts this session against `registry`, as each process of it does. */
function startOn(directory: string, registry: Registry): Promise<ChannelSession> {
  return startChannelSession(
    sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: new FakeNats(),
      client: registry.client,
    }),
  )
}

/** The person unfollows `topics` while the listener refuses every release, so the entry keeps
 *  them. */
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
  // The process stopped before a heartbeat released them: the entry still holds the topic and the
  // base its follow derived.
  expect(registry.topicsOf(SESSION)).toEqual(expect.arrayContaining([ISSUE_TOPIC, ISSUE_BASE]))

  const second = await startOn(directory, registry)
  try {
    expect(second.topics()).not.toContain(ISSUE_TOPIC)
    expect(second.topics()).not.toContain(ISSUE_BASE)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_TOPIC)
    expect(registry.topicsOf(SESSION)).not.toContain(ISSUE_BASE)
    // The release landed, so the file holds no record of the unfollow any more.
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
      // From here every write of the file fails, as a full disk fails it: a directory where the
      // file goes, so the rename onto it fails. The file keeps what the unfollow wrote.
      lastWritten = await stateOf(directory, SESSION)
      await rm(file)
      await mkdir(file)
      await first.follow([TEAM_TOPIC])
      // The registration took the follow; the file did not.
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
    // The restart released the person's unfollow and nothing the file merely does not name.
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
    // The `X.>` follow derives the base again: a follow after the person's unfollow of it.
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
    // The base was never released, not even for the registration to add it back: the restart
    // released the person's unfollow alone.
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
  // A directory where the file goes: every rename onto it fails.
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
    // The in-memory ledger still holds it, so the relay's next copy is not shown again.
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

// The notice naming a frame the session was never shown is that session's: the ledger hands the
// host the session the frame was relayed to (`DeliveryLedgerHost.showFailureNotice`), and this
// process cards it only while that is the id it serves. The notice waits its turn in the
// channel's one write queue, behind every frame queued before it, and a `/clear` that lands while
// it waits moves the id under it: that wait is the window where the session the notice names and
// the conversation open here part company. So the id is compared when the notice's turn comes
// (`ChannelDeliveryPath.notice`), and the new conversation is shown nothing of the old id's
// frame, which goes back to the stream for whoever takes ses_old next (dispatch://INFRA-771).
//
// The row holds that window open with nothing but the channel itself: an earlier write still in
// the queue when the notice joins it, held until the `/clear` has landed. A comparison made when
// the ledger called rather than when the write ran passes the notice, since the id had not moved
// yet then, and so does no comparison at all; either cards it here, and the row reds.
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
      // The earlier write: queued from inside the old frame's third failed card, so it stands
      // in the queue ahead of the notice the give-up queues next, and it is not done until the
      // row lets it go.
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
    // The third delivery is given up on. The give-up's log line is written in the same run of
    // the code that calls the ledger, which calls the host's show, which queues the notice, so
    // once it is read the notice stands in the queue behind the held write.
    deliver("ses_old", old, 11, 3)
    await holding.promise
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

    // The new id's own give-up is carded in the conversation this process serves now. The queue
    // is one line, so once that notice is shown the old id's notice has had its turn.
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
