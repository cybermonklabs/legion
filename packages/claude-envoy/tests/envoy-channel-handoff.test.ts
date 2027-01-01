import { expect, spyOn, test } from "bun:test"
import { mkdir, readdir, readFile, stat, utimes, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import type { EnvoyClient } from "@legion/envoy-client/transport"
import { settled as waitSettled } from "@legion/test-fixtures/wait"
import { claudeHostRecordsFile } from "../src/claude-session"
import {
  type ChannelNotifier,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { replayStateFile } from "../src/replay-state"
import {
  pruneStaleSessionRoles,
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  readChosenTitleSync,
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeChosenTitle,
} from "../src/session-state"
import { sessionTitle } from "../src/session-title"
import {
  deliveryRaw,
  directSubject,
  FakeNats,
  FakeNotifier,
  noInterest,
  observedClient,
  optionsWithoutRecords,
  recordingClient,
  sessionOptions,
  settled,
  testOnBothPaths,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { runHook } from "./transcript-sources-harness"

isolatePaneEnvironment()

const scratchState = useScratchState()

test("follows the session id its Claude process hands off: new subject first, the old one dropped before re-registering, then role transfer", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const identity = new SessionIdentity("ses_old", "/tmp")
  const oldRoleFile = roleStateFile(stateDirectory, "ses_old")
  await mkdir(dirname(oldRoleFile), { recursive: true })
  await writeFile(oldRoleFile, JSON.stringify({ session_id: "ses_old", role: "reviewer" }))
  const handoff = sessionHandoffFile(stateDirectory, 777)
  await writeSessionHandoff(handoff, "ses_old")
  const newRegistrationTopics: Array<readonly string[]> = []
  const client = recordingClient(calls, {
    subscribe: async (input) => {
      calls.push(`subscribe ${input.sessionID} [${input.capabilities?.join(",") ?? ""}]`)
      if (input.sessionID === "ses_new") newRegistrationTopics.push(input.topics)
      return noInterest()
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, {
    connection: nats,
    client,
    heartbeatMs: 25,
    handoffPid: 777,
  })
  const session = await startChannelSession(options)

  try {
    calls.length = 0
    await writeSessionHandoff(handoff, "ses_new")
    const newRoleFile = roleStateFile(stateDirectory, "ses_new")
    const expectedRole = `${JSON.stringify({
      session_id: "ses_new",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })}\n`
    await waitFor(
      async () =>
        newRegistrationTopics.length >= 2 &&
        (await readFile(newRoleFile, "utf8").catch(() => undefined)) === expectedRole,
      `a second registration of ses_new and ${expectedRole.trim()} in ${newRoleFile}`,
    )

    const reregister = "subscribe ses_new [aside,steer]"
    const handoffCalls = calls.filter(
      (call) => call !== "subscribe ses_old [aside,steer]" && call !== "getInterest",
    )
    expect(handoffCalls.slice(0, 6)).toEqual([
      "unregister ses_old",
      "nats.unsubscribe notifications.envoy.deliver.ses_old",
      "nats.subscribe notifications.envoy.deliver.ses_new",
      reregister,
      "setRole ses_new reviewer soft previous=ses_old",
      reregister,
    ])
    expect(newRegistrationTopics.flat()).not.toContain("notifications.agent.ses_old")
    expect(handoffCalls.slice(6).filter((call) => call !== reregister)).toEqual([])
    expect(identity.id).toBe("ses_new")
    expect(
      await executeEnvoyTool(
        {
          identity,
          client: client as unknown as EnvoyClient,
          session,
          clientInstanceID: options.clientInstanceID,
        },
        "envoy_whoami",
        {},
      ),
    ).toMatchObject({ session_id: "ses_new" })

    expect(await readdir(join(stateDirectory, "roles"))).toEqual(["ses_new.json"])

    calls.length = 0
    await session.shutdown()
    expect(calls.filter((call) => call !== reregister)).toEqual([
      "nats.unsubscribe notifications.envoy.deliver.ses_new",
      "unregister ses_new",
    ])
    expect(calls.at(-1)).toBe("unregister ses_new")
    expect(await readdir(join(stateDirectory, "sessions"))).toEqual(["777"])
  } finally {
    await session.shutdown()
  }
})

test("a /clear of a session without host records leaves behind the topics that the earlier session followed", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 779)
  await writeSessionHandoff(handoff, "ses_old")
  const topic = "notifications.dispatch.issue.DSP-9"
  const registered: Record<string, (readonly string[])[]> = {}
  const client = recordingClient([], {
    subscribe: async ({ sessionID, topics }) => {
      registered[sessionID] = [...(registered[sessionID] ?? []), topics]
      return noInterest(sessionID)
    },
  })
  const session = await startChannelSession(
    optionsWithoutRecords(identity, stateDirectory, { client, heartbeatMs: 25, handoffPid: 779 }),
  )

  try {
    await session.follow([topic])
    expect(registered["ses_old"]?.flat()).toContain(topic)

    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => (registered["ses_new"]?.length ?? 0) >= 2,
      "two registrations of ses_new",
    )
    expect(registered["ses_new"]?.flat()).not.toContain(topic)

    await session.follow([topic])
    expect(registered["ses_new"]?.flat()).toContain(topic)
  } finally {
    await session.shutdown()
  }
})

const startsSession = (
  stateDirectory: string,
  id: string,
  source: "clear" | "fork" | "resume",
): Promise<void> =>
  runHook(
    ["session-hook.ts", "open-asks"],
    { cwd: stateDirectory, hook_event_name: "SessionStart", session_id: id, source },
    { CLAUDE_PLUGIN_DATA: stateDirectory, HOME: stateDirectory },
  )

testOnBothPaths("a fork keeps the followed topics and a /clear drops them", async (optionsOn) => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, process.pid)
  await writeSessionHandoff(handoff, "ses_old")
  const ended = "notifications.dispatch.issue.DSP-8"
  const kept = "notifications.dispatch.issue.DSP-9"
  const savedBy = async (sessionID: string): Promise<string> => {
    const files = [claudeHostRecordsFile, replayStateFile].map((file) =>
      file(stateDirectory, sessionID),
    )
    return (await Promise.all(files.map((file) => readFile(file, "utf8").catch(() => "")))).join("")
  }
  const registrations: {
    readonly id: string
    readonly topics: readonly string[]
    readonly saved: string
  }[] = []
  const client = recordingClient([], {
    subscribe: async ({ sessionID, topics }) => {
      registrations.push({ id: sessionID, topics, saved: await savedBy(sessionID) })
      return noInterest(sessionID)
    },
  })
  const session = await startChannelSession(
    optionsOn(identity, stateDirectory, { client, heartbeatMs: 25, handoffPid: process.pid }),
  )
  const registeredAs = async (id: string, source: "clear" | "fork" | "resume") => {
    const before = registrations.length
    await startsSession(stateDirectory, id, source)
    const after = () => registrations.slice(before).filter((one) => one.id === id)
    await waitFor(async () => after().length >= 2, `two registrations of ${id}`)
    return after()
  }

  try {
    await session.follow([ended, kept])
    await session.unfollow([ended])

    const fork = await registeredAs("ses_fork", "fork")
    expect(fork[0]?.topics).toContain(kept)
    expect(fork[0]?.saved).toContain(kept)
    expect(fork.flatMap((one) => one.topics)).not.toContain(ended)

    const cleared = (await registeredAs("ses_cleared", "clear")).flatMap((one) => one.topics)
    expect(cleared).not.toContain(kept)
    expect(cleared).not.toContain(ended)

    const resumed = (await registeredAs("ses_fork", "resume")).flatMap((one) => one.topics)
    expect(resumed).toContain(kept)
    expect(resumed).not.toContain(ended)
  } finally {
    await session.shutdown()
  }
})

