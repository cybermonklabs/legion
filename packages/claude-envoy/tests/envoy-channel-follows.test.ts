import { expect, test } from "bun:test"
import { legacyAgentSubject } from "@legion/contracts"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import { executeEnvoyTool, startChannelSession } from "../src/envoy-channel-server"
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
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push({ sessionID: input.sessionID, topics: [...input.topics] })
      for (const topic of input.topics) row(input.sessionID).add(topic)
      return { ...noInterest(input.sessionID), topics: [...row(input.sessionID)] }
    },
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
    registrations,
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
      expect(answer).toMatchObject({
        topics: expect.arrayContaining([TEAM]),
        warnings: ['Envoy refused the empty topic ""'],
      })
      expect(registrations.at(-1)?.topics).not.toContain("")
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

test.each(["as a message", "in Dispatch's list at the start"] as const)(
  "an unsubscribe that comes %s ends the follow, is reported once, and holds after a restart",
  async (how) => {
    const topic = "notifications.dispatch.issue.CORE-2.message"
    const request = "dispatch-7"
    const isListed = how !== "as a message"
    const directory = scratchState()
    const { client, registrations } = listener({ [SESSION]: [legacyAgentSubject(SESSION), topic] })
    const reports: string[] = []
    const dispatch = async () =>
      ({
        unsubscribeRequests: async () =>
          isListed && reports.length === 0
            ? [{ event_id: request, topics: [topic], requested_at: new Date().toISOString() }]
            : [],
        reportUnsubscribeRequest: async (_session: string, eventId: string) => {
          reports.push(eventId)
        },
      }) as unknown as DispatchClient
    const open = async (connection: FakeNats) =>
      await startChannelSession(
        sessionOptions(new SessionIdentity(SESSION, "/tmp"), directory, {
          connection,
          notifier: new FakeNotifier(),
          client,
          dispatch,
        }),
      )
    const nats = new FakeNats()
    const session = await open(nats)
    try {
      if (!isListed) {
        expect(registrations.at(-1)?.topics).toContain(topic)
        const by = { kind: "user", id: "alice" }
        nats.emitRelay(SESSION, {
          subject: legacyAgentSubject(SESSION),
          seq: 1,
          raw: JSON.stringify({
            event_id: request,
            source: "dispatch",
            source_event_id: "7",
            topic: legacyAgentSubject(SESSION),
            dedupe_key: request,
            issued_at: Date.now(),
            payload_summary: "CORE-2 subscription removed",
            payload: JSON.stringify({
              issue_key: "CORE-2",
              type: "subscription.removed",
              actor: by,
              payload: { session_id: SESSION, by, topics: [topic] },
            }),
          }),
          reply: "_INBOX.removal",
        })
        expect(await nats.settled("_INBOX.removal")).toBe("done")
      }
      await waitFor(async () => reports.length > 0, "the report")
    } finally {
      await session.shutdown()
    }

    const before = registrations.length
    const next = await open(new FakeNats())
    try {
      expect(registrations.length).toBeGreaterThan(before)
      expect(registrations.at(-1)?.topics).not.toContain(topic)
      expect(reports).toEqual([request])
    } finally {
      await next.shutdown()
    }
  },
)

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
