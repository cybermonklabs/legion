import { afterEach, expect, jest, spyOn, test } from "bun:test"
import * as fsPromises from "node:fs/promises"
import { mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join, resolve } from "node:path"
import { agentStreamControlSubject, legacyAgentSubject } from "@legion/contracts"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer"
import {
  createEnvoyClient,
  EnvoyApiError,
  EnvoyUnreachedError,
} from "@legion/envoy-client/transport"
import { createLegionDaemonClient } from "@legion/pi-shared/daemon-client"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { settled as waitSettled } from "@legion/test-fixtures/wait"
import pkg from "../package.json" with { type: "json" }
import { LIVE_VIEW_READ_FAILED } from "../src/agent-stream-runner"
import {
  type ChannelNotifier,
  DELIVERY_FAILED_LINE,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import { inboundOffChannelSession } from "../src/envoy-off"
import { startLegionClaim } from "../src/legion-claim"
import { readRecordedTakes } from "../src/recorded-takes"
import {
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  deliveryRaw,
  directSubject,
  FakeNats,
  noInterest,
  openDelivery,
  optionsWithoutRecords,
  optionsWithRecords,
  recordingClient,
  settled,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { personPostFrame } from "./dispatch-frames"
import { startFakeMod } from "./fake-mod"
import { sessionModSocket } from "./mod-socket-scratch"
import { isolatePaneEnvironment } from "./pane-environment"
import { ROW_TIMEOUT_MS, startReopenServer } from "./reopen-server"
import { reportReleaseFailures, rowReleases } from "./row-release"

const releases = rowReleases()
isolatePaneEnvironment()

const scratchState = useScratchState()
afterEach(() => {
  jest.useRealTimers()
}, 150_000)
reportReleaseFailures(releases)

function held(): { readonly promise: Promise<void>; readonly resolve: () => void } {
  return Promise.withResolvers<void>()
}

const BOUND_MS = 300

async function boundClaim(unreachable: () => boolean = () => false) {
  const session = "0b9c2f4e-2d3a-4c55-9a1e-6f7d8e9a0b1c"
  const stateDirectory = scratchState()
  const configDir = scratchState()
  await mkdir(join(configDir, "projects", "p"), { recursive: true })
  await writeFile(join(configDir, "projects", "p", `${session}.jsonl`), "{}\n")
  const registered: Record<string, unknown> = JSON.parse(
    await readFile(
      resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", "register.json"),
      "utf8",
    ),
  )
  const daemonFetch = (async (input: string | URL | Request) =>
    new URL(input.toString()).pathname.endsWith("/claims/register")
      ? Response.json(registered)
      : new Response(null, { status: 204 })) as typeof fetch
  const booting = new AbortController()
  const deleting = held()
  const calls: string[] = []
  const lines: string[] = []
  let stops = 0
  const client = recordingClient(calls, {
    subscribe: async ({ sessionID }) => {
      if (unreachable()) {
        throw new EnvoyUnreachedError("POST http://envoy.test got no answer: ECONNREFUSED")
      }
      calls.push(`subscribe ${sessionID}`)
      return noInterest(sessionID)
    },
    getRole: async (role) => ({ role, holder: session, last_seen: 1, state: "live" }),
    unregisterSession: async ({ sessionID }) => {
      calls.push(`unregister ${sessionID}`)
      await deleting.promise
    },
  })
  const channel = await startChannelSession(
    optionsWithRecords(new SessionIdentity(session, "/tmp"), stateDirectory, {
      client,
      startSignal: booting.signal,
    }),
  )
  const claim = startLegionClaim({
    pane: { daemonUrl: "http://daemon.test", bootToken: "boot-1", configDir, launcherSaves: false },
    sessionID: session,
    daemon: createLegionDaemonClient("http://daemon.test", {
      pluginContract: daemonContract(pkg, import.meta.dir),
      fetch: daemonFetch,
    }),
    clientInstanceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90",
    client,
    session: channel,
    signal: booting.signal,
    log: (line) => lines.push(line),
    stop: () => {
      stops += 1
    },
    onFirstTurn: () => undefined,
    env: { LEGION_CLAIM_FIRST_TURN_BOUND_MS: String(BOUND_MS) },
    pollMs: 5,
  })
  return {
    session,
    stateDirectory,
    booting,
    deleting,
    calls,
    lines,
    stops: () => stops,
    channel,
    claim,
    claimToken: String(registered["claimToken"]),
  }
}

test("a Legion claim made while the listener is unreachable registers the session before it claims, and claims once", async () => {
  jest.useFakeTimers()
  let down = true
  const run = await boundClaim(() => down)
  const written = () => run.calls.filter((call) => call !== "getInterest")
  try {
    await run.claim.booted
    let ended = false
    const claimed = run.claim.claimed.then(() => {
      ended = true
    })
    const step = { each: () => jest.advanceTimersByTime(BOUND_MS) }
    await turnsUntil(
      "two failed tries, or the claim's end",
      () => run.lines.length >= 2 || ended,
      step,
    )
    expect(ended).toBe(false)
    expect(written()).toEqual([])
    for (const line of run.lines) expect(line).toContain("ECONNREFUSED")

    down = false
    await turnsUntil("the claim to land", () => ended, step)
    await claimed
    expect(run.stops()).toBe(0)
    expect(written()[0]).toBe(`subscribe ${run.session}`)
    expect(written().filter((call) => call.startsWith("setRole "))).toHaveLength(1)
  } finally {
    run.booting.abort()
    run.deleting.resolve()
    await run.channel.shutdown()
  }
})

test("a channel session the listener registered is not registered again for a claim", async () => {
  const run = await boundClaim()
  try {
    await waitSettled("the session's registration", run.channel.ensureRegistered())
    const registered = run.calls.length
    await run.channel.ensureRegistered()
    expect(run.calls).toHaveLength(registered)
  } finally {
    run.booting.abort()
    run.deleting.resolve()
    await run.channel.shutdown()
  }
})

test("the Legion claim's bound firing during shutdown() sends no claim and writes no role record", async () => {
  jest.useFakeTimers()
  const { session, stateDirectory, booting, deleting, calls, channel, claim } = await boundClaim()
  let stopping: Promise<void> | undefined
  try {
    await claim.booted
    booting.abort()
    stopping = channel.shutdown()
    await turnsUntil("the stop's DELETE", () => calls.includes(`unregister ${session}`))
    jest.advanceTimersByTime(BOUND_MS)
    await claim.claimed
    await settled()

    expect(calls.filter((call) => call.startsWith("setRole"))).toEqual([])
    expect(await readPersistedRole(roleStateFile(stateDirectory, session))).toBeUndefined()
  } finally {
    booting.abort()
    deleting.resolve()
    await stopping
    await channel.shutdown()
    jest.useRealTimers()
  }
})

test("control: the Legion claim's bound firing with no stop begun sends the claim and writes the role record", async () => {
  const { session, stateDirectory, booting, deleting, calls, channel, claim, claimToken } =
    await boundClaim()
  try {
    await claim.booted
    await claim.claimed

    expect(calls.filter((call) => call.startsWith("setRole"))).toEqual([
      `setRole ${session} ${claimToken} soft`,
    ])
    expect(await readPersistedRole(roleStateFile(stateDirectory, session))).toMatchObject({
      session_id: session,
      role: claimToken,
    })
  } finally {
    booting.abort()
    deleting.resolve()
    await channel.shutdown()
  }
})

async function followingSession(session: string, topic: string) {
  const deleting = held()
  const calls: string[] = []
  const client = recordingClient(calls, {
    unregisterSession: async ({ sessionID }) => {
      calls.push(`unregister ${sessionID}`)
      await deleting.promise
    },
  })
  const channel = await startChannelSession(
    optionsWithRecords(new SessionIdentity(session, "/tmp"), scratchState(), { client }),
  )
  expect(await channel.follow([topic])).not.toEqual([])
  return { deleting, calls, channel }
}

test("unfollow once the stop has begun is refused and sends no removal", async () => {
  const session = "ses_unfollow_while_stopping"
  const topic = "notifications.dispatch.issue.DSP-7.>"
  const { deleting, calls, channel } = await followingSession(session, topic)
  let stopping: Promise<void> | undefined
  try {
    stopping = channel.shutdown()
    await waitFor(async () => calls.includes(`unregister ${session}`), "the stop's DELETE")
    const before = calls.length

    await expect(channel.unfollow([topic])).rejects.toThrow(
      "this session is stopping, so it unsubscribes nothing",
    )
    await settled()

    expect(calls.slice(before)).toEqual([])
  } finally {
    deleting.resolve()
    await stopping
    await channel.shutdown()
  }
})

test("control: unfollow with no stop begun drops the topic and sends its removal", async () => {
  const session = "ses_unfollow_no_stop"
  const topic = "notifications.dispatch.issue.DSP-7.>"
  const { deleting, calls, channel } = await followingSession(session, topic)
  try {
    const before = calls.length

    const { removed } = await channel.unfollow([topic])
    await settled()

    expect(removed).toContain(topic)
    expect(calls.slice(before)).toEqual([`unsubscribe ${session} ${removed.join(",")}`])
  } finally {
    deleting.resolve()
    await channel.shutdown()
  }
})

async function roleRestore(stopAtRemoval: boolean) {
  const stateDirectory = scratchState()
  const booting = new AbortController()
  const options = optionsWithRecords(new SessionIdentity("ses_old", "/tmp"), stateDirectory, {
    client: recordingClient([], {
      getRole: async (role) => ({ role, holder: "ses_new", last_seen: 1, state: "live" }),
      subscribe: async (input) => noInterest(input.sessionID),
    }),
    heartbeatMs: 25,
    handoffPid: 881,
    startSignal: booting.signal,
  })
  const oldRecord = roleStateFile(stateDirectory, "ses_old")
  await mkdir(dirname(oldRecord), { recursive: true })
  await writePersistedRole(oldRecord, {
    session_id: "ses_old",
    role: "reviewer",
    client_instance_id: options.clientInstanceID,
  })
  const handoff = sessionHandoffFile(stateDirectory, 881)
  await writeSessionHandoff(handoff, "ses_old")
  const realRm = fsPromises.rm
  const removing = held()
  const remove = spyOn(fsPromises, "rm").mockImplementation(async (path, rmOptions) => {
    if (String(path) === oldRecord) {
      if (stopAtRemoval) booting.abort()
      removing.resolve()
    }
    return realRm(path, rmOptions)
  })
  const channel = await startChannelSession(options)
  return {
    booting,
    channel,
    removing: removing.promise,
    newRecord: roleStateFile(stateDirectory, "ses_new"),
    clear: () => writeSessionHandoff(handoff, "ses_new"),
    restore: () => remove.mockRestore(),
  }
}

test("a role restore keeps the role in the new record where a stop overtakes the removal of the old one", async () => {
  const run = await roleRestore(true)
  try {
    await run.clear()
    await run.removing
    await run.channel.shutdown()
    await settled()

    expect(await readPersistedRole(run.newRecord)).toMatchObject({
      session_id: "ses_new",
      role: "reviewer",
    })
  } finally {
    run.restore()
    run.booting.abort()
    await run.channel.shutdown()
  }
})

test("control: a role restore with no stop begun writes the new id's record", async () => {
  const run = await roleRestore(false)
  try {
    await run.clear()
    await run.removing
    await waitFor(
      async () => (await readPersistedRole(run.newRecord)) !== undefined,
      "the new id's role record",
    )

    expect(await readPersistedRole(run.newRecord)).toMatchObject({
      session_id: "ses_new",
      role: "reviewer",
    })
  } finally {
    run.restore()
    run.booting.abort()
    await run.channel.shutdown()
  }
})

async function startWithForeignRecord(session: string, stopAtTitle: boolean) {
  const stateDirectory = scratchState()
  const record = roleStateFile(stateDirectory, session)
  await mkdir(dirname(record), { recursive: true })
  const written = { session_id: session, role: "reviewer", client_instance_id: "another-process" }
  await writePersistedRole(record, written)
  const booting = new AbortController()
  const calls: string[] = []
  const options = optionsWithRecords(new SessionIdentity(session, "/tmp"), stateDirectory, {
    client: recordingClient(calls),
    startSignal: booting.signal,
    title: () => {
      if (stopAtTitle) booting.abort()
      return ""
    },
  })
  const channel = await startChannelSession(options)
  return {
    record,
    written,
    ours: { ...written, client_instance_id: options.clientInstanceID },
    calls,
    channel,
  }
}

test("a stop that begins after the start's flush registers nothing, claims nothing and writes no role record", async () => {
  const { record, written, calls, channel } = await startWithForeignRecord(
    "ses_stopped_while_starting",
    true,
  )
  try {
    expect(
      calls.filter((call) => call.startsWith("subscribe") || call.startsWith("setRole")),
    ).toEqual([])
    expect(await readPersistedRole(record)).toEqual(written)
  } finally {
    await channel.shutdown()
  }
})

test("control: a start with no stop begun registers, claims the record's role back and writes the record", async () => {
  const session = "ses_started_no_stop"
  const { record, ours, calls, channel } = await startWithForeignRecord(session, false)
  try {
    await waitFor(
      async () => (await readPersistedRole(record))?.client_instance_id === ours.client_instance_id,
      "the record this process holds",
    )

    expect(calls.some((call) => call.startsWith(`subscribe ${session} `))).toBe(true)
    expect(calls.some((call) => call.startsWith(`setRole ${session} reviewer`))).toBe(true)
    expect(await readPersistedRole(record)).toEqual(ours)
  } finally {
    await channel.shutdown()
  }
})

async function failingDelivery() {
  const booting = new AbortController()
  const writing = held()
  const failing = held()
  const notifier: ChannelNotifier = {
    notification: async () => {
      writing.resolve()
      await failing.promise
      throw new Error("the bridge did not take the message")
    },
  }
  const channel = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      notifier,
      startSignal: booting.signal,
    }),
  )
  return { booting, writing, failing, channel }
}

