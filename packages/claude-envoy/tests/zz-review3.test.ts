import { expect, test } from "bun:test"
import { chmodSync, readdirSync, rmSync } from "node:fs"
import { join } from "node:path"
import { span } from "@legion/test-fixtures/wait"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  toolCallRow,
  turnEnded,
  turnInterrupted,
  turnStarted,
} from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"
const PERSON = "019c0000-0000-7000-8000-000000000001"

for (const withNote of [true, false]) {
  test(`F1 a message whose hook output Codex dropped (note ${withNote}) stays with the older session at a /new outside a pod`, async () => {
    const run = open(THREAD)
    const first = run.rollout({ made: 1 })
    first.append(turnStarted, toolCallRow())
    await run.start(first)
    const sent = run.send(run.mail("evt-private", "private words for the first session"))
    const human = run.send(run.person(PERSON, "Private words of a person."))
    await run.until("both to wait", () => run.waiting() === 2)
    expect(await run.postToolUse()).toContain("private words for the first session")
    if (!withNote)
      rmSync(join(codexInboxDirectory(run.state, THREAD), "finished"), { recursive: true })
    first.append(turnInterrupted)
    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    await run.until("the next session to register", run.subscribed)
    await span(6_000, "a queue run to the wrong thread")
    const n = run.queuedRuns()
    const runs = []
    for (let i = 0; i < n; i += 1) {
      const one = await run.nextRun()
      runs.push({ thread: one.thread, message: one.message.slice(-60) })
      one.end()
    }
    console.log("F1", withNote, JSON.stringify(runs), sent.answers(), human.answers())
    expect(runs.filter(({ thread }) => thread === NEXT)).toEqual([])
  })
}

test("F1c a message that only waits (no hook took it) at Escape and /new outside a pod", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  first.append(turnStarted, toolCallRow())
  await run.start(first)
  const sent = run.send(run.mail("evt-private", "private words for the first session"))
  await run.until("it to wait", () => run.waiting() === 1)
  await run.record(run.rollout({ thread: NEXT, made: 2 }))
  await run.until("the next session to register", run.subscribed)
  await span(4_000, "a queue run to the wrong thread")
  const n = run.queuedRuns()
  const runs = []
  for (let i = 0; i < n; i += 1) {
    const one = await run.nextRun()
    runs.push({ thread: one.thread, message: one.message.slice(-60) })
    one.end()
  }
  console.log("F1c", JSON.stringify(runs), sent.answers())
  expect(runs.filter(({ thread }) => thread === NEXT)).toEqual([])
})

test("F2 a gap notice whose hook output Codex dropped is told again", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted, toolCallRow())
  run.reportGap({ stream_id: "stream-1", sequence: 101 })
  await run.start(journal)
  expect(await run.postToolUse()).toContain("messages may be missing")
  rmSync(join(codexInboxDirectory(run.state, THREAD), "finished"), { recursive: true })
  await span(3_000, "the note to be missed")
  journal.append(turnEnded)
  await span(6_000, "a second notice")
  console.log("F2", run.queuedRuns(), run.waiting(), run.confirmedGaps)
  expect(run.queuedRuns()).toBe(1)
  expect((await run.nextRun()).message).toContain("messages may be missing")
})

for (const broken of [false, true]) {
  test(`F4 two people's messages in one hook output, index ${broken ? "unreadable for a moment" : "readable"}`, async () => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    journal.append(turnStarted, toolCallRow())
    await run.start(journal)
    const one = run.send(run.person(PERSON, "Ship it."))
    const two = run.send(run.person("019c0000-0000-7000-8000-000000000002", "Tag it."))
    await run.until("both to wait", () => run.waiting() === 2)
    const context = await run.postToolUse()
    expect(context).toContain("Tag it.")
    const contexts = join(codexInboxDirectory(run.state, THREAD), "contexts")
    const files = readdirSync(contexts).map((name) => join(contexts, name))
    if (broken) for (const file of files) chmodSync(file, 0)
    journal.append(hookContextRow(context), turnEnded)
    await span(4_000, "a sweep")
    if (broken) for (const file of files) chmodSync(file, 0o600)
    await span(2_000, "another sweep")
    const n = run.queuedRuns()
    console.log("F4", broken, n, one.answers(), two.answers())
    expect(n).toBe(0)
  })
}