test("posts on a topic that two sessions of one process follow show once in each, across a fork, a /clear and a /resume", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_first", "/tmp")
  await writeSessionHandoff(sessionHandoffFile(stateDirectory, process.pid), "ses_first")
  const ended = "notifications.dispatch.issue.DSP-8"
  const kept = "notifications.dispatch.issue.DSP-9"
  const nats = new FakeNats()
  const registrations: { readonly id: string; readonly topics: readonly string[] }[] = []
  const shown: { readonly id: string; readonly content: string }[] = []
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client: recordingClient([], {
        subscribe: async ({ sessionID, topics }) => {
          registrations.push({ id: sessionID, topics })
          return noInterest(sessionID)
        },
      }),
      connection: nats,
      handoffPid: process.pid,
      heartbeatMs: 25,
      notifier: {
        async notification({ content }) {
          shown.push({ id: identity.id, content })
        },
      },
    }),
  )
  const topicsAfter = async (id: string, source: "clear" | "fork" | "resume") => {
    const before = registrations.length
    await startsSession(stateDirectory, id, source)
    const after = () => registrations.slice(before).filter((one) => one.id === id)
    await waitFor(
      async () => after().length >= 2 && nats.subscriptions.has(deliverSubject(id)),
      `the relay of ${id} and two registrations`,
    )
    return after().flatMap(({ topics }) => topics)
  }
  const posts: { readonly words: string; readonly storedAt: string }[] = []
  const post = (words: string): void => {
    posts.push({ words, storedAt: new Date().toISOString() })
  }
  let relayed = 0
  const receives = async (id: string, seq: number, delivered = 1): Promise<void> => {
    const stored = posts[seq - 1]
    if (stored === undefined) throw new Error(`no post ${seq} was made`)
    relayed += 1
    const reply = `_INBOX.posts.${relayed}`
    const raw = JSON.stringify({
      ...JSON.parse(deliveryRaw),
      event_id: `evt-post-${seq}`,
      dedupe_key: `delivery-post-${seq}`,
      topic: kept,
      payload_summary: stored.words,
    })
    const { storedAt } = stored
    nats.emitRelay(id, { subject: kept, seq, raw, reply, delivered, storedAt })
    expect(await nats.settled(reply)).toBe("done")
  }
  const timesShownIn = (id: string): readonly number[] =>
    posts.map(
      ({ words }) => shown.filter((one) => one.id === id && one.content.includes(words)).length,
    )

  try {
    await session.follow([ended, kept])
    await session.unfollow([ended])

    expect(await topicsAfter("ses_fork", "fork")).toContain(kept)
    post("the first post")
    await receives("ses_fork", 1)
    expect(await topicsAfter("ses_cleared", "clear")).not.toContain(kept)
    post("the second post")
    await topicsAfter("ses_fork", "resume")
    await receives("ses_fork", 2)
    post("the third post")
    await receives("ses_fork", 3)
    expect(timesShownIn("ses_fork")).toEqual([1, 1, 1])

    const topics = await topicsAfter("ses_first", "resume")
    expect(topics).toContain(kept)
    expect(topics).not.toContain(ended)
    for (const seq of [1, 2, 3]) await receives("ses_first", seq)
    expect(timesShownIn("ses_first")).toEqual([1, 1, 1])

    for (const seq of [1, 2, 3]) await receives("ses_first", seq, 2)
    expect(timesShownIn("ses_first")).toEqual([1, 1, 1])
    expect(timesShownIn("ses_fork")).toEqual([1, 1, 1])
    expect(timesShownIn("ses_cleared")).toEqual([0, 0, 0])
  } finally {
    await session.shutdown()
  }
})

