import { afterEach, beforeEach, expect, setSystemTime, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import { claudeHostRecordsFile } from "../src/claude-session"
import { ROLE_CLAIM_WAIT_MS } from "../src/legion-role-claim"
import {
  leftSessionFile,
  noteClearedSession,
  noteLeftSession,
  readLeftSession,
  sessionHandoffFile,
} from "../src/session-identity"
import { agentMailTo } from "./agent-mail"
import { recordingClient } from "./channel-session-harness"
import {
  agentMail,
  type NativeRun,
  startNative,
  startSession,
  tool,
  wordsOf,
} from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { claudeProcess, ELSEWHERE, Machine, SESSION } from "./stopped-session"
import { askAllTheTime, OTHER_PROCESS, ROLE, THIRD, WatchedService } from "./watched-service"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(30_000))
afterEach(() => void setSystemTime())

const LATER = "77777777-7777-4777-8777-777777777777"
const LAST = "88888888-8888-4888-8888-888888888888"
const GRANTED = "This session holds role reviewer."
const LATER_MAIL = 10

interface RoleRun extends NativeRun {
  readonly service: WatchedService
  readonly reach: (
    what: string,
    condition: () => boolean | Promise<boolean>,
    stepMs?: number,
  ) => Promise<void>
  readonly during: <T>(what: string, work: Promise<T>, stepMs?: number) => Promise<T>
  readonly pastMs: () => number
}

async function startWithRoles(client = recordingClient([])): Promise<RoleRun> {
  const startedAt = Date.now()
  const clock = new Timeline(startedAt, 12)
  const service = new WatchedService(clock)
  const envoy = new StandInEnvoy("native", { service, clock })
  const machine = await new Machine().create()
  for (const session of [LATER, LAST]) await writeFile(machine.transcript(session), "")
  const run = await startSession({ envoy, machine, client })
  const reach: RoleRun["reach"] = async (what, condition, stepMs = 20) => {
    await until(what, async () => {
      await clock.runUntil(clock.now() + stepMs)
      return await condition()
    })
  }
  await reach("the session to be alive at Envoy", () =>
    service.isLive(SESSION, envoy.libraries[0]?.options.process ?? ""),
  )
  return {
    ...run,
    service,
    reach,
    async during(what, work, stepMs) {
      let isOver = false
      const over = (): void => {
        isOver = true
      }
      void work.then(over, over)
      await reach(what, () => isOver, stepMs)
      return await work
    },
    pastMs: () => clock.now() - startedAt,
  }
}

const takeRole = (run: RoleRun): Promise<unknown> =>
  run.during("the claim to be answered", tool(run, "envoy_role_set", { role: ROLE }))

const shownIn =
  ({ machine }: RoleRun, names: readonly string[]) =>
  (session: string): Promise<number[]> =>
    Promise.all(names.map((name) => machine.shown(wordsOf(name), session)))

test("a role's mail around a /clear shows once, and a session that keeps asking never gets the role", async () => {
  const run = await startWithRoles()
  const { machine, process, service, reach } = run
  await takeRole(run)
  const answers = askAllTheTime(service)

  service.plan("receipt", { request: "lost" })
  service.mail("shown-before")
  await reach("the old session to show it and lose the receipt", async () => {
    const isShown = (await machine.shown(wordsOf("shown-before"))) === 1
    return isShown && service.asked.some(({ verb }) => verb === "receipt")
  })
  expect(service.waiting()).toBe(1)

  service.claimed = {
    by: ELSEWHERE,
    before: () => service.mail("right-before"),
    after: () => service.mail("right-after"),
  }
  await process.change(ELSEWHERE, "clear")
  await reach(
    "the new session to handle the role's mail",
    () => service.claimed === undefined && service.waiting() === 0,
  )
  await reach("the new session to hold the role", () => process.session.role() === "held")
  const asked = answers.length
  await reach("the third session to ask again", () => answers.length > asked + 5)

  expect(new Set(answers)).toEqual(new Set(["refused"]))
  expect(service.holder).toBe(ELSEWHERE)
  const shown = shownIn(run, ["shown-before", "right-before", "right-after"])
  expect(await shown(SESSION)).toEqual([1, 0, 0])
  expect(await shown(ELSEWHERE)).toEqual([0, 1, 1])
})

