import { Database } from "bun:sqlite"
import { expect, test } from "bun:test"
import {
  appendFileSync,
  existsSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs"
import { join } from "node:path"
import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { MOVED_BTW_REFUSAL, MOVED_COMMAND_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import { processRunning } from "@legion/test-fixtures/process-end"
import { span } from "@legion/test-fixtures/wait"
import { codexInboxDirectory, inboxContext, inboxDeliveries } from "../src/codex/codex-inbox"
import { QUEUE_RUN_MAX_MS } from "../src/codex/codex-run-claims"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { CODEX_COMMAND_REFUSAL } from "../src/codex/codex-user-turns"
import { codexPhaseNewsDirectory } from "../src/legion/codex-phase-news"
import {
  codexConversations,
  completedRow,
  hookContextRow,
  inputRows,
  NO_ANSWER,
  REFUSED,
  type RelayedFrame,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnInterrupted,
  turnLeftOpen,
  turnRunsAhead,
  turnStarted,
  typedRows,
  userRow,
} from "./codex-record-fixture"

const open = codexConversations()
type Run = ReturnType<typeof open>

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const FIRST_SEND = "019c0000-0000-7000-8000-000000000001"
const SECOND_SEND = "019c0000-0000-7000-8000-000000000002"
const THIRD_SEND = "019c0000-0000-7000-8000-000000000003"

const QUIET_MS = 1_000
const LOOKS_MS = 4_000
const REFUSED_SAVES_MS = 1_500
const NO_ANSWER_COMES = "an answer that must not come leaves no later fact to wait for"

test("a card is answered once its row is in the rollout, not when codex queue returns", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const sent = run.send(run.mail("evt-queued", "the build is green"))
  const queued = await run.nextRun()
  queued.end()
  await span(QUIET_MS, NO_ANSWER_COMES)
  expect(sent.answers()).not.toContain("done")

  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown card's answer", () => sent.answers().includes("done"))
})

test("a card is answered once Codex wrote it as hook context, not when the hook printed it", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal)
  const sent = run.send(run.mail("evt-hook", "the build is green"))
  const context = await run.postToolUse()
  await span(QUIET_MS, NO_ANSWER_COMES)
  expect(sent.answers()).not.toContain("done")

  journal.append(hookContextRow(context))
  await run.until("the shown card's answer", () => sent.answers().includes("done"))
})

test("cards that arrive during one turn go into one hook context, and one row answers them all", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal)
  const sent = ["first", "second", "third"].map((words) =>
    run.send(run.mail(`evt-${words}`, words)),
  )
  await run.until("every card waiting for the same hook", () => run.waiting() === sent.length)
  journal.append(hookContextRow(await run.postToolUse()))
  await run.until("the answer to each card", () =>
    sent.every((each) => each.answers().includes("done")),
  )
  expect(run.queuedRuns()).toBe(0)
})

interface Effects {
  readonly queued: number
  readonly told: readonly unknown[]
  readonly handled: number
}
const SHOWN_ONCE: Effects = { queued: 1, told: [], handled: 1 }
const REFUSED_ONCE: Effects = { queued: 0, told: ["refused"], handled: 1 }
const ANSWERED: readonly [string, (run: Run) => RelayedFrame, Effects][] = [
  ["a session's message", (run) => run.mail("evt-answered", "the build is green"), SHOWN_ONCE],
  ["a person's message", (run) => run.person(FIRST_SEND, "Ship it."), SHOWN_ONCE],
  ["a direct post", (run) => run.person(FIRST_SEND, "Ship it.", { post: true }), SHOWN_ONCE],
  ["a command", (run) => run.person(FIRST_SEND, "/compact"), REFUSED_ONCE],
]
test.each(ANSWERED)(
  "%s that was answered does nothing when it comes again, also after a restart",
  async (_, made, once) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const effects = (): Effects => ({
      queued: run.queuedRuns(),
      told: run.dispatch.replies.map(({ body }) => body["command_outcome"]),
      handled: run.completions().length,
    })
    const frame = { ...made(run), seq: 1, storedAt: new Date().toISOString() }
    const sent = run.send(frame)
    if (once.queued > 0) {
      const queued = await run.nextRun()
      queued.end()
      journal.append(...inputRows(queued.message, queued.clientId))
    }
    await run.until("the message's answer", () => sent.answers().includes("done"))
    expect(effects()).toEqual(once)

    expect(await run.relayOnce({ ...frame, delivered: 2 })).toBe("done")
    expect(effects()).toEqual(once)

    await run.kill()
    await run.start(journal)
    expect(await run.relayOnce({ ...frame, delivered: 3 })).toBe("done")
    expect(effects()).toEqual(once)
  },
)

const HELD: readonly [string, (run: Run) => RelayedFrame][] = [
  ["a session's message", (run) => run.mail("evt-held", "the build is green")],
  ["a person's message", (run) => run.person(FIRST_SEND, "Ship it.")],
  ["a direct post", (run) => run.person(FIRST_SEND, "Ship it.", { post: true })],
]
test.each(HELD)(
  "%s that waits in Codex's queue when its server ends is not given to Codex again by the next one, also during a turn",
  async (_, made) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const frame = { ...made(run), seq: 1, storedAt: new Date().toISOString() }
    const sent = run.send(frame)
    const queued = await run.nextRun()
    queued.end()
    await run.end()
    expect(sent.answers()).toContain("nak")

    await run.start(journal)
    const idle = run.send({ ...frame, delivered: 2 })
    await span(QUIET_MS, NO_ANSWER_COMES)
    expect(idle.answers()).not.toContain("done")
    expect(run.queuedRuns()).toBe(1)
    await run.end()

    journal.append(turnStarted)
    await run.start(journal)
    const busy = run.send({ ...frame, delivered: 3 })
    await span(QUIET_MS, NO_ANSWER_COMES)
    expect([run.queuedRuns(), run.waiting()]).toEqual([1, 0])

    journal.append(...inputRows(queued.message, queued.clientId))
    await run.until("the shown message's answer", () => busy.answers().includes("done"))
    expect(run.completions()).toHaveLength(1)
  },
)

