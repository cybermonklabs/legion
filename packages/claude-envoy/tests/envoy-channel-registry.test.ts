import { afterEach, expect, jest, setSystemTime, spyOn, test } from "bun:test"
import {
  BUS_UNANSWERED_PREFIX,
  canonicalTopic,
  DISPATCH_ISSUE_TOPIC_PREFIX,
  LISTENER_CALL_TIMEOUT_MS,
  legacyDispatchIssueSubject,
  legacyTwin,
  SESSION_HEARTBEAT_MS,
  uncapturedTopicWarning,
} from "@legion/contracts"
import {
  OUTAGE_MS,
  outageRunEnd,
  restoredAfter,
  retryGaps,
  type Sent,
  sentAfterRestored,
  Timeline,
  unresolvedName,
  WITHIN_MS,
} from "@legion/envoy-client/test/registration-outage"
import { createEnvoyClient, EnvoyApiError, type EnvoyClient } from "@legion/envoy-client/transport"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import {
  type ChannelNotification,
  type ChannelSession,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { readReplayState, replayStateFile } from "../src/replay-state"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  deliveryRaw,
  directSubject,
  type FakeClient,
  FakeNats,
  FakeNotifier,
  noInterest,
  recordingClient,
  sessionOptions,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

function relayRemoval(
  nats: FakeNats,
  event: string,
  topics: readonly string[],
  seq = 1,
  storedAt?: string,
  redelivery?: { readonly reply: string; readonly delivered: number },
): void {
  nats.emitRelay("ses_claude", {
    subject: directSubject,
    seq,
    reply: `_INBOX.${event}`,
    ...redelivery,
    ...(storedAt === undefined ? {} : { storedAt }),
    raw: JSON.stringify({
      event_id: event,
      source: "dispatch",
      topic: directSubject,
      issued_at: 1,
      payload_summary: "DSP-3 subscription removed",
      payload: JSON.stringify({
        issue_key: "DSP-3",
        type: "subscription.removed",
        actor: { kind: "user", id: "alice" },
        payload: { session_id: "ses_claude", by: { kind: "user", id: "alice" }, topics },
      }),
    }),
  })
}

const scratchState = useScratchState()
afterEach(() => {
  jest.useRealTimers()
}, 150_000)

test("a shared owner handoff retains the listener route until the thread unloads", async () => {
  const stateDirectory = scratchState()
  const oldConnection = new FakeNats()
  const newConnection = new FakeNats()
  const id = "codex-shared-thread"
  let registeredInstance: string | undefined
  const deletedBy: (string | undefined)[] = []
  const client = recordingClient([], {
    subscribe: async ({ clientInstanceID }) => {
      registeredInstance = clientInstanceID
      return noInterest()
    },
    unregisterSession: async ({ clientInstanceID }) => {
      deletedBy.push(clientInstanceID)
      if (registeredInstance === clientInstanceID) registeredInstance = undefined
    },
  })
  const start = (connection: FakeNats, clientInstanceID: string) =>
    startChannelSession(
      sessionOptions(new SessionIdentity(id, "/tmp"), stateDirectory, {
        client,
        clientInstanceID,
        connection,
      }),
    )

  const owner = await start(oldConnection, "old-owner")
  try {
    expect(registeredInstance).toBe("old-owner")
    await owner.shutdown(async () => true)
    expect(oldConnection.subscriptions.size).toBe(0)
    expect(registeredInstance).toBe("old-owner")
    expect(deletedBy).toEqual([])

    const successor = await start(newConnection, "new-owner")
    try {
      expect(registeredInstance).toBe("new-owner")
      await successor.shutdown(async () => false)
      expect(newConnection.subscriptions.size).toBe(0)
      expect(registeredInstance).toBeUndefined()
      expect(deletedBy).toEqual(["new-owner"])
    } finally {
      await successor.shutdown()
    }
  } finally {
    await owner.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("the shutdown DELETE is one attempt of the listener's timeout, the call's last, so a trade still unanswered cannot hold it past the pane's kill grace", async () => {
  const deletes: (number | undefined)[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection: new FakeNats(),
      client: recordingClient([], {
        unregisterSession: async ({ timeoutMs }) => {
          deletes.push(timeoutMs)
        },
      }),
    }),
  )
  await session.shutdown(async () => false)
  expect(deletes).toEqual([LISTENER_CALL_TIMEOUT_MS])
})

test("drops local topics named by a human Dispatch subscription removal", async () => {
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const stateDirectory = scratchState()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client: recordingClient(calls),
    }),
  )
  const topic = "notifications.dispatch.issue.DSP-3.>"

  try {
    await session.follow([topic])
    relayRemoval(nats, "remove-1", [topic])
    await waitFor(
      async () => !session.topics().includes(topic),
      "the removed topic to leave the session",
    )

    expect(session.topics()).toEqual([directSubject])
    expect(calls.filter((call) => call.startsWith("unsubscribe"))).toEqual([
      "unsubscribe ses_claude notifications.dispatch.issue.DSP-3.>",
    ])
  } finally {
    await session.shutdown()
  }
})

test("a resumed server rebuilds the interests its session id already registered and follow reports them as not fresh", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const subscribes: Array<readonly string[]> = []
  const issueTopic = "notifications.dispatch.issue.DSP-3.>"
  const client = recordingClient([], {
    getInterest: async () => ({
      ...noInterest(),
      topics: [
        directSubject,
        "notifications.dispatch.issue.DSP-3",
        issueTopic,
        "notifications.role.reviewer",
      ],
    }),
    subscribe: async (input) => {
      subscribes.push(input.topics)
      return noInterest()
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
    }),
  )

  try {
    expect(subscribes).toEqual([[directSubject, "notifications.dispatch.issue.DSP-3", issueTopic]])
    expect([...nats.subscriptions.keys()]).toEqual(["notifications.envoy.deliver.ses_claude"])
    expect(await session.follow([issueTopic])).toEqual({ added: [], warnings: [] })
  } finally {
    await session.shutdown()
  }
})

test("a registration in flight when a topic is unsubscribed cannot write it back into the entry", async () => {
  const stateDirectory = scratchState()
  const entry = new Set<string>()
  let held: PromiseWithResolvers<void> | undefined
  let registrationHeld = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      const topics = [...input.topics]
      if (held !== undefined) {
        registrationHeld = true
        await held.promise
      }
      for (const topic of topics) entry.add(topic)
      return noInterest()
    },
    unsubscribe: async (input) => {
      for (const topic of input.topics) entry.delete(topic)
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, { client }),
  )
  const dropped = "notifications.dispatch.issue.DSP-1"
  const kept = "notifications.dispatch.issue.DSP-9"

  try {
    await session.follow([dropped])
    expect(entry.has(dropped)).toBe(true)
    const release = Promise.withResolvers<void>()
    held = release
    const following = session.follow([kept])
    await waitFor(async () => registrationHeld, "the registration to reach the listener")
    held = undefined
    const unfollowing = session.unfollow([dropped])
    await settled()
    release.resolve()
    expect(await unfollowing).toEqual({ removed: [dropped] })
    await following
    expect([...entry].sort()).toEqual([directSubject, kept])
  } finally {
    await session.shutdown()
  }
})

test("a registration in flight when Dispatch removes a subscription cannot write the topic back", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const entry = new Set<string>()
  let held: PromiseWithResolvers<void> | undefined
  let registrationHeld = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      const topics = [...input.topics]
      if (held !== undefined) {
        registrationHeld = true
        await held.promise
      }
      for (const topic of topics) entry.add(topic)
      return noInterest()
    },
    unsubscribe: async (input) => {
      for (const topic of input.topics) entry.delete(topic)
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
    }),
  )
  const removed = "notifications.dispatch.issue.DSP-3"
  const kept = "notifications.dispatch.issue.DSP-9"

  try {
    await session.follow([removed])
    const release = Promise.withResolvers<void>()
    held = release
    const following = session.follow([kept])
    await waitFor(async () => registrationHeld, "the registration to reach the listener")
    held = undefined
    entry.delete(removed)
    relayRemoval(nats, "remove-2", [removed])
    await waitFor(async () => !session.topics().includes(removed), "the removal to be taken")
    release.resolve()
    await following
    await waitFor(async () => !entry.has(removed), `${removed} to stay out of the entry`)
    expect([...entry].sort()).toEqual([directSubject, kept])
  } finally {
    await session.shutdown()
  }
})

