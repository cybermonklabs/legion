import { expect, jest, setSystemTime, test } from "bun:test"
import { mkdir, readdir, rm, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { LISTENER_CALL_TIMEOUT_MS, ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { heldRoleText, lostRoleText } from "@legion/envoy-client/tool-contract"
import {
  createEnvoyClient,
  EnvoyUnansweredError,
  type Interest,
  LATE_ROLE_CLAIM_MS,
  type SubscribeResult,
  UNNAMED_HOLDER,
} from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import type {
  ChannelBrokerMessage,
  ChannelConnection,
  ChannelConnectionStatus,
  ChannelTopicSubscription,
} from "../src/channel-topics"
import { claudeMailHarness } from "../src/claude-mail-harness"
import { type ChannelSession, startChannelSession } from "../src/envoy-channel-server"
import { ROLE_CLAIM_WAIT_MS } from "../src/legion-role-claim"
import type { NativeSessionOptions } from "../src/native-channel"
import { NO_CONNECTION } from "../src/native-stream"
import {
  askedRoleFile,
  leftRolesFile,
  leftSessionFile,
  readLeftRoles,
  readPersistedRole,
  readSessionHandoff,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writeLeftRoles,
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
import { type RoleStep, roleListener } from "./role-listener"
import { StandInEnvoy } from "./stand-in-envoy"
import { WatchedService } from "./watched-service"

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
  const givenBack: unknown[] = []
  let heartbeats = 0
  const session = await startChannelSession(
    sessionOptions(new SessionIdentity("ses_current", "/tmp"), stateDirectory, {
      client: recordingClient([], {
        setRole: async ({ role }) => {
          claimedRoles.push(role)
          if (claimedRoles.length === 1) throw new Error("the listener did not answer")
          return { claimed: true, interest: noInterest(), warnings: [] }
        },
        unsubscribe: async ({ topics, clientInstanceID }) => {
          const roles = topics.filter((topic) => topic.startsWith(ROLE_TOPIC_PREFIX))
          if (roles.length > 0) givenBack.push({ roles, by: clientInstanceID })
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
    expect(claimedRoles).toEqual(["reviewer", "architect", "reviewer"])
    expect(givenBack).toEqual([{ roles: [`${ROLE_TOPIC_PREFIX}architect`], by: SUCCESSOR }])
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

test("a session that takes another role gives the older one back once it has the new one, and names it in the answer", async () => {
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(scratchState(), INSTANCE)
  try {
    expect(await take(" architect ")).not.toHaveProperty("released")
    expect(await take("reviewer")).toHaveProperty("released", "architect")
    expect(listener.calls).toEqual([
      "ask architect",
      "ask reviewer",
      `give back architect of ${INSTANCE}`,
    ])
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })

    for (const same of ["reviewer", "_.reviewer"]) {
      expect(await take(same)).not.toHaveProperty("released")
      expect(listener.holders()).toEqual({ reviewer: INSTANCE })
    }
  } finally {
    await session.shutdown()
  }
})

test("a refused role leaves the session with the role it has, and the next process asks for that role alone", async () => {
  const stateDirectory = scratchState()
  const listener = roleListener("ses_current")
  listener.give("reviewer", { session: "ses_other", instance: "other-process" })
  const first = await listener.start(stateDirectory, INSTANCE)
  await first.take("architect")
  await expect(first.take("reviewer")).rejects.toThrow("role reviewer is held by ses_other")
  expect(listener.calls).toEqual(["ask architect", "ask reviewer"])

  listener.lapse(INSTANCE)
  const next = await listener.start(stateDirectory, SUCCESSOR)
  try {
    expect(listener.calls.slice(2)).toEqual(["ask architect"])
    expect(listener.holders()).toEqual({ architect: SUCCESSOR, reviewer: "other-process" })
  } finally {
    await next.session.shutdown()
    await first.session.shutdown()
  }
})

function cutAtRecord(
  stateDirectory: string,
  listener: ReturnType<typeof roleListener>,
): Parameters<typeof sessionOptions>[2] {
  const recorded = roleStateFile(stateDirectory, "ses_current")
  return {
    writePersistedRole: async (file, record) => {
      await writePersistedRole(file, record)
      if (file === recorded) await listener.passes("record", record.role)
    },
  }
}

async function killedInMove(stateDirectory: string, step: RoleStep) {
  const listener = roleListener("ses_current")
  const cuts = cutAtRecord(stateDirectory, listener)
  const killed = await listener.start(stateDirectory, INSTANCE, cuts)
  await killed.take("architect")
  const reached = listener.cutAt(step, step === "give back" ? "architect" : "reviewer")
  const moving = killed.take("reviewer")
  moving.catch(() => undefined)
  await Promise.race([reached, moving])
  expect(listener.calls).toEqual(["ask architect", "ask reviewer"])
  return {
    listener,
    async end(): Promise<void> {
      listener.endCuts()
      await killed.session.shutdown()
    },
  }
}

test.each([
  ["before the listener has the request", "ask"],
  ["before the answer comes", "answer"],
  ["once its record names the new role", "record"],
  ["while the older role is given back", "give back"],
] as const)("a session whose process is killed %s keeps only the new role", async (_, step) => {
  const stateDirectory = scratchState()
  const { listener, end } = await killedInMove(stateDirectory, step)
  const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    expect(Object.keys(listener.holders())).toEqual(["reviewer"])
    listener.lapse(INSTANCE)
    await waitFor(async () => next.session.role() === "held", "the next process to hold a role")
    expect(listener.holders()).toEqual({ reviewer: SUCCESSOR })
    const givenBack = listener.calls.filter((call) => call.startsWith("give back"))
    expect(givenBack).toEqual([`give back architect of ${INSTANCE}`])
    const told = () => next.notices.filter((notice) => notice.includes("reviewer"))
    await waitFor(async () => told().length > 0, "a line on the roles")
    expect(told()).toEqual([expect.stringContaining(heldRoleText("reviewer", "architect"))])
  } finally {
    await next.session.shutdown()
    await end()
  }
})

test.each([
  ["before the listener has the request", "ask"],
  ["while the older role is given back", "give back"],
] as const)(
  "a session whose process is killed %s has the older role where another session took the new one",
  async (_, step) => {
    const stateDirectory = scratchState()
    const { listener, end } = await killedInMove(stateDirectory, step)
    listener.lapse(INSTANCE)
    listener.give("reviewer", { session: "ses_other", instance: "other-process" })
    const before = listener.calls.length
    const next = await listener.start(stateDirectory, SUCCESSOR)
    try {
      expect(listener.calls.slice(before)).toEqual(["ask reviewer", "ask architect"])
      expect(listener.holders()).toEqual({ architect: SUCCESSOR, reviewer: "other-process" })
      expect(next.session.role()).toBe("held")
    } finally {
      await next.session.shutdown()
      await end()
    }
  },
)

test("a role that another session holds is refused to the next process where the listener names no holder", async () => {
  const stateDirectory = scratchState()
  const { listener, end } = await killedInMove(stateDirectory, "ask")
  listener.lapse(INSTANCE)
  const refusing = createEnvoyClient({
    baseUrl: "http://envoy.test",
    fetch: async () =>
      Response.json({ error: "role held by another session", role: "reviewer" }, { status: 409 }),
  })
  const next = await listener.start(stateDirectory, SUCCESSOR, {
    client: {
      ...listener.client,
      setRole: (input) => (input.role === "reviewer" ? refusing : listener.client).setRole(input),
    },
  })
  try {
    const asked = askedRoleFile(stateDirectory, "ses_current")
    expect(await readPersistedRole(asked)).toBeUndefined()
    expect(next.session.role()).toBe("held")
    expect(listener.holders()).toEqual({ architect: SUCCESSOR })
    const told = () => next.notices.filter((notice) => notice.includes("reviewer"))
    await waitFor(async () => told().length > 0, "a line on the role")
    expect(told()).toEqual([expect.stringContaining("another session holds it")])
  } finally {
    await next.session.shutdown()
    await end()
  }
})

test("the agent is told once of a move that a kill cut, however often the older role is given back", async () => {
  const stateDirectory = scratchState()
  const { listener, end } = await killedInMove(stateDirectory, "answer")
  listener.failGiveBacks(2)
  const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    const told = () => next.notices.filter((notice) => notice.includes("architect"))
    await waitFor(async () => told().length > 0, "a line on the roles")
    await listener.heartbeats()
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })
    expect(told()).toHaveLength(1)
  } finally {
    await next.session.shutdown()
    await end()
  }
})

test("a role restored while the listener does not answer goes once the killed process turns out to have the new one", async () => {
  const stateDirectory = scratchState()
  const { listener, end } = await killedInMove(stateDirectory, "answer")
  listener.free("architect")
  listener.silence("reviewer")
  const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    expect(listener.holders()).toEqual({ architect: SUCCESSOR, reviewer: INSTANCE })
    listener.answerAgain()
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })
  } finally {
    await next.session.shutdown()
    await end()
  }
})

