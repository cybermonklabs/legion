import { afterEach, expect, setSystemTime, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { SESSION_LIVE_WINDOW_MS } from "@legion/contracts"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { heldRoleText, lostRoleText } from "@legion/envoy-client/tool-contract"
import { createEnvoyClient } from "@legion/envoy-client/transport"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { claudeMailHarness } from "../src/claude-mail-harness"
import {
  type ChannelNotifier,
  type ChannelSession,
  executeEnvoyTool,
  startChannelSession,
} from "../src/envoy-channel-server"
import type { NativeSessionOptions } from "../src/native-channel"
import {
  askedRoleFile,
  noteLeftSession,
  readLeftSession,
  readPersistedRole,
  roleStateFile,
  SessionIdentity,
  sessionHandoffFile,
  writePersistedRole,
  writeSessionHandoff,
} from "../src/session-identity"
import { StartupDeferral } from "../src/startup-deferral"
import { recordingClient, sessionOptions, useScratchState, waitFor } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { WatchedService } from "./watched-service"

isolatePaneEnvironment()
afterEach(() => void setSystemTime())

const scratchState = useScratchState()

const INSTANCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90"
const SUCCESSOR = "0f9e8d7c6b5a49382716f5e4d3c2b1a0"
const OTHER_INSTANCE = "f0e1d2c3b4a596876543210fedcba987"
const WAIT_IS_OVER_MS = SESSION_LIVE_WINDOW_MS + 11_000
const ARCHITECT = "ACME.architect"
const REVIEWER = "ACME.reviewer"
const AUDITOR = "ACME.auditor"

const showingLines: NativeSessionOptions["harness"] = (host) =>
  claudeMailHarness({
    async showLine(content) {
      await host.notifier.notification({ content })
      return {}
    },
    takeBack: async () => "withdrawn",
  })(host)

function roleWorld() {
  const stateDirectory = scratchState()
  const clock = new Timeline(Date.now(), 12)
  const service = new WatchedService(clock)
  const envoy = new StandInEnvoy({ service, clock })
  const notices: string[] = []
  const roleOf = (name: string) => service.role(name.slice("ACME.".length))

  const reach = (
    what: string,
    isReached: () => boolean | Promise<boolean>,
    stepMs = 20,
  ): Promise<void> =>
    waitFor(
      async () => {
        await clock.runUntil(clock.now() + stepMs)
        return await isReached()
      },
      what,
      () => JSON.stringify({ holders: holders(), notices, asked: service.asked.slice(-12) }),
    )
  const holders = (): Readonly<Record<string, string>> =>
    Object.fromEntries(
      [ARCHITECT, REVIEWER, AUDITOR].flatMap((name) => {
        const hold = roleOf(name).holdAt(clock.now())
        if (hold === undefined || !service.isLive(hold.session, hold.process)) return []
        return [[name, hold.process]]
      }),
    )
  const during = async <Answer>(what: string, work: Promise<Answer>): Promise<Answer> => {
    let isOver = false
    const over = (): void => {
      isOver = true
    }
    void work.then(over, over)
    await reach(what, () => isOver)
    return await work
  }
  const client = recordingClient([], {
    getRole: async (role) => {
      const mailbox = roleOf(role)
      const { hold } = mailbox
      if (hold === undefined || mailbox.hidden.has(hold.session)) {
        throw new Error("the listener names no holder")
      }
      const { session: holder, process: client_instance_id } = hold
      return { role, holder, client_instance_id, last_seen: 1, state: "live" }
    },
  })
  const claims = (): readonly string[] =>
    service.asked.filter(({ verb }) => verb === "claim").map(({ text }) => text)
  return {
    stateDirectory,
    clock,
    service,
    envoy,
    notices,
    reach,
    during,
    claims,
    async claimsTwice(): Promise<void> {
      const from = claims().length
      await reach("two more claims", () => claims().length >= from + 2)
    },
    holders,
    async start(
      session: string,
      process: string,
      options: Partial<Parameters<typeof sessionOptions>[2]> = {},
    ): Promise<ChannelSession> {
      const opened = envoy.libraries.length
      const started = await during(
        "the start of the server",
        startChannelSession(
          sessionOptions(new SessionIdentity(session, "/tmp"), stateDirectory, {
            clientInstanceID: process,
            native: envoy.options(showingLines),
            heartbeatMs: 25,
            notifier: {
              notification: async ({ content }) => {
                notices.push(content)
              },
            },
            client,
            ...options,
          }),
        ),
      )
      await reach("the path to Envoy", () => envoy.libraries.length > opened)
      return started
    },
    take: (session: ChannelSession, sessionID: string, role: string): Promise<unknown> =>
      executeEnvoyTool(
        {
          identity: new SessionIdentity(sessionID, "/tmp"),
          client: { ...createEnvoyClient({ baseUrl: "http://127.0.0.1:9", fetch }), ...client },
          session,
        },
        "envoy_role_set",
        { role },
      ),
    stop: (session: ChannelSession): Promise<void> =>
      during("the stop of the server", session.shutdown()),
  }
}

type RoleWorld = ReturnType<typeof roleWorld>

const ofRole = (notices: readonly string[], role: string): readonly string[] =>
  notices.filter((notice) => notice.includes(role))

const CURRENT = "ses_current"

async function withArchitect(world: RoleWorld): Promise<ChannelSession> {
  const session = await world.start(CURRENT, INSTANCE)
  await world.during("the first role", world.take(session, CURRENT, ARCHITECT))
  expect(world.holders()).toEqual({ [ARCHITECT]: INSTANCE })
  return session
}

const recordOf = ({ stateDirectory }: RoleWorld, session = CURRENT) =>
  readPersistedRole(roleStateFile(stateDirectory, session))

test("a session that takes another role gives the older one back once it has the new one, and names it in the answer", async () => {
  const world = roleWorld()
  const session = await withArchitect(world)
  try {
    const taken = await world.during("the move", world.take(session, CURRENT, REVIEWER))
    expect(taken).toHaveProperty("released", ARCHITECT)
    await world.reach("the older role to be free", () => world.holders()[ARCHITECT] === undefined)
    expect(world.holders()).toEqual({ [REVIEWER]: INSTANCE })
    expect(session.role()).toBe("held")
    expect(await recordOf(world)).toEqual({
      session_id: CURRENT,
      role: REVIEWER,
      client_instance_id: INSTANCE,
    })
    const order = world.service.asked.map(({ text }) => text)
    const claimed = order.findIndex((text) => text.startsWith("claim reviewer"))
    const released = order.findIndex((text) => text.startsWith("release architect"))
    expect(claimed).toBeGreaterThan(-1)
    expect(released).toBeGreaterThan(claimed)
  } finally {
    await world.stop(session)
  }
})

test("a refused role leaves the session with the role it has, and the next process asks for that role alone", async () => {
  const world = roleWorld()
  const { service } = world
  const session = await withArchitect(world)
  service.claimed = {
    by: CURRENT,
    before: () => void service.give("reviewer", "ses_other"),
    after: () => undefined,
  }
  await expect(
    world.during("the refusal", world.take(session, CURRENT, REVIEWER)),
  ).rejects.toThrow("ses_other")
  expect(session.role()).toBe("held")
  expect(world.holders()).toEqual({ [ARCHITECT]: INSTANCE, [REVIEWER]: "other" })
  await world.stop(session)

  const told = world.notices.length
  const asked = world.claims().length
  const next = await world.start(CURRENT, SUCCESSOR)
  try {
    await world.reach("the role after the restart", () => next.role() === "held")
    expect(world.claims().slice(asked).join()).not.toContain("reviewer")
    expect(world.holders()).toEqual({ [ARCHITECT]: SUCCESSOR, [REVIEWER]: "other" })
    expect(world.notices.slice(told)).toEqual([])
  } finally {
    await world.stop(next)
  }
})

const KILLS = {
  "before Envoy has its request": {
    fault: (service: WatchedService) => service.plan("claim", { request: "lost" }),
    isReached: async (world: RoleWorld) => world.claims().some((text) => text.includes("reviewer")),
  },
  "before it has Envoy's answer": {
    fault: (service: WatchedService) => service.plan("claim", { answer: "lost" }),
    isReached: async (world: RoleWorld) => world.holders()[REVIEWER] === INSTANCE,
  },
  "once its record names the new role": {
    fault: (service: WatchedService) => service.plan("release", { request: "lost" }),
    isReached: async (world: RoleWorld) => (await recordOf(world))?.role === REVIEWER,
  },
}

async function killedMove(kill: keyof typeof KILLS): Promise<RoleWorld> {
  const world = roleWorld()
  const session = await withArchitect(world)
  const { fault, isReached } = KILLS[kill]
  fault(world.service)
  world.take(session, CURRENT, REVIEWER).catch(() => undefined)
  await world.reach(`the move to be cut ${kill}`, () => isReached(world))
  await world.stop(session)
  return world
}

test.each(Object.keys(KILLS) as (keyof typeof KILLS)[])(
  "a session whose process ends %s has the new role alone at its next start",
  async (kill) => {
    const world = await killedMove(kill)
    const next = await world.start(CURRENT, SUCCESSOR)
    try {
      await world.reach(
        "the new role alone",
        () => next.role() === "held" && world.holders()[ARCHITECT] === undefined,
      )
      expect(world.holders()).toEqual({ [REVIEWER]: SUCCESSOR })
      expect(await recordOf(world)).toMatchObject({
        role: REVIEWER,
        client_instance_id: SUCCESSOR,
      })
      expect(ofRole(world.notices, "no longer")).toEqual([])
    } finally {
      await world.stop(next)
    }
  },
)

test.each([
  "before Envoy has its request",
  "before it has Envoy's answer",
] as const)(
  "a session whose process ends %s keeps the older role where another session took the new one, and its agent is told once",
  async (kill) => {
    const world = await killedMove(kill)
    world.service.give("reviewer", "ses_other")
    const next = await world.start(CURRENT, SUCCESSOR)
    try {
      await world.reach("the older role", () => next.role() === "held")
      const ofNewRole = () => ofRole(world.notices, "role reviewer")
      await world.reach("the line on the new role", () => ofNewRole().length > 0)
      await world.claimsTwice().catch(() => undefined)
      expect(world.holders()).toEqual({ [ARCHITECT]: SUCCESSOR, [REVIEWER]: "other" })
      expect(await recordOf(world)).toMatchObject({ role: ARCHITECT })
      expect(ofNewRole()).toHaveLength(1)
    } finally {
      await world.stop(next)
    }
  },
)

test("a role whose record cannot be saved is given back, and the session keeps the older one", async () => {
  const world = roleWorld()
  const recorded = roleStateFile(world.stateDirectory, CURRENT)
  const session = await world.start(CURRENT, INSTANCE, {
    writePersistedRole: async (file, record) => {
      if (file === recorded && record.role === REVIEWER) throw new Error("the disk is full")
      await writePersistedRole(file, record)
    },
  })
  try {
    await world.during("the first role", world.take(session, CURRENT, ARCHITECT))
    await expect(
      world.during("the move", world.take(session, CURRENT, REVIEWER)),
    ).rejects.toThrow("the disk is full")
    await world.reach("the new role to be free", () => world.holders()[REVIEWER] === undefined)
    expect(world.holders()).toEqual({ [ARCHITECT]: INSTANCE })
    expect(session.role()).toBe("held")
    expect(await recordOf(world)).toMatchObject({ role: ARCHITECT })
    expect(await readPersistedRole(askedRoleFile(world.stateDirectory, CURRENT))).toBeUndefined()
  } finally {
    await world.stop(session)
  }
})

test("two roles that a session asks for at once are taken one after the other", async () => {
  const world = roleWorld()
  const session = await withArchitect(world)
  try {
    world.service.plan("claim", { answer: { lateBy: 2_000 } })
    const first = world.take(session, CURRENT, REVIEWER)
    const second = world.take(session, CURRENT, AUDITOR)
    expect(await world.during("the first move", first)).toHaveProperty("released", ARCHITECT)
    expect(await world.during("the second move", second)).toHaveProperty("released", REVIEWER)
    await world.reach("the other roles to be free", () => {
      const { [AUDITOR]: _, ...others } = world.holders()
      return Object.keys(others).length === 0
    })
    expect(world.holders()).toEqual({ [AUDITOR]: INSTANCE })
  } finally {
    await world.stop(session)
  }
})

test("a session that stops asks for no role that still waits, and notes the one it asked for", async () => {
  const world = roleWorld()
  const session = await withArchitect(world)
  world.service.isSilentTo = (text) => text.startsWith("claim ")
  const first = world.take(session, CURRENT, REVIEWER)
  const second = world.take(session, CURRENT, AUDITOR)
  for (const asked of [first, second]) asked.catch(() => undefined)
  await world.reach("the first request", () => world.claims().join().includes("reviewer"))
  await world.stop(session)
  await world.during("both tools to end", Promise.allSettled([first, second]))
  expect(world.claims().join()).not.toContain("auditor")
  await expect(second).rejects.toThrow("stopping")
  const noted = askedRoleFile(world.stateDirectory, CURRENT)
  expect(await readPersistedRole(noted)).toMatchObject({ role: REVIEWER })
})

test.each([
  ["role record of another process", roleStateFile],
  ["role note of another process", askedRoleFile],
] as const)("a %s is left where it is while this process holds a role", async (_, recordFile) => {
  const world = roleWorld()
  const { stateDirectory } = world
  const handoff = sessionHandoffFile(stateDirectory, 786)
  await writeSessionHandoff(handoff, "ses_old")
  const session = await world.start("ses_old", INSTANCE, { handoffPid: 786 })
  try {
    await world.during("the role", world.take(session, "ses_old", REVIEWER))
    const file = recordFile(stateDirectory, "ses_old")
    const other = { session_id: "ses_old", role: ARCHITECT, client_instance_id: OTHER_INSTANCE }
    await writePersistedRole(file, other)
    await writeSessionHandoff(handoff, "ses_new")
    await world.reach(
      "the role to move to the next session",
      () => session.role() === "held" && world.service.role("reviewer").hold?.session === "ses_new",
    )
    expect(world.claims().join()).not.toContain("architect")
    expect(await readPersistedRole(file)).toEqual(other)
  } finally {
    await world.stop(session)
  }
})

test("a record another process wrote is pressed while this process holds no role", async () => {
  const world = roleWorld()
  const { stateDirectory } = world
  const handoff = sessionHandoffFile(stateDirectory, 787)
  await writeSessionHandoff(handoff, "ses_old")
  const session = await world.start("ses_old", INSTANCE, { handoffPid: 787 })
  try {
    await writePersistedRole(roleStateFile(stateDirectory, "ses_old"), {
      session_id: "ses_old",
      role: ARCHITECT,
      client_instance_id: OTHER_INSTANCE,
    })
    await writeSessionHandoff(handoff, "ses_new")
    await world.reach("the role of the next session", () => session.role() === "held")
    expect(world.holders()).toEqual({ [ARCHITECT]: INSTANCE })
    expect(await recordOf(world, "ses_new")).toEqual({
      session_id: "ses_new",
      role: ARCHITECT,
      client_instance_id: INSTANCE,
    })
  } finally {
    await world.stop(session)
  }
})

test("a role taken while a heartbeat's refused claim of the old role is still out keeps its record", async () => {
  const world = roleWorld()
  const { service } = world
  const session = await withArchitect(world)
  try {
    service.plan("claim", { answer: { lateBy: 2_000 } })
    const claims = world.claims().length
    service.give("architect", "ses_newer")
    await world.reach("the claim of the lost role", () => world.claims().length > claims, 1_000)
    await world.during("the new role", world.take(session, CURRENT, REVIEWER))
    await world.reach("the refusal of the lost role to arrive", () => true, 3_000)
    expect(session.role()).toBe("held")
    expect(await recordOf(world)).toEqual({
      session_id: CURRENT,
      role: REVIEWER,
      client_instance_id: INSTANCE,
    })
  } finally {
    await world.stop(session)
  }
})

const OLDER_RECORD = {
  session_id: "ses_old",
  role: ARCHITECT,
  client_instance_id: INSTANCE,
}

const NEXT_THREAD = ["ses_new"]
const THIRD_THREAD = ["ses_new", "ses_last"]
const OLDER_THREAD = ["ses_new", "ses_old"]

async function besideOlderServer(
  way: "starts in" | "moves to",
  path: readonly string[],
  {
    hasRole = true,
    isNoted = true,
    isUnnamed = false,
    notifier,
  }: {
    readonly hasRole?: boolean
    readonly isNoted?: boolean
    readonly isUnnamed?: boolean
    readonly notifier?: ChannelNotifier
  } = {},
) {
  const world = roleWorld()
  const { stateDirectory, service, reach, claimsTwice } = world
  const handoff = sessionHandoffFile(stateDirectory, process.pid)
  const older = roleStateFile(stateDirectory, "ses_old")
  const last = path.at(-1) ?? "ses_old"
  const transcripts = join(stateDirectory, "projects", "workspace")
  await mkdir(transcripts, { recursive: true })
  for (const thread of ["ses_old", ...path]) {
    await writeFile(join(transcripts, `${thread}.jsonl`), "")
  }
  const role = service.role("architect")
  if (isUnnamed) role.hidden.add("ses_old")
  let person = "ses_old"
  let served = way === "starts in" ? last : person

  const giveToOlder = async (): Promise<void> => {
    if (!hasRole) return
    service.give("architect", "ses_old", INSTANCE)
    await writePersistedRole(older, OLDER_RECORD)
  }
  const goTo = async (next: string): Promise<void> => {
    if (isNoted) await noteLeftSession(stateDirectory, next, person)
    await writeSessionHandoff(handoff, next)
    person = next
  }
  const start = (): Promise<ChannelSession> =>
    world.start(served, SUCCESSOR, {
      handoffPid: process.pid,
      adopted: (_, next) => {
        served = next
      },
      ...(notifier === undefined ? {} : { notifier }),
    })
  const moveTo = async (next: string): Promise<void> => {
    await goTo(next)
    await reach(`the move to ${next}`, () => served === next)
  }

  await writeSessionHandoff(handoff, person)
  if (way === "starts in") {
    await giveToOlder()
    for (const thread of path) await goTo(thread)
  }
  const session = await start()
  if (way === "moves to") {
    await giveToOlder()
    for (const thread of path) await moveTo(thread)
  }
  if (hasRole && isNoted) await claimsTwice()
  return {
    ...world,
    last,
    lastNote: () => readLeftSession(stateDirectory, last),
    lastRecord: roleStateFile(stateDirectory, last),
    moveTo,
    older,
    role,
    session,
    start,
    take: (name: string) => world.during("the role", world.take(session, served, name)),
    endOlder: (): void => service.goesAway("ses_old", INSTANCE),
    killOlder: (): void => service.beat("ses_old", INSTANCE),
  }
}

test.each([
  ["starts in", "a third thread", "ends", THIRD_THREAD],
  ["moves to", "the next thread", "is killed", NEXT_THREAD],
] as const)(
  "a Codex server that %s %s has the role at the heartbeat after the older thread's server %s, and after a restart",
  async (way, _, end, path) => {
    useRowGuard(30_000)
    const beside = await besideOlderServer(way, path)
    const { last, lastNote, lastRecord, notices, older, reach, role, start, stop } = beside
    let { session } = beside
    try {
      expect(session.role()).toBe("none")
      expect(role.hold).toMatchObject({ session: "ses_old", process: INSTANCE })
      expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)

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
        ...OLDER_RECORD,
        session_id: last,
        client_instance_id: SUCCESSOR,
      })

      await stop(session)
      session = await start()
      await reach("the role after the restart", () => session.role() === "held")
      expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
      expect(ofRole(notices, ARCHITECT)).toEqual([])
    } finally {
      await stop(session)
    }
  },
)

