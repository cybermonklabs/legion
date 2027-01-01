import { expect, test } from "bun:test"
import { mkdir, stat, utimes, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { setImmediate as turn } from "node:timers/promises"
import { manualClock } from "@legion/envoy-client/test/manual-clock"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import {
  EnvoyApiError,
  EnvoyUnreachedError,
  type Interest,
  type SubscribeResult,
} from "@legion/envoy-client/transport"
import { settled } from "@legion/test-fixtures/wait"
import type {
  ChannelBrokerMessage,
  ChannelConnection,
  ChannelConnectionStatus,
  ChannelTopicSubscription,
} from "../src/channel-topics"
import { startChannelSession } from "../src/envoy-channel-server"
import {
  pruneStaleSessionRoles,
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  writePersistedRole,
} from "../src/session-identity"
import { STATE_FILE_MAX_AGE_MS } from "../src/session-state"
import {
  type FakeClient,
  sessionOptions,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"

isolatePaneEnvironment()

const scratchState = useScratchState()

class IdleNats implements ChannelConnection {
  subscribe(): ChannelTopicSubscription {
    return {
      unsubscribe: () => undefined,
      async *[Symbol.asyncIterator](): AsyncGenerator<ChannelBrokerMessage> {},
    }
  }

  publish(): void {}

  flush(): Promise<void> {
    return Promise.resolve()
  }

  isClosed(): boolean {
    return false
  }

  drain(): Promise<void> {
    return Promise.resolve()
  }

  close(): Promise<void> {
    return Promise.resolve()
  }

  async *status(): AsyncGenerator<ChannelConnectionStatus> {}

  closed(): Promise<Error | undefined> {
    return new Promise(() => undefined)
  }
}

function interest(): Interest {
  return {
    session_id: "ses_current",
    machine_id: "devbox",
    dir: "/tmp",
    topics: ["notifications.agent.ses_current"],
  }
}

function registered(): SubscribeResult {
  return {
    ...interest(),
    delivery: consumerDelivery("ses_current"),
  }
}

const INSTANCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
const OTHER_INSTANCE = "f0e1d2c3b4a596876543210fedcba987"

test("reasserts a restored role after a successful registration heartbeat loses it", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_current")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_current", role: "reviewer" }))
  const setRoles: unknown[] = []
  const reasserted = Promise.withResolvers<void>()
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      setRoles.push(input)
      if (setRoles.length === 2) reasserted.resolve()
      return { claimed: true, interest: interest(), warnings: [] }
    },
    getRole: async () => ({ role: "reviewer", holder: "ses_lost", last_seen: 1, state: "live" }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )

  try {
    await reasserted.promise
    expect(setRoles).toEqual([
      {
        sessionID: "ses_current",
        role: "reviewer",
        soft: true,
        previousSessionID: "ses_current",
        clientInstanceID: INSTANCE,
      },
      { sessionID: "ses_current", role: "reviewer", soft: true, clientInstanceID: INSTANCE },
    ])
  } finally {
    await session.shutdown()
  }
})

test("runs the regain hook once a heartbeat's soft claim takes the held role back, and not while the listener still names this session", async () => {
  const stateDirectory = scratchState()
  let holder = "ses_current"
  const regains: string[] = []
  const regained = Promise.withResolvers<void>()
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async () => {
      holder = "ses_current"
      return { claimed: true, interest: interest(), warnings: [] }
    },
    getRole: async () => {
      const answer = { role: "legion-claim", holder, last_seen: 1, state: "live" } as const
      if (holder === "ses_current" && regains.length === 0) holder = "ses_lost"
      return answer
    },
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
    regained.resolve()
  })

  try {
    await session.rememberRole("legion-claim")
    await settled("the regain hook after the reclaim", regained.promise)
    expect(regains).toEqual(["legion-claim reclaimed"])
  } finally {
    await session.shutdown()
  }
})