test("a registry removal that fails is reconciled by the next heartbeat, without stripping a topic re-followed since", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const entry = new Set<string>([directSubject])
  let failNextUnsubscribe = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      for (const topic of input.topics) entry.add(topic)
      return noInterest()
    },
    unsubscribe: async (input) => {
      if (failNextUnsubscribe) {
        failNextUnsubscribe = false
        throw new Error("registry unavailable")
      }
      for (const topic of input.topics) entry.delete(topic)
    },
    getInterest: async (sessionID) => ({
      ...noInterest(),
      session_id: sessionID,
      topics: [...entry],
    }),
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 20,
    }),
  )
  const staysRemoved = "notifications.dispatch.issue.DSP-3"
  const reFollowed = "notifications.dispatch.issue.DSP-9"

  try {
    await session.follow([staysRemoved, reFollowed])
    failNextUnsubscribe = true
    relayRemoval(nats, "remove-reconcile", [staysRemoved, reFollowed])
    await waitFor(async () => !failNextUnsubscribe, "the removal's own registry write to fail once")
    await session.follow([reFollowed])
    await waitFor(
      async () => !entry.has(staysRemoved),
      "the heartbeat to reconcile the stale entry",
    )
    expect([...entry].sort()).toEqual([directSubject, reFollowed])
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("a removal's registry write the listener's message bus did not answer is reported as that outage, and any other failure as not dropped", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const outage = `${BUS_UNANSWERED_PREFIX}: set the filter of ses_claude's session consumer: bus: NATS is reconnecting`
  let failure: unknown
  const client = recordingClient([], {
    unsubscribe: async () => {
      throw failure
    },
  })
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
    }),
  )
  const outageBody = JSON.stringify({ error: outage })
  const url = "http://listener/v1/interests/unsubscribe"
  const notDropped = "envoy-channel: could not drop a removed subscription from the registry"

  try {
    const rows = [
      {
        issue: "DSP-31",
        error: new EnvoyApiError({ method: "POST", url, status: 503, responseBody: outageBody }),
        line: `envoy-channel: the listener's message bus did not answer a request to drop a removed subscription from the registry — ${outage}; the registry may already be without it, and the next heartbeat reconciles the registry and sets the consumer's filter to the topics it holds\n`,
      },
      {
        issue: "DSP-32",
        error: new EnvoyApiError({ method: "POST", url, status: 500, responseBody: outageBody }),
        line: `${notDropped} — ${outage}; the next heartbeat reconciles it\n`,
      },
      {
        issue: "DSP-33",
        error: new TypeError("fetch failed"),
        line: `${notDropped} — fetch failed; the next heartbeat reconciles it\n`,
      },
    ]
    const lines = () => written.filter((line) => line.includes("removed subscription"))
    for (const [index, row] of rows.entries()) {
      const topic = `notifications.dispatch.issue.${row.issue}`
      await session.follow([topic])
      failure = row.error
      relayRemoval(nats, `remove-${row.issue}`, [topic], index + 1)
      await waitFor(async () => lines().length > index, `the line about ${row.issue}'s removal`)
      expect(lines()[index]).toBe(row.line)
    }
  } finally {
    await session.shutdown()
    stderr.mockRestore()
  }
})

test("a persistent reconciliation failure retries once after a delay of its own, then waits for the next heartbeat, rather than hot-looping", async () => {
  jest.useFakeTimers()
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  let getInterestAttempts = 0
  const client = recordingClient([], {
    getInterest: async () => {
      getInterestAttempts++
      throw new Error("listener degraded")
    },
  })
  const scheduled: { readonly delayMs: number; readonly run: () => void }[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 10_000,
      handoffPid: 991,
      scheduleRetry: (run, delayMs) => {
        scheduled.push({ delayMs, run })
        return () => undefined
      },
    }),
  )

  try {
    await turnsUntil(
      "the startup read, the first reconciliation attempt, and the one extra call it schedules",
      () => getInterestAttempts >= 2 && scheduled.length === 1,
      { each: () => jest.advanceTimersByTime(1) },
    )
    expect(scheduled[0]?.delayMs).toBeGreaterThanOrEqual(20_000)
    expect(scheduled[0]?.delayMs).toBeLessThanOrEqual(40_000)
    scheduled[0]?.run()
    await turnsUntil("the extra call itself", () => getInterestAttempts >= 3)
    for (let ms = 0; ms < 150; ms += 1) {
      jest.advanceTimersByTime(1)
      await turn()
    }
    expect(getInterestAttempts).toBe(3)
    expect(scheduled).toHaveLength(1)
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("a registration that times out is retried once inside forty seconds, and a success returns the cadence to the heartbeat", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const claudePid = 993
  let registryDown = false
  let attempted = 0
  let registered = 0
  const client = recordingClient([], {
    subscribe: async () => {
      attempted += 1
      if (registryDown) throw new Error("The operation timed out.")
      registered += 1
      return noInterest()
    },
  })
  const scheduled: { readonly delayMs: number; readonly run: () => void }[] = []
  const handoff = sessionHandoffFile(stateDirectory, claudePid)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 90_000,
      handoffPid: claudePid,
      scheduleRetry: (run, delayMs) => {
        scheduled.push({ delayMs, run })
        return () => undefined
      },
    }),
  )

  try {
    await waitFor(
      async () => registered >= 2,
      "the registrations startup and the tick it asks for make",
    )

    registryDown = true
    await writeSessionHandoff(handoff, "ses_claude")
    await waitFor(
      async () => scheduled.length === 1,
      "the failed registration to schedule one extra call",
    )
    const delayMs = scheduled[0]?.delayMs ?? 0
    expect(delayMs).toBeGreaterThanOrEqual(20_000)
    expect(delayMs).toBeLessThanOrEqual(40_000)

    const beforeRetry = attempted
    scheduled[0]?.run()
    await waitFor(async () => attempted > beforeRetry, "the extra call to reach the listener")
    await settled()
    expect(scheduled).toHaveLength(1)

    registryDown = false
    const beforeHealthy = registered
    await writeSessionHandoff(handoff, "ses_claude")
    await waitFor(
      async () => registered > beforeHealthy,
      "the next heartbeat to register the session",
    )

    registryDown = true
    await writeSessionHandoff(handoff, "ses_claude")
    await waitFor(async () => scheduled.length === 2, "a fresh extra call after the success")
    expect(scheduled[1]?.delayMs).toBeGreaterThanOrEqual(20_000)
    expect(scheduled[1]?.delayMs).toBeLessThanOrEqual(40_000)
  } finally {
    await session.shutdown()
  }
})

function unresolvedListener(): EnvoyClient {
  return createEnvoyClient({
    baseUrl: "http://listener",
    fetch: (async () => {
      throw unresolvedName()
    }) as unknown as typeof fetch,
    retry: false,
  })
}

interface OutageSession {
  readonly nats: FakeNats
  readonly handoff: string
}

async function registrationsThroughOutage(
  tickAtMs: number,
  events: readonly {
    readonly atMs: number
    readonly run: (session: OutageSession) => unknown
  }[] = [],
): Promise<{
  readonly sent: readonly Sent[]
  readonly stderr: readonly string[]
  readonly told: readonly ChannelNotification[]
}> {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const claudePid = 994
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const timeline = new Timeline(tickAtMs - SESSION_HEARTBEAT_MS)
  const sent: Sent[] = []
  const unresolved = unresolvedListener()
  const client = recordingClient([], {
    subscribe: async (input) => {
      const accepted = timeline.now < 0 || timeline.now >= OUTAGE_MS
      sent.push({ atMs: timeline.now, sessionID: input.sessionID, accepted })
      return accepted ? noInterest(input.sessionID) : unresolved.subscribe(input)
    },
  })
  const handoff = sessionHandoffFile(stateDirectory, claudePid)
  timeline.every(SESSION_HEARTBEAT_MS, () => writeSessionHandoff(handoff, identity.id), tickAtMs)
  for (const event of events) timeline.at(event.atMs, () => event.run({ nats, handoff }))
  const stderr: string[] = []
  const told: ChannelNotification[] = []
  const written = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
  const draws = spyOn(Math, "random").mockReturnValue(0)
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      client,
      notifier: {
        notification: async (notification) => {
          told.push(notification)
        },
      },
      heartbeatMs: SESSION_HEARTBEAT_MS,
      handoffPid: claudePid,
      scheduleRetry: (run, delayMs) => timeline.after(delayMs, run),
    }),
  )
  try {
    await waitFor(
      async () => sent.length >= 2,
      "the registrations startup and the tick it asks for make",
    )
    let before = sent.length
    await timeline.run(
      () => outageRunEnd(restoredAfter(sent)),
      async () => {
        await waitFor(async () => sent.length > before, `a registration at ${timeline.now} ms`)
        await settled()
        await settled()
        before = sent.length
      },
    )
    return { sent: sent.filter((each) => each.atMs >= 0), stderr, told }
  } finally {
    draws.mockRestore()
    await session.shutdown()
    written.mockRestore()
  }
}

test.each([0, 14_000, 33_000])(
  "a heartbeat %p ms into the outage is followed by a registration accepted within 15 s of the name resolving again, and then by the heartbeat alone",
  async (tickAtMs) => {
    const { sent } = await registrationsThroughOutage(tickAtMs)
    expect(sent[0]).toEqual({ atMs: tickAtMs, sessionID: "ses_claude", accepted: false })
    expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
    expect(sentAfterRestored(sent)).toEqual([tickAtMs + SESSION_HEARTBEAT_MS])
  },
)

test("a session told that a registration reached no listener is told it registers again within 15 s, as the heartbeat says, and never that it waits for every heartbeat", async () => {
  const { stderr } = await registrationsThroughOutage(0)
  expect(stderr.filter((line) => line.includes("this session receives nothing"))).toEqual([
    "envoy-channel: this session receives nothing (POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND); the session registers again within 15 s until a registration is accepted\n",
  ])
  expect(stderr.filter((line) => line.includes("registry heartbeat failed"))).toEqual([
    "envoy-channel: registry heartbeat failed (POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND); the session registers again within 15 s until a registration is accepted\n",
  ])
  expect(stderr.filter((line) => line.includes("every heartbeat"))).toEqual([])
})

test("a registration that reached no listener, and the end of that outage, are told as status lines, which start no turn", async () => {
  const { told } = await registrationsThroughOutage(0)
  expect(
    told.map(({ content, status }) => ({
      notice: /notice: (.*)/.exec(content)?.[1],
      status,
    })),
  ).toEqual([
    { notice: "Envoy inbound unavailable", status: true },
    { notice: "Envoy inbound restored", status: true },
  ])
})

test("a session whose first registration at start reaches no listener registers within 15 s of the name resolving again", async () => {
  const { sent } = await registrationsThroughOutage(SESSION_HEARTBEAT_MS)
  expect(sent[0]).toEqual({ atMs: 0, sessionID: "ses_claude", accepted: false })
  expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS])
})

test("a reconnect's registration that reached no listener is retried within 15 s, not left to the next heartbeat", async () => {
  const { sent } = await registrationsThroughOutage(-1_000, [
    { atMs: 34_000, run: ({ nats }) => nats.emitStatus("reconnect") },
  ])
  expect(sent[0]).toEqual({ atMs: 34_000, sessionID: "ses_claude", accepted: false })
  expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([89_000])
})