test("a session whose process starts again keeps its role, and the role's mail from between shows once", async () => {
  const run = await startWithRoles()
  const { envoy, machine, process, service, during, reach } = run
  await takeRole(run)
  await process.kill()
  service.mail("between")
  const next = await during(
    "the next process to start",
    startSession({ envoy, machine, client: recordingClient([]) }),
  )
  await reach("the next process to hold the role", () => next.process.session.role() === "held")
  await reach("the next process to handle the role's mail", () => service.waiting() === 0)
  expect(service.holder).toBe(SESSION)
  expect(await machine.shown(wordsOf("between"))).toBe(1)
})

test("a role's message that comes before the session after a /clear is open shows in that session alone", async () => {
  const run = await startWithRoles()
  const { process, service, reach, pastMs } = run
  await takeRole(run)
  const opening = process.holdOpening()
  await process.change(ELSEWHERE, "clear")
  await opening.reached
  service.mail("between")
  const cameAt = pastMs()
  await reach("a second to pass", () => pastMs() - cameAt > 1_000)
  opening.letIn()
  await reach("the new session to handle the message", () => service.waiting() === 0)
  const shown = shownIn(run, ["between"])
  expect([await shown(SESSION), await shown(ELSEWHERE)]).toEqual([[0], [1]])
})

test("a /clear whose claim comes three seconds late loses the role to no session that keeps asking", async () => {
  const run = await startWithRoles()
  const { envoy, process, service, reach } = run
  await takeRole(run)
  const answers = askAllTheTime(service)
  const old = envoy.library

  let isAsked = false
  service.claimed = {
    by: ELSEWHERE,
    before: () => {
      isAsked = true
    },
    after: () => undefined,
    lateMs: 3_000,
  }
  await process.change(ELSEWHERE, "clear")
  await reach("the new session to claim the role", () => isAsked)
  await reach(
    "a session to get the role",
    () => process.session.role() === "held" || answers.some((answer) => answer !== "refused"),
  )
  expect(new Set(answers)).toEqual(new Set(["refused"]))
  expect(service.holder).toBe(ELSEWHERE)
  await reach("the old session to end", () => old.hasEnded)
})

test("two /clear in a row bring the role and its mail to the last session over one that held it", async () => {
  const run = await startWithRoles()
  const { process, service, reach } = run
  await takeRole(run)
  const answers = askAllTheTime(service)

  await process.change(ELSEWHERE, "clear")
  await reach("the middle session's claim", () => service.holder === ELSEWHERE)
  service.mail("between")
  await process.change(LAST, "clear")
  await reach(
    "the last session to hold the role",
    () => service.holder === LAST && process.session.role() === "held",
  )
  service.mail("after-both")
  await reach("the role's mail to be handled", () => service.waiting() === 0)

  expect(new Set(answers)).toEqual(new Set(["refused"]))
  const shown = shownIn(run, ["between", "after-both"])
  const [first, middle, last] = [await shown(SESSION), await shown(ELSEWHERE), await shown(LAST)]
  expect(first).toEqual([0, 0])
  expect((middle[0] ?? 0) + (last[0] ?? 0)).toBe(1)
  expect([middle[1], last[1]]).toEqual([0, 1])
})