test("the role read's 404 still means no live holder: the kept lane changed only the publish route", async () => {
  const stateDirectory = scratchState()
  const regains: string[] = []
  const regained = Promise.withResolvers<void>()
  let unclaimed = true
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async () => ({ claimed: true, interest: interest(), warnings: [] }),
    getRole: async () => {
      if (!unclaimed) {
        return { role: "legion-claim", holder: "ses_current", last_seen: 1, state: "live" } as const
      }
      unclaimed = false
      throw new EnvoyApiError({
        method: "GET",
        url: "http://listener.test/v1/roles/legion-claim",
        status: 404,
        responseBody: JSON.stringify({
          error: "no holder for role legion-claim",
          reason: "unclaimed",
        }),
      })
    },
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
    regained.resolve()
  })

  try {
    await session.rememberRole("legion-claim")
    await settled("the regain hook after the role read's 404", regained.promise)
    expect(regains).toEqual(["legion-claim reclaimed"])
    expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_current"))).toEqual({
      session_id: "ses_current",
      role: "legion-claim",
      client_instance_id: INSTANCE,
    })
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("a soft claim a different live session refuses removes the role record, which no kept answer touches", async () => {
  const stateDirectory = scratchState()
  const removed = Promise.withResolvers<void>()
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async () => {
      removed.resolve()
      return { claimed: false, holder: "ses_newer" }
    },
    getRole: async () => ({
      role: "legion-claim",
      holder: "ses_newer",
      last_seen: 1,
      state: "live" as const,
    }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  const regains: string[] = []
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
  })

  try {
    await session.rememberRole("legion-claim")
    await settled("the soft claim another holder refuses reaching the listener", removed.promise)
    await waitFor(
      async () =>
        (await readPersistedRole(roleStateFile(stateDirectory, "ses_current"))) === undefined,
      "the refused role's record to be removed",
    )
    expect(regains).toEqual([])
  } finally {
    await session.shutdown()
  }
})

test("a refusal naming this session under another process keeps the record, asks again, and takes the role back once that claim lapses", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_current")
  const claims: unknown[] = []
  let staleClaimLive = true
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      claims.push(input)
      if (staleClaimLive) return { claimed: false, holder: "ses_current" }
      return { claimed: true, interest: interest(), warnings: [] }
    },
    getRole: async () => ({
      role: "legion-claim",
      holder: "ses_current",
      last_seen: 1,
      state: "live" as const,
      client_instance_id: OTHER_INSTANCE,
    }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  const regains: string[] = []
  const regained = Promise.withResolvers<void>()
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
    regained.resolve()
  })

  try {
    await session.rememberRole("legion-claim")
    await waitFor(
      async () => claims.length >= 2,
      "the refused claim to be asked again on a later heartbeat",
      () => `${claims.length} claims so far`,
    )
    expect(regains).toEqual([])
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_current",
      role: "legion-claim",
      client_instance_id: INSTANCE,
    })

    staleClaimLive = false

    await settled("the later reclaim's regain hook", regained.promise)
    expect(regains).toEqual(["legion-claim reclaimed"])
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_current",
      role: "legion-claim",
      client_instance_id: INSTANCE,
    })
  } finally {
    await session.shutdown()
  }
})

test("a role taken after an outage runs no regain hook, and a role held in one runs it once", async () => {
  const clock = manualClock({ start: 0 })
  const heartbeatMs = 60_000
  const stateDirectory = scratchState()
  let isDown = true
  let refusals = 0
  let roleReads = 0
  let roleReadsAtInterestRead = 0
  const client: FakeClient = {
    subscribe: async () => {
      if (!isDown) return registered()
      refusals += 1
      throw new EnvoyUnreachedError("connect ECONNREFUSED")
    },
    getInterest: async () => {
      roleReadsAtInterestRead = roleReads
      return interest()
    },
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async () => ({ claimed: true, interest: interest(), warnings: [] }),
    getRole: async () => {
      roleReads += 1
      return { role: "reviewer", holder: "ses_current", last_seen: 1, state: "live" }
    },
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs,
      heartbeatClock: clock,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  const regains: string[] = []
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
  })
  const twoHeartbeats = async (): Promise<void> => {
    const before = roleReads
    for (const expected of [before + 1, before + 2]) {
      await clock.advance(clock.now() + heartbeatMs)
      await waitFor(
        async () => roleReadsAtInterestRead >= expected,
        `the interest check after heartbeat role read ${expected}`,
      )
    }
  }

  try {
    expect(refusals).toBeGreaterThan(0)
    isDown = false
    await session.rememberRole("reviewer")
    await twoHeartbeats()
    expect(regains).toEqual([])

    isDown = true
    const before = refusals
    await clock.advance(clock.now() + heartbeatMs)
    await waitFor(async () => refusals > before, "a heartbeat that the listener refuses")
    isDown = false
    await twoHeartbeats()
    expect(regains).toEqual(["reviewer reregistered"])
  } finally {
    await session.shutdown()
  }
})

test("a lookup marked handed back makes the heartbeat claim the role again and keeps the record", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_current")
  const claims: unknown[] = []
  let handedBack = true
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      claims.push(input)
      handedBack = false
      return { claimed: true, interest: interest(), warnings: [] }
    },
    getRole: async () => ({
      role: "legion-claim",
      holder: "ses_current",
      last_seen: 1,
      state: "live" as const,
      client_instance_id: INSTANCE,
      ...(handedBack ? { handed_back: true } : {}),
    }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  const regains: string[] = []
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
  })

  try {
    await session.rememberRole("legion-claim")
    await waitFor(
      async () => regains.length >= 1,
      "the heartbeat to claim the marked role again and be granted it",
      () => `${claims.length} claims so far; regains [${regains.join(", ")}]`,
    )
    expect(regains).toEqual(["legion-claim reclaimed"])
    expect(claims).toEqual([
      { sessionID: "ses_current", role: "legion-claim", soft: true, clientInstanceID: INSTANCE },
    ])
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_current",
      role: "legion-claim",
      client_instance_id: INSTANCE,
    })
  } finally {
    await session.shutdown()
  }
})