test("a /clear whose registration of the new id reached no listener is retried within 15 s, not left to the next heartbeat", async () => {
  const { sent } = await registrationsThroughOutage(-1_000, [
    { atMs: 34_000, run: ({ handoff }) => writeSessionHandoff(handoff, "ses_cleared") },
  ])
  expect(sent[0]).toEqual({ atMs: 34_000, sessionID: "ses_cleared", accepted: false })
  expect(restoredAfter(sent, "ses_cleared")).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([89_000])
})

test("registrations that reach no listener share one retry, whichever path sent them", async () => {
  const { sent } = await registrationsThroughOutage(0, [
    { atMs: 2_000, run: ({ nats }) => nats.emitStatus("reconnect") },
  ])
  expect(sent.filter((each) => each.atMs === 2_000)).toEqual([
    { atMs: 2_000, sessionID: "ses_claude", accepted: false },
  ])
  const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY
  expect(restored).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  const gaps = retryGaps(
    sent.filter((each) => each.atMs !== 2_000 && each.atMs <= restored).map(({ atMs }) => atMs),
  )
  expect(gaps.every((gap, index) => gap > 0 && gap >= (gaps[index - 1] ?? 0))).toBe(true)
  expect(Math.max(...gaps)).toBeLessThanOrEqual(WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS])
})

test("a registration a reconnect has accepted drops the retry the session owed, and the heartbeat alone follows", async () => {
  const { sent } = await registrationsThroughOutage(30_000, [
    { atMs: 36_000, run: ({ nats }) => nats.emitStatus("reconnect") },
  ])
  expect(restoredAfter(sent)).toBe(36_000)
  expect(sentAfterRestored(sent)).toEqual([120_000])
})

test("a /clear whose DELETE of the old id reaches no listener ends that visit and drops its short retry; the failed heartbeat owes the extra tick instead", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const claudePid = 996
  const unresolved = unresolvedListener()
  let resolving = true
  let registrations = 0
  let deletes = 0
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations += 1
      return resolving ? noInterest(input.sessionID) : unresolved.subscribe(input)
    },
    unregisterSession: async (input) => {
      deletes += 1
      if (!resolving) await unresolved.unregisterSession(input)
    },
  })
  const scheduled: { readonly delayMs: number; readonly run: () => void; dropped: boolean }[] = []
  const stderr: string[] = []
  const written = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
  const draws = spyOn(Math, "random").mockReturnValue(0)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: SESSION_HEARTBEAT_MS,
      handoffPid: claudePid,
      scheduleRetry: (run, delayMs) => {
        const entry = { delayMs, run, dropped: false }
        scheduled.push(entry)
        return () => {
          entry.dropped = true
        }
      },
    }),
  )
  try {
    await waitFor(
      async () => registrations >= 2,
      "the registrations startup and the tick it asks for make",
    )
    resolving = false
    nats.emitStatus("reconnect")
    await waitFor(async () => scheduled.length === 1, "the retry the reconnect's registration owes")

    await writeSessionHandoff(sessionHandoffFile(stateDirectory, claudePid), "ses_cleared")
    await waitFor(
      async () => stderr.some((line) => line.includes("registry heartbeat failed")),
      "the handoff's heartbeat to fail at its DELETE",
    )
    expect(deletes).toBe(1)
    expect(scheduled[0]?.dropped).toBe(true)
    expect(scheduled.filter((each) => !each.dropped).map(({ delayMs }) => delayMs)).toEqual([
      20_000,
    ])
    const before = registrations
    scheduled[0]?.run()
    await settled()
    expect(registrations).toBe(before)
    expect(deletes).toBe(1)
  } finally {
    draws.mockRestore()
    await session.shutdown()
    written.mockRestore()
  }
})

test("a short retry queued inside the registry chain while a /clear flush waits sends nothing after the flush fails and owes the extra tick", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const pid = 997
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const unresolved = unresolvedListener()
  let resolving = true
  let registrations = 0
  let deletes = 0
  let holding = false
  const entered = Promise.withResolvers<void>()
  const flushed = Promise.withResolvers<void>()
  const flush = nats.flush.bind(nats)
  nats.flush = () => {
    if (!holding) return flush()
    entered.resolve()
    return flushed.promise
  }
  const scheduled: { readonly delayMs: number; readonly run: () => void; dropped: boolean }[] = []
  const stderr: string[] = []
  const written = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
  const draws = spyOn(Math, "random").mockReturnValue(0)
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      handoffPid: pid,
      heartbeatMs: SESSION_HEARTBEAT_MS,
      scheduleRetry: (run, delayMs) => {
        const entry = { delayMs, run, dropped: false }
        scheduled.push(entry)
        return () => {
          entry.dropped = true
        }
      },
      client: recordingClient([], {
        subscribe: async (input) => {
          registrations += 1
          return resolving ? noInterest(input.sessionID) : unresolved.subscribe(input)
        },
        unregisterSession: async () => {
          deletes += 1
        },
      }),
    }),
  )
  try {
    await waitFor(async () => registrations >= 2, "the startup tick")
    await settled()
    resolving = false
    nats.emitStatus("reconnect")
    await waitFor(async () => scheduled.length === 1, "the reconnect's short retry")
    holding = true
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, pid), "ses_cleared")
    await entered.promise
    const before = registrations
    scheduled[0]?.run()
    await settled()
    flushed.reject(new Error("flushing NATS failed"))
    await waitFor(
      async () => stderr.some((line) => line.includes("registry heartbeat failed")),
      "the flush's failed heartbeat",
    )
    await settled()
    expect(registrations).toBe(before)
    expect(deletes).toBe(0)
    expect(identity.id).toBe("ses_claude")
    expect(scheduled.filter((each) => !each.dropped).map(({ delayMs }) => delayMs)).toEqual([
      500, 20_000,
    ])
    holding = false
    resolving = true
    scheduled.at(-1)?.run()
    await waitFor(
      async () => identity.id === "ses_cleared" && registrations > before,
      "the extra tick's handoff and registration",
    )
    expect(deletes).toBe(1)
  } finally {
    holding = false
    flushed.resolve()
    await session.shutdown()
    draws.mockRestore()
    written.mockRestore()
  }
})

test("an unreached reconnect inside the extra tick's window tells the session the extra tick, not a registration within 15 s", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const pid = 998
  const unresolved = unresolvedListener()
  let failRead = false
  let resolving = true
  let registrations = 0
  const scheduled: { readonly delayMs: number; readonly run: () => void }[] = []
  const stderr: string[] = []
  const written = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
  const draws = spyOn(Math, "random").mockReturnValue(0)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      handoffPid: pid,
      heartbeatMs: SESSION_HEARTBEAT_MS,
      scheduleRetry: (run, delayMs) => {
        scheduled.push({ delayMs, run })
        return () => undefined
      },
      client: recordingClient([], {
        subscribe: async (input) => {
          registrations += 1
          return resolving ? noInterest(input.sessionID) : unresolved.subscribe(input)
        },
        getInterest: async () => {
          if (failRead) {
            throw new EnvoyApiError({
              method: "GET",
              url: "http://listener/v1/interests/ses_claude",
              status: 503,
              responseBody: JSON.stringify({ error: "listener overloaded" }),
            })
          }
          return noInterest()
        },
      }),
    }),
  )
  try {
    await waitFor(async () => registrations >= 2, "the startup tick")
    await settled()
    failRead = true
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, pid), "ses_claude")
    await waitFor(async () => scheduled.length === 1, "the extra tick owed at the interests read")
    expect(scheduled[0]?.delayMs).toBe(20_000)
    resolving = false
    nats.emitStatus("reconnect")
    await waitFor(
      async () => stderr.some((line) => line.includes("this session receives nothing")),
      "the unreached outage",
    )
    const line = stderr.find((each) => each.includes("this session receives nothing"))
    expect(line).toContain("; retrying once in 20 s, then every heartbeat")
    expect(line).not.toContain("within 15 s")
    expect(scheduled).toHaveLength(1)
  } finally {
    await session.shutdown()
    draws.mockRestore()
    written.mockRestore()
  }
})

test("a short retry owed when the session stops is dropped, and registers nothing", async () => {
  const stateDirectory = scratchState()
  const claudePid = 995
  const unresolved = unresolvedListener()
  let resolving = true
  let registrations = 0
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations += 1
      return resolving ? noInterest(input.sessionID) : unresolved.subscribe(input)
    },
  })
  const scheduled: { readonly delayMs: number; readonly run: () => void; dropped: boolean }[] = []
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      client,
      heartbeatMs: SESSION_HEARTBEAT_MS,
      handoffPid: claudePid,
      scheduleRetry: (run, delayMs) => {
        const entry = { delayMs, run, dropped: false }
        scheduled.push(entry)
        return () => {
          entry.dropped = true
        }
      },
    }),
  )
  try {
    await waitFor(
      async () => registrations >= 2,
      "the registrations startup and the tick it asks for make",
    )
    resolving = false
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, claudePid), "ses_claude")
    await waitFor(async () => scheduled.length === 1, "the retry the failed tick owes")
    expect(scheduled[0]?.delayMs).toBeLessThanOrEqual(1_000)
  } finally {
    await session.shutdown()
  }
  expect(scheduled[0]?.dropped).toBe(true)
  const before = registrations
  scheduled[0]?.run()
  await settled()
  expect(registrations).toBe(before)
})

test("a registry read that fails at startup does not let the heartbeat delete the registered interests", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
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
      connection: nats,
      client,
      heartbeatMs: 20,
    }),
  )

  try {
    await waitFor(async () => reads >= 4, "several heartbeats after the failed startup read")
    expect([...entry].sort()).toEqual([directSubject, alreadyRegistered])
    expect(session.topics()).toContain(alreadyRegistered)
  } finally {
    await session.shutdown()
  }
})