test("natsCredential follows a /clear: the connection is moved to the new id's token before the new relay subject opens", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 779)
  await writeSessionHandoff(handoff, "ses_old")
  const following = Promise.withResolvers<void>()
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      client: recordingClient(calls),
      heartbeatMs: 25,
      handoffPid: 779,
      followSession: async () => {
        calls.push(`follow ${identity.id}`)
        await following.promise
      },
    }),
  )
  try {
    calls.length = 0
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(async () => calls.includes("follow ses_new"), "the credential move to begin")
    await settled()
    expect(nats.subscriptions.has("notifications.envoy.deliver.ses_old")).toBe(false)
    expect(nats.subscriptions.has("notifications.envoy.deliver.ses_new")).toBe(false)
    following.resolve()
    await waitFor(
      async () => calls.includes("nats.subscribe notifications.envoy.deliver.ses_new"),
      "the new id's relay subscription",
    )
    const moved = calls.filter((call) => call.startsWith("nats.") || call.startsWith("follow "))
    expect(moved.slice(0, 3)).toEqual([
      "nats.unsubscribe notifications.envoy.deliver.ses_old",
      "follow ses_new",
      "nats.subscribe notifications.envoy.deliver.ses_new",
    ])
  } finally {
    following.resolve()
    await session.shutdown()
  }
})