test("an older session that runs on keeps its role, and the agent is told once, and again only when the role comes", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("moves to", NEXT_THREAD)
  const { claimsTwice, notices, older, reach, role, session, stop } = beside
  try {
    expect(ofRole(notices, ARCHITECT)).toEqual([])
    setSystemTime(new Date(Date.now() + WAIT_IS_OVER_MS))
    await reach("the line on the role's holder", () => ofRole(notices, ARCHITECT).length > 0)
    await claimsTwice()
    const lost = expect.stringContaining(lostRoleText(ARCHITECT, "ses_old"))
    expect(ofRole(notices, ARCHITECT)).toEqual([lost])
    expect(session.role()).toBe("none")
    expect(role.hold).toMatchObject({ session: "ses_old", process: INSTANCE })
    expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)

    beside.endOlder()
    await reach("the line that the role came", () => ofRole(notices, ARCHITECT).length > 1)
    const held = expect.stringContaining(heldRoleText(ARCHITECT, undefined))
    expect(ofRole(notices, ARCHITECT)).toEqual([lost, held])
  } finally {
    setSystemTime()
    await stop(session)
  }
})

test.each(["in the same thread", "after a move to another"] as const)(
  "a line on a role that comes while the transcript is still being read is told once it was read, %s, and names the thread that it is about",
  async (where) => {
    useRowGuard(30_000)
    const told: { readonly content: string; readonly session: string | undefined }[] = []
    let isRead = false
    let deferred = 0
    const beside = await besideOlderServer("moves to", NEXT_THREAD, {
      notifier: {
        notification: async ({ content, session }) => {
          if (!isRead) {
            deferred += 1
            throw new StartupDeferral("the transcript is still being read")
          }
          told.push({ content, session })
        },
      },
    })
    const { moveTo, reach, session, stop } = beside
    try {
      setSystemTime(new Date(Date.now() + WAIT_IS_OVER_MS))
      await reach("the line to be put off", () => deferred > 0)
      if (where === "after a move to another") await moveTo("ses_last")
      isRead = true
      await reach("the line on the role's holder", () => told.length > 0)
      const content = expect.stringContaining(lostRoleText(ARCHITECT, "ses_old"))
      expect(told).toEqual([{ content, session: "ses_new" }])
    } finally {
      setSystemTime()
      await stop(session)
    }
  },
)