test.each([
  { clears: "two", between: [ELSEWHERE] },
  { clears: "three", between: [ELSEWHERE, LATER] },
])(
  "$clears /clear in a row bring the role from its holder to the last session where none between opened",
  async (row) => {
    const run = await startWithRoles()
    const { envoy, process, service, reach } = run
    await takeRole(run)
    const answers = askAllTheTime(service)
    const old = envoy.library

    envoy.modes = { kind: "pending" }
    for (const session of row.between) {
      const asked = envoy.requests.length
      await process.change(session, "clear")
      await reach("the next session to name what it replaces", () => envoy.requests.length > asked)
    }
    service.mail("between")
    envoy.modes = { kind: "known", takes: ["aside", "btw", "steer"] }
    await process.change(LAST, "clear")
    await reach("the last session to open", () => envoy.library !== old)
    await reach("the role to be asked for", () => envoy.library.wanted.length > 0)
    expect(envoy.library.wanted[0]).toEqual({ role: "reviewer", previous: SESSION })
    await reach(
      "the last session to hold the role",
      () => service.holder === LAST && process.session.role() === "held",
    )
    service.mail("after-all")
    await reach("the role's mail to be handled", () => service.waiting() === 0)
    await reach("the old session to end", () => old.hasEnded)

    expect(new Set(answers)).toEqual(new Set(["refused"]))
    expect(envoy.libraries).toHaveLength(2)
    const shown = shownIn(run, ["between", "after-all"])
    for (const session of [SESSION, ...row.between]) expect(await shown(session)).toEqual([0, 0])
    expect(await shown(LAST)).toEqual([1, 1])
  },
)

test("a /clear whose claim gets no answer ends the old session after five seconds, and the role follows", async () => {
  const run = await startWithRoles()
  const { envoy, process, service, reach, pastMs } = run
  await takeRole(run)
  const old = envoy.library

  const isTheClaim = (text: string): boolean =>
    text.startsWith("claim ") && text.includes(`after ${SESSION}`)
  service.isSilentTo = isTheClaim
  await process.change(ELSEWHERE, "clear")
  await reach("the new session to claim the role", () =>
    service.asked.some(({ text }) => isTheClaim(text)),
  )
  const askedAt = pastMs()
  expect(old.hasEnded).toBe(false)
  service.mail("while-silent")
  await reach("the old session to end", () => old.hasEnded, 100)
  expect(pastMs() - askedAt).toBeGreaterThan(4_000)
  expect(pastMs() - askedAt).toBeLessThan(6_000)
  await reach("the claim to stay open for longer", () => pastMs() - askedAt > 15_000, 100)
  const claimed = new Set(envoy.library.wanted.map(({ previous }) => previous))
  expect(claimed).toEqual(new Set([SESSION]))

  service.isSilentTo = () => false
  await reach("the new session to hold the role", () => process.session.role() === "held", 250)
  await reach("the role's mail to be handled", () => service.waiting() === 0)
  expect(service.holder).toBe(ELSEWHERE)
  const shown = shownIn(run, ["while-silent"])
  expect([await shown(SESSION), await shown(ELSEWHERE)]).toEqual([[0], [1]])
})

test("a role of a session at work moves with the epoch that this session read", async () => {
  const run = await startWithRoles()
  const { process, service } = run
  const { epoch } = service.give("reviewer", THIRD, OTHER_PROCESS)
  await takeRole(run)
  expect(service.holder).toBe(SESSION)
  expect(process.session.role()).toBe("held")
  const claims = service.asked.filter(({ verb }) => verb === "claim").map(({ text }) => text)
  expect(claims).toEqual([`claim reviewer hard seen ${epoch}`])
})

test("a role that moved after this session read its holder stays there, and the agent reads who has it", async () => {
  const run = await startWithRoles(
    recordingClient([], {
      getRole: async (role) => ({ role, holder: LATER, last_seen: 1, state: "live" }),
    }),
  )
  const { process, service } = run
  service.give("reviewer", THIRD, OTHER_PROCESS)
  service.claimed = {
    by: SESSION,
    before: () => void service.give("reviewer", LATER, OTHER_PROCESS),
    after: () => undefined,
  }
  await expect(takeRole(run)).rejects.toThrow(LATER)
  expect(service.holder).toBe(LATER)
  expect(process.session.role()).not.toBe("held")
})