test("a managed worker's card that waits in Codex's queue when its server is killed is not given to Codex again by the next one", async () => {
  const run = open(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  const env = { ...run.managedRole(journal), ...run.nativeQueue() }
  await run.start(journal, { env })
  const card = {
    ...run.mail("evt-queued", "the build is green"),
    seq: 1,
    storedAt: new Date().toISOString(),
  }
  run.send(card)
  const queued = await run.nextNativeRun()
  expect(queued.message).toContain("the build is green")
  await run.kill()

  await run.start(journal, { env })
  const repeat = run.send({ ...card, delivered: 2 })
  run.send(run.mail("evt-after", "after it"))
  expect((await run.nextNativeRun()).message).toContain("after it")
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown card's answer", () => repeat.answers().includes("done"))
})

test.each([
  ["had not reached Codex", false],
  ["had reached Codex", true],
] as const)(
  "a person's message to a managed worker whose server was killed before Codex answered the add shows once where the add %s",
  async (_, isStored) => {
    const run = open(THREAD, { managed: true })
    const journal = run.rollout({ made: 1 })
    const queue = run.nativeQueue()
    await run.start(journal, { env: { ...run.managedRole(journal), ...queue } })
    const message = run.person("019c0000-0000-7000-8000-000000000001", "Ship it.")
    const cut = run.cutNextAdd(isStored)
    run.send(message)
    await cut
    await run.kill()

    await run.start(journal, { env: { ...run.managedRole(journal, 2), ...queue } })
    const again = run.send(message)
    const shown = await run.nextNativeRun()
    expect(shown.message).toBe("Ship it.")
    run.send(run.person("019c0000-0000-7000-8000-000000000002", "Tag it."))
    expect((await run.nextNativeRun()).message).toBe("Tag it.")
    journal.append(...inputRows(shown.message, shown.clientId))
    writeFileSync(
      join(codexPhaseNewsDirectory(run.home, THREAD), `${shown.clientId}.consumed.json`),
      JSON.stringify({ threadId: THREAD, clientId: shown.clientId }),
      { mode: 0o600 },
    )
    await run.until("the answer of the shown message", () => again.answers().includes("done"))
  },
)

test.each([
  ["had not reached Codex", false],
  ["had reached Codex", true],
] as const)(
  "a person's message to a managed worker that goes on after Codex's queue closed without an answer to the add shows once where the add %s",
  async (_, isStored) => {
    const run = open(THREAD, { managed: true })
    const journal = run.rollout({ made: 1 })
    const queue = run.nativeQueue()
    await run.start(journal, { env: { ...run.managedRole(journal), ...queue } })
    const message = run.person("019c0000-0000-7000-8000-000000000001", "Ship it.")
    const cut = run.cutNextAdd(isStored, true)
    const first = run.send(message)
    await cut
    await run.until("the message to be given back", () => first.answers().includes("nak"))

    const again = run.send(message)
    const shown = await run.nextNativeRun()
    expect(shown.message).toBe("Ship it.")
    run.send(run.person("019c0000-0000-7000-8000-000000000002", "Tag it."))
    expect((await run.nextNativeRun()).message).toBe("Tag it.")
    journal.append(...inputRows(shown.message, shown.clientId))
    writeFileSync(
      join(codexPhaseNewsDirectory(run.home, THREAD), `${shown.clientId}.consumed.json`),
      JSON.stringify({ threadId: THREAD, clientId: shown.clientId }),
      { mode: 0o600 },
    )
    await run.until("the answer of the shown message", () => again.answers().includes("done"))
  },
)

test.each([
  {
    state: "whose turn a kill ended before its line",
    isTaken: true,
    turns: () => [turnLeftOpen(), turnStarted, turnEnded],
    again: true,
  },
  { state: "whose turn runs", isTaken: true, turns: () => [turnRunsAhead()], again: false },
  {
    state: "still in the queue",
    isTaken: false,
    turns: () => [turnLeftOpen(), turnStarted, turnEnded],
    again: false,
  },
])(
  "after a kill during a turn, a message $state is given to Codex again: $again",
  async ({ isTaken, turns, again }) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const frame = run.mail("evt-taken", "the build is green")
    run.send(frame)
    const queued = await run.nextRun()
    queued.end()
    if (isTaken) queued.take()
    journal.append(...turns())
    await run.kill()

    const readable = run.breakQueueReads()
    await run.start(journal, { preload: run.clockAhead() })
    const sent = run.send(frame)
    await span(LOOKS_MS, NO_ANSWER_COMES)
    expect({ runs: run.queuedRuns(), answers: sent.answers() }).toMatchObject({ runs: 1 })
    expect(sent.answers()).not.toContain("nak")

    readable()
    let shown = queued
    if (again) {
      shown = await run.nextRun()
      expect(shown.message).toBe(`${queued.message}\n${MAY_BE_A_REPEAT}`)
      shown.end()
    } else {
      await span(LOOKS_MS, NO_ANSWER_COMES)
      expect(run.queuedRuns()).toBe(1)
    }
    journal.append(...inputRows(shown.message, shown.clientId))
    await run.until("the shown message's answer", () => sent.answers().includes("done"))
    expect(run.completions()).toHaveLength(1)
  },
)