test("a refusal that names no holder does not end the wait for the older thread's role", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("starts in", NEXT_THREAD, { isUnnamed: true })
  const { last, notices, older, reach, role, session, stop } = beside
  try {
    expect(session.role()).toBe("none")
    expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)
    beside.endOlder()
    await reach("the role to come", () => session.role() === "held")
    expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
    expect(ofRole(notices, ARCHITECT)).toEqual([])
  } finally {
    await stop(session)
  }
})

test("a release that comes late after a refused claim leaves the role with the claim that then won it", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("starts in", NEXT_THREAD)
  const { clock, endOlder, last, notices, reach, role, service, session, stop } = beside
  try {
    service.plan("release", { request: { lateBy: 5_000 } })
    service.claimed = { by: last, before: () => undefined, after: endOlder }
    await reach("the role to come", () => session.role() === "held")
    const until = clock.now() + 60_000
    await reach("the time of a late release to pass", () => clock.now() >= until, 1_000)
    expect(session.role()).toBe("held")
    expect(role.hold).toMatchObject({ session: last, process: SUCCESSOR })
    expect(ofRole(notices, ARCHITECT)).toEqual([])
  } finally {
    await stop(session)
  }
})

test("the agent of a third thread is told once as well where the agent before it was, after the same time again", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("moves to", NEXT_THREAD)
  const { claimsTwice, moveTo, notices, reach, role, session, stop } = beside
  const lost = expect.stringContaining(lostRoleText(ARCHITECT, "ses_old"))
  try {
    setSystemTime(new Date(Date.now() + WAIT_IS_OVER_MS))
    await reach("the line in the next thread", () => ofRole(notices, ARCHITECT).length > 0)
    await moveTo("ses_last")
    await claimsTwice()
    expect(ofRole(notices, ARCHITECT)).toEqual([lost])

    setSystemTime(new Date(Date.now() + WAIT_IS_OVER_MS))
    await reach("the line in the third thread", () => ofRole(notices, ARCHITECT).length > 1)
    await claimsTwice()
    expect(ofRole(notices, ARCHITECT)).toEqual([lost, lost])
    expect(role.hold).toMatchObject({ session: "ses_old", process: INSTANCE })
  } finally {
    setSystemTime()
    await stop(session)
  }
})

