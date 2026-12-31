import { expect, jest, test } from "bun:test"
import { mkdir, readdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { LISTENER_CALL_TIMEOUT_MS } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import type { Interest, SubscribeResult } from "@legion/envoy-client/transport"
import type {
  ChannelBrokerMessage,
  ChannelConnection,
  ChannelConnectionStatus,
  ChannelTopicSubscription,
} from "../src/channel-topics"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
import {
  askedRoleFile,
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  type FakeClient,
  noInterest,
  recordingClient,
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

test("reasserts a role claimed after channel startup on the next heartbeat", async () => {
  jest.useFakeTimers()
  const stateDirectory = scratchState()
  const reasserted = Promise.withResolvers<void>()
  const setRoles: unknown[] = []
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      setRoles.push(input)
      reasserted.resolve()
      return { claimed: true, interest: interest(), warnings: [] }
    },
    getRole: async () => ({ role: "reviewer", holder: "ses_lost", last_seen: 1, state: "live" }),
  }
  let session: ChannelSession | undefined

  try {
    session = await startChannelSession(
      sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
        connection: new IdleNats(),
        client,
        heartbeatMs: 25,
        configFile: { path: join(stateDirectory, "envoy.json"), error: null },
        clientInstanceID: INSTANCE,
      }),
    )

    await session.rememberRole("reviewer")
    jest.advanceTimersByTime(25)
    jest.useRealTimers()
    await reasserted.promise
    expect(setRoles).toEqual([
      { sessionID: "ses_current", role: "reviewer", soft: true, clientInstanceID: INSTANCE },
    ])
  } finally {
    await session?.shutdown()
    jest.useRealTimers()
  }
})

const SUCCESSOR = "0f9e8d7c6b5a49382716a5b4c3d2e1f0"

async function claimingSession(stateDirectory: string, clientInstanceID: string, holder?: string) {
  const setRoles: unknown[] = []
  const notices: string[] = []
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async (input) => {
      setRoles.push(input)
      return holder === undefined
        ? { claimed: true, interest: interest(), warnings: [] }
        : { claimed: false, holder }
    },
    getRole: async () => ({ role: "reviewer", holder: "ses_current", last_seen: 1, state: "live" }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 60_000,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID,
      notifier: {
        notification: async ({ content }) => {
          notices.push(content)
        },
      },
    }),
  )
  return { session, setRoles, notices }
}

test.each([
  ["is free", undefined],
  ["went to another session", "ses_other"],
] as const)(
  "a role granted just before a kill is claimed softly by the next process, which says so where it %s",
  async (_, holder) => {
    const stateDirectory = scratchState()
    const granted = Promise.withResolvers<never>()
    granted.promise.catch(() => undefined)
    const killed = await claimingSession(stateDirectory, INSTANCE)
    const claiming = Promise.withResolvers<void>()
    const asked = killed.session.whileClaiming("reviewer", async () => {
      claiming.resolve()
      return await granted.promise
    })
    asked.catch(() => undefined)
    await claiming.promise

    const next = await claimingSession(stateDirectory, SUCCESSOR, holder)
    try {
      expect(next.setRoles).toEqual([
        {
          sessionID: "ses_current",
          role: "reviewer",
          soft: true,
          previousSessionID: "ses_current",
          clientInstanceID: SUCCESSOR,
        },
      ])
      expect(next.session.role()).toBe(holder === undefined ? "held" : "none")
      const told = next.notices.filter((notice) => notice.includes("reviewer"))
      expect(told).toEqual(
        holder === undefined ? [] : [expect.stringContaining("ses_other holds it")],
      )
    } finally {
      await next.session.shutdown()
      granted.reject(new Error("the test ended"))
      await killed.session.shutdown()
    }
  },
)

test("a role granted just before a kill replaces the older role of the session once the listener answers", async () => {
  const stateDirectory = scratchState()
  const killed = { session_id: "ses_current", client_instance_id: INSTANCE }
  const held = roleStateFile(stateDirectory, "ses_current")
  await writePersistedRole(held, { ...killed, role: "architect" })
  const asked = askedRoleFile(stateDirectory, "ses_current")
  await writePersistedRole(asked, { ...killed, role: "reviewer" })
  const claimedRoles: string[] = []
  let heartbeats = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      client: recordingClient([], {
        setRole: async ({ role }) => {
          claimedRoles.push(role)
          if (claimedRoles.length === 2) throw new Error("the listener did not answer")
          return { claimed: true, interest: noInterest(), warnings: [] }
        },
        getRole: async (role) => {
          heartbeats += 1
          return { role, holder: "ses_current", last_seen: 1, state: "live" }
        },
      }),
      heartbeatMs: 25,
      clientInstanceID: SUCCESSOR,
    }),
  )

  try {
    await waitFor(async () => heartbeats >= 3, "three heartbeats of the next process")
    expect(claimedRoles.filter((role) => role === "reviewer")).toHaveLength(2)
    expect(await readPersistedRole(held)).toMatchObject({ role: "reviewer" })
    expect(await readPersistedRole(asked)).toBeUndefined()
  } finally {
    await session.shutdown()
  }
})

