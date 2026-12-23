import { afterEach, expect, jest, spyOn, test } from "bun:test"
import {
  BUS_UNANSWERED_PREFIX,
  canonicalTopic,
  LISTENER_CALL_TIMEOUT_MS,
  legacyDispatchIssueSubject,
  SESSION_HEARTBEAT_MS,
  uncapturedTopicWarning,
} from "@legion/contracts"
import { createEnvoyClient, EnvoyApiError, type EnvoyClient } from "@legion/envoy-client/transport"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import {
  type ChannelSession,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { SessionIdentity, sessionHandoffFile, writeSessionHandoff } from "../src/session-identity"
import {
  directSubject,
  type FakeClient,
  FakeNats,
  noInterest,
  recordingClient,
  sessionOptions,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

function relayRemoval(nats: FakeNats, event: string, topics: readonly string[], seq = 1): void {
  nats.emitRelay("ses_claude", {
    subject: directSubject,
    seq,
    reply: `_INBOX.${event}`,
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
})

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

test("the shutdown DELETE is one attempt of the listener's timeout, the call's last, so a trade still unanswered cannot hold it past the pane's kill grace", async () => {
  // With two attempts, a trade still unanswered at stop holds the first back to its 4 s share and
  // the DELETE leaves at about 8 s, after the 5 s between SIGTERM and SIGKILL. One attempt goes
  // without the credential at its share's end instead.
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

    // Both the base and the wildcard leave the session, and the removal's own registry write
    // names the topic it named; the heartbeat's reconciliation takes the rest of the entry back
    // in line with what the session follows.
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
    // The relay subject (consumer delivery) is the whole subscription set: a registered topic is
    // what the session's consumer is filtered on, never a subscription of its own.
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
    // Both are already out of local state; re-follow one before any heartbeat
    // reconciles. A stale retry replaying the failure-time topic list would strip
    // it right back out; reconciliation, driven by live forwarder.topics(), must not.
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

// The listener answers its bus-outage 503 also after it wrote the entry, when only the update of
// the consumer's filter met a NATS reconnect, so the line that says the removal could not be
// dropped from the registry is for every other failure.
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
  // The session's timers run on the fake clock, which the row moves; the file's afterEach puts
  // the real clock back.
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
  // The one extra call the failed tick buys, read rather than waited out: a session waits
  // 20–40 s for it, and this fires it by hand.
  const scheduled: { readonly delayMs: number; readonly run: () => void }[] = []
  // A handoff pid makes startup request one heartbeat without waiting out the 10 s
  // interval below, which otherwise contributes no tick in this test's window. No
  // handoff file exists, so that tick's adoptHandoff no-ops, and the watcher's
  // zeroed-stat callback for the missing file must not request a second tick.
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
    // One at startup (`syncRegisteredInterests`, swallowed there) and one from the heartbeat the
    // handoff pid requests. The call that failure buys waits out a delay rather than going at
    // once, so a listener that is already slow is not asked again in the same breath.
    await turnsUntil(
      "the startup read, the first reconciliation attempt, and the one extra call it schedules",
      () => getInterestAttempts >= 2 && scheduled.length === 1,
      { each: () => jest.advanceTimersByTime(1) },
    )
    expect(scheduled[0]?.delayMs).toBeGreaterThanOrEqual(20_000)
    expect(scheduled[0]?.delayMs).toBeLessThanOrEqual(40_000)
    scheduled[0]?.run()
    await turnsUntil("the extra call itself", () => getInterestAttempts >= 3)
    // The guard holds when nothing further happens in a window, and nothing else here gives an
    // event to wait for instead: 150 ms of the fake clock, a millisecond and a turn of the event
    // loop at a time, in which a hot loop would run many times (measured: about 9,000 in 300 ms
    // without the guard).
    for (let ms = 0; ms < 150; ms += 1) {
      jest.advanceTimersByTime(1)
      await turn()
    }
    expect(getInterestAttempts).toBe(3)
    // The extra call failed too: the session waits for the next heartbeat rather than asking
    // for a second one.
    expect(scheduled).toHaveLength(1)
  } finally {
    await session.shutdown()
  }
})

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
      // The symptom from production: the registration call itself times out under listener load.
      if (registryDown) throw new Error("The operation timed out.")
      registered += 1
      return noInterest()
    },
  })
  // The extra call a failed tick buys, read rather than waited out: its delay is the assertion,
  // and the call itself is fired here, so the test spends none of the seconds a session does.
  const scheduled: { readonly delayMs: number; readonly run: () => void }[] = []
  // The handoff file is this test's tick: the server polls it, and one naming the id the session
  // already has adopts nothing, leaving a plain heartbeat behind it. The interval is the
  // production 90 s, so every call here is one a failure or this test asked for.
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

    // A tick whose registration times out buys one extra call, well short of the 90 s the
    // interval would otherwise leave the session unregistered for.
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