test.each(["moves to", "starts in"] as const)(
  "a Codex server that %s the older thread again has its role by that thread's own record",
  async (way) => {
    useRowGuard(30_000)
    const beside = await besideOlderServer(way, OLDER_THREAD)
    const { lastNote, notices, older, reach, role, session, stop } = beside
    try {
      expect(session.role()).toBe("not known")
      expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)

      beside.killOlder()
      await reach("the role to come", () => session.role() === "held", 30_000)
      expect(role.hold).toMatchObject({ session: "ses_old", process: SUCCESSOR })
      expect(await readPersistedRole(older)).toEqual({
        ...OLDER_RECORD,
        client_instance_id: SUCCESSOR,
      })
      expect(await lastNote()).toBeUndefined()
      expect(ofRole(notices, ARCHITECT)).toEqual([])
    } finally {
      await stop(session)
    }
  },
)

test("a person who comes back to a thread over one without a role either can take a role there", async () => {
  const beside = await besideOlderServer("starts in", OLDER_THREAD, { hasRole: false })
  const { holders, session, stop, take } = beside
  try {
    expect(session.role()).toBe("none")
    await take(REVIEWER)
    expect(holders()).toEqual({ [REVIEWER]: SUCCESSOR })
  } finally {
    await stop(session)
  }
})