function stderrWrites(): { readonly written: string[]; readonly restore: () => void } {
  const written: string[] = []
  const stderr = spyOn(process.stderr, "write").mockImplementation((chunk) => {
    written.push(String(chunk))
    return true
  })
  return { written, restore: () => stderr.mockRestore() }
}

test("a delivery queued before the stop that fails after the stop began says nothing on stderr", async () => {
  const { booting, writing, failing, channel } = await failingDelivery()
  const stderr = stderrWrites()
  try {
    const delivered = channel.delivery
      .enqueue({ subject: directSubject, raw: deliveryRaw }, openDelivery)
      .catch(() => false)
    await waitSettled("the delivery reaching the failing notifier", writing.promise)
    booting.abort()
    failing.resolve()
    expect(await delivered).toBe(false)
    await settled()

    expect(stderr.written.filter((line) => line.startsWith(DELIVERY_FAILED_LINE))).toEqual([])
  } finally {
    stderr.restore()
    await channel.shutdown()
  }
})

test("control: a delivery that fails with no stop begun says so on stderr", async () => {
  const { writing, failing, channel } = await failingDelivery()
  const stderr = stderrWrites()
  try {
    const delivered = channel.delivery
      .enqueue({ subject: directSubject, raw: deliveryRaw }, openDelivery)
      .catch(() => false)
    await waitSettled("the delivery reaching the failing notifier", writing.promise)
    failing.resolve()
    expect(await delivered).toBe(false)
    await settled()

    expect(stderr.written.filter((line) => line.startsWith(DELIVERY_FAILED_LINE))).toEqual([
      `${DELIVERY_FAILED_LINE}the bridge did not take the message\n`,
    ])
  } finally {
    stderr.restore()
    await channel.shutdown()
  }
})