test("a listener error that is not a 404 is not an absence, so the heartbeat still adopts", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const alreadyRegistered = "notifications.dispatch.issue.DSP-7"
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
      if (reads === 1) {
        throw new EnvoyApiError({
          method: "GET",
          url: "http://127.0.0.1:9020/v1/interests/ses_claude",
          status: 500,
          responseBody: "upstream unavailable",
        })
      }
      return { ...noInterest(), session_id: sessionID, topics: [...entry] }
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 20,
    }),
  )

  try {
    await waitFor(
      async () => session.topics().includes(alreadyRegistered),
      "the heartbeat to adopt the topic the failed startup read could not",
    )
    await waitFor(async () => reads >= 4, "several heartbeats after the failed startup read")
    expect([...entry].sort()).toEqual([directSubject, alreadyRegistered])
  } finally {
    await session.shutdown()
  }
})

test("a shutdown landing before the heartbeat's registry read leaves the registry entry alone", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const alreadyRegistered = "notifications.dispatch.issue.DSP-1"
  const entry = new Set<string>([directSubject, alreadyRegistered])
  const release = Promise.withResolvers<void>()
  let holdRegistration = false
  let registrationHeld = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      const topics = [...input.topics]
      if (holdRegistration) {
        registrationHeld = true
        await release.promise
      }
      for (const topic of topics) entry.add(topic)
      return noInterest()
    },
    unsubscribe: async (input) => {
      for (const topic of input.topics) entry.delete(topic)
    },
    getInterest: async (sessionID) => ({
      ...noInterest(),
      session_id: sessionID,
      topics: [...entry],
    }),
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 20,
    }),
  )

  try {
    expect(session.topics()).toContain(alreadyRegistered)
    holdRegistration = true
    await waitFor(async () => registrationHeld, "a heartbeat to reach the listener")
    holdRegistration = false
    const shuttingDown = session.shutdown()
    await waitFor(async () => session.topics().length === 0, "the forwarder to close")
    release.resolve()
    await shuttingDown
    expect([...entry].sort()).toEqual([directSubject, alreadyRegistered])
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

test("a shutdown landing inside the heartbeat's registry read leaves the registry entry alone", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const alreadyRegistered = "notifications.dispatch.issue.DSP-2"
  const entry = new Set<string>([directSubject, alreadyRegistered])
  const release = Promise.withResolvers<void>()
  const removals: string[][] = []
  let holdRead = false
  let readHeld = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      for (const topic of input.topics) entry.add(topic)
      return noInterest()
    },
    unsubscribe: async (input) => {
      removals.push([...input.topics])
      for (const topic of input.topics) entry.delete(topic)
    },
    getInterest: async (sessionID) => {
      if (holdRead) {
        readHeld = true
        await release.promise
      }
      return { ...noInterest(), session_id: sessionID, topics: [...entry] }
    },
  })
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: 20,
    }),
  )

  try {
    expect(session.topics()).toContain(alreadyRegistered)
    holdRead = true
    await waitFor(async () => readHeld, "a heartbeat to reach the registry read")
    holdRead = false
    const shuttingDown = session.shutdown()
    await waitFor(async () => session.topics().length === 0, "the forwarder to close")
    release.resolve()
    await shuttingDown
    expect(removals).toEqual([])
    expect([...entry].sort()).toEqual([directSubject, alreadyRegistered])
  } finally {
    release.resolve()
    await session.shutdown()
  }
})

test("a Dispatch subscription removal that names no topics removes nothing", async () => {
  const stateDirectory = scratchState()
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
      connection: nats,
      client: recordingClient(calls),
    }),
  )
  const topic = "notifications.dispatch.issue.DSP-3"

  try {
    await session.follow([topic])
    calls.length = 0
    relayRemoval(nats, "remove-empty", [])
    await waitFor(
      async () => nats.repliesOn("_INBOX.remove-empty").includes("done"),
      "the removal frame's done",
    )
    expect(calls.filter((call) => call.includes("unsubscribe"))).toEqual([])
    expect(session.topics()).toEqual([directSubject, topic])
  } finally {
    await session.shutdown()
  }
})