test.each([
  ["its process", OLDER_RECORD],
  ["no process", { session_id: "ses_old", role: ARCHITECT }],
] as const)(
  "a role that the agent takes ends the wait for the one of the older Codex session, whose record names %s",
  async (_, record) => {
    useRowGuard(30_000)
    const beside = await besideOlderServer("moves to", NEXT_THREAD)
    const { clock, endOlder, holders, notices, older, reach, session, stop, take } = beside
    try {
      await writePersistedRole(older, record)
      await take(REVIEWER)
      endOlder()
      const until = clock.now() + 60_000
      await reach("the time of a later claim to pass", () => clock.now() >= until, 1_000)
      expect(session.role()).toBe("held")
      expect(holders()[REVIEWER]).toBe(SUCCESSOR)
      expect(holders()[ARCHITECT]).not.toBe(SUCCESSOR)
      expect(await readPersistedRole(older)).toEqual(record)
      expect(ofRole(notices, ARCHITECT)).toEqual([])
    } finally {
      await stop(session)
    }
  },
)

test("a role that the older Codex session takes instead is not awaited", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("moves to", NEXT_THREAD)
  const { clock, endOlder, holders, older, reach, service, session, stop } = beside
  try {
    await writePersistedRole(older, { ...OLDER_RECORD, role: REVIEWER })
    service.give("reviewer", "ses_old", INSTANCE)
    service.handBack("architect")
    const until = clock.now() + 60_000
    await reach("the time of a later claim to pass", () => clock.now() >= until, 1_000)
    endOlder()
    expect(session.role()).toBe("none")
    expect(Object.values(holders())).not.toContain(SUCCESSOR)
  } finally {
    await stop(session)
  }
})