test("a role that could not be given back is given back at a heartbeat", async () => {
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(scratchState(), INSTANCE, { heartbeatMs: 25 })
  try {
    await take("architect")
    listener.failGiveBacks(1)
    expect(await take("reviewer")).toHaveProperty("released", "architect")
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })
  } finally {
    await session.shutdown()
  }
})

test("a role that a killed process could not give back is given back by the next one", async () => {
  const stateDirectory = scratchState()
  const listener = roleListener("ses_current")
  const killed = await listener.start(stateDirectory, INSTANCE)
  await killed.take("architect")
  listener.failGiveBacks(1)
  await killed.take("reviewer")
  expect(listener.holders()).toEqual({ architect: INSTANCE, reviewer: INSTANCE })

  const next = await listener.start(stateDirectory, SUCCESSOR)
  try {
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })
  } finally {
    await next.session.shutdown()
    await killed.session.shutdown()
  }
})

async function unansweredGiveBack() {
  const listener = roleListener("ses_current")
  const running = await listener.start(scratchState(), INSTANCE, { heartbeatMs: 60_000 })
  await running.take("architect")
  listener.loseGiveBacks(1)
  await running.take("reviewer")
  expect(listener.named).toEqual(["architect 1 of ses_current"])
  return { listener, ...running }
}

test("a role whose give-back got no answer is given back once more, naming the same claim, before the session takes it again", async () => {
  const { listener, session, take } = await unansweredGiveBack()
  try {
    const before = listener.calls.length
    await take("architect")
    expect(listener.calls.slice(before)).toEqual([
      `give back architect of ${INSTANCE}`,
      "ask architect",
      `give back reviewer of ${INSTANCE}`,
    ])
    expect(listener.named.slice(1)).toEqual([
      "architect 1 of ses_current",
      "reviewer 2 of ses_current",
    ])
    listener.lateGiveBacksArrive()
    expect(listener.holders()).toEqual({ architect: INSTANCE })
  } finally {
    await session.shutdown()
  }
})

test("a role is not asked for while its repeated give-back gets no answer, and the next try begins with the repeat", async () => {
  const { listener, session, take } = await unansweredGiveBack()
  try {
    listener.loseGiveBacks(1)
    const before = listener.calls.length
    await expect(take("architect")).rejects.toThrow("the listener did not answer")
    expect(listener.calls.slice(before)).toEqual([`give back architect of ${INSTANCE}`])
    expect(session.role()).toBe("held")

    await take("architect")
    expect(listener.calls.slice(before + 1, before + 3)).toEqual([
      `give back architect of ${INSTANCE}`,
      "ask architect",
    ])
    expect(new Set(listener.named.filter((name) => name.startsWith("architect")))).toEqual(
      new Set(["architect 1 of ses_current"]),
    )
    listener.lateGiveBacksArrive()
    expect(listener.holders()).toEqual({ architect: INSTANCE })
  } finally {
    await session.shutdown()
  }
})

test("a role that a killed process left is given back under the claim that the next one made, and the repeat makes no other", async () => {
  const stateDirectory = scratchState()
  const listener = roleListener("ses_current")
  const running = await listener.start(stateDirectory, INSTANCE)
  await running.take("architect")
  const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    await next.take("reviewer")
    listener.loseGiveBacks(1)
    const before = listener.calls.length
    listener.lapse(INSTANCE)
    await waitFor(async () => listener.named.length > 1, "the repeated give-back")
    const calls = listener.calls.slice(before)
    const giveBack = `give back architect of ${SUCCESSOR}`
    expect(calls.slice(calls.indexOf(giveBack))).toEqual([giveBack, giveBack])
    expect(listener.named).toEqual(["architect 3 of ses_current", "architect 3 of ses_current"])
    expect(listener.holders()).toEqual({ reviewer: SUCCESSOR })
  } finally {
    await next.session.shutdown()
    await running.session.shutdown()
  }
})

test("an unanswered give-back holds up no claim of the next session id, and a role that moves along is not given back", async () => {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 795)
  await writeSessionHandoff(handoff, "ses_old")
  const listener = roleListener("ses_old")
  const { session, take } = await listener.start(stateDirectory, INSTANCE, {
    heartbeatMs: 25,
    handoffPid: 795,
  })
  try {
    await take("architect")
    listener.loseGiveBacks(Number.POSITIVE_INFINITY)
    await take("reviewer")
    await writeSessionHandoff(handoff, "ses_new")
    const recorded = roleStateFile(stateDirectory, "ses_new")
    await waitFor(
      async () => (await readPersistedRole(recorded)) !== undefined,
      "the move of the role to the next session id",
    )
    await listener.heartbeats()
    expect(listener.named.filter((name) => name.startsWith("reviewer"))).toEqual([])
    listener.free("architect")
    expect(await take("architect")).toHaveProperty("released", "reviewer")
    expect(listener.holders()).toHaveProperty("architect", INSTANCE)
    expect(listener.named).not.toContain("architect 1 of ses_new")
  } finally {
    listener.loseGiveBacks(0)
    await session.shutdown()
  }
})

test("a role that the session asks for again is not given back while the request is out", async () => {
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(scratchState(), INSTANCE, { heartbeatMs: 25 })
  try {
    await take("architect")
    listener.failGiveBacks(Number.POSITIVE_INFINITY)
    await take("reviewer")
    const reached = listener.cutAt("answer", "architect")
    const again = take("architect")
    again.catch(() => undefined)
    await Promise.race([reached, again])
    listener.failGiveBacks(0)
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ architect: INSTANCE, reviewer: INSTANCE })
  } finally {
    listener.endCuts()
    await session.shutdown()
  }
})

test.each([
  ["renewed no more", ["ask architect", `give back architect of ${SUCCESSOR}`]],
  ["free", []],
] as const)(
  "a role of another running process of the session is given back only once it is %s",
  async (state, calls) => {
    const stateDirectory = scratchState()
    const listener = roleListener("ses_current")
    const running = await listener.start(stateDirectory, INSTANCE)
    await running.take("architect")
    const second = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
    try {
      await second.take("reviewer")
      const shared = listener.calls.length
      await listener.heartbeats()
      expect(new Set(listener.calls.slice(shared))).toEqual(new Set(["ask architect"]))
      expect(listener.holders()).toEqual({ architect: INSTANCE, reviewer: SUCCESSOR })

      const ended = listener.calls.length
      if (state === "free") listener.free("architect")
      else listener.lapse(INSTANCE)
      await listener.heartbeats()
      expect(listener.calls.slice(ended)).toEqual([...calls])
      expect(listener.holders()).toEqual({ reviewer: SUCCESSOR })
    } finally {
      await second.session.shutdown()
      await running.session.shutdown()
    }
  },
)

test.each([
  ["still holds", false],
  ["asked for, without an answer yet,", true],
] as const)(
  "a third role leaves no claim of the role that the killed process %s",
  async (_, isSilent) => {
    const stateDirectory = scratchState()
    const { listener, end } = await killedInMove(stateDirectory, "answer")
    if (isSilent) listener.silence("reviewer")
    const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
    try {
      await next.take("auditor")
      listener.answerAgain()
      listener.lapse(INSTANCE)
      await listener.heartbeats()
      expect(listener.holders()).toEqual({ auditor: SUCCESSOR })
    } finally {
      await next.session.shutdown()
      await end()
    }
  },
)