test("a /clear retries a failed credential move before opening the new relay", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const notifier = new FakeNotifier()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 780)
  await writeSessionHandoff(handoff, "ses_old")
  const refused: string[] = []
  let brokerAvailable = false
  let admitted = "ses_old"
  let attempts = 0
  const subscribe = nats.subscribe.bind(nats)
  const subscribing = spyOn(nats, "subscribe").mockImplementation((subject) => {
    const subscription = subscribe(subject)
    if (subject !== `notifications.envoy.deliver.${admitted}`) {
      refused.push(subject)
      subscription.unsubscribe()
    }
    return subscription
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      notifier,
      client: recordingClient(calls),
      heartbeatMs: 25,
      handoffPid: 780,
      followSession: async () => {
        attempts += 1
        if (!brokerAvailable) throw new Error("broker unavailable")
        admitted = identity.id
      },
    }),
  )
  try {
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => attempts >= 2 || refused.length > 0,
      "a failed credential move to retry without subscribing as the old user",
    )
    expect(refused).toEqual([])
    expect(nats.subscriptions.has("notifications.envoy.deliver.ses_new")).toBe(false)

    brokerAvailable = true
    await waitFor(
      async () => nats.subscriptions.has("notifications.envoy.deliver.ses_new"),
      "the new relay to open once its credential is admitted",
    )
    nats.emitRelay("ses_new", {
      subject: "notifications.agent.ses_new",
      seq: 1,
      raw: deliveryRaw.replace(directSubject, "notifications.agent.ses_new"),
      reply: "_INBOX.handoff-recovered",
    })
    await waitFor(
      async () => nats.repliesOn("_INBOX.handoff-recovered").includes("done"),
      "the handed-off session to receive and acknowledge its message",
    )
    expect(notifier.notifications).toHaveLength(1)
    expect(calls.filter((call) => call === "unregister ses_old")).toHaveLength(1)
    expect(refused).toEqual([])
  } finally {
    subscribing.mockRestore()
    await session.shutdown()
  }
})

test("registers the session's title, and a handoff re-registers under the new id's title", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 778)
  await writeSessionHandoff(handoff, "ses_old")
  const titles: string[] = []
  const stamped: string[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      titles.push(`${input.sessionID} ${input.title}`)
      return noInterest()
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client,
      heartbeatMs: 25,
      handoffPid: 778,
      title: (sessionId) => `legion ${sessionId}`,
      stampTitle: (sessionId, title) => stamped.push(`${sessionId} ${title}`),
    }),
  )

  try {
    expect(titles[0]).toBe("ses_old legion ses_old")
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => titles.some((title) => title.startsWith("ses_new ")),
      "a registration of ses_new",
    )
    await waitFor(
      async () => titles.filter((title) => title.startsWith("ses_new ")).length >= 3,
      "three registrations of ses_new",
    )
    expect(new Set(titles)).toEqual(new Set(["ses_old legion ses_old", "ses_new legion ses_new"]))
    expect(stamped).toEqual(["ses_old legion ses_old", "ses_new legion ses_new"])
  } finally {
    await session.shutdown()
  }
})

test("a name chosen after the server started is what the next registration and stamp carry", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_one", "/tmp")
  const titles: string[] = []
  const stamped: string[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      titles.push(input.title ?? "")
      return noInterest()
    },
  })
  const title = await sessionTitle({}, "/work/legion", {
    chosen: (sessionId) => readChosenTitleSync(sessionTitleFile(stateDirectory, sessionId)),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client,
      heartbeatMs: 25,
      title,
      stampTitle: (sessionId, value) => stamped.push(`${sessionId} ${value}`),
    }),
  )

  try {
    expect(titles[0]).toBe("legion ses_one")
    await writeChosenTitle(sessionTitleFile(stateDirectory, "ses_one"), "review the listener")
    await waitFor(
      async () => titles.includes("review the listener"),
      "a registration carrying the chosen name",
    )
    expect(stamped).toEqual(["ses_one legion ses_one", "ses_one review the listener"])
  } finally {
    await session.shutdown()
  }
})

