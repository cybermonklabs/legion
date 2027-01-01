import { expect, test } from "bun:test"
import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { FOLLOW_CLOCK_ALLOWANCE_MS } from "@legion/envoy-client/host/follows"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { NATIVE } from "./codex-native-session"
import { codexConversations, type RelayedFrame } from "./codex-record-fixture"

const openConversation = codexConversations()
const ROW_MS = 20_000
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const ISSUE = "notifications.dispatch.issue.CORE-2"
const TOPIC = `${ISSUE}.>`
const FORMS = [ISSUE, TOPIC]
const RELEASE = "POST /v1/interests/unsubscribe"
const EVENT = "dispatch-7"
const TEAM = "notifications.team.deploys"
const OTHER_TEAM = "notifications.team.reviews"
const ALICE = { kind: "user", id: "alice" }

const removal = (askedAt = Date.now()): RelayedFrame => ({
  subject: legacyAgentSubject(THREAD),
  payload: JSON.stringify({
    event_id: EVENT,
    source: "dispatch",
    source_event_id: "7",
    topic: legacyAgentSubject(THREAD),
    dedupe_key: EVENT,
    issued_at: Date.now(),
    payload_summary: "CORE-2 subscription removed",
    trace_id: "trace-7",
    payload: JSON.stringify({
      issue_key: "CORE-2",
      type: "subscription.removed",
      created_at: new Date(askedAt).toISOString(),
      actor: ALICE,
      payload: { session_id: THREAD, by: ALICE, topics: [TOPIC] },
    }),
  }),
})

const forms = (topics: readonly string[] = []): readonly string[] =>
  FORMS.filter((topic) => topics.includes(topic))

test.each(["as a message", "in Dispatch's list at the start"] as const)(
  "an unsubscribe that comes %s ends the follow, is reported, and holds after a restart",
  async (how) => {
    useRowGuard(ROW_MS)
    const run = openConversation(THREAD, { follows: FORMS })
    const journal = run.rollout({ made: 1 })
    if (how !== "as a message") {
      const requested_at = new Date().toISOString()
      run.unsubscribes.push({ event_id: EVENT, topics: [TOPIC], requested_at })
    }
    await run.start(journal)
    if (how === "as a message") {
      expect(forms(run.registrations.at(-1)?.topics)).toEqual(FORMS)
      run.send(removal())
    }
    await run.until("the report", () => run.unsubscribeReports.length > 0)
    expect(run.releases).toContain(RELEASE)

    await run.kill()
    const before = run.registrations.length
    await run.start(journal)
    await run.until("the next registration", () => run.registrations.length > before)
    expect(forms(run.registrations.at(-1)?.topics)).toEqual([])
    expect(new Set(run.unsubscribeReports)).toEqual(new Set([EVENT]))
  },
)

test("a topic that one of two Codex programs on a thread left is not put back by the other", async () => {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.callTool("envoy_subscribe", { topics: [TEAM] })
  const beside = await run.startBeside(journal)
  await beside("envoy_subscribe", { topics: [OTHER_TEAM] })
  await run.until("both topics at the listener", () =>
    [TEAM, OTHER_TEAM].every((topic) => run.listed().includes(topic)),
  )
  const [first] = run.registrations
  await run.callTool("envoy_unsubscribe", { topics: [TEAM] })
  const before = run.registrations.length
  const later = () =>
    run.registrations.slice(before).filter(({ instance }) => instance !== first?.instance)
  await run.until("two registrations of the second program", () => later().length > 1)
  expect(later().at(-1)?.topics).not.toContain(TEAM)
})

