import { expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { legacyAgentSubject } from "@legion/contracts"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { wordsOf } from "./agent-mail"
import {
  cardTo,
  give,
  moveToRelay,
  NATIVE,
  type NativeRun,
  runNext,
  THREAD,
  writeRow,
} from "./codex-native-session"
import { codexConversations, hookContextRow, turnStarted } from "./codex-record-fixture"

const open = codexConversations()

const CARD = "card-1"
const raw = cardTo(THREAD, CARD)

const sendOnRelay = (run: NativeRun) =>
  run.send({ subject: legacyAgentSubject(THREAD), payload: raw })

test("a card that waits for the hook when the path moves goes back, and shows once on the relay", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { native: NATIVE })
  const given = give(run, THREAD, "m-1", raw)
  await run.until("the card to wait for the hook", () => run.waiting() === 1)
  await moveToRelay(run)
  expect(await given.word()).toBe("not-now")
  expect(run.waiting()).toBe(0)

  const sent = sendOnRelay(run)
  const context = await run.postToolUse()
  expect(context.split(wordsOf(CARD))).toHaveLength(2)
  journal.append(hookContextRow(context))
  await run.until("the relay's answer", () => sent.answers().includes("done"))
  expect(run.waiting()).toBe(0)
  expect(run.queuedRuns()).toBe(0)
})

test("a card that Codex's queue holds when the path moves is not given to Codex again", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const given = give(run, THREAD, "m-1", raw)
  const queued = await run.nextRun()
  queued.end()
  await moveToRelay(run)
  expect(await given.word()).toBe("not-now")

  const sent = sendOnRelay(run)
  writeRow(journal, queued)
  await run.until("the relay's answer", () => sent.answers().includes("done"))
  expect(run.queuedRuns()).toBe(1)
})

test("a card that Codex's queue holds at a kill is not given to Codex again by the next start", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  give(run, THREAD, "m-1", raw)
  const queued = await run.nextRun()
  queued.end()
  await run.kill()

  await run.start(journal, { native: NATIVE })
  const again = give(run, THREAD, "m-1", raw)
  writeRow(journal, queued)
  expect(await again.word()).toBe("handled")
  expect(run.queuedRuns()).toBe(1)
})

test("a card that waits for the hook at a kill shows once after the next start", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { native: NATIVE })
  give(run, THREAD, "m-1", raw)
  await run.until("the card to wait for the hook", () => run.waiting() === 1)
  await run.kill()

  await run.start(journal, { native: NATIVE })
  const again = give(run, THREAD, "m-1", raw)
  const context = await run.postToolUse()
  expect(context.split(wordsOf(CARD))).toHaveLength(2)
  expect(context).not.toContain(MAY_BE_A_REPEAT)
  journal.append(hookContextRow(context))
  expect(await again.word()).toBe("handled")
  expect(run.waiting()).toBe(0)
  expect(run.queuedRuns()).toBe(0)
})

test("after its record is lost, a card whose line stands in the rollout does not show again", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const given = give(run, THREAD, "m-1", raw)
  await runNext(run, journal)
  expect(await given.word()).toBe("handled")
  await run.kill()
  rmSync(codexHostRecordsFile(run.state, THREAD))

  await run.start(journal, { native: NATIVE })
  expect(await give(run, THREAD, "m-1", raw).word()).toBe("handled-before")
  expect(run.queuedRuns()).toBe(1)
})