test("a lost role that the session claims again names no holder until Envoy has answered", async () => {
  const run = await startNative()
  const { envoy } = run
  await tool(run, "envoy_role_set", { role: ROLE })
  const named = () => tool(run, "envoy_role_get", { role: ROLE })
  expect(await named()).toMatchObject({ holder: SESSION })
  envoy.roleAnswer = undefined
  for (const kind of ["lost", "pending"] as const) {
    envoy.library.answerClaim({ kind })
    expect(await named()).toEqual({ role: ROLE, note: expect.any(String) })
  }
  envoy.library.answerClaim({ kind: "held" })
  expect(await named()).toMatchObject({ holder: SESSION })
})

test("a role asked for just before a kill, which another session has now, is told in one line", async () => {
  const killed = await startWithRoles()
  const { envoy, machine, service, during, reach } = killed
  service.isSilentTo = (text) => text.startsWith("claim ")
  tool(killed, "envoy_role_set", { role: ROLE }).catch(() => undefined)
  await reach("the claim to go out", () => service.asked.some(({ verb }) => verb === "claim"))
  await killed.process.kill()
  service.give("reviewer", THIRD, OTHER_PROCESS)
  service.isSilentTo = () => false

  const libraries = envoy.libraries.length
  const next = startSession({ envoy, machine, client: recordingClient([]) })
  await during("the next session to start", next)
  const told = async (): Promise<readonly string[]> =>
    (await machine.texts()).filter((text) => text.includes("reviewer"))
  await reach("the agent to read of the role", async () => (await told()).length > 0)
  expect(envoy.libraries).toHaveLength(libraries + 1)
  for (const name of ["later-a", "later-b"]) {
    expect(await envoy.library.give(name, agentMail(name))).toBe("handled")
  }
  expect(await told()).toEqual([expect.stringContaining(`Session ${THIRD} holds it now.`)])
})

test("a claim that Envoy never answers holds up no other claim, and the agent hears of no grant and no loss", async () => {
  const run = await startWithRoles()
  const { envoy, machine, process, service } = run
  service.isSilentTo = (text) => text.startsWith("claim reviewer")
  const claim = tool(run, "envoy_role_set", { role: ROLE })
  await expect(run.during("the tool to stop waiting", claim, 500)).rejects.toThrow(
    "Envoy has not said yet",
  )
  expect(process.session.role()).toBe("none")
  const next = tool(run, "envoy_role_set", { role: "ACME.deployer" })
  await run.during("the next claim to be answered", next)
  expect(process.session.role()).toBe("held")
  expect(service.role("deployer").hold?.session).toBe(SESSION)
  expect(service.holder).toBeUndefined()
  expect(envoy.library.released).toEqual([])
  for (const line of [GRANTED, "no longer holds role"]) expect(await machine.shown(line)).toBe(0)
})

test("a role that Envoy grants after the tool has stopped waiting is told to the agent", async () => {
  const run = await startWithRoles()
  const { machine, reach, service } = run
  service.isSilentTo = (text) => text.startsWith("claim ")
  const claim = tool(run, "envoy_role_set", { role: ROLE })
  await expect(run.during("the tool to stop waiting", claim, 500)).rejects.toThrow(
    "Envoy has not said yet",
  )
  expect(await machine.shown(GRANTED)).toBe(0)
  service.isSilentTo = () => false
  await reach("the session to hold the role", () => service.holder === SESSION, 500)
  for (let later = 0; later < LATER_MAIL && (await machine.shown(GRANTED)) === 0; later += 1) {
    const name = `later-${later}`
    service.mail(name)
    await reach("the role's mail to show", async () => (await machine.shown(wordsOf(name))) === 1)
  }
  expect(await machine.shown(GRANTED)).toBe(1)
})

const noteClear = ({ machine }: RoleRun): Promise<void> => {
  const handoff = sessionHandoffFile(machine.stateDirectory, process.pid)
  return noteClearedSession(machine.stateDirectory, handoff, ELSEWHERE)
}