// SLOW(>=2s): two real Codex programs start one after the other, and the second reads the saved list only at its own heartbeat
test("a removal from before one of two Codex programs on a thread was asked for the topic again, which reaches the other one first, ends it in neither", async () => {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD, { follows: FORMS })
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const beside = await run.startBeside(journal, { ENVOY_HEARTBEAT_MS: "800" })
  await beside("envoy_subscribe", { topics: [TOPIC] })
  beside.signal("SIGSTOP")
  run.send(removal(Date.now() - 2 * FOLLOW_CLOCK_ALLOWANCE_MS))
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  beside.signal("SIGCONT")
  const [first] = run.registrations
  const before = run.registrations.length
  const isOfFirst = ({ instance }: { readonly instance: string }) => instance === first?.instance
  const since = (isFirst: boolean) =>
    run.registrations.slice(before).filter((each) => isOfFirst(each) === isFirst)
  await run.until("two registrations of the second program", () => since(false).length > 1)
  const count = since(true).length
  await run.until("two more registrations of the first one", () => since(true).length > count + 1)
  expect([true, false].map((isFirst) => forms(since(isFirst).at(-1)?.topics))).toEqual([
    FORMS,
    FORMS,
  ])
  expect(run.releases).not.toContain(RELEASE)
})

async function cutOff() {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD, { follows: FORMS })
  const journal = run.rollout({ made: 1 })
  run.refuseReleases(true)
  await run.start(journal)
  run.send(removal())
  await run.until("the unsubscribe at the listener", () => run.releases.includes(RELEASE))
  return { run, journal }
}

test("an unsubscribe that a kill cuts off before the listener's answer brings the topic back at no later start", async () => {
  const { run, journal } = await cutOff()
  await run.kill()
  expect(run.unsubscribeReports).toEqual([])

  run.refuseReleases(false)
  for (const start of ["the next start", "the start after it"]) {
    const before = run.registrations.length
    await run.start(journal)
    await run.until("the report", () => run.unsubscribeReports.length > 0)
    await run.until("the registration", () => run.registrations.length > before)
    const since = run.registrations.slice(before)
    expect(forms(since.flatMap(({ topics }) => topics)), start).toEqual([])
    await run.kill()
  }
})

test("an unsubscribe that a kill cuts off leaves a follow made since, also at the listener", async () => {
  const { run, journal } = await cutOff()
  await run.callTool("envoy_subscribe", { topics: [TOPIC] })
  await run.kill()

  run.refuseReleases(false)
  const released = run.releases.length
  const before = run.registrations.length
  await run.start(journal)
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  await run.until("the registration", () => run.registrations.length > before)
  expect(run.releases.slice(released)).not.toContain(RELEASE)
  expect(forms(run.registrations.at(-1)?.topics)).toEqual(FORMS)
})

function followSavesHeldFromTheClaimOn(directory: string) {
  const save = join(directory, "held-save-")
  const preload = join(directory, "hold-follow-saves.ts")
  writeFileSync(
    preload,
    `import { existsSync, writeFileSync } from "node:fs"
import { open } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
const probe = await open(import.meta.path)
const handles = Object.getPrototypeOf(probe)
await probe.close()
const { write } = handles
let isHolding = false
let saves = 0
handles.write = async function (bytes, ...rest) {
  isHolding ||= Buffer.isBuffer(bytes) && bytes.includes('"kind":"removal"')
  if (isHolding && Buffer.isBuffer(bytes) && bytes.includes('"kind":"follow-change"')) {
    saves += 1
    const held = ${JSON.stringify(save)} + saves
    writeFileSync(held, "")
    while (!existsSync(held + ".through")) await delay(20)
  }
  return await write.call(this, bytes, ...rest)
}
`,
  )
  return {
    preload,
    isReached: (count: number) => existsSync(`${save}${count}`),
    letThrough: (count: number) => writeFileSync(`${save}${count}.through`, ""),
  }
}