test("registers a topic no compiled stream subject captures, however it was followed, and shows the listener's warning only for a topic the caller named", async () => {
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const stateDirectory = scratchState()
  const uncaptured = new Set([
    "notifications.team",
    "notifications.lxspec.probe",
    "notifications.y.z",
  ])
  const subscribes: Array<readonly string[]> = []
  const client = recordingClient(calls, {
    getInterest: async () => ({
      ...noInterest(),
      topics: [directSubject, "notifications.team", "notifications.team.deploys"],
    }),
    subscribe: async (input) => {
      subscribes.push(input.topics)
      return {
        ...noInterest(),
        warnings: input.topics
          .filter((topic) => uncaptured.has(topic))
          .map((topic) => uncapturedTopicWarning(topic, input.sessionID)),
      }
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { connection: nats, client }),
  )

  try {
    expect(session.topics()).toEqual([
      directSubject,
      "notifications.team",
      "notifications.team.deploys",
    ])
    expect(subscribes).toEqual([
      [directSubject, "notifications.team", "notifications.team.deploys"],
    ])

    const subscribe = (topics: readonly string[]) =>
      executeEnvoyTool(
        { identity, client: client as unknown as EnvoyClient, session, clientInstanceID: "x" },
        "envoy_subscribe",
        { topics },
      )

    expect(await subscribe(["notifications.y.z.>"])).not.toHaveProperty("warnings")
    expect(subscribes.at(-1)).toEqual([
      directSubject,
      "notifications.team",
      "notifications.team.deploys",
      "notifications.y.z",
      "notifications.y.z.>",
    ])

    expect(await subscribe(["notifications.x.y", "notifications.lxspec.probe"])).toMatchObject({
      warnings: [uncapturedTopicWarning("notifications.lxspec.probe", "ses_claude")],
    })
    expect(session.topics()).toEqual(
      expect.arrayContaining(["notifications.x.y", "notifications.lxspec.probe"]),
    )
    expect(subscribes.at(-1)).toEqual(
      expect.arrayContaining([
        "notifications.team",
        "notifications.x.y",
        "notifications.lxspec.probe",
      ]),
    )

    expect(await session.follow(["notifications.w.v.>", "notifications.lxspec.probe"])).toEqual({
      added: ["notifications.w.v", "notifications.w.v.>"],
      warnings: [uncapturedTopicWarning("notifications.lxspec.probe", "ses_claude")],
    })
  } finally {
    await session.shutdown()
  }
})

function toolRuntime(identity: SessionIdentity, client: FakeClient, session: ChannelSession) {
  return { identity, client: client as unknown as EnvoyClient, session, clientInstanceID: "x" }
}

test("the Claude and Codex channel tools register and remove a short topic by its full name", async () => {
  const entry = new Set([directSubject])
  const client = recordingClient([], {
    getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
    subscribe: async (input) => {
      for (const topic of input.topics) entry.add(topic)
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: async (input) => {
      for (const topic of input.topics) entry.delete(topic)
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(sessionOptions(identity, scratchState(), { client }))
  const runtime = toolRuntime(identity, client, session)
  const full = "notifications.github.acme.widgets.pr.7.>"
  try {
    const answer = await executeEnvoyTool(runtime, "envoy_subscribe", {
      topics: ["github.acme.widgets.pr.7.>"],
    })
    expect(answer).toMatchObject({ topics: expect.arrayContaining([full]) })
    expect(session.topics()).toContain(full)
    const removed = await executeEnvoyTool(runtime, "envoy_unsubscribe", {
      topics: ["github.acme.widgets.pr.7.>"],
    })
    expect(removed).toMatchObject({ removed: expect.arrayContaining([full]) })
    expect(session.topics()).not.toContain(full)
    expect(entry.has(full)).toBe(false)
  } finally {
    await session.shutdown()
  }
})

test("a subscribe whose registration fails answers its error, and a restart follows the topic again", async () => {
  const stateDirectory = scratchState()
  let refusing = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      if (refusing) throw new Error("the listener is down")
      return noInterest(input.sessionID)
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const start = () => startChannelSession(sessionOptions(identity, stateDirectory, { client }))
  const topic = "notifications.dispatch.issue.DSP-4.>"

  const first = await start()
  try {
    refusing = true
    const answer = await executeEnvoyTool(toolRuntime(identity, client, first), "envoy_subscribe", {
      topics: [topic],
    })
    expect(answer).toEqual({
      added: ["notifications.dispatch.issue.DSP-4", topic],
      registrationError: "the listener is down",
    })
    expect(first.topics()).toContain(topic)
  } finally {
    await first.shutdown()
  }

  refusing = false
  const second = await start()
  try {
    expect(second.topics()).toContain(topic)
  } finally {
    await second.shutdown()
  }
})

test("an unsubscribe of a role's topic drops the follow and sends the listener no release of it", async () => {
  const stateDirectory = scratchState()
  const releases: Array<readonly string[]> = []
  const client = recordingClient([], {
    unsubscribe: async (input) => {
      releases.push(input.topics)
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(sessionOptions(identity, stateDirectory, { client }))
  const runtime = toolRuntime(identity, client, session)
  const roleTopic = "notifications.role.reviewer"
  const issueTopic = "notifications.dispatch.issue.DSP-6"

  try {
    await session.follow([roleTopic, issueTopic])
    const named = await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [roleTopic] })
    expect(releases).toEqual([])
    expect(named).toEqual({ removed: [roleTopic], kept: [] })
    expect(session.topics()).not.toContain(roleTopic)

    await session.follow([roleTopic])
    const all = await executeEnvoyTool(runtime, "envoy_unsubscribe", {})
    expect(releases).toEqual([[issueTopic]])
    expect(all).toEqual({ removed: [issueTopic, roleTopic], kept: [] })
  } finally {
    await session.shutdown()
  }
})

test("an unsubscribe whose release fails answers its error, and a restart does not follow the topic again", async () => {
  const stateDirectory = scratchState()
  let refusing = false
  const client = recordingClient([], {
    unsubscribe: async () => {
      if (refusing) throw new Error("the listener is down")
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const start = () => startChannelSession(sessionOptions(identity, stateDirectory, { client }))
  const topic = "notifications.dispatch.issue.DSP-8"

  const first = await start()
  try {
    await first.follow([topic])
    refusing = true
    const answer = await executeEnvoyTool(
      toolRuntime(identity, client, first),
      "envoy_unsubscribe",
      { topics: [topic] },
    )
    expect(answer).toEqual({
      removed: [topic],
      kept: [],
      registrationError: "the listener is down",
    })
    expect(first.topics()).not.toContain(topic)
  } finally {
    await first.shutdown()
  }

  const second = await start()
  try {
    expect(second.topics()).not.toContain(topic)
  } finally {
    await second.shutdown()
  }
})

function supersededRemoval(): EnvoyApiError {
  return new EnvoyApiError({
    method: "POST",
    url: "http://listener/v1/interests/unsubscribe",
    status: 409,
    responseBody: JSON.stringify({
      error: "envoy: this session's interest record stores a newer interest order",
      reason: "interest_order_superseded",
    }),
  })
}

function supersededAnswer(): Response {
  return Response.json(
    {
      error: "envoy: this session's interest record stores a newer interest order",
      reason: "interest_order_superseded",
    },
    { status: 409 },
  )
}

function listenerRemovals(
  answer: (topics: readonly string[]) => Promise<Response>,
): EnvoyClient["unsubscribe"] {
  return createEnvoyClient({
    baseUrl: "http://listener",
    fetch: async (url, init) => {
      const request =
        url instanceof Request ? new Request(url, init) : new Request(String(url), init)
      const body = (await request.json()) as { topics: string[] }
      return answer(body.topics)
    },
  }).unsubscribe
}

function refusingOnceListener() {
  const entry = new Set([directSubject])
  const removals: (readonly string[])[] = []
  let registrations = 0
  let refusing = true
  const client = recordingClient([], {
    getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
    subscribe: async (input) => {
      registrations += 1
      for (const topic of input.topics) entry.add(topic)
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: async (input) => {
      removals.push([...input.topics])
      if (refusing) {
        refusing = false
        throw supersededRemoval()
      }
      for (const topic of input.topics) entry.delete(topic)
    },
  })
  return { entry, removals, client, registrations: () => registrations }
}

test("an unsubscribe the listener refuses as superseded answers the refusal and keeps the topic followed, the next heartbeats send no removal, and a second unsubscribe sends it", async () => {
  const listener = refusingOnceListener()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, scratchState(), { client: listener.client, heartbeatMs: 20 }),
  )
  const runtime = toolRuntime(identity, listener.client, session)
  const topic = "notifications.dispatch.issue.DSP-12"
  try {
    await session.follow([topic])
    const refused = await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [topic] })
    const before = listener.registrations()
    await waitFor(
      async () => listener.registrations() >= before + 2,
      "two heartbeats after the refusal",
    )
    const afterHeartbeats = [...listener.removals]
    const followed = session.topics().includes(topic)
    const again = await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [topic] })

    expect({
      refused,
      afterHeartbeats,
      followed,
      again,
      registered: listener.entry.has(topic),
    }).toEqual({
      refused: {
        removed: [],
        kept: [],
        refused: [topic],
        registrationError: expect.stringContaining("interest_order_superseded"),
      },
      afterHeartbeats: [[topic]],
      followed: true,
      again: { removed: [topic], kept: [] },
      registered: false,
    })
  } finally {
    await session.shutdown()
  }
})

test("a heartbeat whose release of a topic another process registered the listener refuses as superseded follows that topic, and later heartbeats send no release of it", async () => {
  const listener = refusingOnceListener()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, scratchState(), { client: listener.client, heartbeatMs: 20 }),
  )
  const topic = "notifications.dispatch.issue.DSP-14"
  try {
    listener.entry.add(topic)
    await waitFor(async () => listener.removals.length > 0, "a heartbeat's release of the topic")
    const before = listener.registrations()
    await waitFor(
      async () => listener.registrations() >= before + 2,
      "two heartbeats after the refusal",
    )

    expect({
      removals: listener.removals,
      followed: session.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({ removals: [[topic]], followed: true, registered: true })
  } finally {
    await session.shutdown()
  }
})

test("a Dispatch subscription removal whose registry write the listener refuses as superseded follows the topic again, and the next heartbeats send no release of it", async () => {
  const listener = refusingOnceListener()
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection: nats,
      client: listener.client,
      heartbeatMs: 20,
    }),
  )
  const topic = "notifications.dispatch.issue.DSP-15"
  try {
    await session.follow([topic])
    relayRemoval(nats, "remove-superseded", [topic])
    await waitFor(async () => listener.removals.length > 0, "the removal's registry write")
    const before = listener.registrations()
    await waitFor(
      async () => listener.registrations() >= before + 2,
      "two heartbeats after the refusal",
    )

    expect({
      removals: listener.removals,
      followed: session.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({ removals: [[topic]], followed: true, registered: true })
  } finally {
    await session.shutdown()
  }
})

test("an unsubscribe queued behind a heartbeat whose release of the topic the listener refuses as superseded stays unfollowed, and later heartbeats register it nowhere", async () => {
  const topic = "notifications.dispatch.issue.DSP-16"
  const entry = new Set([directSubject])
  const removals: (readonly string[])[] = []
  let registrations = 0
  let refusals = 2
  let holding = false
  let held = false
  const open = Promise.withResolvers<void>()
  const client = recordingClient([], {
    getInterest: async (sessionID) => {
      if (holding) {
        holding = false
        held = true
        await open.promise
      }
      return { ...noInterest(sessionID), topics: [...entry] }
    },
    subscribe: async (input) => {
      registrations += 1
      for (const subscribed of input.topics) entry.add(subscribed)
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: async (input) => {
      removals.push([...input.topics])
      if (refusals > 0) {
        refusals -= 1
        throw supersededRemoval()
      }
      for (const released of input.topics) entry.delete(released)
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, scratchState(), { client, heartbeatMs: 20 }),
  )
  try {
    await session.follow([topic])
    holding = true
    await waitFor(async () => held, "a heartbeat's read of the interests")
    const runtime = toolRuntime(identity, client, session)
    const first = executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [topic] })
    await waitFor(async () => !session.topics().includes(topic), "the first unsubscribe's drop")
    const following = session.follow([topic])
    await waitFor(
      async () => session.topics().includes(topic),
      "the follow between the unsubscribes",
    )
    const second = executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [topic] })
    await waitFor(async () => !session.topics().includes(topic), "the second unsubscribe's drop")
    open.resolve()
    const answers = [await first, await second]
    await following
    const before = registrations
    await waitFor(async () => registrations >= before + 2, "two heartbeats after the unsubscribes")

    expect({
      removals,
      answers,
      followed: session.topics().includes(topic),
      registered: entry.has(topic),
    }).toEqual({
      removals: [[topic], [topic], [topic]],
      answers: [
        {
          removed: [],
          kept: [],
          refused: [topic],
          registrationError: expect.stringContaining("interest_order_superseded"),
        },
        { removed: [topic], kept: [] },
      ],
      followed: false,
      registered: false,
    })
  } finally {
    await session.shutdown()
  }
})

test("a heartbeat's refused qualified-topic removal does not restore an interest whose legacy twin a newer explicit unsubscribe removed", async () => {
  const legacy = "notifications.dispatch.issue.INFRA-12"
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-12"
  const entry = new Set([directSubject])
  const removals: (readonly string[])[] = []
  const registrations: (readonly string[])[] = []
  const open = Promise.withResolvers<void>()
  let holding = false
  let held = false
  let refused = false
  const client = recordingClient([], {
    getInterest: async (sessionID) => {
      if (holding) {
        holding = false
        held = true
        await open.promise
      }
      return { ...noInterest(sessionID), topics: [...entry] }
    },
    subscribe: async (input) => {
      registrations.push([...input.topics])
      for (const topic of input.topics) entry.add(topic)
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: async (input) => {
      removals.push([...input.topics])
      if (!refused) {
        refused = true
        throw supersededRemoval()
      }
      for (const topic of input.topics) {
        entry.delete(topic)
        if (topic === legacy || topic === qualified) {
          entry.delete(legacy)
          entry.delete(qualified)
        }
      }
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, scratchState(), { client, heartbeatMs: 20 }),
  )
  try {
    await session.follow([legacy])
    entry.add(qualified)
    holding = true
    await waitFor(async () => held, "the heartbeat's interest read")
    const removing = executeEnvoyTool(toolRuntime(identity, client, session), "envoy_unsubscribe", {
      topics: [legacy],
    })
    await waitFor(async () => !session.topics().includes(legacy), "the explicit local removal")
    open.resolve()
    const answer = await removing
    const before = registrations.length
    await waitFor(
      async () => registrations.length >= before + 2,
      "two registrations after both removals",
    )
    expect({
      removedQualifiedAtHeartbeat: removals[0]?.includes(qualified),
      answer,
      followedLegacy: session.topics().includes(legacy),
      followedQualified: session.topics().includes(qualified),
      registeredLegacy: entry.has(legacy),
      registeredQualified: entry.has(qualified),
    }).toEqual({
      removedQualifiedAtHeartbeat: true,
      answer: { removed: [legacy], kept: [] },
      followedLegacy: false,
      followedQualified: false,
      registeredLegacy: false,
      registeredQualified: false,
    })
  } finally {
    open.resolve()
    await session.shutdown()
  }
})

test("a heartbeat's refused release of a qualified topic adds no spelling beside a newer follow of its legacy twin, so an accepted unsubscribe of the twin leaves neither registered", async () => {
  const legacy = "notifications.dispatch.issue.INFRA-13"
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-13"
  const entry = new Set([directSubject])
  const removals: (readonly string[])[] = []
  const registrations: (readonly string[])[] = []
  const answer = Promise.withResolvers<void>()
  let held = false
  const client = recordingClient([], {
    getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
    subscribe: async (input) => {
      registrations.push([...input.topics])
      for (const topic of input.topics) entry.add(topic)
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: listenerRemovals(async (topics) => {
      removals.push(topics)
      if (removals.length === 1) {
        held = true
        await answer.promise
        return supersededAnswer()
      }
      for (const topic of topics) {
        entry.delete(topic)
        if (topic === legacy || topic === qualified) {
          entry.delete(legacy)
          entry.delete(qualified)
        }
      }
      return Response.json({ removed: topics })
    }),
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(
    sessionOptions(identity, scratchState(), { client, heartbeatMs: 20 }),
  )
  try {
    entry.add(qualified)
    await waitFor(async () => held, "the heartbeat's release of the qualified topic")
    const following = session.follow([legacy])
    answer.resolve()
    await following
    const unsubscribed = await executeEnvoyTool(
      toolRuntime(identity, client, session),
      "envoy_unsubscribe",
      { topics: [legacy] },
    )
    const before = registrations.length
    await waitFor(
      async () => registrations.length >= before + 2,
      "two registrations after the unsubscribe",
    )
    expect({
      heldRelease: removals[0],
      unsubscribed,
      followedLegacy: session.topics().includes(legacy),
      followedQualified: session.topics().includes(qualified),
      registeredLegacy: entry.has(legacy),
      registeredQualified: entry.has(qualified),
    }).toEqual({
      heldRelease: [qualified],
      unsubscribed: { removed: [legacy], kept: [] },
      followedLegacy: false,
      followedQualified: false,
      registeredLegacy: false,
      registeredQualified: false,
    })
  } finally {
    answer.resolve()
    await session.shutdown()
  }
})

interface LogicalListener {
  readonly entry: Set<string>
  readonly removals: (readonly string[])[]
  readonly registrations: (readonly string[])[]
  readonly client: FakeClient
  readonly answer: PromiseWithResolvers<void>
  held(): boolean
}

function logicalListener(
  refusesFirstRemoval: boolean,
  store: (topic: string) => string = (topic) => topic,
): LogicalListener {
  const entry = new Set([directSubject])
  const removals: (readonly string[])[] = []
  const registrations: (readonly string[])[] = []
  const answer = Promise.withResolvers<void>()
  let held = false
  const client = recordingClient([], {
    getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
    subscribe: async (input) => {
      registrations.push([...input.topics])
      for (const topic of input.topics) entry.add(store(topic))
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: listenerRemovals(async (topics) => {
      removals.push(topics)
      if (refusesFirstRemoval && removals.length === 1) {
        held = true
        await answer.promise
        return supersededAnswer()
      }
      const removed = new Set(topics.map((topic) => legacyTwin(topic) ?? topic))
      for (const stored of entry) {
        if (removed.has(legacyTwin(stored) ?? stored)) entry.delete(stored)
      }
      return Response.json({ removed: topics })
    }),
  })
  return { entry, removals, registrations, client, answer, held: () => held }
}

test("a heartbeat's refused release of a qualified topic is not sent again by later heartbeats once its legacy twin is followed", async () => {
  const legacy = "notifications.dispatch.issue.INFRA-18"
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-18"
  const listener = logicalListener(true)
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      client: listener.client,
      heartbeatMs: 20,
    }),
  )
  try {
    listener.entry.add(qualified)
    await waitFor(async () => listener.held(), "the heartbeat's release of the qualified topic")
    const following = session.follow([legacy])
    listener.answer.resolve()
    await following
    const before = listener.registrations.length
    await waitFor(
      async () => listener.registrations.length >= before + 2,
      "two registrations after the refusal",
    )
    expect({
      wire: listener.removals,
      followedLegacy: session.topics().includes(legacy),
      followedQualified: session.topics().includes(qualified),
      registeredLegacy: listener.entry.has(legacy),
    }).toEqual({
      wire: [[qualified]],
      followedLegacy: true,
      followedQualified: false,
      registeredLegacy: true,
    })
  } finally {
    listener.answer.resolve()
    await session.shutdown()
  }
})

test("an unsubscribe of a qualified topic refused after a newer follow of its legacy twin leaves nothing owed, so a restart neither releases nor follows the qualified topic", async () => {
  const legacy = "notifications.dispatch.issue.INFRA-19"
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-19"
  const stateDirectory = scratchState()
  const listener = logicalListener(true)
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const start = () =>
    startChannelSession(sessionOptions(identity, stateDirectory, { client: listener.client }))
  const first = await start()
  let removal: unknown
  try {
    await first.follow([qualified])
    const removing = first.unfollow([qualified])
    await waitFor(async () => listener.held(), "the held unsubscribe")
    const following = first.follow([legacy])
    listener.answer.resolve()
    removal = await removing
    await following
  } finally {
    listener.answer.resolve()
    await first.shutdown()
  }
  const second = await start()
  try {
    expect({
      removal,
      wire: listener.removals,
      followedLegacy: second.topics().includes(legacy),
      followedQualified: second.topics().includes(qualified),
      registeredLegacy: listener.entry.has(legacy),
    }).toEqual({
      removal: {
        removed: [],
        refused: [qualified],
        registrationError: expect.stringContaining("interest_order_superseded"),
      },
      wire: [[qualified]],
      followedLegacy: true,
      followedQualified: false,
      registeredLegacy: true,
    })
  } finally {
    await second.shutdown()
  }
})

test("refused and accepted removals of a twin's two raw registry keys settle each key alone, so a restart sends neither again", async () => {
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-23"
  const legacy = "notifications.dispatch.issue.INFRA-23"
  const qualifiedKey = "dispatch.issue.INFRA.INFRA-23"
  const legacyKey = "dispatch.issue.INFRA-23"
  const stateDirectory = scratchState()
  const listener = logicalListener(true)
  listener.entry.add(qualifiedKey)
  listener.entry.add(legacyKey)
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const start = () =>
    startChannelSession(sessionOptions(identity, stateDirectory, { client: listener.client }))
  const first = await start()
  let answers: unknown[] = []
  try {
    const refusing = first.unfollow([qualified])
    await waitFor(async () => listener.held(), "the held removal of the qualified key")
    const accepting = first.unfollow([legacy])
    listener.answer.resolve()
    answers = [await refusing, await accepting]
  } finally {
    listener.answer.resolve()
    await first.shutdown()
  }
  const second = await start()
  try {
    expect({ answers, wire: listener.removals }).toEqual({
      answers: [
        {
          removed: [],
          refused: [qualified],
          registrationError: expect.stringContaining("interest_order_superseded"),
        },
        { removed: [legacy] },
      ],
      wire: [[qualifiedKey], [legacyKey]],
    })
  } finally {
    await second.shutdown()
  }
})

test("a removal still owed at a restart for a qualified topic whose legacy twin was followed while it waited is neither sent nor followed", async () => {
  const legacy = "notifications.dispatch.issue.INFRA-25"
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-25"
  const stateDirectory = scratchState()
  const stateFile = replayStateFile(stateDirectory, "ses_claude")
  const listener = logicalListener(true)
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const nats = new FakeNats()
  const first = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client: listener.client, connection: nats }),
  )
  let removing: Promise<unknown> | undefined
  let following: Promise<unknown> | undefined
  try {
    await first.follow([qualified])
    removing = first.unfollow([qualified])
    await waitFor(async () => listener.held(), "the held unsubscribe")
    await waitFor(
      async () =>
        (await readReplayState(stateFile)).state?.unfollowed?.includes(qualified) === true,
      "the unsubscribe's removal owed in the state file",
    )
    following = first.follow([legacy])
    nats.emitRelay("ses_claude", {
      subject: directSubject,
      seq: 2,
      reply: "_INBOX.owed-twin-barrier",
      raw: deliveryRaw,
    })
    await waitFor(
      async () => nats.repliesOn("_INBOX.owed-twin-barrier").includes("done"),
      "the message written after the follow",
    )
  } finally {
    await first.shutdown()
    listener.answer.resolve()
    await removing
    await following
  }
  const second = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client: listener.client }),
  )
  try {
    expect({
      wire: listener.removals,
      followedLegacy: second.topics().includes(legacy),
      followedQualified: second.topics().includes(qualified),
      registeredLegacy: listener.entry.has(legacy),
    }).toEqual({
      wire: [[qualified]],
      followedLegacy: true,
      followedQualified: false,
      registeredLegacy: true,
    })
  } finally {
    await second.shutdown()
  }
})