test("two channel servers under different Claude processes rebind independently", async () => {
  const stateDirectory = scratchState()
  const callsA: string[] = []
  const callsB: string[] = []
  const identityA = new SessionIdentity("ses_a", "/tmp")
  const identityB = new SessionIdentity("ses_b", "/tmp")
  await writeSessionHandoff(sessionHandoffFile(stateDirectory, 1001), "ses_a")
  await writeSessionHandoff(sessionHandoffFile(stateDirectory, 1002), "ses_b")
  const rebound = Promise.withResolvers<void>()
  const serverA = await startChannelSession(
    sessionOptions(identityA, stateDirectory, {
      connection: new FakeNats(callsA),
      client: recordingClient(callsA, {
        unregisterSession: async ({ sessionID }) => {
          callsA.push(`unregister ${sessionID}`)
          rebound.resolve()
        },
      }),
      heartbeatMs: 25,
      handoffPid: 1001,
    }),
  )
  let heartbeatsB = 0
  let afterRebind: PromiseWithResolvers<void> | undefined
  const serverB = await startChannelSession(
    sessionOptions(identityB, stateDirectory, {
      connection: new FakeNats(callsB),
      client: recordingClient(callsB, {
        subscribe: async (input) => {
          callsB.push(`subscribe ${input.sessionID}`)
          heartbeatsB += 1
          afterRebind?.resolve()
          return noInterest()
        },
      }),
      heartbeatMs: 25,
      handoffPid: 1002,
    }),
  )

  try {
    callsA.length = 0
    callsB.length = 0
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, 1001), "ses_a2")
    await waitSettled("server A deregistering its old id", rebound.promise)
    afterRebind = Promise.withResolvers<void>()
    await waitSettled("server B's heartbeat after A rebound", afterRebind.promise)

    expect(identityA.id).toBe("ses_a2")
    expect(identityB.id).toBe("ses_b")
    expect(callsA).toContain("unregister ses_a")
    expect(heartbeatsB).toBeGreaterThan(0)
    expect(callsB.filter((call) => call !== "subscribe ses_b" && call !== "getInterest")).toEqual(
      [],
    )
  } finally {
    await serverA.shutdown()
    await serverB.shutdown()
  }
})

test("a heartbeat tick that outlives the interval is never overlapped by the next one", async () => {
  const clock = manualClock({ start: 0 })
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const events: string[] = []
  const release = Promise.withResolvers<void>()
  const reconciled = Promise.withResolvers<void>()
  let registrations = 0
  const client = recordingClient([], {
    subscribe: async () => {
      registrations += 1
      events.push(`start ${registrations}`)
      if (registrations === 2) await release.promise
      events.push(`end ${registrations}`)
      return noInterest()
    },
    getInterest: async (sessionID) => {
      if (registrations >= 2) reconciled.resolve()
      return noInterest(sessionID)
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25, heartbeatClock: clock }),
  )

  try {
    await clock.advance(25)
    await waitFor(async () => registrations === 2, "the first heartbeat tick to begin")
    await clock.advance(clock.now() + 100)
    expect(events).toEqual(["start 1", "end 1", "start 2"])

    release.resolve()
    await waitSettled("the released heartbeat to reconcile interests", reconciled.promise)
    await clock.advance(149)
    expect(events).toEqual(["start 1", "end 1", "start 2", "end 2"])

    await clock.advance(150)
    await waitFor(async () => registrations === 3, "the heartbeat to resume after the slow tick")
    expect(events.slice(0, 5)).toEqual(["start 1", "end 1", "start 2", "end 2", "start 3"])
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

test("a follow made while a handoff deregisters the old id registers nothing more under the old id", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 778)
  await writeSessionHandoff(handoff, "ses_old")
  const unregistering = Promise.withResolvers<void>()
  let unregisterStarted = false
  const client = recordingClient(calls, {
    unregisterSession: async ({ sessionID }) => {
      calls.push(`unregister ${sessionID}`)
      if (sessionID !== "ses_old") return
      unregisterStarted = true
      await unregistering.promise
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25, handoffPid: 778 }),
  )

  try {
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(async () => unregisterStarted, "the handoff to start deregistering ses_old")
    const following = session.follow(["notifications.dispatch.issue.DSP-9"])
    await settled()
    unregistering.resolve()
    await following
    const afterUnregister = calls.slice(calls.indexOf("unregister ses_old") + 1)
    expect(afterUnregister.filter((call) => call.startsWith("subscribe ses_old"))).toEqual([])
    expect(identity.id).toBe("ses_new")
  } finally {
    unregistering.resolve()
    await session.shutdown()
  }
})

test("the DELETE of the id a /clear handoff leaves keeps its retry, unlike the shutdown's", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 780)
  await writeSessionHandoff(handoff, "ses_old")
  const deletes: { readonly sessionID: string; readonly timeoutMs: number | undefined }[] = []
  const client = recordingClient([], {
    unregisterSession: async ({ sessionID, timeoutMs }) => {
      deletes.push({ sessionID, timeoutMs })
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25, handoffPid: 780 }),
  )
  try {
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => deletes.some((one) => one.sessionID === "ses_old"),
      "the handoff to deregister ses_old",
    )
    expect(deletes.filter((one) => one.sessionID === "ses_old")).toEqual([
      { sessionID: "ses_old", timeoutMs: undefined },
    ])
  } finally {
    await session.shutdown(async () => false)
  }
})

