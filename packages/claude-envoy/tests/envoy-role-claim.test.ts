import { expect, jest, onTestFinished, spyOn, test } from "bun:test"
import * as fsPromises from "node:fs/promises"
import { mkdir, readdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { LISTENER_CALL_TIMEOUT_MS } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { EnvoyApiError, type Interest, type SubscribeResult } from "@legion/envoy-client/transport"
import { settled } from "@legion/test-fixtures/wait"
import type {
  ChannelBrokerMessage,
  ChannelConnection,
  ChannelConnectionStatus,
  ChannelTopicSubscription,
} from "../src/channel-topics"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
import {
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import {
  type FakeClient,
  handoffTrigger,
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

test("a record another process wrote is left where it is while this process holds a role", async () => {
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
    await writePersistedRole(roleStateFile(stateDirectory, "ses_old"), otherRecord)

    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => registrations.filter((id) => id === "ses_new").length >= 3,
      "three registrations under the handed-off id",
    )

    expect(claimedRoles).not.toContain("architect")
    expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_old"))).toEqual(otherRecord)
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

test("a role move after a /clear that the listener keeps failing is asked for once each heartbeat", async () => {
  const stateDirectory = scratchState()
  const identity = new SessionIdentity("ses_old", "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 791)
  await writeSessionHandoff(handoff, "ses_old")
  const moves: string[] = []
  const watched = handoffTrigger()
  const client = recordingClient([], {
    setRole: async (input) => {
      if (input.sessionID === "ses_new" && input.previousSessionID === "ses_old") {
        moves.push(input.role)
        throw new Error("the listener is restarting")
      }
      return { claimed: true, interest: noInterest(), warnings: [] }
    },
    getRole: async (role) => ({ role, holder: identity.id, last_seen: 1, state: "live" }),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client,
      handoffPid: 791,
      watchHandoff: watched.watchHandoff,
    }),
  )

  try {
    await session.rememberRole("reviewer")
    await writeSessionHandoff(handoff, "ses_new")
    const askedAfter: number[] = []
    for (let beat = 0; beat < 3; beat += 1) {
      await settled("a heartbeat", watched.changed())
      askedAfter.push(moves.length)
    }
    expect({ id: identity.id, role: session.role(), askedAfter }).toEqual({
      id: "ses_new",
      role: "not known",
      askedAfter: [1, 2, 3],
    })
  } finally {
    await session.shutdown()
  }
})

test("a role move whose first claim fails keeps the old holder until its mail can move too", async () => {
  const OLD = "ses_role_move_old"
  const NEXT = "ses_role_move_next"
  const stateDirectory = scratchState()
  const identity = new SessionIdentity(OLD, "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 794)
  const watched = handoffTrigger()
  let holder = OLD
  let predecessor: string | undefined
  let refuseMove = true
  const client = recordingClient([], {
    setRole: async ({ sessionID, previousSessionID }) => {
      if (previousSessionID === OLD && refuseMove) {
        throw new Error("the listener could not write the role handover")
      }
      holder = sessionID
      predecessor = previousSessionID
      return { claimed: true, interest: noInterest(sessionID), warnings: [] }
    },
    getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
  })
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      client,
      handoffPid: 794,
      watchHandoff: watched.watchHandoff,
    }),
  )
  try {
    await session.rememberRole("reviewer")
    await writeSessionHandoff(handoff, NEXT)
    await settled("the heartbeat whose role move was refused", watched.changed())
    expect({ id: identity.id, holder, role: session.role() }).toEqual({
      id: NEXT,
      holder: OLD,
      role: "not known",
    })

    refuseMove = false
    await settled("the heartbeat that can move the role and its mail", watched.changed())
    expect({ holder, predecessor, role: session.role() }).toEqual({
      holder: NEXT,
      predecessor: OLD,
      role: "held",
    })
  } finally {
    await session.shutdown()
  }
})

test("a failed write of the new role record keeps the predecessor for the next transfer attempt", async () => {
  const OLD = "ses_role_record_old"
  const NEXT = "ses_role_record_next"
  const stateDirectory = scratchState()
  const identity = new SessionIdentity(OLD, "/tmp")
  const handoff = sessionHandoffFile(stateDirectory, 796)
  const watched = handoffTrigger()
  const oldFile = roleStateFile(stateDirectory, OLD)
  const nextFile = roleStateFile(stateDirectory, NEXT)
  const predecessors: (string | undefined)[] = []
  let refuseWrite = true
  let holder = OLD
  const session = await startChannelSession(
    sessionOptions(identity, stateDirectory, {
      handoffPid: 796,
      watchHandoff: watched.watchHandoff,
      writePersistedRole: async (file, record) => {
        if (file === nextFile && refuseWrite) throw new Error("the new role record cannot be saved")
        await writePersistedRole(file, record)
      },
      client: recordingClient([], {
        setRole: async ({ sessionID, previousSessionID }) => {
          predecessors.push(previousSessionID)
          holder = sessionID
          return { claimed: true, interest: noInterest(sessionID), warnings: [] }
        },
        getRole: async (role) => ({ role, holder, last_seen: 1, state: "live" }),
      }),
    }),
  )
  try {
    await session.rememberRole("reviewer")
    await writeSessionHandoff(handoff, NEXT)
    await settled("the failed write of the new role record", watched.changed())
    expect({
      holder,
      role: session.role(),
      before: (await readPersistedRole(oldFile))?.session_id,
      after: (await readPersistedRole(nextFile))?.session_id,
    }).toEqual({ holder: NEXT, role: "not known", before: OLD, after: undefined })

    refuseWrite = false
    await settled("the retry of the role transfer", watched.changed())
    expect({
      predecessors,
      role: session.role(),
      before: await readPersistedRole(oldFile),
      after: (await readPersistedRole(nextFile))?.session_id,
    }).toEqual({ predecessors: [OLD, OLD], role: "held", before: undefined, after: NEXT })
  } finally {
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
    readonly fenced?: () => boolean
    readonly mayHaveLanded?: () => void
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
      {
        sessionID: "ses_old",
        clientInstanceID: instance,
        fenced: expect.any(Function),
        mayHaveLanded: expect.any(Function),
      },
      { sessionID: "ses_new", clientInstanceID: instance, timeoutMs: LISTENER_CALL_TIMEOUT_MS },
    ])
    expect(subscribes.filter((input) => input.clientInstanceID === instance)).toHaveLength(
      subscribes.length,
    )
  } finally {
    await session.shutdown()
  }
})