test.each([
  ["shows, is answered by that line, and Codex does not get it", true, "done"],
  ["has lost without a line, is given to Codex itself", false, "queued"],
] as const)(
  "after a kill, a Retry that finds the first attempt in Codex's queue, which Codex then %s",
  async (_, isShown, fate) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    run.send(run.person(FIRST_SEND, "Ship it."))
    const queued = await run.nextRun()
    queued.end()
    await run.kill()

    await run.start(journal, { preload: run.clockAhead() })
    const retry = run.relay(run.person(FIRST_SEND, "Ship it.", { attempt: 2 }))
    await span(QUIET_MS, NO_ANSWER_COMES)
    expect(run.queuedRuns()).toBe(1)
    queued.take()
    if (isShown) journal.append(...inputRows(queued.message, queued.clientId))
    expect(await retry).toBe(fate)
  },
)

test.each(["before", "after"] as const)(
  "a Retry shows where Codex lost the first attempt from its queue %s the Retry came, also without a restart",
  async (order) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    run.send(run.person(FIRST_SEND, "Ship it."))
    const queued = await run.nextRun()
    queued.end()
    if (order === "before") queued.take()
    const retry = run.relay(run.person(FIRST_SEND, "Ship it.", { attempt: 2 }))
    await span(QUIET_MS, NO_ANSWER_COMES)
    if (order === "after") queued.take()
    expect(await retry).toBe("queued")
  },
)

test.each(["the same", "a new"] as const)(
  "outside a pod, a message in the queue of an interrupted thread stays there at a /new, and shows once when that thread is resumed in %s plugin process",
  async (resumedIn) => {
    const run = open(THREAD)
    const first = run.rollout({ made: 1 })
    await run.start(first)
    first.append(turnStarted, turnInterrupted)
    const frame = run.mail("evt-interrupted", "the build is green")
    const sent = run.send(frame)
    const queued = await run.nextRun()
    queued.end()

    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    await run.until("the next session to register", run.subscribed)
    expect(sent.answers()).not.toContain("done")
    expect(queued.waits()).toBe(true)

    if (resumedIn === "a new") {
      await run.end()
      await run.start(first)
    } else {
      await run.record(first)
      await run.until("the first session to register again", run.subscribed)
    }
    const again = run.relay(frame)
    await span(LOOKS_MS, NO_ANSWER_COMES)
    expect({ runs: run.queuedRuns(), waits: queued.waits() }).toEqual({ runs: 1, waits: true })
    first.append(...inputRows(queued.message, queued.clientId))
    expect(await again).toBe("done")
    expect(run.queuedRuns()).toBe(1)
  },
)

test("the lines of an outage start no turn and leave no record, and a restart that finds them waiting holds up no message", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.outage()
  const asked = run.person(FIRST_SEND, "Ship it.")
  const sent = run.send(asked)
  const queued = await run.nextRun()
  expect(queued.message).toBe("Ship it.")
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the message's answer", () => sent.answers().includes("done"))
  expect(run.waiting()).toBe(2)

  await run.kill()
  await run.start(journal)
  expect(await run.relay(asked)).toBe("done")
  expect(await run.relay(run.person(SECOND_SEND, "Then tag it."))).toBe("queued")
  expect(run.queuedRuns()).toBe(2)
  expect(run.completions()).toEqual([
    expect.objectContaining({
      identity: expect.objectContaining({ person: expect.objectContaining({ id: FIRST_SEND }) }),
    }),
  ])
})

test.each([
  { row: "is written after that end", isWritten: true, fate: "done" },
  { row: "is never written", isWritten: false, fate: "queued" },
] as const)(
  "a card shown before the terminal ended is $fate at the next start where its row $row",
  async ({ isWritten, fate }) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const card = run.mail("evt-end", "shown before the end")
    run.send(card)
    const queued = await run.nextRun()
    queued.end()
    await run.end()
    queued.take()
    if (isWritten) journal.append(...inputRows(queued.message, queued.clientId))
    await run.start(journal, { preload: run.clockAhead() })
    expect(await run.relay(card)).toBe(fate)
  },
)

test("a server that still looks for a row makes no removed state directory again, and ends", async () => {
  const run = open(THREAD)
  await run.start(run.rollout({ made: 1 }))
  run.send(run.mail("evt-gone", "its row never comes"))
  ;(await run.nextRun()).end()
  renameSync(run.state, `${run.state}.gone`)
  await span(1_500, "a look that leaves the directory removed leaves nothing to wait for")
  await run.end()
  expect(existsSync(run.state)).toBe(false)
})

test("a session with a damaged record file is told what to do, and makes a removed one again from the conversation", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const shown = run.mail("evt-shown", "the build is green")
  const sent = run.send(shown)
  const queued = await run.nextRun()
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the message's answer", () => sent.answers().includes("done"))
  await run.kill()
  const file = codexHostRecordsFile(run.state, THREAD)
  appendFileSync(file, "damaged\n")
  const clock = run.clockThatJumps()

  await run.start(journal, { preload: clock.preload })
  expect(run.takesNoMail()).toBe(true)
  clock.jump()
  const told = await run.postToolUse()
  expect(told).toContain(file)
  expect(told).toContain("Repair it, or remove it")
  expect(told).not.toContain("earlier Codex threads")

  rmSync(file)
  await run.until("the session to take mail again", run.subscribed)
  expect(await run.relay(shown)).toBe("done")
  expect(run.queuedRuns()).toBe(1)
})

