import { expect, test } from "bun:test"
import { existsSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { SHUTDOWN_SETTLE_MS } from "@legion/envoy-client/envoy-settings"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { codexConversations, type RelayedFrame } from "./codex-record-fixture"

const openConversation = codexConversations()
const ROW_MS = 20_000
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const ISSUE = "notifications.dispatch.issue.CORE-2"
const TOPIC = `${ISSUE}.>`
const FORMS = [ISSUE, TOPIC]
const EVENT = "dispatch-7"
const TEAM = "notifications.team.deploys"
const OTHER_TEAM = "notifications.team.reviews"
const ALICE = { kind: "user", id: "alice" }
const STOP_SLOWED = 10

const removal = (): RelayedFrame => ({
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
      created_at: new Date().toISOString(),
      actor: ALICE,
      payload: { session_id: THREAD, by: ALICE, topics: [TOPIC] },
    }),
  }),
})

const forms = (topics: readonly string[] = []): readonly string[] =>
  FORMS.filter((topic) => topics.includes(topic))

const isAsked = async (run: ReturnType<typeof openConversation>): Promise<boolean> => {
  const library = await run.libraryOf()
  const asked = [...(library?.startChanges ?? []), ...(library?.changes ?? [])]
  return FORMS.every((form) => asked.some(({ kind, topic }) => kind === "unfollow" && topic === form))
}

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
      await run.giveList(FORMS)
      expect(forms(await run.listed())).toEqual(FORMS)
      run.send(removal())
    }
    await run.until("the unfollow of both forms", () => isAsked(run))
    expect(run.unsubscribeReports).toEqual([])
    await run.saveList()
    await run.until("the report", () => run.unsubscribeReports.length > 0)

    await run.kill()
    await run.start(journal)
    expect(forms(await run.listed())).toEqual([])
    expect(new Set(run.unsubscribeReports)).toEqual(new Set([EVENT]))
  },
)

async function cutOff() {
  useRowGuard(ROW_MS)
  const run = openConversation(THREAD, { follows: FORMS })
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.giveList(FORMS)
  run.send(removal())
  await run.until("the unfollow of both forms", () => isAsked(run))
  return { run, journal }
}

test("an unsubscribe that a kill cuts off before Envoy's answer brings the topic back at no later start", async () => {
  const { run, journal } = await cutOff()
  await run.kill()
  expect(run.unsubscribeReports).toEqual([])

  await run.start(journal)
  expect(forms(await run.listed())).toEqual([])
  await run.saveList()
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  await run.kill()

  await run.start(journal)
  expect(forms(await run.listed())).toEqual([])
})

test("an unsubscribe that a kill cuts off leaves a follow made since, also at Envoy", async () => {
  const { run, journal } = await cutOff()
  await run.callTool("envoy_subscribe", { topics: [TOPIC] })
  await run.kill()

  await run.start(journal)
  await run.until("the report", () => run.unsubscribeReports.length > 0)
  expect(forms(await run.listed())).toEqual(FORMS)
})

function followSaveHeldUntilTheStop(directory: string, topic: string) {
  const reached = join(directory, "save-held-until-the-stop")
  const preload = join(directory, "hold-a-save-until-the-stop.ts")
  writeFileSync(
    preload,
    `import { writeFileSync } from "node:fs"
import { open } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
const stopping = Promise.withResolvers()
const arm = globalThis.setTimeout
let slower = 1
const stops = () => {
  slower = ${STOP_SLOWED}
  stopping.resolve()
}
process.stdin.once("end", stops)
globalThis.setTimeout = Object.assign(
  (run, ms, ...rest) => arm(run, ms > ${SHUTDOWN_SETTLE_MS} ? ms * slower : ms, ...rest),
  arm,
)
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
  await run.callTool("envoy_whoami", {})
  run.callTool("envoy_subscribe", { topics: [TEAM] }).catch(() => undefined)
  await run.until("the save of the first follow", save.isReached)
  run.callTool("envoy_subscribe", { topics: [OTHER_TEAM] }).catch(() => undefined)
  await run.callTool("envoy_whoami", {})
  await run.end()

  await run.start(journal)
  const { libraries } = await run.native.look()
  expect(libraries.at(-1)?.startChanges.map(({ topic, kind }) => [topic, kind])).toEqual([
    [TEAM, "follow"],
    [OTHER_TEAM, "follow"],
  ])
})