test.each([
  ["with no stop begun", 1],
  ["once the stop has begun", 0],
] as const)(
  "with records, a relayed message whose write fails %s is named on stderr %i times",
  async (when, times) => {
    const booting = new AbortController()
    const writing = held()
    const failing = held()
    const nats = new FakeNats()
    const channel = await startChannelSession(
      optionsWithRecords(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
        connection: nats,
        notifier: {
          notification: async () => {
            writing.resolve()
            await failing.promise
            throw new Error("the bridge did not take the message")
          },
        },
        startSignal: booting.signal,
      }),
    )
    const stderr = stderrWrites()
    try {
      nats.emitRelay("ses_claude", {
        subject: directSubject,
        seq: 1,
        raw: deliveryRaw,
        reply: "_INBOX.1",
      })
      await waitSettled("the message reaching the failing notifier", writing.promise)
      if (when === "once the stop has begun") booting.abort()
      failing.resolve()
      expect(await nats.settled("_INBOX.1")).toBe("nak")

      const named = stderr.written.filter((line) =>
        line.includes("the bridge did not take the message"),
      )
      expect(named).toHaveLength(times)
    } finally {
      stderr.restore()
      await channel.shutdown()
    }
  },
)

async function heldFrameSession() {
  const booting = new AbortController()
  const writing = held()
  const releasing = held()
  const written: { readonly content: string; readonly eventId?: string }[] = []
  const notifier: ChannelNotifier = {
    notification: async (notification) => {
      written.push(notification)
      if (notification.eventId === undefined || written.length > 1) return
      writing.resolve()
      await releasing.promise
    },
  }
  let refusing = false
  const client = recordingClient([], {
    subscribe: async (input) => {
      if (!refusing) return noInterest(input.sessionID)
      throw new EnvoyApiError({
        method: "POST",
        url: "http://127.0.0.1:4000/v1/interests/subscribe",
        status: 409,
        responseBody: JSON.stringify({
          error: "the listener could not give this session a consumer",
          reason: "not_requested",
        }),
      })
    },
  })
  const channel = await startChannelSession(
    optionsWithoutRecords(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      notifier,
      client,
      startSignal: booting.signal,
    }),
  )
  return {
    booting,
    release: releasing.resolve,
    written,
    channel,
    noticeBehindHeldFrame: async () => {
      const delivered = channel.delivery.enqueue(
        { subject: directSubject, raw: deliveryRaw },
        openDelivery,
      )
      await waitSettled("the first frame entering the held notifier", writing.promise)
      refusing = true
      await channel.follow(["notifications.team.r24-queued-notice"]).catch(() => [])
      return { delivered }
    },
  }
}