test("a role that the listener refused is not claimed by the next process", async () => {
  const stateDirectory = scratchState()
  const first = await claimingSession(stateDirectory, INSTANCE)
  const refused = first.session.whileClaiming("reviewer", async () => {
    throw new Error("role reviewer is held by ses_other")
  })
  await expect(refused).rejects.toThrow("held by ses_other")
  await first.session.shutdown()

  const next = await claimingSession(stateDirectory, SUCCESSOR)
  expect(next.setRoles).toEqual([])
  await next.session.shutdown()
})

test("the record a remembered role writes names this process, so another one tells it from its own", async () => {
  const stateDirectory = scratchState()
  const client: FakeClient = {
    subscribe: async () => registered(),
    getInterest: async () => interest(),
    unsubscribe: async () => undefined,
    unregisterSession: async () => undefined,
    setRole: async () => ({ claimed: true, interest: interest(), warnings: [] }),
    getRole: async () => ({
      role: "reviewer",
      holder: "ses_current",
      last_seen: 1,
      state: "live",
      client_instance_id: INSTANCE,
    }),
  }
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      connection: new IdleNats(),
      client,
      heartbeatMs: 60_000,
      configFile: { path: join(stateDirectory, "envoy.json"), error: null },
      clientInstanceID: INSTANCE,
    }),
  )

  try {
    await session.rememberRole("reviewer")

    expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_current"))).toEqual({
      session_id: "ses_current",
      role: "reviewer",
      client_instance_id: INSTANCE,
    })
  } finally {
    await session.shutdown()
  }
})

const OTHER_INSTANCE = "f0e1d2c3b4a596876543210fedcba987"

test.each([
  ["role record of another process", roleStateFile],
  ["role note of another process", askedRoleFile],
] as const)("a %s is left where it is while this process holds a role", async (_, recordFile) => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 786)
  await writeSessionHandoff(handoff, "ses_old")
  const registrations: string[] = []
  const claimedRoles: string[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input.sessionID)
      return noInterest()
    },
    setRole: async (input) => {
      claimedRoles.push(input.role)
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, {
    client,
    heartbeatMs: 25,
    handoffPid: 786,
  })
  const session = await startChannelSession(options)

  try {
    await session.rememberRole("reviewer")
    const otherRecord = {
      session_id: "ses_old",
      role: "architect",
      client_instance_id: OTHER_INSTANCE,
    }
    await writePersistedRole(recordFile(stateDirectory, "ses_old"), otherRecord)

    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => registrations.filter((id) => id === "ses_new").length >= 3,
      "three registrations under the handed-off id",
    )

    expect(claimedRoles).not.toContain("architect")
    expect(await readPersistedRole(recordFile(stateDirectory, "ses_old"))).toEqual(otherRecord)
  } finally {
    await session.shutdown()
  }
})

test("a session says that it holds a role, that it holds none, or that a move of the role is not settled", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 788)
  await writeSessionHandoff(handoff, "ses_old")
  const asked = Promise.withResolvers<void>()
  const answered = Promise.withResolvers<void>()
  const client = recordingClient([], {
    setRole: async () => {
      asked.resolve()
      await answered.promise
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25, handoffPid: 788 }),
  )

  try {
    expect(session.role()).toBe("none")
    await session.rememberRole("reviewer")
    expect(session.role()).toBe("held")
    await writeSessionHandoff(handoff, "ses_new")
    await asked.promise
    expect(session.role()).toBe("not known")
    answered.resolve()
    await waitFor(async () => session.role() === "held", "the role to move to the next session")
  } finally {
    answered.resolve()
    await session.shutdown()
  }
})

