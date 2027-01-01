import { beforeEach, expect, test } from "bun:test"
import { readdir, readFile } from "node:fs/promises"
import { join } from "node:path"
import { Timeline } from "@legion/envoy-client/test/timeline"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import { recordingClient } from "./channel-session-harness"
import { type NativeRun, startSession, tool, wordsOf } from "./native-session"
import { isolatePaneEnvironment } from "./pane-environment"
import { StandInEnvoy } from "./stand-in-envoy"
import { claudeProcess, ELSEWHERE, Machine, SESSION } from "./stopped-session"
import { ROLE, WatchedService } from "./watched-service"

isolatePaneEnvironment()
beforeEach(() => useRowGuard(170_000))

const HOLD_MS = 300_000
const LONGEST_MS = 3_700_000

async function roleFiles(machine: Machine): Promise<Record<string, string>> {
  const directory = join(machine.stateDirectory, "roles")
  const names = await readdir(directory).catch(() => [])
  const files = await Promise.all(
    names.map(async (name) => [name, await readFile(join(directory, name), "utf8")] as const),
  )
  return Object.fromEntries(files)
}

test.each([
  { order: "control: the process lives through the clear", dies: false, mustHold: true },
  { order: "control: the process dies and serves the same session again", dies: true, startsAs: SESSION, handoff: SESSION, mustHold: true },
  { order: "the next process starts as the new session", dies: true, startsAs: ELSEWHERE, handoff: ELSEWHERE },
  { order: "the next process starts as the old session and reads the new one", dies: true, startsAs: SESSION, handoff: ELSEWHERE },
  { order: "the next process starts as the new session, whose agent asks for the role", dies: true, startsAs: ELSEWHERE, handoff: ELSEWHERE, asks: true },
])("a role and its mail where a /clear meets a death: $order", async (row) => {
  const clock = new Timeline(Date.now(), 12)
  const service = new WatchedService(clock)
  const envoy = new StandInEnvoy("native", { service, clock })
  const machine = await new Machine().create()
  const step = async (ms: number): Promise<void> => {
    await clock.runUntil(clock.now() + ms)
    await Bun.sleep(15)
  }
  const reach = async (what: string, condition: () => boolean | Promise<boolean>): Promise<void> =>
    until(what, async () => {
      await step(20)
      return await condition()
    })
  const during = async <T>(work: Promise<T>): Promise<T | string> => {
    let end: { readonly value: T | string } | undefined
    work.then(
      (value) => {
        end = { value }
      },
      (error: unknown) => {
        end = { value: String(error) }
      },
    )
    await until("the tool to answer", async () => {
      await step(200)
      return end !== undefined
    })
    return end?.value ?? "no answer"
  }

  const first = await startSession({ envoy, machine, client: recordingClient([]) })
  const processOf = (session: string): string =>
    envoy.libraries.findLast(({ options }) => options.session === session)?.options.process ?? ""
  await reach("the session to be alive at Envoy", () => service.isLive(SESSION, processOf(SESSION)))
  const old = processOf(SESSION)
  await during(tool(first, "envoy_role_set", { role: ROLE }))
  expect(service.holder).toBe(SESSION)
  service.mail("before")
  await reach("the old session to handle the role's mail", () => service.waiting() === 0)
  const written = await roleFiles(machine)
  expect(Object.keys(written)).toContain(`${SESSION}.json`)

  const at = row.startsAs === SESSION && row.handoff === SESSION ? SESSION : ELSEWHERE
  const requests = envoy.requests.length
  const startedAt = clock.now()
  let run: NativeRun = first
  if (row.dies) {
    service.isSilentTo = () => true
    await first.process.kill()
    await step(2_000)
    service.isSilentTo = () => false
    expect(service.isLive(SESSION, old)).toBe(true)
    expect(service.holder).toBe(SESSION)
    expect(await roleFiles(machine)).toEqual(written)
    service.mail("while-nobody")
    const { startsAs, handoff } = row
    const process = await claudeProcess("a terminal", machine, {
      native: envoy.options,
      client: recordingClient([]),
      heartbeatMs: 200,
      ...(startsAs === undefined ? {} : { startsAs }),
      ...(handoff === undefined ? {} : { handoff }),
    })
    run = { envoy, machine, process }
  } else {
    await first.process.change(ELSEWHERE, "clear")
    service.mail("while-nobody")
  }
  const { process } = run
  await reach("the session to be the one on the screen", () => process.identity.id === at)
  const pastMs = (): number => clock.now() - startedAt
  const opened = envoy.libraries.length
  await reach("the session on the screen to be alive at Envoy", () => {
    const serves = processOf(at)
    return serves !== (at === SESSION ? old : "") && service.isLive(at, serves)
  })

  const told = async (): Promise<readonly string[]> =>
    (await machine.texts(at)).filter((text) => text.includes("reviewer") && !text.includes(wordsOf("while-nobody")))
  const holds = (): boolean => service.holder === at && process.session.role() === "held"
  const answers: object[] = []
  let heldAtMs: number | undefined
  let toldAtMs: number | undefined
  let asksAt = 0
  while (pastMs() < LONGEST_MS) {
    if (heldAtMs === undefined && holds()) heldAtMs = pastMs()
    if (toldAtMs === undefined && (await told()).length > 0) toldAtMs = pastMs()
    if (heldAtMs !== undefined) break
    if (row.asks === true && pastMs() >= asksAt) {
      const askedAtMs = pastMs()
      const answer = await during(tool(run, "envoy_role_set", { role: ROLE }))
      answers.push({ askedAtMs, answer: JSON.stringify(answer).slice(0, 260) })
      asksAt = pastMs() + 30_000
      continue
    }
    await step(pastMs() < 30_000 ? 500 : pastMs() < 400_000 ? 5_000 : 30_000)
  }
  service.mail("after")
  for (let i = 0; i < 40; i += 1) await step(500)

  const shown = async (session: string): Promise<number[]> =>
    Promise.all(["before", "while-nobody", "after"].map((name) => machine.shown(wordsOf(name), session)))
  const named = envoy.requests.slice(requests)
  const result = {
    order: row.order,
    heldAtMs,
    toldAtMs,
    told: (await told()).map((text) => text.slice(0, 300)),
    holder: service.holder === SESSION ? "the old session" : service.holder === ELSEWHERE ? "the new session" : service.holder,
    roleByTheSession: process.session.role(),
    waiting: service.waiting(),
    shownInTheOld: await shown(SESSION),
    shownInTheNew: await shown(ELSEWHERE),
    namesTheOldAsReplaced: JSON.stringify(named).includes(SESSION),
    roleFiles: Object.keys(await roleFiles(machine)),
    claims: service.asked.filter(({ verb, at: when }) => verb === "claim" && when >= startedAt).map(({ text, said, at: when }) => ({ text, atMs: when - startedAt, said: said?.slice(0, 160) })).slice(0, 12),
    answers: [...answers.slice(0, 2), ...answers.slice(-2)],
    asked: answers.length,
    opened,
    libraries: envoy.libraries.map(({ options }) => (options.session === SESSION ? "old" : "new")),
  }
  console.log(`clear-death ${JSON.stringify(result)}`)

  if (row.mustHold === true) expect(heldAtMs).toBeDefined()
  const settledAtMs = Math.min(heldAtMs ?? Number.POSITIVE_INFINITY, toldAtMs ?? Number.POSITIVE_INFINITY)
  expect(settledAtMs).toBeLessThan(HOLD_MS + 60_000)
  const both = (await shown(SESSION))
  const next = await shown(ELSEWHERE)
  expect(both.map((count, i) => count + (next[i] ?? 0))).toEqual([1, 1, 1])
  if (at === ELSEWHERE) expect(result.namesTheOldAsReplaced).toBe(true)
}, 180_000)