test.each(["unasked", "answer lost"] as const)(
  "a role taken while an older one is still to move to the next session id stays (%s)",
  async (how) => {
    const stateDirectory = scratchState()
    const handoff = sessionHandoffFile(stateDirectory, 789)
    await writeSessionHandoff(handoff, "ses_old")
    const listener = roleListener("ses_old")
    const { session, take } = await listener.start(stateDirectory, INSTANCE, {
      heartbeatMs: 25,
      handoffPid: 789,
    })
    try {
      await take("architect")
      listener.silence("architect", how)
      await writeSessionHandoff(handoff, "ses_new")
      await waitFor(async () => session.role() === "not known", "the move to the next session id")
      await listener.heartbeats()
      expect(await take("reviewer")).toHaveProperty("released", "architect")
      expect(session.role()).toBe("held")
      expect(listener.holders()).toEqual({ reviewer: INSTANCE })
      const older = roleStateFile(stateDirectory, "ses_old")
      expect(await readPersistedRole(older)).toBeUndefined()
    } finally {
      await session.shutdown()
    }
  },
)

test("a role granted once the session has changed is given back, and the next session id has the role held before", async () => {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 790)
  await writeSessionHandoff(handoff, "ses_old")
  const listener = roleListener("ses_old")
  const { session, take } = await listener.start(stateDirectory, INSTANCE, {
    heartbeatMs: 25,
    handoffPid: 790,
  })
  try {
    await take("architect")
    const reached = listener.cutAt("answer", "reviewer")
    const moving = take("reviewer")
    moving.catch(() => undefined)
    await Promise.race([reached, moving])
    await writeSessionHandoff(handoff, "ses_new")
    const recorded = roleStateFile(stateDirectory, "ses_new")
    await waitFor(
      async () => (await readPersistedRole(recorded)) !== undefined,
      "the move of the role to the next session id",
    )
    listener.resume()
    await Promise.allSettled([moving])
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ architect: INSTANCE })
    expect(session.role()).toBe("held")
    expect(await readPersistedRole(recorded)).toMatchObject({ role: "architect" })
    expect(await readPersistedRole(askedRoleFile(stateDirectory, "ses_old"))).toBeUndefined()
    await expect(moving).rejects.toThrow("the session changed before it got the role reviewer")
  } finally {
    listener.endCuts()
    await session.shutdown()
  }
})

const ofArchitect = (notices: readonly string[]): readonly string[] =>
  notices.filter((notice) => notice.includes("architect"))

async function movedWhileAskedAgain(isLostBefore = false) {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 791)
  await writeSessionHandoff(handoff, "ses_old")
  const listener = roleListener("ses_old")
  let beforeLook = (): void => undefined
  const { session, notices, take } = await listener.start(stateDirectory, INSTANCE, {
    heartbeatMs: 25,
    handoffPid: 791,
    client: {
      ...listener.client,
      getRole: async (role) => {
        beforeLook()
        beforeLook = () => undefined
        return await listener.client.getRole(role)
      },
    },
  })
  await take("architect")
  const reached = listener.cutAt("ask", "architect")
  const again = take("architect")
  again.catch(() => undefined)
  await Promise.race([reached, again])
  if (isLostBefore) {
    listener.silence("architect")
    listener.resume()
    await Promise.allSettled([again])
    listener.answerAgain()
  }
  await writeSessionHandoff(handoff, "ses_new")
  const holder = async () => (await listener.client.getRole("architect")).holder
  await waitFor(async () => (await holder()) === "ses_new", "the move of the role")
  await listener.heartbeats()
  return {
    stateDirectory,
    listener,
    session,
    notices,
    take,
    again,
    holder,
    landLate: (): void => {
      beforeLook = () => listener.give("architect", { session: "ses_old", instance: INSTANCE })
    },
    async end(): Promise<void> {
      listener.endCuts()
      await session.shutdown()
    },
  }
}

test.each([
  ["comes", false],
  ["is lost", true],
] as const)(
  "a role that moved to the next session id stays there where the answer to an older request for it %s",
  async (_, isLost) => {
    const { listener, session, again, holder, end } = await movedWhileAskedAgain()
    try {
      if (isLost) listener.silence("architect", "answer lost")
      listener.resume()
      await Promise.allSettled([again])
      listener.answerAgain()
      await listener.heartbeats()
      expect(session.role()).toBe("held")
      expect(await holder()).toBe("ses_new")
    } finally {
      await end()
    }
  },
)

test("a heartbeat keeps a role that an older request, still without its answer, took back to the session id before", async () => {
  const { listener, session, notices, again, holder, end } = await movedWhileAskedAgain()
  try {
    const landed = listener.cutAt("answer", "architect")
    listener.resume()
    await landed
    expect(await holder()).toBe("ses_old")
    await listener.heartbeats()
    expect(session.role()).toBe("held")
    listener.resume()
    await Promise.allSettled([again])
    await listener.heartbeats()
    expect(session.role()).toBe("held")
    expect(await holder()).toBe("ses_new")
    expect(ofArchitect(notices)).toEqual([])
  } finally {
    await end()
  }
})

test.each([
  ["given up on", false],
  ["given up on and made again", true],
] as const)(
  "a heartbeat keeps a role that a request %s takes back late to the session id before",
  async (_, isAskedAgain) => {
    const moved = await movedWhileAskedAgain()
    const { listener, session, notices, take, again, holder, landLate, end } = moved
    try {
      listener.silence("architect")
      listener.resume()
      await expect(again).rejects.toThrow("the listener did not answer")
      listener.answerAgain()
      if (isAskedAgain) await take("architect")
      await listener.heartbeats()
      for (let late = 0; late < 2; late += 1) {
        landLate()
        await listener.heartbeats()
        expect(session.role()).toBe("held")
        await listener.heartbeats()
        expect(await holder()).toBe("ses_new")
      }
      expect(ofArchitect(notices)).toEqual([])
    } finally {
      await end()
    }
  },
)

test("a heartbeat keeps a role that a request takes back late, whose connection was lost before the session id changed", async () => {
  useRowGuard(30_000)
  const moved = await movedWhileAskedAgain(true)
  const { listener, session, notices, again, holder, landLate, end } = moved
  try {
    await expect(again).rejects.toThrow("the listener did not answer")
    landLate()
    await listener.heartbeats()
    expect(session.role()).toBe("held")
    await listener.heartbeats()
    expect(await holder()).toBe("ses_new")
    expect(listener.registered()).toEqual(["ses_new"])
    expect(ofArchitect(notices)).toEqual([])
  } finally {
    await end()
  }
})

test("the agent is told at the next heartbeat of a role that another terminal took under the session id before", async () => {
  useRowGuard(30_000)
  const { listener, session, notices, again, end } = await movedWhileAskedAgain()
  try {
    listener.silence("architect")
    listener.resume()
    await expect(again).rejects.toThrow("the listener did not answer")
    listener.answerAgain()
    listener.register("ses_old", "other-process")
    listener.give("architect", { session: "ses_old", instance: "other-process" })
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([
      expect.stringContaining(lostRoleText("architect", "ses_old")),
    ])
    expect(session.role()).toBe("none")
    expect(listener.holders()).toEqual({ architect: "other-process" })
    expect(listener.registered()).toContain("ses_old")
  } finally {
    await end()
  }
})

async function expectLostToOlderID(
  stateDirectory: string,
  listener: ReturnType<typeof roleListener>,
  { session, notices }: { readonly session: ChannelSession; readonly notices: readonly string[] },
): Promise<void> {
  await listener.heartbeats()
  await listener.heartbeats()
  expect(session.role()).toBe("none")
  expect(ofArchitect(notices)).toEqual([
    expect.stringContaining(lostRoleText("architect", "ses_old")),
  ])
  expect(listener.holders()).toEqual({ architect: INSTANCE })
  expect(await listener.client.getRole("architect")).toMatchObject({
    holder: "ses_old",
    client_instance_id: INSTANCE,
  })
  expect(listener.registered()).toContain("ses_old")
  expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_new"))).toBeUndefined()
}

test("a role stays under the session id before a clear where another terminal has that session, and the agent is told once", async () => {
  useRowGuard(30_000)
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 794)
  await writeSessionHandoff(handoff, "ses_old")
  const listener = roleListener("ses_old")
  const started = await listener.start(stateDirectory, INSTANCE, {
    heartbeatMs: 25,
    handoffPid: 794,
    client: {
      ...listener.client,
      unregisterSession: async (input) => {
        if (input.sessionID === "ses_old") listener.register("ses_old", "other-process")
        await listener.client.unregisterSession(input)
      },
    },
  })
  try {
    await started.take("architect")
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(
      async () => listener.registered().includes("ses_new"),
      "the registration of the next session id",
    )
    await expectLostToOlderID(stateDirectory, listener, started)
    const older = roleStateFile(stateDirectory, "ses_old")
    expect(await readPersistedRole(older)).toMatchObject({ role: "architect" })
  } finally {
    await started.session.shutdown()
  }
})