// The resolver outage of the rows below, on the row's own clock: as long as a whole machine's
// resolver failed for, and longer than the 20 s a failed tick's one extra call can wait.
const OUTAGE_MS = 35_000
// The longest wait of the backoff a registration that reached no listener is retried on.
const WITHIN_MS = 15_000

interface Sent {
  readonly atMs: number
  readonly sessionID: string
  readonly accepted: boolean
}

/** The transport itself, over a fetch that meets what Bun's meets for a name that does not
 *  resolve (measured on Bun 1.4.4), so a session reads the error the transport throws. */
function unresolvedListener(): EnvoyClient {
  return createEnvoyClient({
    baseUrl: "http://listener",
    fetch: (async () => {
      throw Object.assign(new TypeError("getaddrinfo ENOTFOUND listener"), {
        code: "ENOTFOUND",
        syscall: "getaddrinfo",
      })
    }) as unknown as typeof fetch,
    retry: false,
  })
}

/** What a row's event is handed: the session's connection, and its handoff file, which a
 *  `/clear` writes with the id it moves the session to. */
interface OutageSession {
  readonly nats: FakeNats
  readonly handoff: string
}

/**
 * One session whose listener's name does not resolve from 0 to `OUTAGE_MS` on a clock the row
 * drives: its heartbeat ticks every `SESSION_HEARTBEAT_MS` from `tickAtMs` (the handoff file,
 * naming the id the session is on, is the tick), and its scheduled retries and `events` run in
 * time order, each once the registration it sends has been answered. The session starts one
 * interval before `tickAtMs`. Answers each registration, when it was sent, for which id and
 * whether it was accepted, until one whole interval after the first one accepted once the name
 * resolves again, so a retry still owed after that one shows; and what the session wrote on
 * stderr. Every draw is 0, so the waits are the low ends of their ranges.
 */
async function registrationsThroughOutage(
  tickAtMs: number,
  events: readonly {
    readonly atMs: number
    readonly run: (session: OutageSession) => unknown
  }[] = [],
): Promise<{ readonly sent: readonly Sent[]; readonly stderr: readonly string[] }> {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const claudePid = 994
  const identity = new SessionIdentity("ses_claude", "/tmp")
  let now = tickAtMs - SESSION_HEARTBEAT_MS
  const sent: Sent[] = []
  const unresolved = unresolvedListener()
  const client = recordingClient([], {
    subscribe: async (input) => {
      const accepted = now < 0 || now >= OUTAGE_MS
      sent.push({ atMs: now, sessionID: input.sessionID, accepted })
      return accepted ? noInterest(input.sessionID) : unresolved.subscribe(input)
    },
  })
  type Timer = { atMs: number; readonly run: () => unknown; readonly tick?: true }
  const handoff = sessionHandoffFile(stateDirectory, claudePid)
  const timers: Timer[] = [
    { atMs: tickAtMs, run: () => writeSessionHandoff(handoff, identity.id), tick: true },
    ...events.map((event) => ({ atMs: event.atMs, run: () => event.run({ nats, handoff }) })),
  ]
  const stderr: string[] = []
  const written = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    stderr.push(String(chunk))
    return true
  })
  const draws = spyOn(Math, "random").mockReturnValue(0)
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      connection: nats,
      client,
      heartbeatMs: SESSION_HEARTBEAT_MS,
      handoffPid: claudePid,
      // A dropped retry leaves the row's clock, as a cleared timer leaves the process's.
      scheduleRetry: (run, delayMs) => {
        const timer: Timer = { atMs: now + delayMs, run }
        timers.push(timer)
        return () => {
          if (timers.includes(timer)) timers.splice(timers.indexOf(timer), 1)
        }
      },
    }),
  )
  try {
    await waitFor(
      async () => sent.length >= 2,
      "the registrations startup and the tick it asks for make",
    )
    const endsAt = () => {
      const restored = restoredAfter(sent)
      return restored === undefined
        ? OUTAGE_MS + SESSION_HEARTBEAT_MS * 2
        : restored + SESSION_HEARTBEAT_MS
    }
    for (;;) {
      timers.sort((a, b) => a.atMs - b.atMs)
      const next = timers[0]
      if (next === undefined || next.atMs > endsAt()) break
      timers.shift()
      now = next.atMs
      if (next.tick) timers.push({ ...next, atMs: now + SESSION_HEARTBEAT_MS })
      const before = sent.length
      await next.run()
      await waitFor(async () => sent.length > before, `a registration at ${now} ms`)
      await settled()
      await settled()
    }
    return { sent: sent.filter((each) => each.atMs >= 0), stderr }
  } finally {
    draws.mockRestore()
    await session.shutdown()
    written.mockRestore()
  }
}