test("a refused registration behind a frame still being written with the stop begun produces the frame and no notice", async () => {
  const session = await heldFrameSession()
  const stderr = stderrWrites()
  try {
    const { delivered } = await session.noticeBehindHeldFrame()
    session.booting.abort()
    session.release()
    expect(await delivered).toBe(true)
    await settled()

    expect(session.written.map((write) => write.eventId ?? "notice")).toEqual(["evt-42"])
  } finally {
    stderr.restore()
    session.release()
    await session.channel.shutdown()
  }
})

test("control: a refused registration behind a frame still being written produces the frame and stderr but no model-visible notice", async () => {
  const session = await heldFrameSession()
  const stderr = stderrWrites()
  try {
    const { delivered } = await session.noticeBehindHeldFrame()
    session.release()
    expect(await delivered).toBe(true)
    await settled()

    expect(session.written.map((write) => write.eventId ?? "notice")).toEqual(["evt-42"])
    expect(stderr.written.some((line) => line.includes("this session receives nothing"))).toBe(true)
  } finally {
    stderr.restore()
    session.release()
    await session.channel.shutdown()
  }
})

class UnclosableNats extends FakeNats {
  override drain(): Promise<void> {
    return Promise.reject(new Error("the drain failed"))
  }

  override close(): Promise<void> {
    return Promise.reject(new Error("the close failed"))
  }
}