test("a record another process wrote is pressed while this process holds no role", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 787)
  await writeSessionHandoff(handoff, "ses_old")
  const setRoles: unknown[] = []
  const client = recordingClient([], {
    setRole: async (input) => {
      setRoles.push(input)
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, {
    client,
    heartbeatMs: 25,
    handoffPid: 787,
  })
  const session = await startChannelSession(options)

  try {
    await writePersistedRole(roleStateFile(stateDirectory, "ses_old"), {
      session_id: "ses_old",
      role: "architect",
      client_instance_id: OTHER_INSTANCE,
    })

    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => (await readPersistedRole(roleStateFile(stateDirectory, "ses_new"))) !== undefined,
      "the role record of the handed-off id",
    )

    expect(setRoles).toEqual([
      {
        sessionID: "ses_new",
        role: "architect",
        soft: true,
        previousSessionID: "ses_old",
        clientInstanceID: options.clientInstanceID,
      },
    ])
    expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_new"))).toEqual({
      session_id: "ses_new",
      role: "architect",
      client_instance_id: options.clientInstanceID,
    })
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("every role claim and every release carries that same instance id, not one of its own", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const subscribes: Array<{ readonly clientInstanceID?: string | undefined }> = []
  const claims: Array<{ readonly role: string; readonly clientInstanceID?: string | undefined }> =
    []
  const releases: Array<{
    readonly sessionID: string
    readonly topics: readonly string[]
    readonly clientInstanceID?: string | undefined
  }> = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input)
      return noInterest()
    },
    setRole: async (input) => {
      claims.push(input)
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    unsubscribe: async (input) => {
      releases.push(input)
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 60_000 }),
  )

  try {
    const roleTopic = "notifications.role.reviewer"
    const issueTopic = "notifications.dispatch.issue.DSP-5"
    await session.follow([roleTopic, issueTopic])
    await session.unfollow([roleTopic, issueTopic])

    const instance = subscribes[0]?.clientInstanceID
    expect(instance).toMatch(/^[0-9a-f]{32}$/)
    expect(claims.map(({ role }) => role)).toEqual(["reviewer"])
    expect(claims.filter((claim) => claim.clientInstanceID === instance)).toHaveLength(
      claims.length,
    )
    expect(releases).toEqual([
      { sessionID: "ses_claude", topics: [issueTopic], clientInstanceID: instance },
    ])
  } finally {
    await session.shutdown()
  }
})

test("a refused claim naming the predecessor itself as holder keeps that record and keeps asking for it", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const setRoles: unknown[] = []
  let standingClaim = true
  const client = recordingClient([], {
    setRole: async (input) => {
      setRoles.push(input)
      if (standingClaim) return { claimed: false, holder: "ses_claude" }
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const options = sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25 })
  const session = await startChannelSession(options)

  try {
    await waitFor(
      async () => setRoles.length >= 2,
      "a heartbeat asking again after the refusal that named this session",
    )
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
    })

    standingClaim = false
    await waitFor(
      async () => (await readPersistedRole(roleFile))?.client_instance_id !== undefined,
      "the granted claim rewriting the record as this process's",
    )
    expect(await readPersistedRole(roleFile)).toEqual({
      session_id: "ses_claude",
      role: "reviewer",
      client_instance_id: options.clientInstanceID,
    })
    expect(setRoles).toEqual(
      setRoles.map(() => ({
        sessionID: "ses_claude",
        role: "reviewer",
        soft: true,
        previousSessionID: "ses_claude",
        clientInstanceID: options.clientInstanceID,
      })),
    )
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("a refused claim naming a third session holder drops the predecessor's record and asks no more", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_claude", "/tmp")
  const roleFile = roleStateFile(stateDirectory, "ses_claude")
  await mkdir(dirname(roleFile), { recursive: true })
  await writeFile(roleFile, JSON.stringify({ session_id: "ses_claude", role: "reviewer" }))
  const registrations: string[] = []
  const setRoles: unknown[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input.sessionID)
      return noInterest()
    },
    setRole: async (input) => {
      setRoles.push(input)
      return { claimed: false, holder: "ses_other" }
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25 }),
  )

  try {
    expect(await readdir(join(stateDirectory, "roles"))).toEqual([])
    await waitFor(
      async () => registrations.length >= 3,
      "three registrations: the startup's and two heartbeats",
    )
    expect(setRoles).toHaveLength(1)
  } finally {
    await session.shutdown()
  }
})

// If this test fails because it is brittle, delete it.
test("every registration and both deregistrations carry the one client instance id the process minted", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 785)
  await writeSessionHandoff(handoff, "ses_old")
  interface InstanceCall {
    readonly sessionID: string
    readonly clientInstanceID?: string | undefined
    readonly timeoutMs?: number
  }
  const subscribes: InstanceCall[] = []
  const deregistrations: InstanceCall[] = []
  const client = recordingClient([], {
    subscribe: async (input) => {
      subscribes.push(input)
      return noInterest()
    },
    unregisterSession: async (input) => {
      deregistrations.push(input)
    },
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, { client, heartbeatMs: 25, handoffPid: 785 }),
  )

  try {
    const instance = subscribes[0]?.clientInstanceID
    expect(instance).toMatch(/^[0-9a-f]{32}$/)
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => subscribes.some((input) => input.sessionID === "ses_new"),
      "a registration under the handed-off id",
    )
    await session.shutdown()

    expect(deregistrations).toEqual([
      { sessionID: "ses_old", clientInstanceID: instance },
      { sessionID: "ses_new", clientInstanceID: instance, timeoutMs: LISTENER_CALL_TIMEOUT_MS },
    ])
    expect(subscribes.filter((input) => input.clientInstanceID === instance)).toHaveLength(
      subscribes.length,
    )
  } finally {
    await session.shutdown()
  }
})