test("the advice about a damaged record file waits for no prompt once the file is whole again", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.kill()
  const file = codexHostRecordsFile(run.state, THREAD)
  const whole = readFileSync(file)
  appendFileSync(file, "damaged\n")
  const clock = run.clockThatJumps()
  await run.start(journal, { preload: clock.preload })
  clock.jump()
  await run.until("the advice to wait for a hook", () => run.waiting() === 1)

  writeFileSync(file, whole)
  await run.until("the session to take mail again", run.subscribed)
  expect(await run.relay(run.mail("evt-later", "the tag is cut"))).toBe("queued")
  expect(run.waiting()).toBe(0)
})

test("a server ends with its terminal although a sync of its rollout never returns", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const hung = join(run.root, "hung-rollout")
  const preload = join(run.root, "hang-a-sync.ts")
  writeFileSync(
    preload,
    `import { existsSync, readFileSync, writeFileSync } from "node:fs"
import { open } from "node:fs/promises"
const probe = await open(import.meta.path)
const handles = Object.getPrototypeOf(probe)
await probe.close()
const { sync } = handles
const hung = ${JSON.stringify(hung)}
handles.sync = async function () {
  if (existsSync(hung) && readFileSync(hung, "utf8") === String((await this.stat()).ino)) {
    writeFileSync(hung + ".reached", "")
    await new Promise((resolve) => setTimeout(resolve, 2 ** 31 - 1))
  }
  return await sync.call(this)
}
`,
  )
  await run.start(journal, { preload })
  run.send(run.mail("evt-hung", "its row is never synced"))
  const queued = await run.nextRun()
  queued.end()
  writeFileSync(hung, String(statSync(journal.path).ino))
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the sync that never returns", () => existsSync(`${hung}.reached`))
  await run.end()
})

test("the lines of an outage during a turn go to the hook with the message behind them, and only the message is recorded", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal)
  await run.outage()
  const asked = run.person(FIRST_SEND, "Ship it.")
  const sent = run.send(asked)
  await run.until("the message to wait behind the lines", () => run.waiting() === 3)
  const context = await run.postToolUse()
  expect(context).toMatch(
    /notice: Envoy inbound unavailable[\s\S]*notice: Envoy inbound restored[\s\S]*Ship it\.$/,
  )
  journal.append(hookContextRow(context))
  await run.until("the message's answer", () => sent.answers().includes("done"))

  await run.kill()
  await run.start(journal)
  expect(await run.relay(asked)).toBe("done")
  expect(run.queuedRuns()).toBe(0)
  expect(run.completions()).toHaveLength(1)
  expect(run.recorded()).toEqual([{ attempt: 1, kind: "conversation", row: 1 }])
})

test("a person's words that the hook gave Codex are not shown again after a kill before their record", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  await run.start(journal)
  const asked = run.person(FIRST_SEND, "Ship it.")
  run.send(asked)
  const context = await run.postToolUse()
  await run.kill()
  journal.append(hookContextRow(context))
  await run.start(journal)
  expect(await run.relay(asked)).toBe("done")
})

test("two messages that one hook gave Codex are not shown again after a kill, though the hook's index is lost", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted, toolCallRow())
  await run.start(journal)
  const frames = {
    first: run.person(FIRST_SEND, "Ship it."),
    second: run.person(SECOND_SEND, "Tag it."),
  }
  for (const frame of Object.values(frames)) run.send(frame)
  await run.until("both messages waiting for a hook", () => run.waiting() === 2)
  const context = await run.postToolUse()
  await run.kill()
  rmSync(join(codexInboxDirectory(run.state, THREAD), "contexts"), { recursive: true })
  journal.append(hookContextRow(context), turnEnded)
  await run.start(journal)
  expect(await run.fates(frames)).toEqual({ first: "done", second: "done" })
  expect(run.queuedRuns()).toBe(0)
})

test.each([
  ["message", false],
  ["direct post", true],
] as const)(
  "the label and the record of a %s both name its second attempt, also after a kill before its record",
  async (_, post) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    journal.append(turnStarted)
    await run.start(journal)
    const asked = run.person(FIRST_SEND, "Ship it.", { attempt: 2, post })
    run.send(asked)
    const context = await run.postToolUse()
    expect(context).toContain(`(message ${FIRST_SEND}, attempt 2):\nShip it.`)
    await run.kill()
    journal.append(hookContextRow(context))
    await run.start(journal)
    expect(await run.relay(asked)).toBe("done")
    expect(run.recorded()).toEqual([{ attempt: 2, kind: "conversation", row: 2 }])
  },
)

test.each([
  ["message", false],
  ["direct post", true],
] as const)(
  "a %s whose accept Dispatch refuses as withdrawn reaches nobody, and the next start does not ask for it again",
  async (_, post) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const asked = run.person(FIRST_SEND, "Ship it.", { post })
    run.dispatch.refusesWithdrawn = true
    run.dispatch.takesStop([FIRST_SEND])
    expect(await run.relay(asked)).toBe("done")
    expect(run.recorded()).toEqual([{ attempt: 1, kind: "withdrawn" }])

    await run.kill()
    await run.start(journal)
    expect(await run.relay(asked)).toBe("done")
    expect(run.dispatch.accepts).toEqual([`${FIRST_SEND}#1`])
    expect(run.queuedRuns()).toBe(0)
  },
)