test("the age sweep does not reach the record of a process still pressing its refused claim", async () => {
  const stateDirectory = scratchState()
  const roleFile = roleStateFile(stateDirectory, "ses_current")
  const claims: unknown[] = []
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      claims.push(input)
      return { claimed: false, holder: "ses_current" }
    },
    getRole: async () => ({
      role: "legion-claim",
      holder: "ses_current",
      last_seen: 1,
      state: "live" as const,
      client_instance_id: OTHER_INSTANCE,
    }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )

  try {
    await session.rememberRole("legion-claim")
    await waitFor(async () => claims.length >= 1, "the first refusal")
    const past = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(roleFile, past, past)
    await waitFor(
      async () => (await stat(roleFile)).mtimeMs > Date.now() - STATE_FILE_MAX_AGE_MS,
      `a heartbeat marking ${roleFile} seen while the claim is refused`,
    )
    await session.shutdown()
    await pruneStaleSessionRoles(stateDirectory, "ses_other")

    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_current",
      role: "legion-claim",
      client_instance_id: INSTANCE,
    })
  } finally {
    await session.shutdown()
  }
})

test("a role taken while a heartbeat's refused claim of the old role is still out keeps its record", async () => {
  const stateDirectory = scratchState()
  const OLD = "reviewer"
  const NEW = "legion-claim"
  const oldClaim = Promise.withResolvers<{ claimed: false; holder: string }>()
  const oldClaimAsked = Promise.withResolvers<void>()
  let interestReads = 0
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => {
      interestReads += 1
      return interest()
    },
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      if (input.role !== OLD) return { claimed: true, interest: interest(), warnings: [] }
      oldClaimAsked.resolve()
      return oldClaim.promise
    },
    getRole: async (role) =>
      role === OLD
        ? { role, holder: "ses_newer", last_seen: 1, state: "live" as const }
        : {
            role,
            holder: "ses_current",
            client_instance_id: INSTANCE,
            last_seen: 1,
            state: "live" as const,
          },
  }
  let newRoleWriteDone: Promise<void> | undefined
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
      writePersistedRole: (file, record) => {
        const written = writePersistedRole(file, record)
        if (record.role === NEW) newRoleWriteDone = written
        return written
      },
    }),
  )
  const roleFile = roleStateFile(stateDirectory, "ses_current")

  try {
    await session.rememberRole(OLD)
    await settled("the heartbeat's claim of the old role", oldClaimAsked.promise)

    const remembering = session.rememberRole(NEW)
    await turn()
    if (newRoleWriteDone !== undefined) await newRoleWriteDone

    const readsBeforeRefusal = interestReads
    oldClaim.resolve({ claimed: false, holder: "ses_newer" })

    await waitFor(
      async () => interestReads > readsBeforeRefusal,
      "the heartbeat's next interest read",
    )

    await remembering
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_current",
      role: NEW,
      client_instance_id: INSTANCE,
    })
  } finally {
    oldClaim.resolve({ claimed: false, holder: "ses_newer" })
    await session.shutdown()
  }
})

test("a heartbeat body past its stop check when the shutdown begins makes no role write after it", async () => {
  const stateDirectory = scratchState()
  let shutdownBegan = false
  const claimsAfterShutdown: unknown[] = []
  const readOut = Promise.withResolvers<void>()
  const readAnswered = Promise.withResolvers<void>()
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      if (shutdownBegan) claimsAfterShutdown.push(input)
      return { claimed: true, interest: interest(), warnings: [] }
    },
    getRole: async (role) => {
      readOut.resolve()
      await readAnswered.promise
      return { role, holder: "ses_lost", last_seen: 1, state: "live" as const }
    },
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 25,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )
  const regains: string[] = []
  session.onRoleRegained(async (role, reason) => {
    regains.push(`${role} ${reason}`)
  })

  try {
    await session.rememberRole("legion-claim")
    await settled("the heartbeat's role read on the wire before shutdown", readOut.promise)

    shutdownBegan = true
    const stopping = session.shutdown()
    readAnswered.resolve()
    await stopping

    expect(claimsAfterShutdown).toEqual([])
    expect(regains).toEqual([])
  } finally {
    readAnswered.resolve()
    await session.shutdown()
  }
})
