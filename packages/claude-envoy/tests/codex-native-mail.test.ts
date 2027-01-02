import { beforeEach, expect, test } from "bun:test"
import { rmSync } from "node:fs"
import { DELIVERY_CAPABILITIES, legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { addCardMarks } from "@legion/envoy-client/host/card-correlation"
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { wordsOf } from "./agent-mail"
import {
  cardTo,
  give,
  LAST,
  NATIVE,
  NATIVE_ROW_MS,
  runNext,
  SEND,
  THREAD,
  writeRow,
} from "./codex-native-session"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  turnInterrupted,
  turnStarted,
} from "./codex-record-fixture"
import { POD_SESSION } from "./codex-shared-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const open = codexConversations()
beforeEach(() => useRowGuard(NATIVE_ROW_MS))

test("a thread whose record file is gone hears that once", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const given = give(run, THREAD, "m-1", cardTo(THREAD, "card-1"))
  await runNext(run, journal)
  expect(await given.word()).toBe("handled")
  await run.kill()
  rmSync(codexHostRecordsFile(run.state, THREAD))

  await run.start(journal, { native: NATIVE })
  await run.until("the line to reach Codex", () => run.waiting() > 0)
  journal.append(turnStarted)
  expect(await run.postToolUse()).toContain("messages that it handled was lost")
  expect(run.queuedRuns()).toBe(1)
})

test.each([
  { of: "a pod's session", session: POD_SESSION, gone: "record file is", ends: [""] },
  {
    of: "a pod's session",
    session: POD_SESSION,
    gone: "record file and its lock are",
    ends: ["", ".lock"],
  },
  { of: "a thread", session: THREAD, gone: "record file and its lock are", ends: ["", ".lock"] },
])("$of whose $gone gone hears that at a gap of its mailbox", async ({ session, ends }) => {
  const pod = session === POD_SESSION ? { podSession: POD_SESSION } : {}
  const run = open(THREAD, { ...pod, signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  await run.kill()
  for (const end of ends) rmSync(`${codexHostRecordsFile(run.state, session)}${end}`)

  await run.start(journal, { native: NATIVE })
  expect(run.waiting()).toBe(0)
  await run.native.call("loseMail", session)
  await run.until("the line to reach Codex", () => run.waiting() > 0)
  journal.append(turnStarted)
  expect(await run.postToolUse()).toContain("messages that it handled was lost")
})

test.each([
  { what: "a first start", source: "startup", isKilled: false, knewList: false, isLost: false },
  {
    what: "a first start that is killed before the answer",
    source: "startup",
    isKilled: true,
    knewList: false,
    isLost: false,
  },
  {
    what: "a resumed thread without a record",
    source: "resume",
    isKilled: false,
    knewList: false,
    isLost: true,
  },
  {
    what: "a start whose list Envoy knew",
    source: "startup",
    isKilled: false,
    knewList: true,
    isLost: true,
  },
] as const)("$what in a pod says that the list was lost: $isLost", async (row) => {
  const { source, knewList, isLost } = row
  const run = open(THREAD, { podSession: POD_SESSION, signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE, source })
  await run.native.call("saveNews", POD_SESSION, { listWasAsked: true, knewList })
  if (row.isKilled) {
    await run.kill()
    await run.start(journal, { native: NATIVE, source: "resume" })
  }
  const answer = await run.native.call("wholeList", POD_SESSION)
  expect(answer).toEqual(isLost ? "not-known" : [])
  expect(run.waiting()).toBe(0)
  if (!isLost) return
  await run.native.call("saveNews", POD_SESSION, { followsGone: true })
  await run.until("the line to reach Codex", () => run.waiting() > 0)
  journal.append(turnStarted)
  expect(await run.postToolUse()).toContain("Its list was lost.")
})

test("a fork whose source showed a message with its marks hears of no lost record", async () => {
  const run = open(LAST, { signsIn: true })
  const source = run.rollout({ thread: THREAD, made: 1 })
  const card = renderInbound(cardTo(THREAD, "card-1"), THREAD, legacyAgentSubject(THREAD)).content
  const identity = identityFromCard({ sessionId: THREAD, journalId: THREAD }, card)
  if (identity === undefined) throw new Error("the source's card names no message")
  source.append(...inputRows(addCardMarks(card, identity, "the source's secret")))
  const fork = run.rollout({ made: 2, base: source.here(), forkedFrom: THREAD })
  await run.start(fork, { native: NATIVE })
  const given = give(run, LAST, "m-2", cardTo(LAST, "card-2"))
  await runNext(run, fork)
  expect(await given.word()).toBe("handled")
  expect(run.waiting()).toBe(0)
})

test("a card and a person's message of the native path show once each, also after a kill", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const mail = [
    ["m-1", cardTo(THREAD, "card-1")],
    ["m-2", run.person(SEND, "Ship it.").payload],
  ] as const
  for (const [id, raw] of mail) {
    const given = give(run, THREAD, id, raw)
    await runNext(run, journal)
    expect(await given.word()).toBe("handled")
    expect(await give(run, THREAD, id, raw).word()).toBe("handled-before")
  }
  const { libraries } = await run.native.look()
  expect(libraries.map(({ capabilities }) => capabilities)).toEqual([[...DELIVERY_CAPABILITIES]])
  await run.kill()

  await run.start(journal, { native: NATIVE })
  for (const [id, raw] of mail) {
    expect(await give(run, THREAD, id, raw).word()).toBe("handled-before")
  }
  expect(run.queuedRuns()).toBe(2)
  expect(run.dispatch.accepts).toEqual([`${SEND}#1`])
})

test.each([
  { what: "a command", body: "/compact", mode: "steer", answer: "command_outcome" },
  { what: "a side question", body: "which file?", mode: "btw", answer: "error" },
] as const)(
  "$what is answered once on the native path, also when Envoy repeats it",
  async (row) => {
    const run = open(THREAD, { signsIn: true })
    await run.start(run.rollout({ made: 1 }), { native: NATIVE })
    const raw = run.person(SEND, row.body, { mode: row.mode, issuedAt: Date.now() }).payload
    expect(await give(run, THREAD, "m-1", raw).wordOrRun()).toBe("handled")
    expect(await give(run, THREAD, "m-1", raw).wordOrRun()).toBe("handled-before")
    await run.until("the answer to reach Dispatch", () => run.dispatch.replies.length > 0)
    expect(run.dispatch.replies.map(({ body }) => Object.keys(body))).toEqual([
      expect.arrayContaining([row.answer]),
    ])
    expect(run.queuedRuns()).toBe(0)
  },
)

test("a person's message that Codex holds while its turn is interrupted is read once, and nobody hears of a Stop", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const raw = run.person(SEND, "Ship it.").payload
  const given = give(run, THREAD, "m-1", raw)
  const queued = await run.nextRun()
  journal.append(turnStarted, turnInterrupted)
  queued.end()
  writeRow(journal, queued)
  expect(await given.word()).toBe("handled")
  expect(await give(run, THREAD, "m-1", raw).word()).toBe("handled-before")
  expect(run.queuedRuns()).toBe(1)
  expect(run.dispatch.replies).toEqual([])
})