const OLDER_RECORD = {
  session_id: "ses_old",
  role: "architect",
  client_instance_id: INSTANCE,
}

const NEXT_THREAD = ["ses_new"]
const THIRD_THREAD = ["ses_new", "ses_last"]
const OLDER_THREAD = ["ses_new", "ses_old"]

async function besideOlderServer(
  way: "starts in" | "moves to",
  path: readonly string[],
  { hasRole = true, holder = INSTANCE, waitsForLeftRole = true, isOwnRoleTaken = false } = {},
) {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, process.pid)
  const older = roleStateFile(stateDirectory, "ses_old")
  const last = path.at(-1) ?? "ses_old"
  let person = "ses_old"
  let served = way === "starts in" ? last : person
  const listener = roleListener(served)
  listener.register("ses_old", INSTANCE)
  if (hasRole && holder === INSTANCE) {
    listener.give("architect", { session: "ses_old", instance: INSTANCE })
    await writePersistedRole(older, OLDER_RECORD)
  }
  if (isOwnRoleTaken) {
    listener.give("reviewer", { session: "ses_other", instance: "other-process" })
    listener.silence("reviewer")
    await writePersistedRole(roleStateFile(stateDirectory, last), {
      session_id: last,
      role: "reviewer",
      client_instance_id: INSTANCE,
    })
  }
  await writeSessionHandoff(handoff, person)
  const goTo = async (next: string): Promise<void> => {
    await writeFile(leftSessionFile(handoff, next), `${person}\n`)
    await writeSessionHandoff(handoff, next)
    person = next
  }
  const start = () =>
    listener.start(stateDirectory, SUCCESSOR, {
      heartbeatMs: 25,
      handoffPid: process.pid,
      waitsForLeftRole,
      adopted: (_, next) => {
        served = next
      },
      client: {
        ...listener.client,
        unregisterSession: async (input) => {
          await listener.client.unregisterSession(input)
          if (input.sessionID === "ses_old") listener.register("ses_old", INSTANCE)
        },
      },
    })
  const moveTo = async (next: string): Promise<void> => {
    await goTo(next)
    await waitFor(async () => served === next, `the move to ${next}`)
    await listener.heartbeats()
  }
  if (way === "starts in") for (const thread of path) await goTo(thread)
  const started = await start()
  if (holder === SUCCESSOR) await started.take("architect")
  if (way === "moves to") for (const thread of path) await moveTo(thread)
  else await listener.heartbeats()
  return {
    ...started,
    last,
    lastRecord: roleStateFile(stateDirectory, last),
    lastNote: () => readSessionHandoff(leftSessionFile(handoff, last)),
    listener,
    moveTo,
    older,
    start,
    endOlder: () =>
      listener.client.unregisterSession({ sessionID: "ses_old", clientInstanceID: INSTANCE }),
  }
}

test.each([
  ["starts in", "the next thread", "ends", NEXT_THREAD],
  ["starts in", "the next thread", "is killed", NEXT_THREAD],
  ["moves to", "the next thread", "ends", NEXT_THREAD],
  ["moves to", "the next thread", "is killed", NEXT_THREAD],
  ["starts in", "a third thread", "ends", THIRD_THREAD],
  ["starts in", "a third thread", "is killed", THIRD_THREAD],
  ["moves to", "a third thread", "ends", THIRD_THREAD],
  ["moves to", "a third thread", "is killed", THIRD_THREAD],
] as const)(
  "a Codex server that %s %s has the role at the heartbeat after the older thread's server %s",
  async (way, _, end, path) => {
    const beside = await besideOlderServer(way, path)
    const { last, lastRecord, lastNote, listener, session, notices, older, endOlder } = beside
    try {
      expect(session.role()).toBe("none")
      expect(listener.holders()).toEqual({ architect: INSTANCE })
      expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)

      if (end === "ends") await endOlder()
      else listener.lapse(INSTANCE)
      await listener.heartbeats()
      expect(session.role()).toBe("held")
      expect(listener.holders()).toEqual({ architect: SUCCESSOR })
      expect(await listener.client.getRole("architect")).toMatchObject({ holder: last })
      expect(await readPersistedRole(older)).toBeUndefined()
      expect(await readPersistedRole(lastRecord)).toEqual({
        ...OLDER_RECORD,
        session_id: last,
        client_instance_id: SUCCESSOR,
      })
      expect(await lastNote()).toBeUndefined()
      expect(ofArchitect(notices)).toEqual([])
    } finally {
      await session.shutdown()
    }
  },
)

test("a Codex server that hears only at a heartbeat that another session has its thread's own role has the role of the thread before it then, and the agent is told once", async () => {
  const beside = await besideOlderServer("starts in", NEXT_THREAD, { isOwnRoleTaken: true })
  const { last, lastRecord, lastNote, listener, session, notices, older, endOlder } = beside
  const ofReviewer = () => notices.filter((notice) => notice.includes("reviewer"))
  try {
    await endOlder()
    expect(session.role()).toBe("not known")
    expect(ofReviewer()).toEqual([])

    listener.answerAgain()
    await waitFor(async () => ofReviewer().length > 0, "the line on the thread's own role")
    await listener.heartbeats()
    expect(session.role()).toBe("held")
    expect(listener.holders()).toEqual({ architect: SUCCESSOR, reviewer: "other-process" })
    expect(await listener.client.getRole("architect")).toMatchObject({ holder: last })
    expect(await readPersistedRole(older)).toBeUndefined()
    expect(await readPersistedRole(lastRecord)).toEqual({
      ...OLDER_RECORD,
      session_id: last,
      client_instance_id: SUCCESSOR,
    })
    expect(await lastNote()).toBeUndefined()
    expect(ofReviewer()).toEqual([expect.stringContaining(lostRoleText("reviewer", "ses_other"))])
    expect(ofArchitect(notices)).toEqual([])
  } finally {
    await session.shutdown()
  }
})

test.each([
  ["moves to", "the next thread", NEXT_THREAD, INSTANCE],
  ["moves to", "the next thread after it took the role itself", NEXT_THREAD, SUCCESSOR],
  ["starts in", "a third thread", THIRD_THREAD, INSTANCE],
] as const)(
  "where a Codex server %s %s and the older session runs on, that one keeps its role, and the agent is told once, and again only when the role comes",
  async (way, _, path, holder) => {
    const beside = await besideOlderServer(way, path, { holder })
    const { listener, session, notices, older, endOlder } = beside
    try {
      expect(ofArchitect(notices)).toEqual([])
      setSystemTime(new Date(Date.now() + ROLE_CLAIM_WAIT_MS + 1_000))
      await waitFor(async () => ofArchitect(notices).length > 0, "the line on the role's holder")
      await listener.heartbeats()
      const lost = expect.stringContaining(lostRoleText("architect", "ses_old"))
      expect(ofArchitect(notices)).toEqual([lost])
      expect(session.role()).toBe("none")
      expect(listener.holders()).toEqual({ architect: holder })
      expect(listener.registered()).toContain("ses_old")
      expect(await readPersistedRole(older)).toEqual({
        ...OLDER_RECORD,
        client_instance_id: holder,
      })

      await endOlder()
      await waitFor(async () => ofArchitect(notices).length > 1, "the line that the role came")
      await listener.heartbeats()
      expect(listener.holders()).toEqual({ architect: SUCCESSOR })
      const held = expect.stringContaining(heldRoleText("architect", undefined))
      expect(ofArchitect(notices)).toEqual([lost, held])
    } finally {
      setSystemTime()
      await session.shutdown()
    }
  },
)

const NATIVE_RECORD = { ...OLDER_RECORD, role: "ACME.architect" }

const showingLines: NativeSessionOptions["harness"] = (host) =>
  claudeMailHarness({
    async showLine(content) {
      await host.notifier.notification({ content })
      return {}
    },
    takeBack: async () => "withdrawn",
  })(host)