test.each([
  ["accept", "with its answer lost", false],
  ["reply", "before it", false],
  ["reply", "with its answer lost", false],
  ["reply", "before the record", false],
  ["reply", "before it", true],
] as const)(
  "a command that Codex refuses never reaches the agent after a kill at its %s, %s (managed: %p), and waits while Dispatch does not answer",
  async (step, at, managed) => {
    const run = open(THREAD, { managed })
    const journal = run.rollout({ made: 1 })
    const env = managed ? run.managedRole(journal) : {}
    await run.start(journal, { env })
    const asked = run.person(FIRST_SEND, "/compact")
    await run.killAt(asked, step, at)

    await run.start(journal, { env })
    run.dispatch.silent = true
    run.dispatch.refusesReplies = { status: 503, code: "UNAVAILABLE" }
    const waiting = run.send(asked)
    await run.until("the command to wait for Dispatch", () =>
      step === "accept"
        ? waiting.answers().includes("nak")
        : run.dispatch.refusedReplies.length > 0,
    )
    expect(waiting.answers()).not.toContain("done")
    run.dispatch.silent = false
    run.dispatch.refusesReplies = undefined
    if (step === "accept") expect(await run.relay(asked)).toBe("done")
    else await run.until("the saved answer to be stored", () => waiting.answers().includes("done"))
    expect(run.queuedRuns()).toBe(0)
    expect(run.recorded()).toEqual([{ attempt: 1, kind: "answered-command" }])
    expect(run.dispatch.accepts).toEqual([`${FIRST_SEND}#1`])
    for (const { body } of run.dispatch.replies) {
      expect(body).toMatchObject({
        body: expect.stringContaining(CODEX_COMMAND_REFUSAL),
        command_outcome: "refused",
      })
    }
    expect(run.dispatch.replies).toHaveLength(1)
  },
)

test("the plugin's process does not end at its stop before an answer on its way is stored and recorded", async () => {
  const run = open(THREAD)
  await run.start(run.rollout({ made: 1 }))
  const replying = run.holdStep("reply")
  run.send(run.person(FIRST_SEND, "/compact"))
  const reply = await replying
  const ended = run.end()
  await span(1_000, "a process that must stay leaves no later fact to wait for")
  await reply.answer()
  await ended
  expect(run.dispatch.replies).toHaveLength(1)
  expect(run.recorded()).toEqual([{ attempt: 1, kind: "answered-command" }])
})

test("a managed worker's message comes back uncounted while Dispatch refuses its sign-in, and shows once after that", async () => {
  const run = open(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  const env = run.managedRole(journal)
  await run.start(journal, { env })
  const asked = { ...run.person(FIRST_SEND, "Ship it."), seq: 1 }
  run.dispatch.refusesTakes = { status: 401, code: "UNAUTHENTICATED" }
  for (let delivered = 1; delivered <= 4; delivered += 1) {
    const sent = run.send({ ...asked, delivered })
    await run.until("the message to go back", () => sent.answers().includes("nak"))
    expect(sent.answers()).toContain("refused:other")
  }
  expect(run.waiting()).toBe(0)
  expect(run.timesLogged("went back to the listener")).toBe(1)

  run.dispatch.refusesTakes = undefined
  const sent = run.send({ ...asked, delivered: 5 })
  await run.until("the accepted message in the hook's inbox", () => run.waiting() === 1)
  const context = await run.postToolUse(env)
  expect(context.split("Ship it.")).toHaveLength(2)
  journal.append(hookContextRow(context))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  expect(run.recorded()).toMatchObject([{ attempt: 1, kind: "conversation" }])
})

test("a message that showed as a card shows as a card again when its person sends it in the other mode", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const asked = run.person(FIRST_SEND, "Ship it.")
  run.dispatch.storesAccepted(asked.payload)
  const first = run.send(asked)
  const queued = await run.nextRun()
  queued.end()
  expect(queued.message).not.toBe("Ship it.")
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the message's answer", () => first.answers().includes("done"))

  run.send(run.person(FIRST_SEND, "Ship it.", { attempt: 2, mode: "aside" }))
  const card = await run.nextRun()
  card.end()
  expect(card.message).toContain("Ship it.")
  expect(card.message).not.toBe("Ship it.")
})

test("a command whose take never reached Dispatch shows as a card with its whole body, and nobody is told that it was refused", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const asked = run.person(FIRST_SEND, `/compact ${"word ".repeat(1_000)}and keep the plan`)
  await run.killAt(asked, "accept", "before it")

  await run.start(journal)
  run.dispatch.silent = true
  expect(await run.relayOnce(asked)).toBe("nak")
  run.dispatch.silent = false
  expect(await run.relayOnce(asked)).toBe("queued")
  const card = await run.nextRun()
  card.end()
  expect(card.message).toContain("and keep the plan")
  const { queued } = inboxDeliveries(codexInboxDirectory(join(run.root, "plugin-data"), THREAD))
  expect(queued(card.message, card.clientId)).toMatchObject({ cardDispatchMessageId: FIRST_SEND })
  expect(run.dispatch.replies).toEqual([])
})

test("a /new outside a pod shows the next session no message that waits for the old one, and each is answered once, also after a resume", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const frames = {
    asked: run.person(FIRST_SEND, "Ship it."),
    command: run.person(SECOND_SEND, "/compact", { post: true }),
    question: run.person(THIRD_SEND, "which file?", { mode: "btw", post: true }),
  }
  const accepting = run.holdStep("accept")
  const sent = Object.values(frames).map((frame) => run.send(frame))
  const accept = await accepting
  await run.until("the messages behind it", () => sent.every((one) => one.answers().length > 0))

  await run.record(run.rollout({ thread: NEXT, made: 2 }))
  await run.until("the next session to register", run.subscribed)
  await accept.answer()
  await run.until("each waiting message to be given back or answered", () =>
    sent.every((one) => ["done", "nak"].includes(one.answers().at(-1) ?? "")),
  )
  expect(sent.map((one) => one.answers().at(-1))).toEqual(["nak", "nak", "done"])
  expect(run.queuedRuns()).toBe(0)
  const answered = () =>
    Object.fromEntries(run.dispatch.replies.map(({ path, body }) => [path, body]))
  const moved = {
    [`/api/v1/messages/${FIRST_SEND}/reply`]: { body: MOVED_ACCEPTED_SEND_REPLY },
    [`/api/v1/comments/${THIRD_SEND}/direct-replies`]: { error: MOVED_BTW_REFUSAL },
  }
  expect(run.dispatch.replies).toHaveLength(2)
  expect(answered()).toMatchObject(moved)

  await run.record(first)
  await run.until("the first session to register again", run.subscribed)
  expect(await run.fates(frames)).toEqual({ asked: "queued", command: "done", question: "done" })
  expect(run.dispatch.replies).toHaveLength(3)
  expect(answered()).toMatchObject({
    ...moved,
    [`/api/v1/comments/${SECOND_SEND}/direct-replies`]: {
      body: expect.stringContaining(CODEX_COMMAND_REFUSAL),
    },
  })
})