function restoredAfter(sent: readonly Sent[]): number | undefined {
  return sent.find((each) => each.accepted && each.atMs >= OUTAGE_MS)?.atMs
}

/** When each registration after the first one accepted once the name resolves again was sent:
 *  the plain heartbeat's alone, unless a retry was still owed. */
function sentAfterRestored(sent: readonly Sent[]): number[] {
  const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY
  return sent.filter((each) => each.atMs > restored).map(({ atMs }) => atMs)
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
    "envoy-channel: this session receives nothing (POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND); registering again within 15 s until a registration is accepted\n",
  ])
  expect(stderr.filter((line) => line.includes("registry heartbeat failed"))).toEqual([
    "envoy-channel: registry heartbeat failed (POST http://listener/v1/interests/subscribe got no answer: getaddrinfo ENOTFOUND); retrying within 15 s until a registration is accepted\n",
  ])
  expect(stderr.filter((line) => line.includes("every heartbeat"))).toEqual([])
})

test("a session whose first registration at start reaches no listener registers within 15 s of the name resolving again", async () => {
  // The session starts at 0, inside the outage, and its first tick is 90 s later.
  const { sent } = await registrationsThroughOutage(SESSION_HEARTBEAT_MS)
  expect(sent[0]).toEqual({ atMs: 0, sessionID: "ses_claude", accepted: false })
  expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS])
})

test("a reconnect's registration that reached no listener is retried within 15 s, not left to the next heartbeat", async () => {
  // The last tick was accepted just before the outage, so the next is 89 s into it.
  const { sent } = await registrationsThroughOutage(-1_000, [
    { atMs: 34_000, run: ({ nats }) => nats.emitStatus("reconnect") },
  ])
  expect(sent[0]).toEqual({ atMs: 34_000, sessionID: "ses_claude", accepted: false })
  expect(restoredAfter(sent)).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([89_000])
})

test("a /clear whose registration of the new id reached no listener is retried within 15 s, not left to the next heartbeat", async () => {
  // The handoff deletes the old id's record and then registers the new one, as the resolver
  // fails: until the new id is registered, the session is reachable under neither.
  const { sent } = await registrationsThroughOutage(-1_000, [
    { atMs: 34_000, run: ({ handoff }) => writeSessionHandoff(handoff, "ses_cleared") },
  ])
  expect(sent[0]).toEqual({ atMs: 34_000, sessionID: "ses_cleared", accepted: false })
  const restored = sent.find((each) => each.accepted && each.atMs >= OUTAGE_MS)
  expect(restored?.sessionID).toBe("ses_cleared")
  expect(restored?.atMs).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([89_000])
})