// If this test fails because it is brittle, delete it.
test("a delivery still in flight on the old subject does not hold back registration under the new id", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const gate = Promise.withResolvers<void>()
  let notified = false
  const notifier: ChannelNotifier = {
    notification: async () => {
      notified = true
      await gate.promise
    },
  }
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 779)
  await writeSessionHandoff(handoff, "ses_old")
  const client = recordingClient(calls, {
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      notifier,
      client,
      heartbeatMs: 25,
      handoffPid: 779,
    }),
  )

  try {
    nats.emitRelay("ses_old", {
      subject: "notifications.agent.ses_old",
      seq: 1,
      raw: deliveryRaw.replace(directSubject, "notifications.agent.ses_old"),
      reply: "_INBOX.in-flight",
    })
    await waitFor(async () => notified, "the delivery on the old subject to reach the notifier")
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => calls.includes("subscribe ses_new [aside,steer]"),
      "a registration under ses_new while the old subject's delivery is still in flight",
    )
  } finally {
    gate.resolve()
    await session.shutdown()
  }
})

test("a handoff whose first registration under the new id fails takes the role back on a later heartbeat", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const identity = new SessionIdentity("ses_old", "/tmp")
  const oldRoleFile = roleStateFile(stateDirectory, "ses_old")
  await mkdir(dirname(oldRoleFile), { recursive: true })
  await writeFile(oldRoleFile, JSON.stringify({ session_id: "ses_old", role: "reviewer" }))
  const handoff = sessionHandoffFile(stateDirectory, 780)
  await writeSessionHandoff(handoff, "ses_old")
  let listenerDown = false
  const client = recordingClient(calls, {
    subscribe: async (input) => {
      if (input.sessionID === "ses_new" && listenerDown) {
        listenerDown = false
        throw new Error("listener unavailable")
      }
      calls.push(`subscribe ${input.sessionID} [${input.capabilities?.join(",") ?? ""}]`)
      return noInterest()
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, {
    client,
    heartbeatMs: 25,
    handoffPid: 780,
  })
  const session = await startChannelSession(options)

  try {
    listenerDown = true
    await writeSessionHandoff(handoff, "ses_new")
    const newRoleFile = roleStateFile(stateDirectory, "ses_new")
    const expectedRole = `${JSON.stringify({
      session_id: "ses_new",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })}\n`
    await waitFor(
      async () => (await readFile(newRoleFile, "utf8").catch(() => undefined)) === expectedRole,
      `${expectedRole.trim()} in ${newRoleFile}`,
    )
    expect(calls).toContain("setRole ses_new reviewer soft previous=ses_old")
    expect(await readdir(join(stateDirectory, "roles"))).toEqual(["ses_new.json"])
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("adopts a handed-off session id when the hook writes it, without waiting for a heartbeat", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 781)
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client: recordingClient(calls),
      heartbeatMs: 60_000,
      handoffPid: 781,
    }),
  )

  try {
    await waitFor(
      async () => calls.filter((call) => call === "subscribe ses_old [aside,steer]").length >= 2,
      "the startup registration and the startup tick",
    )
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(async () => identity.id === "ses_new", "identity to follow the handoff file")
  } finally {
    await session.shutdown()
  }
})

test("a handoff stuck on a stalled NATS flush gives up, so shutdown still deregisters", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 782)
  await writeSessionHandoff(handoff, "ses_old")
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      client: recordingClient(calls),
      heartbeatMs: 25,
      handoffPid: 782,
      handoffFlushTimeoutMs: 50,
    }),
  )

  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  try {
    nats.stallFlush = true
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => written.some((line) => line.includes("flushing NATS timed out")),
      "the handoff to give up on the stalled flush",
    )
    calls.length = 0
    await session.shutdown()
    expect(calls).toContain("unregister ses_old")
    expect(identity.id).toBe("ses_old")
  } finally {
    stderr.mockRestore()
    await session.shutdown()
  }
})