test.each(["unsubscribe", "subscription removal", "ordinary failure"] as const)(
  "a refused removal keeps the relay interval of a message stored during its original follow (%s)",
  async (kind) => {
    const topic = "notifications.team.claude-refused-interval"
    const entry = new Set([directSubject])
    const answer = Promise.withResolvers<void>()
    const removals: (readonly string[])[] = []
    const nats = new FakeNats()
    const notifier = new FakeNotifier()
    let reached = false
    const client = recordingClient([], {
      getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
      subscribe: async (input) => {
        for (const followed of input.topics) entry.add(followed)
        return { ...noInterest(input.sessionID), topics: [...entry] }
      },
      unsubscribe: async (input) => {
        removals.push([...input.topics])
        reached = true
        await answer.promise
        if (kind === "ordinary failure") throw new Error("removal failed before writing")
        throw supersededRemoval()
      },
    })
    const identity = new SessionIdentity("ses_claude", "/tmp")
    const session = await startChannelSession(
      sessionOptions(identity, scratchState(), { client, connection: nats, notifier }),
    )
    try {
      const followedAt = Date.now()
      await session.follow([topic])
      setSystemTime(new Date(followedAt + 10 * 60_000))
      let removing: Promise<unknown> | undefined
      if (kind === "subscription removal") relayRemoval(nats, "interval-removal", [topic], 1)
      else removing = session.unfollow([topic])
      await waitFor(async () => reached, "the held removal")
      answer.resolve()
      await removing
      if (kind === "subscription removal") {
        await waitFor(async () => session.topics().includes(topic), "the refusal's restoration")
      }
      await session.follow(["notifications.team.claude-unrelated-interval"])
      const label = `claude-original-interval-${kind.replaceAll(" ", "-")}`
      const reply = `_INBOX.${label}`
      nats.emitRelay("ses_claude", {
        subject: topic,
        seq: 2,
        reply,
        storedAt: new Date(followedAt + 60_000).toISOString(),
        raw: JSON.stringify({
          event_id: label,
          source: "agent",
          source_session: "ses_peer",
          topic,
          dedupe_key: `delivery-${label}`,
          issued_at: 1,
          payload_summary: label,
        }),
      })
      await waitFor(async () => nats.repliesOn(reply).includes("done"), "the stored frame's answer")
      expect({
        wire: removals,
        shown: notifier.notifications.some(({ content }) => content.includes(label)),
        followed: session.topics().includes(topic),
      }).toEqual({
        wire: [[topic]],
        shown: kind !== "ordinary failure",
        followed: kind !== "ordinary failure",
      })
    } finally {
      setSystemTime()
      answer.resolve()
      await session.shutdown()
    }
  },
)

