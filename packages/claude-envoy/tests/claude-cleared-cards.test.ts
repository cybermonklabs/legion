import { afterEach, expect, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { legacyAgentSubject } from "@legion/contracts"
import { digestOfWords } from "@legion/envoy-client/host/identity"
import type { HostRecord } from "@legion/envoy-client/host/records"
import { systemClock } from "@legion/envoy-client/native/clock"
import { until } from "@legion/test-fixtures/wait"
import { type ClaudeHostRecords, createClaudeHostRecords } from "../src/claude-host-records"
import {
  type ClaudeRecordRuntime,
  createClaudeRecordRuntime,
  moveOwedCards,
} from "../src/claude-record-delivery"
import { noteClearedSession, noteLeftSession, sessionHandoffFile } from "../src/session-identity"
import { agentMailTo } from "./agent-mail"
import { useScratchState } from "./channel-session-harness"
import { agentMail, type NativeRun, startNative, wordsOf } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { claudeProcess, ELSEWHERE, type Machine, SESSION } from "./stopped-session"

isolatePaneEnvironment()

const OTHER = "77777777-7777-4777-8777-777777777777"
const CARDS = Array.from({ length: 10 }, (_, index) => `card-${index}`)
const SAVED = CARDS.slice(0, 2)
const TIMES_FASTER = 10

async function shownIn(machine: Machine, session: string): Promise<readonly string[]> {
  return (await machine.texts(session)).flatMap((text) =>
    [...CARDS, "newer"].filter((name) => text.includes(wordsOf(name))),
  )
}

const savedIn = async (machine: Machine, session: string): Promise<readonly string[]> =>
  (await machine.owed(session)).map(({ identity }) => identity.eventId ?? "")

async function tenCards(options: Parameters<typeof startNative>[0] = {}) {
  const run = await startNative(options)
  run.process.harness("took it and lost its row")
  const words = CARDS.map((name, index) =>
    run.envoy.library.give(`m-${index}`, agentMail(name)).catch(() => "refused"),
  )
  expect(await Promise.all(words.slice(0, 2))).toEqual(["handled", "handled"])
  expect(await savedIn(run.machine, SESSION)).toEqual(SAVED)
  return { ...run, words }
}

async function opens(
  { envoy, process }: NativeRun,
  session: string,
  move: () => Promise<void>,
): Promise<void> {
  const before = envoy.libraries.length
  await move()
  await until(`the path of ${session} to open`, () => envoy.libraries.length > before)
  process.harness("writes its row")
  process.startTurn()
}

const clears = (run: NativeRun): Promise<void> =>
  opens(run, ELSEWHERE, () => run.process.change(ELSEWHERE, "clear"))
const resumes = (run: NativeRun, session: string): Promise<void> =>
  opens(run, session, () => run.process.change(session, "resume"))

const givesNewer = ({ envoy }: NativeRun, session: string): Promise<unknown> =>
  envoy.library.give("m-newer", agentMailTo(legacyAgentSubject(session), "newer"))

test("a /clear takes the saved cards into the new session, which shows each once before newer mail, and the old one shows none of them again", async () => {
  const run = await tenCards()
  const { envoy, machine } = run
  await clears(run)
  expect(await givesNewer(run, ELSEWHERE)).toBe("handled")
  expect(await shownIn(machine, ELSEWHERE)).toEqual([...SAVED, "newer"])
  expect(await savedIn(machine, SESSION)).toEqual([])
  expect(await savedIn(machine, ELSEWHERE)).toEqual([])
  for (const word of await Promise.all(run.words.slice(2))) expect(word).not.toBe("handled")

  await resumes(run, SESSION)
  expect(await envoy.library.give("m-2", agentMail("card-2"))).toBe("handled")
  expect(await shownIn(machine, SESSION)).toEqual(["card-2"])
})

test("a process that starts in the new session, after the one before died in the /clear, takes the saved cards along", async () => {
  const { machine, process: died } = await tenCards()
  const handoff = sessionHandoffFile(machine.stateDirectory, process.pid)
  await noteClearedSession(machine.stateDirectory, handoff, ELSEWHERE)
  await died.kill()
  await claudeProcess(machine, { startsAs: ELSEWHERE, reads: ELSEWHERE })
  await until("the saved cards", async () => {
    return (await shownIn(machine, ELSEWHERE)).length === SAVED.length
  })
  expect(await shownIn(machine, ELSEWHERE)).toEqual(SAVED)
  expect(await savedIn(machine, SESSION)).toEqual([])
})

test("a /resume of a session that an old note names as the next one leaves the saved cards where they are", async () => {
  const run = await tenCards()
  const { machine, process } = run
  await noteLeftSession(machine.stateDirectory, ELSEWHERE, SESSION)
  await opens(run, ELSEWHERE, async () => {
    process.session.observe({ kind: "session-end", reason: "resume" })
    await process.leave()
  })
  expect(await givesNewer(run, ELSEWHERE)).toBe("handled")
  expect(await shownIn(machine, ELSEWHERE)).toEqual(["newer"])
  expect(await savedIn(machine, SESSION)).toEqual(SAVED)
})

test("a /resume leaves the saved cards with their session, which shows them when it comes back", async () => {
  const run = await tenCards()
  const { machine } = run
  await resumes(run, ELSEWHERE)
  expect(await givesNewer(run, ELSEWHERE)).toBe("handled")
  expect(await shownIn(machine, ELSEWHERE)).toEqual(["newer"])
  expect(await savedIn(machine, SESSION)).toEqual(SAVED)

  await resumes(run, SESSION)
  await until("the saved cards", async () => {
    return (await shownIn(machine, SESSION)).length === SAVED.length
  })
  expect(await shownIn(machine, SESSION)).toEqual(SAVED)
})

test.each([
  ["back to the cleared session", SESSION, SAVED],
  ["into a third one", OTHER, []],
] as const)(
  "a /resume %s before the new session's records opened leaves the saved cards with the cleared session",
  async (_, next, shown) => {
    const run = await tenCards()
    const { machine, process } = run
    await writeFile(machine.transcript(OTHER), "")
    process.refuseOpeningOf(ELSEWHERE)
    await process.change(ELSEWHERE, "clear")
    await resumes(run, next)
    expect(await givesNewer(run, next)).toBe("handled")
    expect(await shownIn(machine, next)).toEqual([...shown, "newer"])
    expect(await shownIn(machine, ELSEWHERE)).toEqual([])
    expect(await savedIn(machine, SESSION)).toEqual(next === SESSION ? [] : SAVED)
  },
)

test("an old record that no longer answers holds up the new session's mail for some seconds only", async () => {
  const envoy = new StandInEnvoy()
  envoy.clock = {
    now: systemClock.now,
    setTimer: (ms, run) => systemClock.setTimer(ms / TIMES_FASTER, run),
  }
  const run = await tenCards({ envoy })
  const { machine, process } = run
  const comesBack = process.refuses("reads")
  await clears(run)
  expect(await givesNewer(run, ELSEWHERE)).toBe("handled")
  expect(await shownIn(machine, ELSEWHERE)).toEqual(["newer"])

  comesBack()
  await until("the saved cards", async () => (await shownIn(machine, ELSEWHERE)).length === 3)
  expect(await shownIn(machine, ELSEWHERE)).toEqual(["newer", ...SAVED])
})

const scratch = useScratchState()
const ends: (() => Promise<unknown>)[] = []
afterEach(async () => {
  for (const end of ends.splice(0).reverse()) await end()
})

const bindingOf = (sessionId: string) => ({ sessionId, journalId: sessionId })
const recordsOf = (configDir: string, sessionId: string): ClaudeHostRecords =>
  createClaudeHostRecords({ binding: bindingOf(sessionId), configDir })

async function owedBy(directory: string, sessionId: string): Promise<readonly string[]> {
  const read = await recordsOf(directory, sessionId).read(bindingOf(sessionId))
  return read.kind === "found" ? read.value.owed.map(({ identity }) => identity.eventId ?? "") : []
}

const runtimeOn = (
  directory: string,
  sessionId: string,
  kill?: (batch: readonly HostRecord[]) => void,
) => {
  const records = recordsOf(directory, sessionId)
  const runtime = createClaudeRecordRuntime({
    binding: bindingOf(sessionId),
    storeRetryMs: 1,
    records: {
      ...records,
      async append(address, batch) {
        kill?.(batch)
        return await records.append(address, batch)
      },
    },
  })
  ends.push(() => runtime.close())
  return runtime
}

async function saveCards(runtime: ClaudeRecordRuntime): Promise<void> {
  const subject = legacyAgentSubject(SESSION)
  await runtime.append(
    SAVED.map((eventId) => {
      const wordsDigest = digestOfWords(JSON.stringify([null, eventId]))
      const identity = { sessionId: SESSION, source: "agent", sender: "sender", wordsDigest, eventId }
      return runtime.record("owed", { identity, debt: { kind: "card", subject, raw: eventId } })
    }),
  )
}

test("a kill in the middle of the move leaves the cards in both records and never in none", async () => {
  const directory = scratch()
  await saveCards(runtimeOn(directory, SESSION))
  const killed = (): never => {
    throw new Error("the process was killed")
  }

  const beforeNew = moveOwedCards(runtimeOn(directory, SESSION), runtimeOn(directory, ELSEWHERE, killed))
  await expect(beforeNew).rejects.toThrow("killed")
  expect(await owedBy(directory, SESSION)).toEqual(SAVED)
  expect(await owedBy(directory, ELSEWHERE)).toEqual([])

  const beforeOld = moveOwedCards(runtimeOn(directory, SESSION, killed), runtimeOn(directory, ELSEWHERE))
  await expect(beforeOld).rejects.toThrow("killed")
  expect(await owedBy(directory, SESSION)).toEqual(SAVED)
  expect(await owedBy(directory, ELSEWHERE)).toEqual(SAVED)

  await moveOwedCards(runtimeOn(directory, SESSION), runtimeOn(directory, ELSEWHERE))
  expect(await owedBy(directory, SESSION)).toEqual([])
  expect(await owedBy(directory, ELSEWHERE)).toEqual(SAVED)
})