function followSaveHeldUntilTheStop(directory: string, topic: string) {
  const reached = join(directory, "save-held-until-the-stop")
  const preload = join(directory, "hold-a-save-until-the-stop.ts")
  writeFileSync(
    preload,
    `import { writeFileSync } from "node:fs"
import { open } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
const stopping = Promise.withResolvers()
process.stdin.once("end", stopping.resolve)
const { fetch } = globalThis
globalThis.fetch = Object.assign((input, init) => {
  if (init?.method === "DELETE") stopping.resolve()
  return fetch(input, init)
}, fetch)
const probe = await open(import.meta.path)
const handles = Object.getPrototypeOf(probe)
await probe.close()
const { write } = handles
handles.write = async function (bytes, ...rest) {
  const isHeld =
    Buffer.isBuffer(bytes) &&
    /"kind":"(follow-change|native-session)"/.test(bytes.toString()) &&
    bytes.includes(${JSON.stringify(topic)})
  if (isHeld) {
    writeFileSync(${JSON.stringify(reached)}, "")
    await stopping.promise
    await delay(${2 * SHUTDOWN_SETTLE_MS})
  }
  return await write.call(this, bytes, ...rest)
}
`,
  )
  return { preload, isReached: () => existsSync(reached) }
}

test("a follow that waits behind a slow save as the server stops holds at the next start", async () => {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD)
  const journal = run.rollout({ made: 1 })
  const save = followSaveHeldUntilTheStop(run.root, TEAM)
  await run.start(journal, { preload: save.preload })
  run.callTool("envoy_subscribe", { topics: [TEAM] }).catch(() => undefined)
  await run.until("the save of the first follow", save.isReached)
  run.callTool("envoy_subscribe", { topics: [OTHER_TEAM] }).catch(() => undefined)
  await run.until(
    "a registration with the topic whose save waits",
    () => run.registrations.at(-1)?.topics.includes(OTHER_TEAM) === true,
  )
  await run.end()

  await run.start(journal)
  const topics = run.firstRegistration()?.topics ?? []
  expect([TEAM, OTHER_TEAM].filter((topic) => topics.includes(topic))).toEqual([TEAM, OTHER_TEAM])
})

test("a follow that waits behind a slow save as the server stops on the native path holds at the next start", async () => {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  const save = followSaveHeldUntilTheStop(run.root, TEAM)
  await run.start(journal, { native: NATIVE, preload: save.preload })
  await run.callTool("envoy_whoami", {})
  run.callTool("envoy_subscribe", { topics: [TEAM] }).catch(() => undefined)
  await run.until("the save of the first follow", save.isReached)
  run.callTool("envoy_subscribe", { topics: [OTHER_TEAM] }).catch(() => undefined)
  await run.callTool("envoy_whoami", {})
  await run.end()

  await run.start(journal, { native: NATIVE })
  const { libraries } = await run.native.look()
  expect(libraries.at(-1)?.startChanges.map(({ topic, kind }) => [topic, kind])).toEqual([
    [TEAM, "follow"],
    [OTHER_TEAM, "follow"],
  ])
})

test("a list of follows that waited behind the save of an unsubscribe does not bring the topic back after a kill", async () => {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD, { follows: FORMS })
  const journal = run.rollout({ made: 1 })
  const saves = followSavesHeldFromTheClaimOn(run.root)
  run.refuseReleases(true)
  await run.start(journal, { preload: saves.preload })
  run.send(removal())
  await run.until("the save of the claim", () => saves.isReached(1))
  run.callTool("envoy_subscribe", { topics: [TEAM] }).catch(() => undefined)
  await run.until(
    "a registration with the other topic",
    () => run.registrations.at(-1)?.topics.includes(TEAM) === true,
  )
  saves.letThrough(1)
  await run.until("the save of the list", () => saves.isReached(2))
  saves.letThrough(2)
  const isListSaved = () =>
    completeLines(readFileSync(codexHostRecordsFile(run.state, THREAD), "utf8")).some((line) => {
      const { kind, payload } = JSON.parse(line)
      return kind === "follow-change" && payload.added?.topics?.includes(TEAM)
    })
  await run.until("the list to be saved", isListSaved)
  await run.kill()

  run.refuseReleases(false)
  const before = run.registrations.length
  await run.start(journal)
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  const since = run.registrations.slice(before).flatMap(({ topics }) => topics)
  expect(since).toContain(TEAM)
  expect(forms(since)).toEqual([])
})