test("two cards that one hook context shows are answered each", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal, { native: NATIVE })
  const given = ["card-1", "card-2"].map((name) => give(run, THREAD, name, cardTo(THREAD, name)))
  await run.until("both cards to wait for the hook", () => run.waiting() === 2)
  const context = await run.postToolUse()
  for (const name of ["card-1", "card-2"]) expect(context).toContain(wordsOf(name))
  journal.append(hookContextRow(context))
  for (const card of given) expect(await card.word()).toBe("handled")
  expect(run.queuedRuns()).toBe(0)
})

test("sixteen messages that another session handled leave an idle agent room for a direct message, and start no turn", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const names = Array.from({ length: 16 }, (_, index) => `quiet-${index + 10}`)
  const item = { mail: { handled_elsewhere: "yes" } } as const
  const given = names.map((name) => give(run, THREAD, name, cardTo(THREAD, name), item))
  for (const quiet of given.slice(4)) expect(await quiet.word()).toBe("handled")
  await run.until("each of them to reach Codex", () => run.waiting() === names.length)
  expect(run.queuedRuns()).toBe(0)

  const direct = give(run, THREAD, "m-1", cardTo(THREAD, "card-1"))
  const queued = await runNext(run, journal)
  expect(await direct.word()).toBe("handled")
  expect(queued.message).toContain(wordsOf("card-1"))
  expect(queued.message).not.toContain("quiet-")
  journal.append(turnStarted)
  expect(await run.postToolUse()).toContain(wordsOf("quiet-10"))
  expect(run.queuedRuns()).toBe(1)
})

test("messages that another session handled show once each after a restart on the relay", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  const names = Array.from({ length: 8 }, (_, index) => `quiet-${index + 10}`)
  const item = { mail: { handled_elsewhere: "yes" } } as const
  const given = names.map((name) => give(run, THREAD, name, cardTo(THREAD, name), item))
  for (const quiet of given.slice(4)) expect(await quiet.word()).toBe("handled")
  await run.kill()

  await run.start(journal)
  journal.append(turnStarted)
  const texts: string[] = []
  const shown = (name: string): number => texts.join("\n").split(wordsOf(name)).length - 1
  await run.until("each saved message to reach the agent", async () => {
    if (run.waiting() > 0) texts.push(await run.postToolUse())
    return run.waiting() === 0 && names.slice(4).every((name) => shown(name) > 0)
  })
  expect(names.slice(4).map(shown)).toEqual([1, 1, 1, 1])
  expect(run.queuedRuns()).toBe(0)
})

test("a line of Envoy's own starts no turn, and the agent reads it at its next tool use", async () => {
  const run = open(THREAD, { signsIn: true })
  const journal = run.rollout({ made: 1 })
  await run.start(journal, { native: NATIVE })
  await run.native.call("takeOff", THREAD, ISSUE_MESSAGE_TOPIC)
  await run.until("the line to reach Codex", () => run.waiting() + run.queuedRuns() > 0)
  expect(run.queuedRuns()).toBe(0)
  const card = give(run, THREAD, "m-1", cardTo(THREAD, "card-1"))
  const queued = await runNext(run, journal)
  expect(await card.word()).toBe("handled")
  expect(queued.message).not.toContain(ISSUE_MESSAGE_TOPIC)

  journal.append(turnStarted)
  expect(await run.postToolUse()).toContain(ISSUE_MESSAGE_TOPIC)
  expect(run.queuedRuns()).toBe(1)
})