async function besideOlderServerOnNative(
  way: "starts in" | "moves to",
  path: readonly string[],
  { isUnnamed = false } = {},
) {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, process.pid)
  const older = roleStateFile(stateDirectory, "ses_old")
  const last = path.at(-1) ?? "ses_old"
  const transcripts = join(stateDirectory, "projects", "workspace")
  await mkdir(transcripts, { recursive: true })
  for (const thread of ["ses_old", ...path]) {
    await writeFile(join(transcripts, `${thread}.jsonl`), "")
  }
  const clock = new Timeline(Date.now(), 12)
  const service = new WatchedService(clock)
  const envoy = new StandInEnvoy("native", { service, clock })
  const role = service.role("architect")
  if (isUnnamed) role.hidden.add("ses_old")
  const notices: string[] = []
  let person = "ses_old"
  let served = way === "starts in" ? last : person

  const reach = (
    what: string,
    isReached: () => boolean | Promise<boolean>,
    stepMs = 20,
  ): Promise<void> =>
    waitFor(async () => {
      await clock.runUntil(clock.now() + stepMs)
      return await isReached()
    }, what)
  const during = async <Answer>(what: string, work: Promise<Answer>): Promise<Answer> => {
    let isOver = false
    const over = (): void => {
      isOver = true
    }
    void work.then(over, over)
    await reach(what, () => isOver)
    return await work
  }
  const claims = (): number => service.asked.filter(({ verb }) => verb === "claim").length
  const claimsTwice = async (): Promise<void> => {
    const from = claims()
    await reach("two more claims", () => claims() >= from + 2)
  }
  const giveToOlder = async (): Promise<void> => {
    service.give("architect", "ses_old", INSTANCE)
    await writePersistedRole(older, NATIVE_RECORD)
  }
  const goTo = async (next: string): Promise<void> => {
    await writeFile(leftSessionFile(handoff, next), `${person}\n`)
    await writeSessionHandoff(handoff, next)
    person = next
  }
  const start = (): Promise<ChannelSession> =>
    during(
      "the start of the server",
      startChannelSession(
        sessionOptions(new SessionIdentity(served, "/tmp"), stateDirectory, {
          clientInstanceID: SUCCESSOR,
          connection: NO_CONNECTION,
          native: envoy.options(showingLines),
          heartbeatMs: 25,
          handoffPid: process.pid,
          waitsForLeftRole: true,
          adopted: (_, next) => {
            served = next
          },
          notifier: {
            notification: async ({ content }) => {
              notices.push(content)
            },
          },
          client: recordingClient([], {
            getRole: async (name) => {
              const { hold } = role
              if (hold === undefined || role.hidden.has(hold.session)) {
                throw new Error("the listener names no holder")
              }
              return {
                role: name,
                holder: hold.session,
                client_instance_id: hold.process,
                last_seen: 1,
                state: "live",
              }
            },
          }),
        }),
      ),
    )

  await writeSessionHandoff(handoff, person)
  if (way === "starts in") {
    await giveToOlder()
    for (const thread of path) await goTo(thread)
  }
  const session = await start()
  if (way === "moves to") {
    await giveToOlder()
    for (const thread of path) {
      await goTo(thread)
      await reach(`the move to ${thread}`, () => served === thread)
    }
  }
  await claimsTwice()
  return {
    claimsTwice,
    clock,
    last,
    lastNote: () => readSessionHandoff(leftSessionFile(handoff, last)),
    lastRecord: roleStateFile(stateDirectory, last),
    notices,
    older,
    reach,
    role,
    service,
    session,
    start,
    stop: (running: ChannelSession): Promise<void> =>
      during("the stop of the server", running.shutdown()),
    endOlder: (): void => service.goesAway("ses_old", INSTANCE),
    killOlder: (): void => service.beat("ses_old", INSTANCE),
  }
}

test.each([
  ["starts in", "a third thread", "ends", THIRD_THREAD],
  ["moves to", "the next thread", "is killed", NEXT_THREAD],
] as const)(
  "on the native path a Codex server that %s %s has the role at the heartbeat after the older thread's server %s, and after a restart",
  async (way, _, end, path) => {
    useRowGuard(30_000)
    const beside = await besideOlderServerOnNative(way, path)
    const { last, lastNote, lastRecord, notices, older, reach, role, start, stop } = beside
    let { session } = beside
    try {
      expect(session.role()).toBe("none")
      expect(role.hold).toMatchObject({ session: "ses_old", process: INSTANCE })
      expect(await readPersistedRole(older)).toEqual(NATIVE_RECORD)

      if (end === "ends") beside.endOlder()
      else beside.killOlder()
      await reach(
        "the role to come",
        async () => session.role() === "held" && (await lastNote()) === undefined,
        end === "ends" ? 20 : 30_000,
      )
      expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
      expect(await readPersistedRole(older)).toBeUndefined()
      expect(await readPersistedRole(lastRecord)).toEqual({
        ...NATIVE_RECORD,
        session_id: last,
        client_instance_id: SUCCESSOR,
      })

      await stop(session)
      session = await start()
      await reach("the role after the restart", () => session.role() === "held")
      expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
      expect(ofArchitect(notices)).toEqual([])
    } finally {
      await stop(session)
    }
  },
)

test("on the native path an older session that runs on keeps its role, and the agent is told once, and again only when the role comes", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServerOnNative("moves to", NEXT_THREAD)
  const { claimsTwice, notices, older, reach, role, session, stop } = beside
  try {
    expect(ofArchitect(notices)).toEqual([])
    setSystemTime(new Date(Date.now() + ROLE_CLAIM_WAIT_MS + 1_000))
    await reach("the line on the role's holder", () => ofArchitect(notices).length > 0)
    await claimsTwice()
    const lost = expect.stringContaining(lostRoleText(NATIVE_RECORD.role, "ses_old"))
    expect(ofArchitect(notices)).toEqual([lost])
    expect(session.role()).toBe("none")
    expect(role.hold).toMatchObject({ session: "ses_old", process: INSTANCE })
    expect(await readPersistedRole(older)).toEqual(NATIVE_RECORD)

    beside.endOlder()
    await reach("the line that the role came", () => ofArchitect(notices).length > 1)
    const held = expect.stringContaining(heldRoleText(NATIVE_RECORD.role, undefined))
    expect(ofArchitect(notices)).toEqual([lost, held])
  } finally {
    setSystemTime()
    await stop(session)
  }
})

test("on the native path a refusal that names no holder does not end the wait for the older thread's role", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServerOnNative("starts in", NEXT_THREAD, { isUnnamed: true })
  const { last, notices, older, reach, role, session, stop } = beside
  try {
    expect(session.role()).toBe("none")
    expect(await readPersistedRole(older)).toEqual(NATIVE_RECORD)
    beside.endOlder()
    await reach("the role to come", () => session.role() === "held")
    expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
    expect(ofArchitect(notices)).toEqual([])
  } finally {
    await stop(session)
  }
})

test("on the native path a release that comes late after a refused claim leaves the role with the claim that then won it", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServerOnNative("starts in", NEXT_THREAD)
  const { clock, endOlder, last, notices, reach, role, service, session, stop } = beside
  try {
    service.plan("release", { request: { lateBy: 5_000 } })
    service.claimed = { by: last, before: () => undefined, after: endOlder }
    await reach("the role to come", () => session.role() === "held")
    const until = clock.now() + 60_000
    await reach("the time of a late release to pass", () => clock.now() >= until, 1_000)
    expect(session.role()).toBe("held")
    expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
    expect(ofArchitect(notices)).toEqual([])
  } finally {
    await stop(session)
  }
})

test("the agent of a third thread is told once as well where the agent before it was, after the same time again", async () => {
  const { listener, session, notices, moveTo } = await besideOlderServer("moves to", NEXT_THREAD)
  const lost = expect.stringContaining(lostRoleText("architect", "ses_old"))
  try {
    setSystemTime(new Date(Date.now() + ROLE_CLAIM_WAIT_MS + 1_000))
    await waitFor(async () => ofArchitect(notices).length > 0, "the line in the next thread")
    await moveTo("ses_last")
    expect(ofArchitect(notices)).toEqual([lost])

    setSystemTime(new Date(Date.now() + ROLE_CLAIM_WAIT_MS + 1_000))
    await waitFor(async () => ofArchitect(notices).length > 1, "the line in the third thread")
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([lost, lost])
    expect(listener.holders()).toEqual({ architect: INSTANCE })
  } finally {
    setSystemTime()
    await session.shutdown()
  }
})