test.each([
  ["retries when the listener names the predecessor", "predecessor"],
  ["retries after a 503 from a claim the listener applied", "503"],
  ["retries a failed removal after saving the new role record", "removal"],
  ["ends when the listener names a third session", "third"],
] as const)("N12 a named role move after a /clear %s", async (_, first) => {
  const old = "ses_role_move_old"
  const next = "ses_role_move_next"
  const third = "ses_role_move_third"
  const stateDirectory = scratchState()
  const identity = new SessionIdentity(old, "/tmp")
  const handoffPid = 798
  const handoff = sessionHandoffFile(stateDirectory, handoffPid)
  const watched = handoffTrigger()
  const oldFile = roleStateFile(stateDirectory, old)
  const nextFile = roleStateFile(stateDirectory, next)
  const claims: Parameters<FakeClient["setRole"]>[0][] = []
  const lookups: string[] = []
  const registrations: string[] = []
  const nextAtRemoval: (string | undefined)[] = []
  let holder = old
  let namedAttempts = 0
  const client = recordingClient([], {
    subscribe: async (input) => {
      registrations.push(input.sessionID)
      return noInterest(input.sessionID)
    },
    getRole: async (role) => {
      lookups.push(role)
      return { role, holder, last_seen: 1, state: "live" }
    },
    setRole: async (input) => {
      claims.push(input)
      if (input.previousSessionID === undefined) return { claimed: false, holder }
      namedAttempts += 1
      if (first === "third") {
        holder = third
        return { claimed: false, holder }
      }
      if (namedAttempts === 1 && first === "predecessor") return { claimed: false, holder }
      holder = input.sessionID
      if (namedAttempts === 1 && first === "503") {
        throw new EnvoyApiError({
          method: "POST",
          url: "http://listener/v1/roles/set",
          status: 503,
          responseBody: JSON.stringify({
            error: "the listener lost the reply after moving the role",
          }),
        })
      }
      return { claimed: true, interest: noInterest(input.sessionID), warnings: [] }
    },
  })
  const options = sessionOptions(identity, stateDirectory, {
    client,
    handoffPid,
    watchHandoff: watched.watchHandoff,
  })
  const session = await startChannelSession(options)
  const realRm = fsPromises.rm
  const remove = spyOn(fsPromises, "rm").mockImplementation(async (file, rmOptions) => {
    if (String(file) === oldFile) {
      nextAtRemoval.push((await readPersistedRole(nextFile))?.session_id)
      if (first === "removal" && nextAtRemoval.length === 1) {
        throw new Error("could not remove the predecessor's role record")
      }
    }
    return realRm(file, rmOptions)
  })
  onTestFinished(() => remove.mockRestore())
  const namedClaim = {
    sessionID: next,
    previousSessionID: old,
    role: "reviewer",
    soft: true,
    clientInstanceID: options.clientInstanceID,
  }
  const oldRecord = {
    session_id: old,
    role: "reviewer",
    client_instance_id: options.clientInstanceID,
  }
  const nextRecord = { ...oldRecord, session_id: next }
  try {
    await settled("the startup heartbeat", watched.changed())
    registrations.length = 0
    await session.rememberRole("reviewer")
    await writeSessionHandoff(handoff, next)
    await settled("the heartbeat with the first named claim", watched.changed())

    expect(identity.id).toBe(next)
    if (first === "third") {
      expect(session.role()).toBe("none")
      expect(await readPersistedRole(oldFile)).toBeUndefined()
      expect(await readPersistedRole(nextFile)).toBeUndefined()
      expect(nextAtRemoval).toEqual([undefined])
    } else {
      expect(claims).toEqual([namedClaim])
      expect(lookups).toEqual([])
      expect(session.role()).toBe("not known")
      expect(holder).toBe(first === "predecessor" ? old : next)
      expect(await readPersistedRole(oldFile)).toEqual(oldRecord)
      expect(await readPersistedRole(nextFile)).toEqual(
        first === "removal" ? nextRecord : undefined,
      )
      expect(nextAtRemoval).toEqual(first === "removal" ? [next] : [])
    }

    await settled("the next heartbeat after the first named claim", watched.changed())
    expect(await readPersistedRole(oldFile)).toBeUndefined()
    if (first === "third") {
      expect(claims.filter((claim) => claim.previousSessionID !== undefined)).toEqual([namedClaim])
      expect(session.role()).toBe("none")
      expect(holder).toBe(third)
      expect(await readPersistedRole(nextFile)).toBeUndefined()
    } else {
      expect(claims).toEqual([namedClaim, namedClaim])
      expect(session.role()).toBe("held")
      expect(holder).toBe(next)
      expect(await readPersistedRole(nextFile)).toEqual(nextRecord)
      expect(nextAtRemoval).toEqual(first === "removal" ? [next, next] : [next])
    }

    await settled("a heartbeat after the role move has settled", watched.changed())
    expect(registrations).toEqual([next, next, next])
    expect(claims.filter((claim) => claim.previousSessionID !== undefined)).toEqual(
      first === "third" ? [namedClaim] : [namedClaim, namedClaim],
    )
  } finally {
    await session.shutdown()
  }
})