test("registrations that reach no listener share one retry, whichever path sent them", async () => {
  // The tick fails at 0 and the session owes the retry; the reconnect's registration at 2 s is
  // sent while that retry waits. A second retry beside the first would show as two registrations
  // closer together than the one before them.
  const { sent } = await registrationsThroughOutage(0, [
    { atMs: 2_000, run: ({ nats }) => nats.emitStatus("reconnect") },
  ])
  const restored = restoredAfter(sent) ?? Number.POSITIVE_INFINITY
  expect(restored).toBeLessThanOrEqual(OUTAGE_MS + WITHIN_MS)
  const retries = sent
    .filter((each) => each.atMs !== 2_000 && each.atMs <= restored)
    .map(({ atMs }) => atMs)
  const gaps = retries.slice(1).map((atMs, index) => atMs - (retries[index] ?? 0))
  expect(gaps.every((gap, index) => gap > 0 && gap >= (gaps[index - 1] ?? 0))).toBe(true)
  expect(Math.max(...gaps)).toBeLessThanOrEqual(WITHIN_MS)
  expect(sentAfterRestored(sent)).toEqual([SESSION_HEARTBEAT_MS])
})

test("a registration a reconnect has accepted drops the retry the session owed, and the heartbeat alone follows", async () => {
  // The tick at 30 s fails, and its retries until the one due at 37.5 s; the reconnect at 36 s,
  // after the name resolves again, is accepted first.
  const { sent } = await registrationsThroughOutage(30_000, [
    { atMs: 36_000, run: ({ nats }) => nats.emitStatus("reconnect") },
  ])
  expect(restoredAfter(sent)).toBe(36_000)
  expect(sentAfterRestored(sent)).toEqual([120_000])
})