test.each(["moves to", "starts in"] as const)(
  "a Codex server that %s the older thread again has its role by that thread's own record",
  async (way) => {
    const beside = await besideOlderServer(way, OLDER_THREAD)
    const { lastNote, listener, session, notices, older } = beside
    try {
      expect(session.role()).toBe("not known")
      expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)

      listener.lapse(INSTANCE)
      await listener.heartbeats()
      expect(session.role()).toBe("held")
      expect(listener.holders()).toEqual({ architect: SUCCESSOR })
      expect(await listener.client.getRole("architect")).toMatchObject({ holder: "ses_old" })
      expect(await readPersistedRole(older)).toEqual({
        ...OLDER_RECORD,
        client_instance_id: SUCCESSOR,
      })
      expect(await lastNote()).toBeUndefined()
      expect(ofArchitect(notices)).toEqual([])
    } finally {
      await session.shutdown()
    }
  },
)

test("a Codex server that has the role of its thread from the start forgets the thread before it", async () => {
  const beside = await besideOlderServer("starts in", OLDER_THREAD)
  const { lastNote, listener, session, start } = beside
  await session.shutdown()
  expect(await lastNote()).toBe("ses_new")
  listener.lapse(INSTANCE)
  const next = await start()
  try {
    expect(next.session.role()).toBe("held")
    expect(await lastNote()).toBeUndefined()
  } finally {
    await next.session.shutdown()
  }
})

test("a person who comes back to a thread over one without a role either can take a role there", async () => {
  const beside = await besideOlderServer("starts in", OLDER_THREAD, { hasRole: false })
  const { listener, session, take } = beside
  try {
    expect(session.role()).toBe("none")
    await take("reviewer")
    expect(listener.holders()).toEqual({ reviewer: SUCCESSOR })
  } finally {
    await session.shutdown()
  }
})

test.each([
  ["its process", OLDER_RECORD],
  ["no process", { session_id: "ses_old", role: "architect" }],
] as const)(
  "a role that the agent takes ends the wait for the one of the older Codex session, whose record names %s",
  async (_, record) => {
    const beside = await besideOlderServer("moves to", NEXT_THREAD)
    const { listener, session, notices, take, older, endOlder } = beside
    try {
      await writePersistedRole(older, record)
      await take("reviewer")
      await endOlder()
      await listener.heartbeats()
      expect(session.role()).toBe("held")
      expect(listener.holders()).toEqual({ architect: INSTANCE, reviewer: SUCCESSOR })
      expect(await readPersistedRole(older)).toEqual(record)
      expect(ofArchitect(notices)).toEqual([])
    } finally {
      await session.shutdown()
    }
  },
)

test("a role that the older Codex session takes instead is not awaited", async () => {
  const beside = await besideOlderServer("moves to", NEXT_THREAD)
  const { listener, session, older, endOlder } = beside
  try {
    await writePersistedRole(older, { ...OLDER_RECORD, role: "reviewer" })
    listener.give("reviewer", { session: "ses_old", instance: INSTANCE })
    await listener.heartbeats()
    listener.free("architect")
    await endOlder()
    await listener.heartbeats()
    expect(session.role()).toBe("none")
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })
  } finally {
    await session.shutdown()
  }
})

test("a Codex server that stops while it waits for a role leaves no claim, and the next one waits on", async () => {
  const beside = await besideOlderServer("starts in", NEXT_THREAD)
  const { listener, session, start, endOlder } = beside
  await session.shutdown()
  await endOlder()
  expect(listener.holders()).toEqual({ architect: INSTANCE })
  expect(listener.registered()).toEqual([])
  const next = await start()
  try {
    await listener.heartbeats()
    expect(next.session.role()).toBe("held")
    expect(listener.holders()).toEqual({ architect: SUCCESSOR })
  } finally {
    await next.session.shutdown()
  }
})

test("a Claude Code session asks once for the role of an older session that another terminal has", async () => {
  const beside = await besideOlderServer("moves to", NEXT_THREAD, { waitsForLeftRole: false })
  const { listener, session, notices, older, endOlder } = beside
  try {
    const asked = listener.calls.length
    await endOlder()
    await listener.heartbeats()
    expect(listener.calls.slice(asked)).toEqual([])
    expect(session.role()).toBe("none")
    expect(listener.holders()).toEqual({ architect: INSTANCE })
    expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)
    expect(ofArchitect(notices)).toEqual([])
  } finally {
    await session.shutdown()
  }
})

test("a role that a late request took back stays under the session id before where another terminal has that session", async () => {
  useRowGuard(30_000)
  const moved = await movedWhileAskedAgain()
  const { stateDirectory, listener, again, landLate, end } = moved
  try {
    listener.silence("architect")
    listener.resume()
    await expect(again).rejects.toThrow("the listener did not answer")
    listener.answerAgain()
    listener.register("ses_old", "other-process")
    landLate()
    await expectLostToOlderID(stateDirectory, listener, moved)
  } finally {
    await end()
  }
})

test("a role that a request, answered only after the loss, took back stays under the session id before where another terminal has that session", async () => {
  const moved = await movedWhileAskedAgain()
  const { stateDirectory, listener, session, again, end } = moved
  try {
    listener.register("ses_old", "other-process")
    const landed = listener.cutAt("answer", "architect")
    listener.resume()
    await landed
    await listener.heartbeats()
    expect(session.role()).toBe("none")
    listener.resume()
    await Promise.allSettled([again])
    await expectLostToOlderID(stateDirectory, listener, moved)
  } finally {
    await end()
  }
})

test("a role that a late request of a killed process took back stays under the session id before where another terminal has that session", async () => {
  useRowGuard(30_000)
  const stateDirectory = scratchState()
  await writePersistedRole(roleStateFile(stateDirectory, "ses_new"), {
    session_id: "ses_new",
    role: "architect",
    client_instance_id: INSTANCE,
  })
  const listener = roleListener("ses_new")
  listener.register("ses_old", "other-process")
  listener.give("architect", { session: "ses_old", instance: INSTANCE })
  const started = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    await expectLostToOlderID(stateDirectory, listener, started)
  } finally {
    await started.session.shutdown()
  }
})

test("a request that lands under the session id before leaves no registration of it, however late", async () => {
  const { listener, again, landLate, end } = await movedWhileAskedAgain()
  try {
    listener.silence("architect", "answer lost")
    listener.resume()
    await expect(again).rejects.toThrow("the listener did not answer")
    listener.answerAgain()
    expect(listener.registered()).toEqual(["ses_new"])
    landLate()
    await listener.heartbeats()
    expect(listener.registered()).toEqual(["ses_new"])
  } finally {
    await end()
  }
})

test.each([
  ["names its holder", false],
  ["does not name its holder at first", true],
] as const)(
  "the next process keeps a role that a late request of the killed one took back to the session id before, where the listener %s",
  async (_, isSilentAtFirst) => {
    useRowGuard(30_000)
    const stateDirectory = scratchState()
    await writePersistedRole(roleStateFile(stateDirectory, "ses_new"), {
      session_id: "ses_new",
      role: "architect",
      client_instance_id: INSTANCE,
    })
    const listener = roleListener("ses_new")
    listener.give("architect", { session: "ses_old", instance: INSTANCE })
    let isSilent = isSilentAtFirst
    const { session, notices } = await listener.start(stateDirectory, SUCCESSOR, {
      heartbeatMs: 25,
      client: {
        ...listener.client,
        getRole: async (role) => {
          if (!isSilent) return await listener.client.getRole(role)
          isSilent = false
          throw new EnvoyUnansweredError("the listener did not answer")
        },
      },
    })
    try {
      await listener.heartbeats()
      await listener.heartbeats()
      expect(session.role()).toBe("held")
      expect(listener.holders()).toEqual({ architect: SUCCESSOR })
      expect(listener.registered()).toEqual(["ses_new"])
      expect(ofArchitect(notices)).toEqual([])
    } finally {
      await session.shutdown()
    }
  },
)

const LOST = expect.stringContaining(lostRoleText("architect", "ses_other"))

test.each([
  ["an instance id", "other-process"],
  ["no instance id", ""],
] as const)(
  "the agent is told once of a role that another session took between two heartbeats with %s",
  async (_, instance) => {
    const stateDirectory = scratchState()
    const listener = roleListener("ses_current")
    const { session, notices, take } = await listener.start(stateDirectory, INSTANCE, {
      heartbeatMs: 25,
    })
    try {
      await take("architect")
      listener.give("architect", { session: "ses_other", instance })
      await listener.heartbeats()
      expect(ofArchitect(notices)).toEqual([LOST])
      await listener.heartbeats()
      expect(ofArchitect(notices)).toEqual([LOST])
      expect(session.role()).toBe("none")
      expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_current"))).toBeUndefined()
    } finally {
      await session.shutdown()
    }
  },
)