interface RefollowListener {
  readonly entry: Set<string>
  readonly removals: (readonly string[])[]
  readonly client: FakeClient
  readonly answer: PromiseWithResolvers<void>
  held(): boolean
}

function refollowListener(refusesFirstRemoval: boolean): RefollowListener {
  const entry = new Set([directSubject])
  const removals: (readonly string[])[] = []
  const answer = Promise.withResolvers<void>()
  let held = false
  const client = recordingClient([], {
    getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
    subscribe: async (input) => {
      for (const followed of input.topics) entry.add(followed)
      return { ...noInterest(input.sessionID), topics: [...entry] }
    },
    unsubscribe: listenerRemovals(async (topics) => {
      removals.push(topics)
      if (removals.length === 1) {
        held = true
        await answer.promise
        if (refusesFirstRemoval) return supersededAnswer()
      }
      for (const removed of topics) entry.delete(removed)
      return Response.json({ removed: topics })
    }),
  })
  return { entry, removals, client, answer, held: () => held }
}

async function followAgainWhileRemovalWaits(
  session: ChannelSession,
  listener: RefollowListener,
  topic: string,
  again = topic,
) {
  const followedAt = Date.now()
  await session.follow([topic])
  setSystemTime(new Date(followedAt + 10 * 60_000))
  const removing = session.unfollow([topic])
  await waitFor(async () => listener.held(), "the held unsubscribe")
  setSystemTime(new Date(followedAt + 20 * 60_000))
  const following = session.follow([again])
  listener.answer.resolve()
  const removal = await removing
  await following
  return { followedAt, removal }
}

test("an unsubscribe the listener accepts after its topic was followed again ends the old follow, so a Dispatch removal stored before the new follow leaves the topic followed", async () => {
  const topic = "notifications.team.claude-refollowed-accepted"
  const listener = refollowListener(false)
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      client: listener.client,
      connection: nats,
    }),
  )
  try {
    const { followedAt, removal } = await followAgainWhileRemovalWaits(session, listener, topic)
    const storedAt = new Date(followedAt + 15 * 60_000).toISOString()
    relayRemoval(nats, "remove-before-refollow", [topic], 1, storedAt)
    await waitFor(
      async () => nats.repliesOn("_INBOX.remove-before-refollow").includes("done"),
      "the stored removal's done",
    )
    await session.follow(["notifications.team.claude-unrelated-refollow"])
    expect({
      removal,
      wire: listener.removals,
      followed: session.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({
      removal: { removed: [topic] },
      wire: [[topic]],
      followed: true,
      registered: true,
    })
  } finally {
    setSystemTime()
    listener.answer.resolve()
    await session.shutdown()
  }
})

test("an unsubscribe the listener accepts after its topic was followed again keeps the new follow through a Dispatch removal stored before that follow and received while the answer is held", async () => {
  const topic = "notifications.team.claude-held-refollow"
  const listener = refollowListener(false)
  const nats = new FakeNats()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      client: listener.client,
      connection: nats,
    }),
  )
  let removing: Promise<unknown> | undefined
  let following: Promise<unknown> | undefined
  try {
    const followedAt = Date.now()
    await session.follow([topic])
    setSystemTime(new Date(followedAt + 10 * 60_000))
    removing = session.unfollow([topic])
    await waitFor(async () => listener.held(), "the held unsubscribe")
    setSystemTime(new Date(followedAt + 20 * 60_000))
    following = session.follow([topic])
    const storedAt = new Date(followedAt + 15 * 60_000).toISOString()
    relayRemoval(nats, "held-stale-removal", [topic], 1, storedAt)
    await nats.settled("_INBOX.held-stale-removal")
    const followedWhileHeld = session.topics().includes(topic)
    listener.answer.resolve()
    const removal = await removing
    await following
    relayRemoval(nats, "held-stale-removal", [topic], 1, storedAt, {
      reply: "_INBOX.held-stale-removal-again",
      delivered: 2,
    })
    const redelivered = await nats.settled("_INBOX.held-stale-removal-again")
    await session.follow(["notifications.team.claude-held-refollow-barrier"])
    expect({
      removal,
      followedWhileHeld,
      redelivered,
      wire: listener.removals,
      followed: session.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({
      removal: { removed: [topic] },
      followedWhileHeld: true,
      redelivered: "done",
      wire: [[topic]],
      followed: true,
      registered: true,
    })
  } finally {
    setSystemTime()
    listener.answer.resolve()
    await removing
    await following
    await session.shutdown()
  }
})

test("a topic followed again while its unsubscribe waits is saved before its registration, so after a restart a Dispatch removal stored before that follow leaves it followed", async () => {
  const topic = "notifications.team.claude-held-restart"
  const stateDirectory = scratchState()
  const stateFile = replayStateFile(stateDirectory, "ses_claude")
  const listener = refollowListener(false)
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const firstNats = new FakeNats()
  const first = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client: listener.client, connection: firstNats }),
  )
  const followedAt = Date.now()
  let removing: Promise<unknown> | undefined
  let following: Promise<unknown> | undefined
  try {
    await first.follow([topic])
    setSystemTime(new Date(followedAt + 10 * 60_000))
    removing = first.unfollow([topic])
    await waitFor(async () => listener.held(), "the held unsubscribe")
    await waitFor(
      async () => (await readReplayState(stateFile)).state?.unfollowed?.includes(topic) === true,
      "the unsubscribe's removal owed in the state file",
    )
    setSystemTime(new Date(followedAt + 20 * 60_000))
    following = first.follow([topic])
    firstNats.emitRelay("ses_claude", {
      subject: directSubject,
      seq: 2,
      reply: "_INBOX.held-restart-barrier",
      raw: deliveryRaw,
    })
    await waitFor(
      async () => firstNats.repliesOn("_INBOX.held-restart-barrier").includes("done"),
      "the message written after the follow",
    )
  } finally {
    await first.shutdown()
    setSystemTime()
    listener.answer.resolve()
    await removing
    await following
  }
  const secondNats = new FakeNats()
  const second = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client: listener.client, connection: secondNats }),
  )
  try {
    relayRemoval(
      secondNats,
      "held-restart-stale-removal",
      [topic],
      3,
      new Date(followedAt + 15 * 60_000).toISOString(),
    )
    await secondNats.settled("_INBOX.held-restart-stale-removal")
    await second.follow(["notifications.team.claude-held-restart-barrier"])
    expect({
      wire: listener.removals,
      followed: second.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({ wire: [[topic]], followed: true, registered: true })
  } finally {
    await second.shutdown()
  }
})

test("an unsubscribe the listener refuses after its topic was followed again keeps the original follow, so a message stored during it is shown", async () => {
  const topic = "notifications.team.claude-refollowed-refused"
  const listener = refollowListener(true)
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      client: listener.client,
      connection: nats,
      notifier,
    }),
  )
  try {
    const { followedAt, removal } = await followAgainWhileRemovalWaits(session, listener, topic)
    const label = "claude-refollowed-original-interval"
    const reply = `_INBOX.${label}`
    nats.emitRelay("ses_claude", {
      subject: topic,
      seq: 1,
      reply,
      storedAt: new Date(followedAt + 5 * 60_000).toISOString(),
      raw: JSON.stringify({
        event_id: label,
        source: "agent",
        source_session: "ses_peer",
        topic,
        dedupe_key: `delivery-${label}`,
        issued_at: 1,
        payload_summary: label,
      }),
    })
    await waitFor(async () => nats.repliesOn(reply).includes("done"), "the stored frame's answer")
    expect({
      removal,
      wire: listener.removals,
      shown: notifier.notifications.some(({ content }) => content.includes(label)),
      followed: session.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({
      removal: {
        removed: [],
        refused: [topic],
        registrationError: expect.stringContaining("interest_order_superseded"),
      },
      wire: [[topic]],
      shown: true,
      followed: true,
      registered: true,
    })
  } finally {
    setSystemTime()
    listener.answer.resolve()
    await session.shutdown()
  }
})