test("a handoff that fails before the id switch leaves the new subject out of registrations under the old id", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 783)
  await writeSessionHandoff(handoff, "ses_old")
  const oldRegistrationTopics: Array<readonly string[]> = []
  let refusedDeregistrations = 0
  const client = recordingClient(calls, {
    subscribe: async (input) => {
      if (input.sessionID === "ses_old") oldRegistrationTopics.push(input.topics)
      return noInterest()
    },
    unregisterSession: async ({ sessionID }) => {
      if (sessionID !== "ses_old") return
      refusedDeregistrations += 1
      throw new Error("listener unavailable")
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 25,
      handoffPid: 783,
    }),
  )

  try {
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(async () => refusedDeregistrations >= 2, "two failed handoff attempts")
    await session.follow(["notifications.dispatch.issue.DSP-9"])
    expect(identity.id).toBe("ses_old")
    expect(oldRegistrationTopics.flat()).not.toContain("notifications.agent.ses_new")
  } finally {
    await session.shutdown()
  }
})

test("two handoffs before a registration succeeds move the role from the first id", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const identity = new SessionIdentity("ses_a", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_a")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_a", role: "reviewer" }))
  const handoff = sessionHandoffFile(stateDirectory, 784)
  await writeSessionHandoff(handoff, "ses_a")
  let refusedB = false
  const client = recordingClient(calls, {
    subscribe: async (input) => {
      if (input.sessionID === "ses_b") {
        refusedB = true
        throw new Error("listener unavailable")
      }
      calls.push(`subscribe ${input.sessionID} [${input.capabilities?.join(",") ?? ""}]`)
      return noInterest()
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, {
    client,
    heartbeatMs: 25,
    handoffPid: 784,
  })
  const session = await startChannelSession(options)

  try {
    await writeSessionHandoff(handoff, "ses_b")
    await waitFor(async () => refusedB, "a failed registration under ses_b")
    await writeSessionHandoff(handoff, "ses_c")
    const cRoleFile = roleStateFile(stateDirectory, "ses_c")
    const expectedRole = `${JSON.stringify({
      session_id: "ses_c",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })}\n`
    await waitFor(
      async () => (await readFile(cRoleFile, "utf8").catch(() => undefined)) === expectedRole,
      `${expectedRole.trim()} in ${cRoleFile}`,
    )
    expect(calls).toContain("setRole ses_c reviewer soft previous=ses_a")
    expect(await readdir(join(stateDirectory, "roles"))).toEqual(["ses_c.json"])
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("a role claim that fails at startup still starts the session, and the next heartbeat takes the role back", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  let holder = ""
  let claims = 0
  const observed = observedClient(
    recordingClient([], {
      setRole: async (input) => {
        claims += 1
        if (claims <= 2) throw new Error("listener unavailable")
        holder = input.sessionID
        return { claimed: true, interest: noInterest(), warnings: [] }
      },
      getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
    }),
  )
  const state = (): string => `holder now "${holder}"; ${observed.describe()}`
  const options = sessionOptions(identity, stateDirectory, {
    client: observed.client,
    heartbeatMs: 25,
  })
  const session = await startChannelSession(options)

  try {
    expect(holder).toBe("")
    await waitFor(
      async () =>
        holder === "ses_claude" &&
        (await readPersistedRole(roleFile))?.client_instance_id !== undefined,
      "the listener naming ses_claude holder and the record rewritten",
      state,
    )
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })
    holder = "ses_lost"
    await waitFor(
      async () => holder === "ses_claude",
      "the heartbeat reclaiming the held role",
      state,
    )
  } finally {
    await session.shutdown()
  }
})

test("a heartbeat that confirms this session as holder refreshes the role record the age sweep reads", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const options = sessionOptions(identity, stateDirectory, {
    client: recordingClient([], {
      getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
    }),
    heartbeatMs: 25,
  })
  const session = await startChannelSession(options)

  try {
    const past = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(roleFile, past, past)
    await waitFor(
      async () => (await stat(roleFile)).mtimeMs > Date.now() - STATE_FILE_MAX_AGE_MS,
      `a heartbeat rewriting ${roleFile}`,
    )
    await session.shutdown()
    await pruneStaleSessionRoles(stateDirectory, "ses_other")

    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })
  } finally {
    await session.shutdown()
  }
})