test("the agent is told once of a role that another session took, where the listener hides that session", async () => {
  const listener = roleListener("ses_current")
  const { session, notices, take } = await listener.start(scratchState(), INSTANCE, {
    heartbeatMs: 25,
  })
  try {
    await take("architect")
    listener.hide("ses_other")
    listener.give("architect", { session: "ses_other", instance: "other-process" })
    await listener.heartbeats()
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([
      expect.stringContaining(lostRoleText("architect", UNNAMED_HOLDER)),
    ])
    expect(session.role()).toBe("none")
    expect(listener.holders()).toEqual({ architect: "other-process" })
  } finally {
    await session.shutdown()
  }
})

test("the agent is told of no loss where it takes the role back just after a heartbeat is refused it", async () => {
  const listener = roleListener("ses_current")
  let onRefusal = async (): Promise<void> => undefined
  const { session, notices, take } = await listener.start(scratchState(), INSTANCE, {
    heartbeatMs: 25,
    client: {
      ...listener.client,
      setRole: async (input) => {
        const answer = await listener.client.setRole(input)
        if (!answer.claimed) await onRefusal()
        return answer
      },
    },
  })
  try {
    await take("architect")
    const asked = listener.cutAt("ask", "architect")
    const again = take("architect")
    again.catch(() => undefined)
    await Promise.race([asked, again])
    const takenBack = Promise.withResolvers<void>()
    onRefusal = async () => {
      listener.lapse("other-process")
      const granted = listener.cutAt("answer", "architect")
      listener.resume()
      await granted
      takenBack.resolve()
    }
    listener.give("architect", { session: "ses_other", instance: "other-process" })
    await takenBack.promise
    await listener.heartbeats()
    listener.resume()
    await again
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([])
    expect(session.role()).toBe("held")
    expect(listener.holders()).toEqual({ architect: INSTANCE })
  } finally {
    listener.endCuts()
    await session.shutdown()
  }
})

test("the agent is told once of a role that another session took before the process started", async () => {
  const stateDirectory = scratchState()
  const recorded = roleStateFile(stateDirectory, "ses_current")
  await writePersistedRole(recorded, {
    session_id: "ses_current",
    role: "architect",
    client_instance_id: INSTANCE,
  })
  const listener = roleListener("ses_current")
  listener.give("architect", { session: "ses_other", instance: "other-process" })
  const { session, notices } = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([LOST])
    expect(session.role()).toBe("none")
    expect(await readPersistedRole(recorded)).toBeUndefined()
  } finally {
    await session.shutdown()
  }
})

test("the agent is told once of a role that another session took as the session id changed", async () => {
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 792)
  await writeSessionHandoff(handoff, "ses_old")
  const listener = roleListener("ses_old")
  const { session, notices, take } = await listener.start(stateDirectory, INSTANCE, {
    heartbeatMs: 25,
    handoffPid: 792,
    client: {
      ...listener.client,
      setRole: async (input) => {
        if (input.previousSessionID === "ses_old") {
          listener.give("architect", { session: "ses_other", instance: "other-process" })
        }
        return await listener.client.setRole(input)
      },
    },
  })
  try {
    await take("architect")
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(async () => ofArchitect(notices).length > 0, "a line on the role")
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([LOST])
    expect(session.role()).toBe("none")
  } finally {
    await session.shutdown()
  }
})

test("the agent is told once of a role that another session took while the next session id could not register", async () => {
  useRowGuard(30_000)
  const stateDirectory = scratchState()
  const handoff = sessionHandoffFile(stateDirectory, 793)
  await writeSessionHandoff(handoff, "ses_old")
  const listener = roleListener("ses_old")
  let isRefused = false
  const { session, notices, take } = await listener.start(stateDirectory, INSTANCE, {
    heartbeatMs: 25,
    handoffPid: 793,
    client: {
      ...listener.client,
      subscribe: async (input) => {
        if (!isRefused && input.sessionID === "ses_new") {
          isRefused = true
          listener.give("architect", { session: "ses_other", instance: "other-process" })
          throw new EnvoyUnansweredError("the listener did not answer")
        }
        return await listener.client.subscribe(input)
      },
    },
  })
  try {
    await take("architect")
    await writeSessionHandoff(handoff, "ses_new")
    await waitFor(async () => ofArchitect(notices).length > 0, "a line on the role")
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([LOST])
    expect(session.role()).toBe("none")
    expect(await readPersistedRole(roleStateFile(stateDirectory, "ses_old"))).toBeUndefined()
  } finally {
    await session.shutdown()
  }
})

test("a role asked for before a kill, which another session has now, is told of once where the record names it too", async () => {
  const stateDirectory = scratchState()
  const record = { session_id: "ses_current", role: "architect", client_instance_id: INSTANCE }
  await writePersistedRole(roleStateFile(stateDirectory, "ses_current"), record)
  await writePersistedRole(askedRoleFile(stateDirectory, "ses_current"), record)
  const listener = roleListener("ses_current")
  listener.give("architect", { session: "ses_other", instance: "other-process" })
  const { session, notices } = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    await listener.heartbeats()
    expect(ofArchitect(notices)).toEqual([expect.stringContaining("just before Envoy's plugin")])
    expect(session.role()).toBe("none")
    expect(listener.calls).toEqual(["ask architect"])
  } finally {
    await session.shutdown()
  }
})

test("a role whose record cannot be saved is given back, and the session keeps the older one", async () => {
  const stateDirectory = scratchState()
  const recorded = roleStateFile(stateDirectory, "ses_current")
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(stateDirectory, INSTANCE, {
    writePersistedRole: async (file, record) => {
      if (file === recorded && record.role === "reviewer") throw new Error("the disk is full")
      await writePersistedRole(file, record)
    },
  })
  try {
    await take("architect")
    await expect(take("reviewer")).rejects.toThrow("the disk is full")
    expect(listener.holders()).toEqual({ architect: INSTANCE })
    expect(session.role()).toBe("held")
    expect(await readPersistedRole(recorded)).toMatchObject({ role: "architect" })
    expect(await readPersistedRole(askedRoleFile(stateDirectory, "ses_current"))).toBeUndefined()
    expect(await readLeftRoles(leftRolesFile(stateDirectory, "ses_current"))).toEqual([])
  } finally {
    await session.shutdown()
  }
})

async function unsavedMove(stateDirectory: string) {
  const listener = roleListener("ses_current")
  const running = await listener.start(stateDirectory, INSTANCE)
  await running.take("architect")
  const left = leftRolesFile(stateDirectory, "ses_current")
  await mkdir(left)
  await expect(running.take("reviewer")).rejects.toThrow()
  await rm(left, { recursive: true })
  expect(running.session.role()).toBe("held")
  expect(listener.holders()).toEqual({ architect: INSTANCE, reviewer: INSTANCE })
  return { listener, running }
}

test("a role that could not even be noted as one to give back is known to the next process", async () => {
  const stateDirectory = scratchState()
  const { listener, running } = await unsavedMove(stateDirectory)
  listener.lapse(INSTANCE)
  const next = await listener.start(stateDirectory, SUCCESSOR)
  try {
    expect(listener.holders()).toEqual({ reviewer: SUCCESSOR })
    expect(next.session.role()).toBe("held")
  } finally {
    await next.session.shutdown()
    await running.session.shutdown()
  }
})

test("a role that could not even be noted as one to give back is given back once the session takes another", async () => {
  const { listener, running } = await unsavedMove(scratchState())
  try {
    expect(await running.take("auditor")).toHaveProperty("released", "architect")
    expect(listener.holders()).toEqual({ auditor: INSTANCE })
  } finally {
    await running.session.shutdown()
  }
})

test("two roles that a session asks for at once are taken one after the other", async () => {
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(scratchState(), INSTANCE, { heartbeatMs: 25 })
  try {
    await take("architect")
    const reached = listener.cutAt("answer", "reviewer")
    const first = take("reviewer")
    first.catch(() => undefined)
    await Promise.race([reached, first])
    const second = take("auditor")
    second.catch(() => undefined)
    await listener.heartbeats()
    listener.resume()
    expect(await first).toHaveProperty("released", "architect")
    expect(await second).toHaveProperty("released", "reviewer")
    expect(listener.holders()).toEqual({ auditor: INSTANCE })
    expect(listener.calls).toEqual([
      "ask architect",
      "ask reviewer",
      `give back architect of ${INSTANCE}`,
      "ask auditor",
      `give back reviewer of ${INSTANCE}`,
    ])
  } finally {
    listener.endCuts()
    await session.shutdown()
  }
})

