import { beforeEach, expect, test } from "bun:test"
import { readFileSync, rmSync } from "node:fs"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { agentMailTo, wordsOf } from "./agent-mail"
import {
  cardTo,
  give,
  moveToNative,
  moveToRelay,
  NATIVE,
  NATIVE_ROW_MS,
  type NativeRun,
  NEXT,
  runNext,
  SEND,
  startWithTurn,
  THREAD,
  writeRow,
} from "./codex-native-session"
import {
  codexConversations,
  hookContextRow,
  turnEnded,
  turnStarted,
  turnStartedBy,
} from "./codex-record-fixture"
import { ROLE } from "./watched-service"

const open = codexConversations()
beforeEach(() => useRowGuard(NATIVE_ROW_MS))

const CARD = "card-1"
const raw = cardTo(THREAD, CARD)
const WORDS = "Ship it."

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

test("a card that Codex's queue holds when the path moves is taken out of it, and shows once on the relay", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const given = give(run, THREAD, "m-1", raw)
  const queued = await run.nextRun()
  queued.end()
  await moveToRelay(run)
  expect(await given.word()).toBe("not-now")
  expect(queued.waits()).toBe(false)

  const sent = sendOnRelay(run)
  const shown = await runNext(run, journal)
  expect(shown.message).toContain(wordsOf(CARD))
  expect(shown.message).not.toContain(MAY_BE_A_REPEAT)
  await run.until("the relay's answer", () => sent.answers().includes("done"))
  expect(run.queuedRuns()).toBe(2)
})

// SLOW(>=2s): the plugin gives Codex four real seconds to take a message out of its queue
test("a card that Codex's queue lets go only after the plugin stopped waiting goes back to Envoy, and shows", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const given = give(run, THREAD, "m-1", raw)
  const queued = await run.nextRun()
  queued.end()
  const letAnswer = run.holdQueueRemovals()
  await moveToRelay(run)
  await run.until("the plugin to stop waiting for Codex", () =>
    readFileSync(codexHostRecordsFile(run.state, THREAD), "utf8").includes('"hand-over"'),
  )
  letAnswer()
  expect(await given.word()).toBe("not-now")

  const sent = sendOnRelay(run)
  const shown = await runNext(run, journal)
  expect(shown.message).toContain(wordsOf(CARD))
  await run.until("the relay's answer", () => sent.answers().includes("done"))
  expect(run.queuedRuns()).toBe(2)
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

test("a side question that the relay has asked when the path moves is asked once and answered once", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: { ...NATIVE, path: "legacy" } })
  const question = run.person(SEND, "which file?", { mode: "btw", issuedAt: Date.now() })
  const letAnswer = run.holdSideQuestions()
  run.send(question)
  await run.until("the relay to ask", () => run.sideQuestions() === 1)
  await moveToNative(run)

  const given = give(run, THREAD, "m-1", question.payload)
  const behind = give(run, THREAD, "m-2", cardTo(THREAD, "card-behind"))
  const queued = await runNext(run, journal)
  expect(queued.message).toContain(wordsOf("card-behind"))
  expect(await behind.word()).toBe("handled")
  expect(run.dispatch.replies).toEqual([])
  letAnswer()
  expect(await given.word()).toBe("handled")
  await run.until("the answer to reach Dispatch", () => run.dispatch.replies.length > 0)
  expect(run.dispatch.replies).toHaveLength(1)
  expect(run.sideQuestions()).toBe(1)
  expect(run.queuedRuns()).toBe(1)
})

test("a side question that the native path has asked when the path goes back is asked once and answered once", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const question = run.person(SEND, "which file?", { mode: "btw", issuedAt: Date.now() })
  const letAnswer = run.holdSideQuestions()
  give(run, THREAD, "m-1", question.payload)
  await run.until("the native path to ask", () => run.sideQuestions() === 1)
  await moveToRelay(run)

  const sent = run.send(question)
  run.send({ subject: legacyAgentSubject(THREAD), payload: cardTo(THREAD, "card-behind") })
  const queued = await runNext(run, journal)
  expect(queued.message).toContain(wordsOf("card-behind"))
  expect(run.dispatch.replies).toEqual([])
  letAnswer()
  await run.until("the relay's answer", () => sent.answers().includes("done"))
  await run.until("the answer to reach Dispatch", () => run.dispatch.replies.length > 0)
  expect(run.dispatch.replies).toHaveLength(1)
  expect(run.sideQuestions()).toBe(1)
})

test("a card that Codex's queue holds since a kill shows after a /new as a possible repeat", async () => {
  const { run, journal } = await startWithTurn(open(THREAD, { signsIn: true }))
  const card = agentMailTo(`notifications.role.${ROLE}`, CARD)
  give(run, THREAD, "m-1", card)
  const held = await run.nextRun()
  held.end()
  await run.kill()

  await run.start(journal, { native: NATIVE })
  await run.callTool("envoy_whoami", {})
  const next = run.rollout({ thread: NEXT, made: 2 })
  next.append(turnStartedBy("user"), turnEnded)
  await run.record(next)
  await run.until("the next session's path to open", () => run.native.hasOpened(NEXT))
  const given = give(run, NEXT, "m-1", card)
  const shown = await runNext(run, next)
  expect(shown.thread).toBe(NEXT)
  expect(shown.message).toContain(wordsOf(CARD))
  expect(shown.message).toContain(MAY_BE_A_REPEAT)
  expect(await given.word()).toBe("handled")
})

test.each([
  { what: "a card", mail: () => raw, words: wordsOf(CARD) },
  {
    what: "a person's message",
    mail: (run: NativeRun) => run.person(SEND, WORDS).payload,
    words: WORDS,
  },
])("$what that waits for the hook at a kill shows once after the next start", async (row) => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { native: NATIVE })
  const mail = row.mail(run)
  give(run, THREAD, "m-1", mail)
  await run.until("the message to wait for the hook", () => run.waiting() === 1)
  const [left] = run.waitingEntries()
  await run.kill()

  await run.start(journal, { native: NATIVE })
  const again = give(run, THREAD, "m-1", mail)
  await run.until("the message to wait anew", () => {
    const [entry] = run.waitingEntries()
    return entry !== undefined && entry !== left
  })
  const context = await run.postToolUse()
  expect(context.split(row.words)).toHaveLength(2)
  expect(context).not.toContain(MAY_BE_A_REPEAT)
  journal.append(hookContextRow(context))
  expect(await again.word()).toBe("handled")
  expect(run.waiting()).toBe(0)
  expect(run.queuedRuns()).toBe(0)
})

test("a person's message whose hook ended without its note before a kill reaches the next hook after the next start", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { native: NATIVE })
  const mail = run.person(SEND, WORDS).payload
  give(run, THREAD, "m-1", mail)
  expect(await run.postToolUse()).toContain(WORDS)
  expect(run.waiting()).toBe(0)
  await run.kill()
  rmSync(join(codexInboxDirectory(run.state, THREAD), "finished"), { recursive: true })

  await run.start(journal, { native: NATIVE })
  const again = give(run, THREAD, "m-1", mail)
  const context = await run.postToolUse()
  expect(context.split(WORDS)).toHaveLength(2)
  expect(context.split(MAY_BE_A_REPEAT)).toHaveLength(2)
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
  expect(await give(run, THREAD, "m-1", raw).wordOrRun()).toBe("handled-before")
  expect(run.queuedRuns()).toBe(1)
})