test("a heartbeat the chain holds while shutdown begins writes no role once it is let go", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const release = Promise.withResolvers<void>()
  let holdRegistration = false
  let registrationHeld = false
  let shutdownBegun = false
  const roleCallsAfterShutdown: string[] = []
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client: recordingClient([], {
        subscribe: async (input) => {
          if (holdRegistration) {
            registrationHeld = true
            await release.promise
          }
          return noInterest(input.sessionID)
        },
        getRole: async (role) => {
          if (shutdownBegun) roleCallsAfterShutdown.push(`getRole ${role}`)
          return { role, holder: identity.id, last_seen: 1, state: "live" }
        },
        setRole: async (input) => {
          if (shutdownBegun) roleCallsAfterShutdown.push(`setRole ${input.role}`)
          return { claimed: true, interest: noInterest(), warnings: [] }
        },
      }),
      heartbeatMs: 20,
    }),
  )

  try {
    holdRegistration = true
    await waitFor(async () => registrationHeld, "a heartbeat held inside its registration")
    holdRegistration = false
    shutdownBegun = true
    const shuttingDown = session.shutdown()
    await waitFor(async () => session.topics().length === 0, "the forwarder to close")
    release.resolve()
    await shuttingDown
    await settled()
    expect(roleCallsAfterShutdown).toEqual([])
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

test("a record already past the sweep's age survives a startup whose claim was refused, and the heartbeat restores it", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const past = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
  await utimes(roleFile, past, past)
  let holder = ""
  let claims = 0
  const client = recordingClient([], {
    setRole: async (input) => {
      claims += 1
      if (claims === 1) throw new Error("listener unavailable")
      holder = input.sessionID
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25 })
  const session = await startChannelSession(options)

  try {
    await waitFor(
      async () =>
        holder === "ses_claude" &&
        (await readPersistedRole(roleFile))?.client_instance_id !== undefined,
      "the heartbeat reclaiming the role and rewriting its record",
    )
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })
  } finally {
    await session.shutdown()
  }
})

test("a listener answer that is not JSON at startup still starts the session, and a later heartbeat takes the role back", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  let holder = ""
  let claims = 0
  const client = recordingClient([], {
    setRole: async (input) => {
      claims += 1
      if (claims === 1) return JSON.parse("<html><body>502 Bad Gateway</body></html>")
      holder = input.sessionID
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25 })
  const session = await startChannelSession(options)

  try {
    expect(holder).toBe("")
    await waitFor(
      async () =>
        holder === "ses_claude" &&
        (await readPersistedRole(roleFile))?.client_instance_id !== undefined,
      "a heartbeat taking the role back and rewriting its record",
    )
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("a role file whose bytes are not JSON starts the session without the role, and says so naming the file", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, '{"session_id":"ses_claude","ro')
  let holder = ""
  let registrations = 0
  const client = recordingClient([], {
    subscribe: async () => {
      registrations += 1
      return noInterest()
    },
    setRole: async (input) => {
      holder = input.sessionID
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
  })
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })

  try {
    const session = await startChannelSession(
      sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25 }),
    )
    try {
      await waitFor(async () => registrations >= 6, "five heartbeats after startup")
      expect(holder).toBe("")
      expect(written.filter((line) => line.includes(roleFile))).toEqual([
        expect.stringContaining("the session starts without a role"),
      ])
    } finally {
      await session.shutdown()
    }
  } finally {
    stderr.mockRestore()
  }
})

test("a role file that cannot be read does not stop the heartbeat adopting the registered interests", async () => {
  const stateDirectory = scratchState()
  await mkdir(roleStateFile(stateDirectory, "ses_claude"), { recursive: true })
  const alreadyRegistered = "notifications.dispatch.issue.DSP-5"
  const entry = new Set<string>([directSubject, alreadyRegistered])
  let reads = 0
  const client = recordingClient([], {
    subscribe: async (input) => {
      for (const topic of input.topics) entry.add(topic)
      return noInterest()
    },
    unsubscribe: async (input) => {
      for (const topic of input.topics) entry.delete(topic)
    },
    getInterest: async (sessionID) => {
      reads++
      if (reads === 1) throw new Error("listener unavailable")
      return { ...noInterest(), session_id: sessionID, topics: [...entry] }
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      client,
      heartbeatMs: 20,
    }),
  )

  try {
    await waitFor(
      async () => session.topics().includes(alreadyRegistered),
      `the heartbeat adopting ${alreadyRegistered}`,
    )
    expect([...entry].sort()).toEqual([directSubject, alreadyRegistered])
  } finally {
    await session.shutdown()
  }
})