test("a session that stops asks for no role that still waits, and notes the one it asked for", async () => {
  const stateDirectory = scratchState()
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(stateDirectory, INSTANCE)
  await take("architect")
  const reached = listener.cutAt("answer", "reviewer")
  const first = take("reviewer")
  first.catch(() => undefined)
  await Promise.race([reached, first])
  const second = take("auditor")
  second.catch(() => undefined)
  const stopped = session.shutdown()
  listener.resume()
  await Promise.allSettled([first, second])
  await stopped
  expect(listener.calls).not.toContain("ask auditor")
  for (const [asked, role] of [
    [first, "reviewer"],
    [second, "auditor"],
  ] as const) {
    await expect(asked).rejects.toThrow(`stopping, so it claims no role: role ${role}`)
  }
  const noted = askedRoleFile(stateDirectory, "ses_current")
  expect(await readPersistedRole(noted)).toMatchObject({ role: "reviewer" })
})

async function lostAnswer(
  stateDirectory: string,
  how: "unasked" | "answer lost",
  extra: Parameters<ReturnType<typeof roleListener>["start"]>[2] = {},
) {
  const listener = roleListener("ses_current")
  const running = await listener.start(stateDirectory, INSTANCE, extra)
  await running.take("architect")
  listener.silence("reviewer", how)
  await expect(running.take("reviewer")).rejects.toThrow("the listener did not answer")
  listener.answerAgain()
  return { listener, running }
}

test.each([
  ["the session", undefined, { architect: INSTANCE }],
  ["another session", "other-process", { architect: INSTANCE, reviewer: "other-process" }],
] as const)(
  "a role whose request got no answer is given back at a heartbeat where %s has it, and the older one stays",
  async (_, holder, holders) => {
    const { listener, running } = await lostAnswer(scratchState(), "answer lost", {
      heartbeatMs: 25,
    })
    try {
      if (holder !== undefined) {
        listener.give("reviewer", { session: "ses_other", instance: holder })
      }
      await listener.heartbeats()
      expect(listener.holders()).toEqual(holders)
      expect(running.session.role()).toBe("held")
      const calls = listener.calls.slice(listener.calls.lastIndexOf("ask reviewer") + 1)
      expect(new Set(calls)).toEqual(new Set([`give back reviewer of ${INSTANCE}`]))
      expect(running.notices.filter((notice) => notice.includes("reviewer"))).toEqual([])
    } finally {
      await running.session.shutdown()
    }
  },
)

test("a role whose request got no answer is given back at each heartbeat until no request for it can arrive", async () => {
  const stateDirectory = scratchState()
  const file = leftRolesFile(stateDirectory, "ses_current")
  const before = Date.now()
  const { listener, running } = await lostAnswer(stateDirectory, "unasked", { heartbeatMs: 25 })
  try {
    const [owed] = await readLeftRoles(file)
    if (owed?.until === undefined) throw new Error("no role with an end is to be given back")
    expect(owed.until).toBeGreaterThanOrEqual(before + LATE_ROLE_CLAIM_MS)
    expect(owed.until).toBeLessThanOrEqual(Date.now() + LATE_ROLE_CLAIM_MS)

    await listener.heartbeats()
    listener.give("reviewer", { session: "ses_current", instance: INSTANCE })
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ architect: INSTANCE })

    await writeLeftRoles(file, [{ ...owed, until: Date.now() - 1 }])
    await listener.heartbeats()
    expect(await readLeftRoles(file)).toEqual([])
    const ended = listener.calls.length
    await listener.heartbeats()
    expect(listener.calls.slice(ended)).toEqual([])
  } finally {
    await running.session.shutdown()
  }
})

test("a role that the session gets on a second request is not given back for the first, which got no answer", async () => {
  const { listener, running } = await lostAnswer(scratchState(), "answer lost", { heartbeatMs: 25 })
  try {
    expect(await running.take("reviewer")).toHaveProperty("released", "architect")
    await listener.heartbeats()
    expect(listener.calls.slice(listener.calls.lastIndexOf("ask reviewer"))).toEqual([
      "ask reviewer",
      `give back architect of ${INSTANCE}`,
    ])
    expect(listener.holders()).toEqual({ reviewer: INSTANCE })
  } finally {
    await running.session.shutdown()
  }
})

test("a held role whose second request got no answer is not to be given back", async () => {
  const stateDirectory = scratchState()
  const listener = roleListener("ses_current")
  const { session, take } = await listener.start(stateDirectory, INSTANCE)
  try {
    await take("architect")
    listener.silence("architect", "answer lost")
    await expect(take("architect")).rejects.toThrow("the listener did not answer")
    expect(await readLeftRoles(leftRolesFile(stateDirectory, "ses_current"))).toEqual([])
  } finally {
    await session.shutdown()
  }
})

test("a role whose request got no answer before a kill is given back by the next process, also where the request arrives late", async () => {
  const stateDirectory = scratchState()
  const { listener, running } = await lostAnswer(stateDirectory, "answer lost")
  const killed = listener.calls.length
  const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
  try {
    expect(listener.holders()).toEqual({ architect: INSTANCE })
    listener.give("reviewer", { session: "ses_current", instance: INSTANCE })
    await listener.heartbeats()
    expect(listener.holders()).toEqual({ architect: INSTANCE })
    expect(listener.calls.slice(killed)).not.toContain("ask reviewer")
    expect(next.notices.filter((notice) => notice.includes("reviewer"))).toEqual([])
  } finally {
    await next.session.shutdown()
    await running.session.shutdown()
  }
})

test.each([
  ["still its own", undefined, { architect: SUCCESSOR }],
  ["with another session", "other-process", { architect: "other-process" }],
] as const)(
  "the next process does not take a role whose request got no answer for the older one, where the session's own role is %s",
  async (_, holder, holders) => {
    const stateDirectory = scratchState()
    const { listener, running } = await lostAnswer(stateDirectory, "unasked")
    const reached = listener.cutAt("ask", "architect")
    const again = running.take("architect")
    again.catch(() => undefined)
    await Promise.race([reached, again])
    listener.lapse(INSTANCE)
    if (holder !== undefined) listener.give("architect", { session: "ses_other", instance: holder })
    const killed = listener.calls.length
    const next = await listener.start(stateDirectory, SUCCESSOR, { heartbeatMs: 25 })
    try {
      await listener.heartbeats()
      expect(listener.calls.slice(killed)).not.toContain("ask reviewer")
      expect(listener.holders()).toEqual(holders)
      expect(next.notices.filter((notice) => notice.includes("reviewer"))).toEqual([])
    } finally {
      await next.session.shutdown()
      listener.endCuts()
      await running.session.shutdown()
    }
  },
)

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

test("a role still to be given back for another process is not taken as the one that a refused role replaced", async () => {
  const stateDirectory = scratchState()
  const listener = roleListener("ses_current")
  await writeLeftRoles(leftRolesFile(stateDirectory, "ses_current"), [
    { role: "architect", session_id: "ses_current", left_by: OTHER_INSTANCE },
  ])
  listener.give("architect", { session: "ses_current", instance: OTHER_INSTANCE })
  listener.failGiveBacks(Number.POSITIVE_INFINITY)
  const cuts = cutAtRecord(stateDirectory, listener)
  const killed = await listener.start(stateDirectory, INSTANCE, cuts)
  const reached = listener.cutAt("record", "reviewer")
  const moving = killed.take("reviewer")
  moving.catch(() => undefined)
  await Promise.race([reached, moving])

  for (const instance of [INSTANCE, OTHER_INSTANCE]) listener.lapse(instance)
  listener.give("reviewer", { session: "ses_other", instance: "other-process" })
  listener.failGiveBacks(0)
  const next = await listener.start(stateDirectory, SUCCESSOR)
  try {
    expect(next.session.role()).toBe("none")
    expect(listener.holders()).toEqual({ reviewer: "other-process" })
  } finally {
    await next.session.shutdown()
    listener.endCuts()
    await killed.session.shutdown()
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
    readonly exactTopics?: boolean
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
      {
        sessionID: "ses_claude",
        topics: [issueTopic],
        exactTopics: true,
        clientInstanceID: instance,
      },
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
    getRole: async (role) => ({ role, holder: "ses_other", last_seen: 1, state: "live" }),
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