test("a short retry that comes while a heartbeat is under way stays owed, and is sent once that heartbeat ends with no registration sent", async () => {
  const stateDirectory = scratchState()
  const nats = new FakeNats()
  const claudePid = 996
  const unresolved = unresolvedListener()
  let resolving = true
  const registered: string[] = []
  let deletes = 0
  let deleteAnswer: Promise<void> = Promise.resolve()
  const client = recordingClient([], {
    subscribe: async (input) => {
      if (!resolving) return unresolved.subscribe(input)
      registered.push(input.sessionID)
      return noInterest(input.sessionID)
    },
    unregisterSession: async (input) => {
      deletes += 1
      await deleteAnswer
      if (!resolving) await unresolved.unregisterSession(input)
    },
  })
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
      client,
      heartbeatMs: SESSION_HEARTBEAT_MS,
      handoffPid: claudePid,
      scheduleRetry: (run, delayMs) => {
        scheduled.push({ delayMs, run })
        return () => undefined
      },
    }),
  )
  try {
    await waitFor(
      async () => registered.length >= 2,
      "the registrations startup and the tick it asks for make",
    )
    resolving = false
    nats.emitStatus("reconnect")
    await waitFor(async () => scheduled.length === 1, "the retry the reconnect's registration owes")

    // A `/clear` starts a heartbeat, which waits on the old id's DELETE; the retry comes then.
    const held = Promise.withResolvers<void>()
    deleteAnswer = held.promise
    await writeSessionHandoff(sessionHandoffFile(stateDirectory, claudePid), "ses_cleared")
    await waitFor(async () => deletes === 1, "the handoff's DELETE of the old id")
    scheduled[0]?.run()
    await settled()
    // The DELETE reaches no listener either: that heartbeat ends having sent no registration.
    held.resolve()
    await waitFor(
      async () => stderr.some((line) => line.includes("registry heartbeat failed")),
      "the handoff's heartbeat to fail",
    )
    // A second timer, while the first retry's tick found the heartbeat under way: still the
    // short retry, not the 20 s extra call a heartbeat's failure owes.
    expect(scheduled).toHaveLength(2)
    expect(scheduled[1]?.delayMs).toBeLessThanOrEqual(WITHIN_MS)

    resolving = true
    scheduled[1]?.run()
    await waitFor(
      async () => registered.includes("ses_cleared"),
      "the retry to register the new id",
    )
  } finally {
    draws.mockRestore()
    await session.shutdown()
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
  // A scheduler that ran it anyway: the stopped session sends nothing.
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
      // The listener is down for exactly the startup read — a redeploy landing on
      // a plugin reload — and healthy from then on.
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
    // A read the session never completed is not evidence that the entry drifted.
    // Nothing restores a topic deleted from it: `unregisterSession` leaves the
    // interests entry behind, so the stripped one is what the next resume reads.
    expect([...entry].sort()).toEqual([directSubject, alreadyRegistered])
    // Adopting it is also what stops the session being deaf to it until a restart.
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
      // The pair of the test above, with the error kind that separates the two
      // conjuncts of the not-found predicate. A plain `Error` is rethrown by any
      // form of it; an `EnvoyApiError` carrying a status that is not 404 is
      // rethrown only while the status is still checked. Dropping that conjunct
      // leaves something that still reads as a not-found handler, and no other
      // test in this suite objects: the read is swallowed as an absence, the adopt
      // branch completes over an empty list and sets the gate, and because
      // adoption runs once the session never hears this topic again.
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
    // And the gate staying shut is what keeps the entry whole: a session that
    // adopted nothing would read every topic in it as drift on the next tick.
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
    // The tick is past the entry check and suspended on the read when shutdown
    // empties the forwarder, so a check evaluated before the await passes going in
    // and finds an empty topic list coming out — every topic drift, the direct
    // subject with them.
    const shuttingDown = session.shutdown()
    await waitFor(async () => session.topics().length === 0, "the forwarder to close")
    release.resolve()
    await shuttingDown
    // The assertion is that the resumed tick does not write to the registry at
    // all, not that the entry happens to survive: keeping the direct subject out of
    // the drift set on its own caps the damage at `[[DSP-2]]` — the entry survives
    // and still holds the direct subject while a live subscription is silently
    // deleted from durable state anyway. Only re-checking `shuttingDown` after the
    // read gets to no write. (Without either, the drift set is both topics, and the
    // real listener deletes the entry outright rather than emptying it:
    // `removeInterestTopics` calls `deleteInterest`, internal/store/kv.go, and the
    // deregistration behind it removes only the sessions row, so a `--resume`
    // before `Registry.Reap` reads nothing back.)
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

// No topic is judged uncaptured here on the stream subjects this build was compiled with: the
// listener judges that on the deployed stream's, which during a roll hold a newer build's too, so
// every followed topic is registered (`registrationTopics`). The caller of the `envoy_subscribe`
// tool is shown the listener's uncaptured-topic warning only for a topic it named in this call: not
// for the base an `X.>` adds (`expandSubscriptionTopics`), nor for another topic the session
// follows (`warningsForNamedTopics`). `notifications.x.y` stands for a topic only a newer build's
// subject captures (`notifications.x.>`, which this build does not compile).
test("registers a topic no compiled stream subject captures, however it was followed, and shows the listener's warning only for a topic the caller named", async () => {
  const calls: string[] = []
  const nats = new FakeNats(calls)
  const stateDirectory = scratchState()
  // What the listener, reading the deployed stream, finds nothing captures yet.
  const uncaptured = new Set([
    "notifications.team",
    "notifications.lxspec.probe",
    "notifications.y.z",
  ])
  const subscribes: Array<readonly string[]> = []
  const client = recordingClient(calls, {
    getInterest: async () => ({
      ...noInterest(),
      // The row an earlier build left: it expanded `notifications.team.>` to the bare base
      // beside it, which no stream subject captures.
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
    // The bare base came back with the row, is followed, and every registration carries it.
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

    // A wildcard whose base no stream subject captures: the base is registered, and its warning,
    // like the restored `notifications.team`'s, is not shown, since the caller named neither.
    expect(await subscribe(["notifications.y.z.>"])).not.toHaveProperty("warnings")
    expect(subscribes.at(-1)).toEqual([
      directSubject,
      "notifications.team",
      "notifications.team.deploys",
      "notifications.y.z",
      "notifications.y.z.>",
    ])

    // A topic the caller named itself still has its warning shown, and that one alone.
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

    // `follow` answers the same: the base's warning is left out, a named topic's kept.
    expect(await session.follow(["notifications.w.v.>", "notifications.lxspec.probe"])).toEqual({
      added: ["notifications.w.v", "notifications.w.v.>"],
      warnings: [uncapturedTopicWarning("notifications.lxspec.probe", "ses_claude")],
    })
  } finally {
    await session.shutdown()
  }
})

/** The tools' runtime over `session`, as `runEnvoyChannelServer` builds it. */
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

// pi-envoy's `envoy_subscribe` answers a registration that failed as a success that names the
// error, and records the follow (`packages/pi-envoy/extensions/envoy.ts`, the subscribe case). A
// tool that throws there records nothing, so a restart forgets the topic.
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

// pi-envoy's `envoy_unsubscribe` sends the listener no role's topic: the listener's release of one
// frees this process's role claim, and the role claim holds that topic, not the follow. The topic
// still leaves the follows. The answer carries an empty `kept`, which pi-envoy leaves out.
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

    // Every other topic is still released, and the role's topic is never in the release.
    await session.follow([roleTopic])
    const all = await executeEnvoyTool(runtime, "envoy_unsubscribe", {})
    expect(releases).toEqual([[issueTopic]])
    expect(all).toEqual({ removed: [issueTopic, roleTopic], kept: [] })
  } finally {
    await session.shutdown()
  }
})

// pi-envoy's `envoy_unsubscribe` answers a release that failed as a success that names the error.
// The topics stay unfollowed and recorded, and the heartbeat's interest reconciliation takes them
// out of the entry.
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

// The first read of the interests that succeeds adopts the entry's topics, because before it the
// followed set holds only the direct subject. A topic the session unfollowed while no read had
// succeeded - the startup read failed with anything but a 404 - is still in the entry when its
// release failed too, and that adopt must not follow it again: the person unsubscribed.
// pi-envoy's resume follows the entry's topics too, and both clients release such a topic by one
// rule, `releasedOnResume` in @legion/envoy-client/delivery-ledger, which states when it holds.
test("a topic unfollowed before the first good read of the interests is not adopted back by that read", async () => {
  const stateDirectory = scratchState()
  const topic = "notifications.dispatch.issue.DSP-9"
  // The listener's entry: a registration merges its topics in, and only a release takes one out.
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
  // The reconciliation's one extra call after a failed read, fired by hand.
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
    // The startup read and the read of the heartbeat the handoff pid requests both fail: no read
    // of the interests has succeeded yet.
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
    // The release failed, so the entry still holds the topic when the listener answers again.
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

// pi-envoy's `envoy_unsubscribe` reads an explicit empty `topics` as no topic named, so it removes
// nothing, and an absent `topics` as every topic the session follows (`topicsFor`).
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

// The listener's record keeps each topic as its caller wrote it, the old form of an issue's name
// included (packages/envoy/internal/store/legacy_topics.go), and the heartbeat's reconciliation
// (`syncRegisteredInterests`) unsubscribes every topic of the record the session does not follow
// by that exact name. So a session that follows an issue in the old form reads its record back as
// its own and unsubscribes nothing. The second row is the control the first leans on: a record
// rewritten to the new form reads to this very comparison as a lost registration, unsubscribed on
// one heartbeat and written back by the next, so a store that rewrote it would show here.
test("a followed topic the record keeps in its old form is never unsubscribed, where a rewritten one would be", async () => {
  const followed = legacyDispatchIssueSubject("INFRA-12", ">")
  const rewritten = canonicalTopic(followed).canonical
  expect(rewritten).toBe("notifications.dispatch.issue.INFRA.INFRA-12.>")
  for (const { name, store, unsubscribed } of [
    { name: "as the caller wrote it", store: (topic: string) => topic, unsubscribed: false },
    {
      name: "rewritten to the new form",
      store: (topic: string) => canonicalTopic(topic).canonical,
      unsubscribed: true,
    },
  ]) {
    const stateDirectory = scratchState()
    const entry = new Set<string>()
    const unsubscribes: string[] = []
    let reads = 0
    const client = recordingClient([], {
      subscribe: async (input) => {
        for (const topic of input.topics) entry.add(store(topic))
        return noInterest()
      },
      unsubscribe: async (input) => {
        unsubscribes.push(...input.topics)
        for (const topic of input.topics) entry.delete(topic)
      },
      getInterest: async (sessionID) => {
        reads++
        return { ...noInterest(), session_id: sessionID, topics: [...entry] }
      },
    })
    const session = await startChannelSession(
      sessionOptions(new SessionIdentity("ses_claude", "/tmp"), stateDirectory, {
        connection: new FakeNats(),
        client,
        heartbeatMs: 20,
      }),
    )
    try {
      await session.follow([followed])
      const followedAt = reads
      await waitFor(async () => reads >= followedAt + 3, `three heartbeats with the record ${name}`)
      expect(unsubscribes.includes(rewritten), name).toBe(unsubscribed)
      if (!unsubscribed) expect(unsubscribes, name).toEqual([])
      expect(session.topics(), name).toContain(followed)
    } finally {
      await session.shutdown()
    }
  }
})