test("a command whose session a /new ends while Dispatch accepts it is refused to its person once, also after a resume", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const command = run.person(FIRST_SEND, "/compact")
  const accepting = run.holdStep("accept")
  const sent = run.send(command)
  const accept = await accepting
  await run.record(run.rollout({ thread: NEXT, made: 2 }))
  await run.until("the next session to register", run.subscribed)
  await accept.answer()
  await run.until("the command to be given back or answered", () =>
    ["done", "nak"].includes(sent.answers().at(-1) ?? ""),
  )
  expect(sent.answers().at(-1)).toBe("done")

  await run.record(first)
  await run.until("the first session to register again", run.subscribed)
  expect(await run.relay(command)).toBe("done")
  expect(run.queuedRuns()).toBe(0)
  expect(run.dispatch.replies).toEqual([
    {
      path: `/api/v1/messages/${FIRST_SEND}/reply`,
      body: expect.objectContaining({ body: MOVED_COMMAND_REFUSAL, command_outcome: "not_sent" }),
    },
  ])
})

test.each(["refuses", "says that a Stop withdrew"] as const)(
  "a message that Dispatch %s as a /new comes shows nothing in the new session, and nobody is told that it moved",
  async (answer) => {
    const run = open(THREAD)
    await run.start(run.rollout({ made: 1 }))
    const asked = run.person(FIRST_SEND, "not for the next session")
    if (answer === "refuses") {
      run.dispatch.storesFailed(asked.payload, "the accept is refused")
    } else {
      run.dispatch.refusesWithdrawn = true
      run.dispatch.takesStop([FIRST_SEND])
    }
    const accepting = run.holdStep("accept")
    const sent = run.send(asked)
    const accept = await accepting
    await run.record(run.rollout({ thread: NEXT, made: 2 }))
    await run.until("the next session to register", run.subscribed)
    await accept.answer()
    await run.until("the message to be given back", () => sent.answers().at(-1) === "nak")
    expect([run.queuedRuns(), run.waiting()]).toEqual([0, 0])
    expect(run.dispatch.replies).toEqual([])
  },
)

test.each([
  ["message", "before it", false],
  ["message", "with its answer lost", false],
  ["message", "before the record", false],
  ["direct post", "before the record", true],
] as const)(
  "a withdrawn %s never reaches the agent after a kill at its accept, %s, and waits while Dispatch does not answer",
  async (_, at, post) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const asked = run.person(FIRST_SEND, "Ship it.", { post })
    run.dispatch.refusesWithdrawn = true
    run.dispatch.takesStop([FIRST_SEND])
    await run.killAt(asked, "accept", at)

    await run.start(journal)
    run.dispatch.silent = true
    expect(await run.relayOnce(asked)).toBe("nak")
    run.dispatch.silent = false
    expect(await run.relay(asked)).toBe("done")
    expect(run.queuedRuns()).toBe(0)
    expect(run.recorded()).toEqual([{ attempt: 1, kind: "withdrawn" }])
  },
)

test.each([
  ["message", { status: 403, code: "FORBIDDEN" }, false],
  ["direct post", { status: 404, code: "COMMENT_NOT_FOUND" }, true],
] as const)(
  "a %s with a saved attempt is not handed over where Dispatch refuses the read, and the agent hears so after the last try",
  async (_, refusal, post) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const asked = { ...run.person(FIRST_SEND, "Ship it.", { post }), seq: 1 }
    await run.killAt(asked, "accept", "with its answer lost")

    await run.start(journal)
    run.dispatch.refusesReads = refusal
    expect(await run.relayOnce(asked)).toBe("nak")
    expect(await run.relayOnce(asked)).toBe("nak")
    const last = run.send(asked)
    const notice = await run.nextRun()
    expect(notice.message).toContain("message not shown")
    notice.end()
    await run.until("the last try's answer", () => last.answers().includes("done"))
    expect(run.queuedRuns()).toBe(1)
    expect(run.dispatch.accepts).toEqual([`${FIRST_SEND}#1`])
  },
)