test.each([
  ["starts in the new session", { startsAs: ELSEWHERE }],
  ["starts in the old session and then reads the new one", { startsAs: SESSION }],
  ["belongs to another Claude Code", { startsAs: ELSEWHERE, handoffPid: process.ppid }],
])(
  "after a death in the middle of a /clear, a process that %s has the role and names the old session to Envoy",
  async (_, start) => {
    useRowGuard(60_000)
    const run = await startWithRoles()
    const { envoy, machine, reach, service } = run
    await takeRole(run)
    service.isSilentTo = () => true
    await run.process.kill()
    service.isSilentTo = () => false
    await noteClear(run)
    service.mail("unread")
    const starting = claudeProcess("a terminal", machine, {
      ...start,
      native: envoy.options,
      client: recordingClient([]),
      heartbeatMs: 100,
      reads: ELSEWHERE,
    })
    const next = await run.during("the next process to start", starting)
    await reach(
      "the new session to have the role",
      () => service.holder === ELSEWHERE && next.session.role() === "held",
      1_000,
    )
    await reach("the role's mail to be handled", () => service.waiting() === 0)
    const shown = shownIn(run, ["unread"])
    expect([await shown(SESSION), await shown(ELSEWHERE)]).toEqual([[0], [1]])
    expect(envoy.library.options.start.replaced).toEqual([{ session: SESSION }])
    expect(envoy.requests.at(-1)?.replaces).toEqual([SESSION])
    await reach("the note to be gone", async () => {
      return (await readLeftSession(machine.stateDirectory, ELSEWHERE)) === undefined
    })
  },
  60_000,
)

test("a /resume of a session that an old note names as the next one replaces nobody at Envoy", async () => {
  const run = await startWithRoles()
  const { envoy, machine, process, reach, service } = run
  await noteLeftSession(machine.stateDirectory, ELSEWHERE, SESSION)
  await run.during("the /resume", process.change(ELSEWHERE, "resume"))
  const isOpen = () => service.isLive(ELSEWHERE, envoy.library.options.process)
  await reach("the resumed session to be open", isOpen)
  expect(envoy.library.options.start.replaced).toEqual([])
  expect(envoy.requests.at(-1)?.replaces ?? []).toEqual([])
})

test.each([
  { returns: "a /resume", opens: "a /resume", names: "nobody" },
  { returns: "a /resume", opens: "a new process", names: "nobody" },
  { returns: "a new process", opens: "a new process", names: "nobody" },
  { returns: "nobody", opens: "a new process", names: "the one before" },
])(
  "a session after a /clear that Envoy has not answered, opened again by $opens after $returns opened the one before, names $names",
  async ({ returns, opens, names }) => {
    const { envoy, machine, process } = await startNative()
    let current = process
    const isAsked = (count: number) => () => envoy.requests.length === count
    const startsOf = async (session: string): Promise<number> => {
      const records = await readFile(claudeHostRecordsFile(machine.configDir, session), "utf8")
      return records.split("\n").filter((line) => line.includes('"starts":true')).length
    }
    const goTo = async (session: string, by: string): Promise<void> => {
      const asked = envoy.requests.length + 1
      const saved = await startsOf(session)
      if (by === "a new process") {
        await current.kill()
        current = await claudeProcess("a terminal", machine, {
          native: envoy.options,
          startsAs: session,
          reads: session,
        })
      } else await current.change(session, "resume")
      await until("the session to ask for its path", isAsked(asked))
      await until("its start to be saved", async () => (await startsOf(session)) > saved)
    }

    envoy.modes = { kind: "pending" }
    await process.change(ELSEWHERE, "clear")
    await until("the next session to name what it replaces", isAsked(2))
    expect(envoy.requests.at(-1)?.replaces).toEqual([SESSION])
    envoy.modes = { kind: "known", takes: ["aside", "btw", "steer"] }
    if (returns !== "nobody") await goTo(SESSION, returns)
    await goTo(ELSEWHERE, opens)
    await until(
      "the newer session to open its mail",
      () => envoy.libraries.at(-1)?.options.session === ELSEWHERE,
    )
    expect(envoy.library.options.start.replaced).toEqual(
      names === "nobody" ? [] : [{ session: SESSION }],
    )
  },
)