test("an unsubscribe of a qualified topic refused after its legacy twin was followed moves the original follow to the twin, so a message stored during it is shown", async () => {
  const qualified = "notifications.dispatch.issue.INFRA.INFRA-21"
  const legacy = "notifications.dispatch.issue.INFRA-21"
  const listener = refollowListener(true)
  const nats = new FakeNats()
  const notifier = new FakeNotifier()
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      client: listener.client,
      connection: nats,
      notifier,
    }),
  )
  try {
    const { followedAt, removal } = await followAgainWhileRemovalWaits(
      session,
      listener,
      qualified,
      legacy,
    )
    const label = "claude-twin-original-interval"
    const reply = `_INBOX.${label}`
    nats.emitRelay("ses_claude", {
      subject: qualified,
      seq: 1,
      reply,
      storedAt: new Date(followedAt + 5 * 60_000).toISOString(),
      raw: JSON.stringify({
        event_id: label,
        source: "agent",
        source_session: "ses_peer",
        topic: qualified,
        dedupe_key: `delivery-${label}`,
        issued_at: 1,
        payload_summary: label,
      }),
    })
    await waitFor(async () => nats.repliesOn(reply).includes("done"), "the stored frame's answer")
    expect({
      removal,
      wire: listener.removals,
      shown: notifier.notifications.some(({ content }) => content.includes(label)),
      followedQualified: session.topics().includes(qualified),
      followedLegacy: session.topics().includes(legacy),
    }).toEqual({
      removal: {
        removed: [],
        refused: [qualified],
        registrationError: expect.stringContaining("interest_order_superseded"),
      },
      wire: [[qualified]],
      shown: true,
      followedQualified: false,
      followedLegacy: true,
    })
  } finally {
    setSystemTime()
    listener.answer.resolve()
    await session.shutdown()
  }
})

test("an unsubscribe the listener refuses while the session stops with its registration kept is recorded, so the restarted session follows the topic and sends no removal", async () => {
  const topic = "notifications.team.claude-refused-at-stop"
  const stateDirectory = scratchState()
  const stateFile = replayStateFile(stateDirectory, "ses_claude")
  const listener = refollowListener(true)
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const start = () =>
    startChannelSession(sessionOptions(identity, stateDirectory, { client: listener.client }))
  const first = await start()
  let removal: unknown
  try {
    await first.follow([topic])
    const removing = first.unfollow([topic])
    await waitFor(async () => listener.held(), "the held unsubscribe")
    await waitFor(
      async () => (await readReplayState(stateFile)).state?.unfollowed?.includes(topic) === true,
      "the unsubscribe's removal owed in the state file",
    )
    const stopping = first.shutdown(async () => true)
    listener.answer.resolve()
    removal = await removing
    await stopping
  } finally {
    listener.answer.resolve()
    await first.shutdown()
  }
  const second = await start()
  try {
    expect({
      removal,
      wire: listener.removals,
      followed: second.topics().includes(topic),
      registered: listener.entry.has(topic),
    }).toEqual({
      removal: {
        removed: [],
        refused: [topic],
        registrationError: expect.stringContaining("interest_order_superseded"),
      },
      wire: [[topic]],
      followed: true,
      registered: true,
    })
  } finally {
    await second.shutdown()
  }
})

test.each(["accepted", "superseded"] as const)(
  "an unsubscribe of a role's topic and a public topic sends the listener only the public topic, and the role's topic stays removed (%s)",
  async (outcome) => {
    const roleTopic = "notifications.role.reviewer"
    const issueTopic = "notifications.dispatch.issue.DSP-17"
    const entry = new Set([directSubject])
    const removals: (readonly string[])[] = []
    const client = recordingClient([], {
      getInterest: async (sessionID) => ({ ...noInterest(sessionID), topics: [...entry] }),
      subscribe: async (input) => {
        for (const followed of input.topics) entry.add(followed)
        return { ...noInterest(input.sessionID), topics: [...entry] }
      },
      unsubscribe: listenerRemovals(async (topics) => {
        removals.push(topics)
        if (outcome === "superseded") return supersededAnswer()
        for (const removed of topics) entry.delete(removed)
        return Response.json({ removed: topics })
      }),
    })
    const identity = new SessionIdentity("ses_claude", "/tmp")
    const session = await startChannelSession(sessionOptions(identity, scratchState(), { client }))
    try {
      await session.follow([roleTopic, issueTopic])
      const answer = await executeEnvoyTool(
        toolRuntime(identity, client, session),
        "envoy_unsubscribe",
        { topics: [roleTopic, issueTopic] },
      )
      expect({
        removals,
        answer,
        followedRole: session.topics().includes(roleTopic),
        followedIssue: session.topics().includes(issueTopic),
        registeredIssue: entry.has(issueTopic),
      }).toEqual(
        outcome === "accepted"
          ? {
              removals: [[issueTopic]],
              answer: { removed: [roleTopic, issueTopic], kept: [] },
              followedRole: false,
              followedIssue: false,
              registeredIssue: false,
            }
          : {
              removals: [[issueTopic]],
              answer: {
                removed: [roleTopic],
                kept: [],
                refused: [issueTopic],
                registrationError: expect.stringContaining("interest_order_superseded"),
              },
              followedRole: false,
              followedIssue: true,
              registeredIssue: true,
            },
      )
    } finally {
      await session.shutdown()
    }
  },
)

test("a topic unfollowed before the first good read of the interests is not adopted back by that read", async () => {
  const stateDirectory = scratchState()
  const topic = "notifications.dispatch.issue.DSP-9"
  const entry = new Set<string>([directSubject])
  let listenerUp = false
  let releasing = true
  let reads = 0
  const registered: Array<readonly string[]> = []
  const client = recordingClient([], {
    getInterest: async (sessionID) => {
      reads++
      if (!listenerUp) throw new Error("listener degraded")
      return { ...noInterest(sessionID), topics: [...entry] }
    },
    subscribe: async (input) => {
      registered.push([...input.topics])
      for (const subscribed of input.topics) entry.add(subscribed)
      return noInterest(input.sessionID)
    },
    unsubscribe: async (input) => {
      if (!releasing) throw new Error("the listener is down")
      for (const released of input.topics) entry.delete(released)
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const scheduled: Array<() => void> = []
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client,
      heartbeatMs: 10_000,
      handoffPid: 991,
      scheduleRetry: (run) => {
        scheduled.push(run)
        return () => undefined
      },
    }),
  )

  try {
    await waitFor(
      async () => reads >= 2 && scheduled.length === 1,
      "two failed reads of the interests",
    )
    await session.follow([topic])
    expect(entry.has(topic)).toBe(true)
    releasing = false
    const answer = await executeEnvoyTool(
      toolRuntime(identity, client, session),
      "envoy_unsubscribe",
      {
        topics: [topic],
      },
    )
    expect(answer).toEqual({
      removed: [topic],
      kept: [],
      registrationError: "the listener is down",
    })
    expect(session.topics()).not.toContain(topic)
    expect(entry.has(topic)).toBe(true)
    const registrationsBefore = registered.length

    listenerUp = true
    scheduled[0]?.()
    await waitFor(async () => reads >= 3, "the first read of the interests that succeeds")
    await settled()

    expect(session.topics()).not.toContain(topic)
    expect(registered.slice(registrationsBefore).flat()).not.toContain(topic)
  } finally {
    await session.shutdown()
  }
})

test("an unsubscribe of an explicit empty topic list removes nothing, and one with no list removes every followed topic", async () => {
  const stateDirectory = scratchState()
  const releases: Array<readonly string[]> = []
  const client = recordingClient([], {
    unsubscribe: async (input) => {
      releases.push(input.topics)
    },
  })
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const session = await startChannelSession(sessionOptions(identity, stateDirectory, { client }))
  const runtime = toolRuntime(identity, client, session)
  const followed = ["notifications.dispatch.issue.DSP-2", "notifications.team.deploy"]

  try {
    await session.follow(followed)
    const none = await executeEnvoyTool(runtime, "envoy_unsubscribe", { topics: [] })
    expect(none).toEqual({ removed: [], kept: [] })
    expect(releases).toEqual([])
    expect(session.topics()).toEqual([directSubject, ...followed])

    const all = await executeEnvoyTool(runtime, "envoy_unsubscribe", {})
    expect(all).toEqual({ removed: followed, kept: [] })
    expect(releases).toEqual([followed])
    expect(session.topics()).toEqual([directSubject])
  } finally {
    await session.shutdown()
  }
})

test.each(["as the caller wrote it", "rewritten to the new form"] as const)(
  "a followed Dispatch issue topic the record keeps %s is never released by a heartbeat that releases a topic the session does not follow",
  async (form) => {
    const followed = legacyDispatchIssueSubject("INFRA-12", ">")
    const base = followed.slice(0, -".>".length)
    const unfollowed = "notifications.team.claude-unfollowed-drift"
    const store = (topic: string): string =>
      form === "rewritten to the new form" && topic.startsWith(DISPATCH_ISSUE_TOPIC_PREFIX)
        ? canonicalTopic(topic).canonical
        : topic
    const listener = logicalListener(false, store)
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
        client: listener.client,
        heartbeatMs: 20,
      }),
    )
    try {
      await session.follow([followed])
      listener.entry.add(unfollowed)
      await waitFor(
        async () => listener.removals.length > 0,
        "the heartbeat's release of the topic the session does not follow",
      )
      const before = listener.registrations.length
      await waitFor(
        async () => listener.registrations.length >= before + 2,
        "two registrations after the release",
      )
      expect({
        wire: listener.removals,
        registered: [...listener.entry].sort(),
        followed: session.topics().includes(followed),
      }).toEqual({
        wire: [[unfollowed]],
        registered: [directSubject, store(base), store(followed)].sort(),
        followed: true,
      })
    } finally {
      await session.shutdown()
    }
  },
)