const asItCame = (frame: RelayedFrame): RelayedFrame => frame
const asTextCard = (frame: RelayedFrame): RelayedFrame => {
  const deep = `${'{"a":'.repeat(9_999)}1${"}".repeat(9_999)}`
  const envelope = JSON.parse(frame.payload)
  const deepActor = envelope.payload.replace('"actor":{', `"actor":{"deep":${deep},`)
  const payload = JSON.stringify({ ...envelope, payload: deepActor })
  if (renderInbound(payload, THREAD, frame.subject).payloadShownAsText === undefined) {
    throw new Error("a card lays out this payload")
  }
  return { ...frame, payload }
}
test.each([
  ["this build", ", attempt 2", "comes again", asItCame],
  ["this build", ", attempt 2", "comes again as a card that shows its payload as text", asTextCard],
  ["a build before the attempt was kept", "", "comes again", asItCame],
] as const)(
  "a second attempt that a managed worker took first keeps its number through a kill before it was shown, from a handoff of %s%s, and %s",
  async (build, label, _, copyOf) => {
    const run = open(THREAD, { managed: true })
    const journal = run.rollout({ made: 1 })
    journal.append(turnStarted)
    const env = run.managedRole(journal)
    await run.start(journal, { env })
    const asked = run.person(FIRST_SEND, "Ship it.", { attempt: 2 })
    run.send(asked)
    await run.until("the accepted message in the hook's inbox", () => run.waiting() === 1)
    await run.kill()
    run.unstage()
    if (build !== "this build") {
      const file = join(codexPhaseNewsDirectory(run.home, THREAD), "phase-inputs.sqlite")
      const database = new Database(file)
      const columns = database.query<{ name: string }, []>("PRAGMA table_info(managed_handoff)")
      if (columns.all().some(({ name }) => name === "attempt")) {
        database.run("ALTER TABLE managed_handoff DROP COLUMN attempt")
      }
      database.close()
    }

    await run.start(journal, { env })
    const again = run.send(copyOf(asked))
    const context = await run.postToolUse(env)
    expect(context).toContain(`(message ${FIRST_SEND}${label}):\nShip it.`)
    journal.append(hookContextRow(context))
    await run.until("the message's answer", () => again.answers().includes("done"))
    expect(run.recorded()).toEqual([{ attempt: 2, kind: "conversation", row: 2 }])
    expect(run.dispatch.accepts).toEqual([`${FIRST_SEND}#2`])
  },
)

test("a card that a person pastes at the terminal does not answer the card itself", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const card = run.mail("evt-pasted", "the build is green")
  const queued = await run.handOver(card, NO_ANSWER)
  await run.kill()
  journal.append(...typedRows(queued.message))
  await run.start(journal, { preload: run.clockAhead() })
  expect(await run.relay(card)).toBe("queued")
})

test("a message whose queue run a kill cut off is given to Codex again only once that run cannot store it any more", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const card = run.mail("evt-cut-off", "the build is green")
  await run.handOver(card, NO_ANSWER)
  await run.kill()

  await run.start(journal)
  run.send(card)
  await span(LOOKS_MS, NO_ANSWER_COMES)
  expect(run.queuedRuns()).toBe(1)
  await run.kill()

  await run.start(journal, { preload: run.clockAhead() })
  expect(await run.relay(card)).toBe("queued")
})

test("words typed at the terminal take no run with the same words", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const sends = {
    shown: run.person(FIRST_SEND, "Check the build."),
    refused: run.person(SECOND_SEND, "Ship it."),
    unknown: run.person(THIRD_SEND, "Ship it."),
  }
  const shown = await run.handOver(sends.shown, NO_ANSWER)
  await run.handOver(sends.refused, REFUSED)
  await run.handOver(sends.unknown, NO_ANSWER)
  await run.kill()
  journal.append(...typedRows("Ship it."), ...inputRows(shown.message, shown.clientId))
  await run.start(journal, { preload: run.clockAhead() })
  expect(await run.fates(sends)).toEqual({ shown: "done", refused: "queued", unknown: "queued" })
})

test.each(["the host restarts again", "Codex writes the row with its client id later"] as const)(
  "a row without its client id takes the oldest run with its words and no second one, also when %s",
  async (then) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    journal.append(userRow("Ship it."))
    await run.start(journal)
    const older = run.person(FIRST_SEND, "Ship it.")
    const newer = run.person(SECOND_SEND, "Ship it.")
    const first = await run.handOver(older, NO_ANSWER)
    await run.handOver(newer, NO_ANSWER)
    await run.kill()
    journal.append(userRow(first.message))
    await run.start(journal, { preload: run.clockAhead() })
    expect(await run.relay(older)).toBe("done")

    if (then === "the host restarts again") {
      await run.kill()
      await run.start(journal, { preload: run.clockAhead() })
    } else {
      journal.append(completedRow(first.message, first.clientId))
    }
    expect(await run.relay(newer)).toBe("queued")
  },
)

test("a row without its client id passes over an older run that Codex refused", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const sends = {
    refused: run.person(FIRST_SEND, "Ship it."),
    taken: run.person(SECOND_SEND, "Ship it."),
  }
  await run.handOver(sends.refused, REFUSED)
  const taken = await run.handOver(sends.taken, NO_ANSWER)
  await run.kill()
  journal.append(userRow(taken.message))
  await run.start(journal, { preload: run.clockAhead() })
  expect(await run.fates(sends)).toEqual({ refused: "queued", taken: "done" })
})

test("a run killed at its time limit is not taken for a refusal, so a row with its words shows it", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const preload = join(run.root, "short-queue-limit.ts")
  writeFileSync(
    preload,
    `
      const set = globalThis.setTimeout
      const short = (run, ms, ...rest) => set(run, ms === ${QUEUE_RUN_MAX_MS} ? 1_000 : ms, ...rest)
      globalThis.setTimeout = Object.assign(short, set)
    `,
  )
  await run.start(journal, { preload })
  const asked = run.person(FIRST_SEND, "Ship it.")
  const sent = run.send(asked)
  const queued = await run.nextRun()
  await run.until(
    "the run past its limit to be killed, and its message to go back",
    () => !processRunning(queued.pid) && sent.answers().includes("nak"),
  )
  await run.kill()
  journal.append(userRow(queued.message))
  await run.start(journal)
  expect(await run.relay(asked)).toBe("done")
})