// If this test fails because it is brittle, delete it.
test("a shutdown whose DELETE, drain and close fail writes those three lines on stderr, and no other line", async () => {
  const connection = new UnclosableNats()
  const channel = await startChannelSession(
    optionsWithRecords(new SessionIdentity("ses_claude", "/tmp"), scratchState(), {
      connection,
      client: recordingClient([], {
        unregisterSession: async () => {
          throw new Error("the listener did not answer")
        },
      }),
    }),
  )
  const stderr = stderrWrites()
  try {
    await channel.shutdown()

    expect(stderr.written).toEqual([
      "envoy-channel: draining the broker connection failed — Error (message withheld)\n",
      "envoy-channel: closing the broker connection failed — Error (message withheld)\n",
      "envoy-channel: session deregistration failed — the listener did not answer\n",
    ])
  } finally {
    stderr.restore()
    await connection.closeForGood()
  }
})

function inboundOffClaim(stopsOnClaim: boolean) {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_inbound_off", "/tmp")
  let stopping = false
  const session = inboundOffChannelSession({
    identity,
    stateDirectory,
    why: "no NATS server is configured",
    stopping: () => stopping,
  })
  const client = createEnvoyClient({
    baseUrl: "http://envoy.test",
    fetch: async () => {
      if (stopsOnClaim) stopping = true
      return Response.json({
        session_id: identity.id,
        machine_id: "devbox",
        dir: "/work",
        topics: ["notifications.role.reviewer"],
      })
    },
  })
  return {
    identity,
    session,
    record: roleStateFile(stateDirectory, identity.id),
    claim: () =>
      executeEnvoyTool(
        { identity, client, session, clientInstanceID: "a1b2c3d4e5f60718293a4b5c6d7e8f90" },
        "envoy_role_set",
        { role: "reviewer" },
      ),
  }
}