test("a Codex server that stops while it waits for a role leaves no claim, and the next one waits on", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("starts in", NEXT_THREAD)
  const { endOlder, holders, reach, session, start, stop } = beside
  await stop(session)
  endOlder()
  expect(Object.values(holders())).not.toContain(SUCCESSOR)
  const next = await start()
  try {
    await reach("the role of the next process", () => next.role() === "held")
    expect(holders()).toEqual({ [ARCHITECT]: SUCCESSOR })
  } finally {
    await stop(next)
  }
})

test("a Claude Code session that a /resume opened asks once for the role of an older session that another terminal has", async () => {
  useRowGuard(30_000)
  const beside = await besideOlderServer("moves to", NEXT_THREAD, { isNoted: false })
  const { claims, clock, endOlder, notices, older, reach, role, session, stop } = beside
  const pass = async (): Promise<void> => {
    const until = clock.now() + 60_000
    await reach("a minute to pass", () => clock.now() >= until, 1_000)
  }
  try {
    await pass()
    const asked = claims().length
    endOlder()
    await pass()
    expect(claims().slice(asked)).toEqual([])
    expect(session.role()).toBe("none")
    expect(role.hold?.process).not.toBe(SUCCESSOR)
    expect(await readPersistedRole(older)).toEqual(OLDER_RECORD)
    expect(ofRole(notices, ARCHITECT)).toEqual([])
  } finally {
    await stop(session)
  }
})