test.each([
  { first: "on the native path", path: "native", isNew: true, topics: [] },
  { first: "on the relay", path: "legacy", isNew: false, topics: "not-known" },
] as const)(
  "a session whose first start, $first, ended before Envoy had stored a list is new at its next start: $isNew",
  async ({ path, isNew, topics }) => {
    const claudeStartedAt = Date.now()
    const {
      envoy: before,
      machine,
      process,
    } = await startSession({
      envoy: new StandInEnvoy(path),
      claudeStartedAt,
    })
    const inbox = deliverSubject(SESSION)
    await until(
      "the session's path to open",
      () =>
        before.libraries.length > 0 ||
        before.relays.some(({ subscriptions }) => subscriptions.has(inbox)),
    )
    await process.kill()
    const typed = {
      type: "user",
      uuid: "typed",
      parentUuid: null,
      timestamp: new Date(claudeStartedAt).toISOString(),
      sessionId: SESSION,
      message: { role: "user", content: "a row of the conversation" },
    }
    await appendFile(machine.transcript(SESSION), `${JSON.stringify(typed)}\n`)

    const { envoy } = await startNative({ machine, claudeStartedAt: claudeStartedAt + 1 })
    const { host, start } = envoy.library.options
    expect(start.isNew).toBe(isNew)
    expect(await host.wholeList()).toEqual(topics)
  },
)

test("a session whose note of the one before cannot be read gets its mail all the same, and keeps the note", async () => {
  const run = await startWithRoles()
  const { envoy, machine, reach, service } = run
  await run.process.kill()
  const note = leftSessionFile(machine.stateDirectory, ELSEWHERE)
  await mkdir(note, { recursive: true })
  const starting = claudeProcess("a terminal", machine, {
    native: envoy.options,
    client: recordingClient([]),
    heartbeatMs: 100,
    startsAs: ELSEWHERE,
    reads: ELSEWHERE,
  })
  await run.during("the next process to start", starting)
  const isOpen = () => service.isLive(ELSEWHERE, envoy.library.options.process)
  await reach("the session to be open at Envoy", isOpen)
  const word = envoy.library.give("m-own", agentMailTo(legacyAgentSubject(ELSEWHERE), "own"))
  await reach(
    "its mail to show",
    async () => (await machine.shown(wordsOf("own"), ELSEWHERE)) === 1,
  )
  expect(await word).toBe("handled")
  await expect(readLeftSession(machine.stateDirectory, ELSEWHERE)).rejects.toThrow("EISDIR")
})

test("after a /clear whose process died, the role stays where another terminal has the old session, and the agent hears that once", async () => {
  const run = await startWithRoles()
  const { envoy, machine, reach, service } = run
  await takeRole(run)
  await noteClear(run)
  const claims = (): number => service.asked.filter(({ verb }) => verb === "claim").length
  const claimed = claims()
  const starting = claudeProcess("a terminal", machine, {
    native: envoy.options,
    client: recordingClient([]),
    heartbeatMs: 25,
    handoffPid: process.ppid,
    startsAs: ELSEWHERE,
    reads: ELSEWHERE,
  })
  const next = await run.during("the new process to start", starting)
  const told = async (): Promise<readonly string[]> =>
    (await machine.texts(ELSEWHERE)).filter((text) => text.includes("reviewer"))
  await reach("the new session to ask for the role", () => claims() > claimed)
  setSystemTime(Date.now() + 2 * ROLE_CLAIM_WAIT_MS)
  await reach("the agent to hear of it", async () => (await told()).length > 0)
  const toldAt = run.pastMs()
  await reach("a further minute to pass", () => run.pastMs() - toldAt >= 60_000, 1_000)
  expect(await told()).toHaveLength(1)
  expect(service.holder).toBe(SESSION)
  expect(next.session.role()).not.toBe("held")
})