test("inbound-off: an envoy_role_set claim the listener answers after the stop began keeps no record", async () => {
  const { session, record, claim } = inboundOffClaim(true)

  await expect(claim()).rejects.toThrow(
    "this session is stopping, so it claims no role: role reviewer is not held here",
  )
  await session.rememberRole("reviewer")
  expect(await readPersistedRole(record)).toBeUndefined()
})

test("control: inbound-off: an envoy_role_set claim the listener answers with no stop begun keeps its record", async () => {
  const { session, record, claim } = inboundOffClaim(false)

  await claim()
  await session.rememberRole("reviewer")
  expect(await readPersistedRole(record)).toMatchObject({ role: "reviewer" })
})

test("inbound-off: an unsubscribe names the role as kept only in the session that took it", async () => {
  const { identity, session } = inboundOffClaim(false)
  const [first, next] = [identity.id, "ses_next_thread"]
  const role = "notifications.role.reviewer"
  await session.rememberRole("reviewer")
  expect(await session.unfollow(undefined)).toEqual({
    removed: [],
    kept: [legacyAgentSubject(first), role],
  })

  identity.set(next)
  expect(await session.unfollow(undefined)).toEqual({
    removed: [],
    kept: [legacyAgentSubject(next)],
  })
  expect(await session.unfollow([role])).toEqual({ removed: [], kept: [] })
})

test("the live view's reads the stop's close of the mod link ends say nothing on stderr", async () => {
  useRowGuard(ROW_TIMEOUT_MS)
  const sessionId = "ses_view_at_stop"
  const run = await startReopenServer({
    sessionId,
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: sessionId,
      CLAUDE_PLUGIN_DATA: stateDirectory,
    }),
    releases,
  })
  const socketPath = sessionModSocket(sessionId, { XDG_RUNTIME_DIR: run.stateDirectory })
  const never = new Promise<never>(() => undefined)
  const mod = await startFakeMod(socketPath, {
    sessionId,
    answers: { "session.model": () => never, "command.list": () => never },
  })
  releases.push(mod.stop)
  await waitFor(
    async () => run.broker.subscribed.includes(agentStreamControlSubject(sessionId)),
    "the live view started",
    run.state,
  )
  await mod.send({ kind: "turn-start", turnId: "turn-at-stop" })
  await waitFor(
    async () => mod.madeOf("session.model").length > 0,
    "the live view's read of the model on the wire",
    run.state,
  )

  run.server.kill("SIGTERM")
  await run.server.exited
  await run.stderrEnded

  expect(run.stderr()).not.toContain(LIVE_VIEW_READ_FAILED)
}, 600_000)

