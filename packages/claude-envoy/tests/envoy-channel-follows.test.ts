import { expect, test } from "bun:test"
import { readFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { hostRecord } from "@legion/envoy-client/host/records"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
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
  let readable = true
  const register = ({ sessionID, topics }: Registration) => {
    registrations.push({ sessionID, topics: [...topics] })
    for (const topic of topics) row(sessionID).add(topic)
    return { ...noInterest(sessionID), topics: [...row(sessionID)] }
  }
  const client = recordingClient([], {
    subscribe: async (input) => register(input),
    unsubscribe: async (input) => {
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
    listed: (sessionID: string): readonly string[] => [...row(sessionID)],
    readable: (next: boolean) => {
      readable = next
    },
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
  })
  const answer = await nats.settled(reply)
  return {
    answer,
    shown: notifier.notifications.filter((each) => each.eventId === eventId).length,
  }
}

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
  const starting = startChannelSession(
    optionsOn(new SessionIdentity(SESSION, "/tmp"), directory, {
      connection: nats,
      notifier,
      heartbeatMs: 25,
      client: {
        ...registry.client,
        setRole,
        getRole: async (role) => ({ role, holder: SESSION, last_seen: 1, state: "live" }),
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

const DIRECT = legacyAgentSubject(SESSION)
const WIDE = `${TEAM}.>`

function followingSession(optionsOn: OptionsOn) {
  const directory = scratchState()
  const { client, register, listed } = listener()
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
          delivered(nats, notifier, { session: SESSION, topic: TEAM, seq, at: Date.now() }),
        personRemoves: async (seq, topics) => {
          const reply = `_INBOX.removal.${seq}`
          const by = { kind: "user", id: "alice" }
          nats.emitRelay(SESSION, {
            subject: DIRECT,
            seq,
            raw: JSON.stringify({
              event_id: `evt-removal-${seq}`,
              source: "dispatch",
              topic: DIRECT,
              issued_at: Date.now(),
              payload_summary: "subscription removed",
              payload: JSON.stringify({
                issue_key: "DSP-1",
                type: "subscription.removed",
                actor: by,
                payload: { session_id: SESSION, by, topics },
              }),
            }),
            reply,
            storedAt: new Date().toISOString(),
          })
          expect(await nats.settled(reply)).toBe("done")
          await waitFor(
            async () => !topics.some((topic) => listed(SESSION).includes(topic)),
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
    listed: () => listed(SESSION),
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

test("without records, a topic's own name holds while the process runs, and no file keeps it", async () => {
  const { directory, listed, released, run } = followingSession(optionsWithoutRecords)
  await run(async ({ session, post }) => {
    await session.follow([TEAM, WIDE])
    expect(await session.unfollow([WIDE])).toEqual({ removed: [WIDE], kept: [] })
    expect(listed()).toEqual([DIRECT, TEAM])
    expect(await post(4)).toEqual({ answer: "done", shown: 1 })
    await session.follow([WIDE])
  })
  expect(await readFile(replayStateFile(directory, SESSION), "utf8")).not.toContain('"asked"')
  await run(async ({ session }) => {
    expect(await session.unfollow([WIDE])).toEqual({ removed: [TEAM, WIDE], kept: [] })
  })
  expect(released).toEqual([[WIDE], [TEAM, WIDE]])
})

test.each([
  ["the wide form alone leaves a topic that was asked for", [TEAM, WIDE], [WIDE], [TEAM], [WIDE]],
  ["the wide form alone takes a topic that was not asked for", [WIDE], [WIDE], [], [TEAM, WIDE]],
  ["the topic alone leaves its wide form", [TEAM, WIDE], [TEAM], [WIDE], [TEAM, WIDE]],
  ["both leaves neither", [TEAM, WIDE], [TEAM, WIDE], [], [TEAM, WIDE]],
] as const)(
  "a person's removal of %s, also for the names after a restart",
  async (_, asked, named, left, endedNext) => {
    const { listed, run } = followingSession(sessionOptions)
    await run(async ({ session, personRemoves, post }) => {
      await session.follow(asked)
      await personRemoves(4, named)
      expect(session.topics()).toEqual([DIRECT, ...left])
      expect(listed()).toEqual([DIRECT, ...left])
      expect(await post(5)).toEqual({ answer: "done", shown: left.length })
    })
    await run(async ({ session }) => {
      await session.follow([WIDE])
      expect(await session.unfollow([WIDE])).toEqual({ removed: [...endedNext], kept: [] })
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