test("a card counts in the hook's own context, and not where a person or a tool quotes one", async () => {
  const run = open(THREAD)
  const cards = {
    fromHook: run.mail("evt-from-hook", "the build is green"),
    quoted: run.mail("evt-quoted", "the deploy is done"),
    printed: run.mail("evt-printed", "the review is ready"),
  }
  const context = (card: keyof typeof cards): string =>
    inboxContext([{ content: run.card(cards[card]) }])
  const journal = run.rollout({ made: 1 })
  journal.append(
    hookContextRow(context("fromHook")),
    ...typedRows(context("quoted")),
    toolResultRow(context("printed")),
  )
  await run.start(journal)
  expect(await run.fates(cards)).toEqual({
    fromHook: "done",
    quoted: "queued",
    printed: "queued",
  })
})

test("a message too long for one argument is known by the input Codex got", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const words = `${"word ".repeat(30_000)}end`
  const asked = run.person(FIRST_SEND, words)
  run.send(asked)
  const queued = await run.nextRun()
  expect(queued.message.length).toBeLessThan(words.length)
  await run.kill()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.start(journal)
  expect(await run.relay(asked)).toBe("done")
})

test("a shown card whose record cannot be written stays open, and is answered without a second showing", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const sent = run.send(run.mail("evt-outage", "the build is green"))
  const queued = await run.nextRun()
  const outage = run.recordOutage()
  outage.begin()
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the record to be refused", run.waitsForRecords)
  await span(REFUSED_SAVES_MS, NO_ANSWER_COMES)
  expect(sent.answers()).toEqual(["received"])

  outage.end()
  await run.until("the card's answer once its record is written", () =>
    sent.answers().includes("done"),
  )
  expect(run.queuedRuns()).toBe(1)
})

test.each([
  ["message", false],
  ["direct post", true],
] as const)(
  "a %s that Dispatch accepted just before a kill, and that never reached Codex's queue, comes once after the restart, as a card",
  async (_, post) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    const asked = run.person(FIRST_SEND, "Ship it.", { post })
    await run.killAt(asked, "accept", "with its answer lost")
    expect(run.queuedRuns()).toBe(0)

    await run.start(journal)
    const sent = run.send(asked)
    const card = await run.nextRun()
    card.end()
    expect(card.message).toContain("Ship it.")
    expect(card.message).not.toBe("Ship it.")
    journal.append(...inputRows(card.message, card.clientId))
    await run.until("the card's answer", () => sent.answers().includes("done"))
    expect(await run.relay(asked)).toBe("done")
    expect(run.queuedRuns()).toBe(1)
    expect(run.dispatch.accepts).toEqual([`${FIRST_SEND}#1`])
  },
)

test("a person's message whose accept is under way when an outage begins is queued once, after the records answer", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const accepting = run.holdStep("accept")
  const sent = run.send(run.person(FIRST_SEND, "Ship it."))
  const accept = await accepting
  const outage = run.recordOutage()
  outage.begin()
  await accept.answer()
  await run.until("the records to be asked in vain", run.waitsForRecords)
  await span(REFUSED_SAVES_MS, NO_ANSWER_COMES)
  expect(run.queuedRuns()).toBe(0)
  expect(sent.answers()).not.toContain("done")

  outage.end()
  const queued = await run.nextRun()
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the message's answer once its record is written", () =>
    sent.answers().includes("done"),
  )
  expect(run.queuedRuns()).toBe(1)
})

test.each([false, true])(
  "a Codex server reports a failing rollout close when a sibling is held: %s",
  async (held) => {
    const run = open("01a2b5d3-56bd-7681-b489-339810d0ce49")
    const first = run.rollout({ made: 1 })
    first.append(...typedRows("the first rollout"))
    const rollout = run.rollout({
      made: 2,
      suffix: "01a2b5eb-c405-7902-98a7-2a8fe916f19d",
      base: first.here(),
    })
    rollout.append(...typedRows("the second rollout"))
    const preload = join(run.root, "close-preload.ts")
    const armed = join(run.root, "arm-close")
    const attempted = join(run.root, "close-attempts")
    const failure = "planted failure closing the rollout as the server stops"
    const control = "stderr capture control as the server stops"
    writeFileSync(
      preload,
      `
    import { appendFileSync, existsSync, readlinkSync } from "node:fs"
    import { open } from "node:fs/promises"
    const probe = await open(import.meta.path)
    const handles = Object.getPrototypeOf(probe)
    await probe.close()
    const close = handles.close
    const paths = new Set(${JSON.stringify([first.path, rollout.path])})
    handles.close = async function () {
      let path
      if (existsSync(${JSON.stringify(armed)})) {
        try {
          path = readlinkSync("/proc/self/fd/" + this.fd)
        } catch {}
      }
      const caller = new Error().stack
      await close.call(this)
      if (paths.has(path) && caller?.includes("codex-record-rows.ts")) {
        paths.delete(path)
        appendFileSync(${JSON.stringify(attempted)}, path + "\\n")
        if (path === ${JSON.stringify(first.path)}) {
          process.stderr.write(${JSON.stringify(`${control}\n`)})
          throw new Error(${JSON.stringify(failure)})
        }
        if (${held}) await new Promise(() => {})
      }
    }
  `,
    )
    await run.start(rollout, { preload })
    writeFileSync(armed, "armed")
    await run.end()
    expect(readFileSync(attempted, "utf8").trim().split("\n").sort()).toEqual(
      [first.path, rollout.path].sort(),
    )
    expect(run.timesLogged(control)).toBe(1)
    expect(run.timesLogged(`Codex rollout files did not close as Envoy stopped — ${failure}`)).toBe(
      1,
    )
  },
)