test("control: a live view read that fails with no stop begun says so on stderr", async () => {
  useRowGuard(ROW_TIMEOUT_MS)
  const sessionId = "ses_view_no_stop"
  const run = await startReopenServer({
    sessionId,
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: sessionId,
      CLAUDE_PLUGIN_DATA: stateDirectory,
    }),
    releases,
  })
  const socketPath = sessionModSocket(sessionId, { XDG_RUNTIME_DIR: run.stateDirectory })
  const mod = await startFakeMod(socketPath, {
    sessionId,
    answers: {
      "session.model": () => Promise.reject(new Error("the session's model is unreadable")),
    },
  })
  releases.push(mod.stop)
  await waitFor(
    async () => run.broker.subscribed.includes(agentStreamControlSubject(sessionId)),
    "the live view started",
    run.state,
  )
  await mod.send({ kind: "turn-start", turnId: "turn-no-stop" })
  await waitFor(
    async () => run.stderr().includes(LIVE_VIEW_READ_FAILED),
    "the live view's warning on stderr",
    run.state,
  )

  expect(run.stderr()).toContain(`envoy-channel: ${LIVE_VIEW_READ_FAILED}model — `)
}, 600_000)

test("a stop closes the mod link before it ends the session, so the error of a command that still runs is posted and its message recorded", async () => {
  useRowGuard(ROW_TIMEOUT_MS)
  const sessionId = "33333333-3333-4333-8333-333333333333"
  const messageId = "44444444-4444-4444-8444-444444444444"
  const replies: string[] = []
  const errorPosted = Promise.withResolvers<void>()
  const dispatch = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    fetch: keyedLayer(
      async (request: Request) => {
        const read = await readStandinBody(request)
        if (read.refusal !== undefined) return read.refusal
        const { pathname: path } = new URL(request.url)
        if (path === `/api/v2/comments/${messageId}/deliveries/1/state`) {
          return Response.json({ comment_id: messageId, body: "/compact", delivery: "steer" })
        }
        if (path !== `/api/v1/comments/${messageId}/direct-replies`) {
          return new Response(`unexpected request: ${request.method} ${path}`, { status: 404 })
        }
        replies.push(JSON.stringify(read.body))
        errorPosted.resolve()
        return Response.json({})
      },
      { judged: (response) => response.ok },
    ),
  })
  releases.push(async () => {
    dispatch.stop(true)
  })
  const run = await startReopenServer({
    sessionId,
    env: (stateDirectory) => ({
      CLAUDE_CODE_SESSION_ID: sessionId,
      CLAUDE_CONFIG_DIR: stateDirectory,
      CLAUDE_PLUGIN_DATA: stateDirectory,
      DISPATCH_URL: dispatch.url.origin,
      DISPATCH_TOKEN: fixtureSecret("dsp"),
    }),
    onRequest: async (method) => {
      if (method === "DELETE") await errorPosted.promise
    },
    releases,
  })
  const socketPath = sessionModSocket(sessionId, { XDG_RUNTIME_DIR: run.stateDirectory })
  const never = new Promise<never>(() => undefined)
  const mod = await startFakeMod(socketPath, {
    sessionId,
    answers: { "command.run": () => never },
  })
  releases.push(mod.stop)
  await waitFor(
    async () => run.broker.subscribed.includes(agentStreamControlSubject(sessionId)),
    "the session to serve its mod",
    run.state,
  )
  run.broker.deliverRelay(sessionId, {
    subject: legacyAgentSubject(sessionId),
    seq: 1,
    payload: personPostFrame({
      session: sessionId,
      eventId: "evt-command-at-stop",
      postId: messageId,
      body: "/compact",
      issuedAt: Date.now(),
    }),
    reply: "_INBOX.1",
  })
  await waitFor(
    async () => mod.madeOf("command.run").length > 0,
    "the command on the wire",
    () => `${run.state()}\nmod calls: ${mod.calls.map(({ call }) => call).join(", ")}`,
  )
  expect(replies).toEqual([])

  run.server.kill("SIGTERM")
  await run.server.exited
  await run.stderrEnded

  expect(run.stderr()).not.toContain("session deregistration failed")
  expect(replies).toEqual([expect.stringContaining("mod link closed")])
  expect(await readRecordedTakes(run.stateDirectory, sessionId)).toEqual(new Set([messageId]))
})
