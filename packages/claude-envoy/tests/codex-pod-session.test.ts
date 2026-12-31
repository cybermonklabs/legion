import { expect, test } from "bun:test"
import { appendFileSync, mkdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"
import { ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { MAY_BE_A_REPEAT } from "@legion/envoy-client/host/identity"
import { completeLines } from "@legion/test-fixtures/transcript-lines"
import { span } from "@legion/test-fixtures/wait"
import { codexHostRecordsFile } from "../src/codex/codex-host-records"
import {
  codexInboxDirectory,
  hookTakes,
  noteHookFinished,
  noteHookTake,
  putInbox,
  takeInbox,
} from "../src/codex/codex-inbox"
import { RUN_ID_MAX_MS } from "../src/codex/codex-run-claims"
import { readCodexSessionRecord, sharedCodexRecordFile } from "../src/codex/codex-session-record"
import { roleStateFile } from "../src/session-identity"
import { blockedPaths } from "./blocked-paths"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  type QueueRun,
  type RelayedFrame,
  type Rollout,
  turnInterrupted,
  turnLeftOpen,
  turnStarted,
  writeRollout,
} from "./codex-record-fixture"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"
import { faultyDisk } from "./sync-faults"

const open = codexConversations()
const { startSharedAppServer } = sharedCodexFixture()

const POD_SESSION = "019c0000-1234-7000-8000-000000000001"
const FIRST = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const SEND = "019c0000-0000-7000-8000-000000000001"
const ROLE = "team.keeper"
const LOOKS_MS = 4_000

type Conversation = ReturnType<typeof open>

const openPod = (): Conversation =>
  open(FIRST, { podSession: POD_SESSION, follows: [ISSUE_MESSAGE_TOPIC] })

async function show(run: Conversation, journal: Rollout, frame: RelayedFrame): Promise<string> {
  const sent = run.send(frame)
  const queued = await run.nextRun()
  expect(queued.thread).toBe(journal.thread)
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  return queued.message
}

async function showBeforeAKill(
  run: Conversation,
  journal: Rollout,
  frames: readonly RelayedFrame[],
): Promise<void> {
  const rows = []
  for (const frame of frames) {
    run.send(frame)
    const queued = await run.nextRun()
    queued.end()
    rows.push(...inputRows(queued.message, queued.clientId))
  }
  await run.kill()
  journal.append(...rows)
}

test("a pod's session is told that the removal of a damaged record file loses the list of its earlier threads", async () => {
  const run = openPod()
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await run.kill()
  appendFileSync(codexHostRecordsFile(run.state, POD_SESSION), "damaged\n")
  const clock = run.clockThatJumps()
  await run.start(journal, { preload: clock.preload })
  clock.jump()
  expect(await run.postToolUse()).toContain("earlier Codex threads")
})

test("a pod's session keeps what it handled over a restart of its thread", async () => {
  const run = openPod()
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const frames = {
    card: run.mail("evt-card", "the build is green"),
    asked: run.person(SEND, "Ship it."),
    hooked: run.mail("evt-hooked", "the tag is cut"),
  }
  await show(run, journal, frames.card)
  await show(run, journal, frames.asked)
  journal.append(turnStarted)
  const sent = run.send(frames.hooked)
  journal.append(hookContextRow(await run.postToolUse()))
  await run.until("the hook message's answer", () => sent.answers().includes("done"))

  await run.kill()
  await run.start(journal)
  expect(await run.fates(frames)).toEqual({ card: "done", asked: "done", hooked: "done" })
  expect(run.firstRegistration()?.topics).toContain(ISSUE_MESSAGE_TOPIC)
})

test("a new thread of a pod's session is not shown again what an older one showed, also where a kill prevented the record", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const frames = {
    recorded: run.mail("evt-recorded", "shown, and recorded"),
    unrecorded: run.mail("evt-unrecorded", "shown, with a kill before its record"),
    asked: run.person(SEND, "Ship it."),
  }
  await show(run, first, frames.recorded)
  await showBeforeAKill(run, first, [frames.unrecorded, frames.asked])

  await run.start(run.rollout({ thread: NEXT, made: 2 }))
  expect(await run.fates(frames)).toEqual({ recorded: "done", unrecorded: "done", asked: "done" })
})

test("a /new goes on with the pod's session, and each message that waits or comes during it shows once: in the older thread where its queue has it, else in the new one", async () => {
  const run = openPod()
  const role = roleStateFile(run.state, POD_SESSION)
  mkdirSync(dirname(role), { recursive: true })
  writeFileSync(role, JSON.stringify({ session_id: POD_SESSION, role: ROLE }))
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const handled = run.mail("evt-handled", "shown in the first thread")
  await show(run, first, handled)
  const words = {
    waiting: "in the first thread's queue at the /new",
    asked: "Ship it.",
    direct: "to the session during the /new",
    toRole: "to the role during the /new",
    toTopic: "to the topic during the /new",
  }
  const frames = {
    waiting: run.mail("evt-waiting", words.waiting),
    asked: run.person(SEND, words.asked),
    direct: run.mail("evt-direct", words.direct),
    toRole: run.mail("evt-role", words.toRole, `${ROLE_TOPIC_PREFIX}${ROLE}`),
    toTopic: run.topicPost("evt-topic", words.toTopic),
  }
  const taken: QueueRun[] = []
  const takeRuns = async (): Promise<void> => {
    while (run.queuedRuns() > 1 + taken.length) {
      const queued = await run.nextRun()
      queued.end()
      taken.push(queued)
    }
  }
  const waitingSent = []
  for (const frame of [frames.waiting, frames.asked]) {
    const before = taken.length
    waitingSent.push(run.send(frame))
    await run.until("the message in the first thread's queue", async () => {
      await takeRuns()
      return taken.length > before
    })
  }
  const waiting = [...taken]

  const next = run.rollout({ thread: NEXT, made: 2 })
  const before = run.registrations.at(-1)?.instance
  const claims = run.roleClaims.length
  await run.record(next)
  for (const frame of [frames.direct, frames.toRole, frames.toTopic]) run.send(frame)
  await run.until("the new thread to register and take its role back", async () => {
    await takeRuns()
    const moved = run.registrations.at(-1)?.instance !== before
    return moved && run.subscribed() && run.roleClaims.length > claims
  })
  expect(waitingSent.flatMap((sent) => sent.answers())).not.toContain("done")

  const looked = { waiting: run.send(frames.waiting), asked: run.send(frames.asked) }
  await span(LOOKS_MS, "a message that must stay in its queue leaves no later fact to wait for")
  expect(waiting.map((queued) => queued.waits())).toEqual([true, true])
  for (const queued of waiting) first.append(...inputRows(queued.message, queued.clientId))
  for (const [name, sent] of Object.entries(looked)) {
    await run.until(`the answer of ${name}`, () => sent.answers().includes("done"))
  }

  for (const name of ["direct", "toRole", "toTopic"] as const) {
    const sent = run.send(frames[name])
    let given: QueueRun | undefined
    await run.until(`${name} to be with a thread`, async () => {
      await takeRuns()
      given = taken.find(({ message }) => message.includes(words[name]))
      return given
    })
    if (given === undefined) throw new Error(`${name} is with no thread`)
    const journal = given.thread === FIRST ? first : next
    journal.append(...inputRows(given.message, given.clientId))
    await run.until(`the answer of ${name}`, () => sent.answers().includes("done"))
  }
  expect(waiting.map(({ thread }) => thread)).toEqual([FIRST, FIRST])
  expect(waiting.map(({ message }) => message)).toEqual([
    expect.stringContaining(words.waiting),
    expect.stringContaining(words.asked),
  ])
  expect(taken.filter(({ message }) => message.includes(MAY_BE_A_REPEAT))).toEqual([])
  expect(await run.fates({ handled, ...frames })).toEqual({
    handled: "done",
    waiting: "done",
    asked: "done",
    direct: "done",
    toRole: "done",
    toTopic: "done",
  })
  expect(run.queuedRuns()).toBe(1 + Object.keys(frames).length)
  expect(run.releases).toEqual([])
  expect(run.roleClaims.at(-1)).toMatchObject({ role: ROLE, session_id: POD_SESSION })
  expect(run.registrations.at(-1)?.topics).toContain(ISSUE_MESSAGE_TOPIC)
})

test("where a /new stops a hand-over during the save of its record, the new thread gets the message at once and as a new one", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  const disk = faultyDisk(run.root)
  await run.start(first, { preload: disk.preload() })
  const records = codexHostRecordsFile(run.state, POD_SESSION)
  const frame = run.mail("evt-stopped", "to the session during the /new")

  disk.breaks(records, "does not return", "evt-stopped")
  run.send(frame)
  await run.until("the save of the hand-over's record", disk.reached)
  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.record(next)
  await run.until("the first thread's session to stop", () => !run.subscribed())
  disk.mends()
  await run.until("the new thread's session to take mail", run.subscribed)

  const message = await show(run, next, frame)
  const savedAt = completeLines(readFileSync(records, "utf8"))
    .map((line) => JSON.parse(line))
    .flatMap(({ kind, recordedAt }) => (kind === "queued-input" ? [recordedAt] : []))
  expect(savedAt).toHaveLength(2)
  expect({
    waitsForARun: savedAt[1] - savedAt[0] >= RUN_ID_MAX_MS,
    saysRepeat: message.includes(MAY_BE_A_REPEAT),
  }).toEqual({ waitsForARun: false, saysRepeat: false })
  expect(run.queuedRuns()).toBe(1)
})

test("where a /new stops a hand-over whose codex queue run has started, the message shows once, in the older thread, and later mail passes it", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const words = {
    started: "to the session before the /new",
    later: "to the session after the /new",
  }
  const frame = run.mail("evt-started", words.started)
  run.send(frame)
  const started = await run.nextRun()
  await moveTo(run, run.rollout({ thread: NEXT, made: 2 }))

  const sent = run.send(frame)
  run.send(run.mail("evt-later", words.later))
  const runs = [started]
  await run.until("the later message to be with the new thread", async () => {
    while (run.queuedRuns() > runs.length) {
      const queued = await run.nextRun()
      queued.end()
      runs.push(queued)
    }
    return runs.some(({ message }) => message.includes(words.later))
  })
  const copies = runs.filter(({ message }) => message.includes(words.started))
  expect(copies.map(({ thread }) => thread)).toEqual([FIRST])
  first.append(...inputRows(started.message, started.clientId))
  started.end()
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  expect(runs.map(({ thread }) => thread)).toEqual([FIRST, NEXT])
  expect(run.queuedRuns()).toBe(2)
})

test("where a /new comes after Codex took a message out of its queue and before it wrote a line of it, the message shows once, in the older thread", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const frame = run.mail("evt-taken", "to the session just before the /new")
  run.send(frame)
  const queued = await run.nextRun()
  queued.end()
  queued.take()
  await moveTo(run, run.rollout({ thread: NEXT, made: 2 }))

  const sent = run.send(frame)
  await span(LOOKS_MS, "a second hand-over that must not come leaves no later fact to wait for")
  expect(run.queuedRuns()).toBe(1)

  first.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  expect(run.queuedRuns()).toBe(1)
})

async function moveTo(run: Conversation, next: Rollout): Promise<void> {
  const before = run.registrations.at(-1)?.instance
  await run.record(next)
  await run.until(
    "the new thread to register",
    () => run.registrations.at(-1)?.instance !== before && run.subscribed(),
  )
}

test.each([
  "was interrupted",
  "Codex has unloaded",
  "Codex unloaded before the new thread's first prompt",
] as const)(
  "a message in the queue of an older thread that %s is taken out of it, and shows once, in the new thread",
  async (state) => {
    const run = openPod()
    const first = run.rollout({ made: 1 })
    await run.start(first)
    if (state === "was interrupted") first.append(turnStarted, turnInterrupted)
    const frames = {
      card: run.mail("evt-waiting", "in the older thread's queue at the /new"),
      asked: run.person(SEND, "Ship it."),
    }
    const older = []
    for (const frame of Object.values(frames)) {
      run.send(frame)
      const queued = await run.nextRun()
      queued.end()
      older.push(queued)
    }

    const next = run.rollout({ thread: NEXT, made: 2 })
    if (state === "Codex unloaded before the new thread's first prompt") {
      await run.unload(FIRST)
      await run.end()
      await run.start(next)
    } else await moveTo(run, next)
    if (state === "Codex has unloaded") await run.unload(FIRST)
    const shown = []
    for (const frame of Object.values(frames)) shown.push(await show(run, next, frame))
    expect(shown.map((message) => message.includes(MAY_BE_A_REPEAT))).toEqual([false, false])
    expect(older.map((queued) => queued.waits())).toEqual([false, false])
    expect(await run.fates(frames)).toEqual({ card: "done", asked: "done" })
    expect(run.queuedRuns()).toBe(4)
  },
)

test("a message whose turn a kill ended in the older thread shows once, in the new thread", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const frame = run.mail("evt-killed", "in the older thread's turn at the kill")
  run.send(frame)
  const queued = await run.nextRun()
  queued.end()
  queued.take()
  first.append(turnLeftOpen())
  await run.kill()

  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.start(next, { preload: run.clockAhead() })
  expect(await show(run, next, frame)).toBe(`${queued.message}\n${MAY_BE_A_REPEAT}`)
  expect(await run.relay(frame)).toBe("done")
  expect(run.queuedRuns()).toBe(2)
})

test("a message that may be a repeat still says so once when it is taken out of an older thread's queue", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first, { preload: run.clockBehind() })
  const frame = run.mail("evt-killed", "in the thread's turn at the kill")
  run.send(frame)
  const queued = await run.nextRun()
  queued.end()
  queued.take()
  first.append(turnLeftOpen(), turnStarted, turnInterrupted)
  await run.kill()

  await run.start(first)
  run.send(frame)
  const again = await run.nextRun()
  again.end()
  const next = run.rollout({ thread: NEXT, made: 2 })
  await moveTo(run, next)
  const shown = await show(run, next, frame)
  expect(again.waits()).toBe(false)
  const asRepeat = `${queued.message}\n${MAY_BE_A_REPEAT}`
  expect([again.message, shown]).toEqual([asRepeat, asRepeat])
})

test("a message that quotes what a possible repeat says comes out of an older thread's queue as it was sent", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  first.append(turnStarted, turnInterrupted)
  const frame = run.mail("evt-quoting", `What does this mean? ${MAY_BE_A_REPEAT} I saw it twice.`)
  run.send(frame)
  const queued = await run.nextRun()
  queued.end()

  const next = run.rollout({ thread: NEXT, made: 2 })
  await moveTo(run, next)
  expect(await show(run, next, frame)).toBe(queued.message)
  expect(queued.waits()).toBe(false)
  expect(run.queuedRuns()).toBe(2)
})

test("a message that an interrupted thread takes up just as it is taken out of its queue stays with that thread", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  first.append(turnStarted, turnInterrupted)
  const frame = run.mail("evt-taken-up", "in the older thread's queue at the /new")
  run.send(frame)
  const queued = await run.nextRun()
  queued.end()
  await moveTo(run, run.rollout({ thread: NEXT, made: 2 }))

  const sent = run.send(frame)
  await run.until("the message to be taken out", () => !queued.waits())
  const reads = run.holdQueueReads()
  await reads.arrived()
  first.append(turnStarted)
  reads.release()
  await span(LOOKS_MS, "a second hand-over that must not come leaves no later fact to wait for")
  expect(run.queuedRuns()).toBe(1)

  first.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  expect(run.queuedRuns()).toBe(1)
})

async function startSharedPod() {
  const run = await startSharedAppServer(1, { podSession: POD_SESSION })
  const home = join(run.root, "codex-home")
  const first = writeRollout(home, { thread: A, made: 1 })
  const next = writeRollout(home, { thread: B, made: 2 })
  const runsOf = (reply: string) =>
    run
      .queued()
      .map(([, , thread = "", message = ""]) => ({ thread, text: message.slice(10) }))
      .filter(({ text }) => text.includes(`words of ${reply}`))
  const send = (seq: number, reply: string, delivered: number): void =>
    run.send(POD_SESSION, seq, `words of ${reply}`, reply, delivered)
  const answers = (reply: string, answer = "done"): number =>
    run.hub.published.filter(({ subject, payload }) => subject === reply && payload === answer)
      .length
  const queuedIn = async ({ thread }: Rollout, reply: string): Promise<string> => {
    const inThread = (each: { readonly thread: string }): boolean => each.thread === thread
    await run.until(`${reply} in the queue of ${thread}`, () => runsOf(reply).some(inThread))
    return runsOf(reply).find(inThread)?.text ?? ""
  }

  await run.record(A, "alpha", "startup", first.path)
  await run.until("the older thread to register", () => run.live(POD_SESSION))
  send(1, "_INBOX.handled", 1)
  first.append(...inputRows(await queuedIn(first, "_INBOX.handled")))
  await run.until("the shown message's answer", () => answers("_INBOX.handled") > 0)

  const relay = deliverSubject(POD_SESSION)
  const goOn = async (leave: () => unknown): Promise<void> => {
    const [older] = run.hub.openSubscribers(relay)
    await run.record(B, "beta", "startup", next.path)
    await leave()
    await run.until("the next thread to take over the session's mail", () =>
      run.hub.openSubscribers(relay).some((subscriber) => subscriber !== older),
    )
  }
  return { run, first, next, relay, runsOf, send, answers, queuedIn, goOn }
}

test("in the shared app server, the next thread gets what still waits as the older one unloads, and nothing that it handled", async () => {
  const { run, first, next, relay, runsOf, send, answers, queuedIn, goOn } = await startSharedPod()
  send(2, "_INBOX.waiting", 1)
  await queuedIn(first, "_INBOX.waiting")

  await goOn(() => run.end(A))
  expect(run.hub.mostSubscribers.get(relay)).toBe(1)
  expect(answers("_INBOX.waiting")).toBe(0)

  send(2, "_INBOX.waiting", 2)
  const waiting = await queuedIn(next, "_INBOX.waiting")
  expect(run.waitingIn(A)).not.toContain(waiting)
  next.append(...inputRows(waiting))
  await run.until("the waiting message's answer", () => answers("_INBOX.waiting") > 0)
  const handled = answers("_INBOX.handled")
  send(3, "_INBOX.handled", 2)
  await run.until(
    "the repeat to be answered or queued again",
    () => answers("_INBOX.handled") > handled || runsOf("_INBOX.handled").length > 1,
  )
  expect(runsOf("_INBOX.handled").map(({ thread }) => thread)).toEqual([A])
})

test("in the shared app server, a damaged record of the older thread fails no message of the next one, and what a hook took there is looked up again", async () => {
  const { run, next, runsOf, send, answers, queuedIn, goOn } = await startSharedPod()
  const state = join(run.root, "state")
  const ended = (reply: string) =>
    completeLines(readFileSync(codexHostRecordsFile(state, POD_SESSION), "utf8"))
      .map((line) => JSON.parse(line))
      .flatMap(({ kind, payload }) =>
        kind === "completion" && payload.identity.eventId === `evt-${reply}` ? [payload] : [],
      )
  const endOf = async (seq: number, reply: string): Promise<readonly string[]> => {
    const isQueued = (): boolean => runsOf(reply).length > 0
    for (let tries = 1; !isQueued() && answers(reply) === 0; tries += 1) {
      send(seq, reply, tries)
      await run.until(
        `the end of try ${tries} of ${reply}`,
        () => isQueued() || answers(reply) > 0 || answers(reply, "nak") >= tries,
      )
    }
    if (answers(reply) === 0) next.append(...inputRows(await queuedIn(next, reply)))
    await run.until("the answer of the message", () => answers(reply) > 0)
    return ended(reply).map(({ outcome }) => outcome.kind)
  }

  const record = sharedCodexRecordFile(state, run.app.pid, A)
  const load = await readCodexSessionRecord(record)
  if (load?.generation === undefined) throw new Error("the older thread has no shared record")
  await goOn(() => writeFileSync(record, "{"))
  const inbox = codexInboxDirectory(state, A)
  const [handled] = ended("_INBOX.handled")
  const name = await putInbox(inbox, { content: "a card", cardIdentity: handled.identity })
  const { pid } = run.app
  const take = {
    id: crypto.randomUUID(),
    hook: { pid, started: "a hook that has ended" },
    codex: { pid, started: load.codex_started ?? "", generation: load.generation },
    turnId: null,
    toolUseId: null,
  }
  await takeInbox(inbox, "hook", undefined, (taken) => noteHookTake(inbox, taken, take))
  await noteHookFinished(inbox, take.id)

  expect(await endOf(2, "_INBOX.damaged")).toEqual(["conversation"])
  expect(await hookTakes(inbox, name)).toEqual([take])
  rmSync(record)
  expect(await endOf(3, "_INBOX.removed")).toEqual(["conversation"])
  expect(await hookTakes(inbox, name)).toEqual([])
})

test("a pod's session takes mail after an older thread's rollout is deleted, and keeps what its record says is handled", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const recorded = run.mail("evt-recorded", "shown, and recorded")
  await show(run, first, recorded)
  await run.kill()

  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.start(next)
  rmSync(first.path)
  await show(run, next, run.mail("evt-running", "sent while the session runs"))
  expect(await run.relay(recorded)).toBe("done")

  await run.kill()
  await run.start(next)
  await show(run, next, run.mail("evt-restarted", "sent after a restart"))
  expect(await run.relay(recorded)).toBe("done")
})

test("an older thread that Codex archived still counts for its pod's session", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const unrecorded = run.mail("evt-unrecorded", "shown, with a kill before its record")
  await showBeforeAKill(run, first, [unrecorded])
  const archive = join(run.home, "archived_sessions")
  mkdirSync(archive)
  renameSync(first.path, join(archive, basename(first.path)))

  await run.start(run.rollout({ thread: NEXT, made: 2 }))
  expect(await run.relay(unrecorded)).toBe("done")
})

test("an older thread that is there and cannot be read holds its pod session's mail, and the agent is told why once", async () => {
  const run = openPod()
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const unrecorded = run.mail("evt-unrecorded", "shown, with a kill before its record")
  await showBeforeAKill(run, first, [unrecorded])
  const disk = blockedPaths()
  disk.block(first.path)
  const later = join(run.root, "two-minutes-later")
  const preload = join(run.root, "clock.ts")
  writeFileSync(
    preload,
    `import { existsSync } from "node:fs"
    const now = Date.now
    Date.now = () => now() + (existsSync(${JSON.stringify(later)}) ? 120_000 : 0)
    `,
  )

  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.start(next, { preload })
  expect(run.takesNoMail()).toBe(true)
  writeFileSync(later, "")
  await run.until("the line that says why no message comes", () => run.waiting() > 0)
  await span(1_000, "a second line that must not come leaves no later fact to wait for")
  expect({ lines: run.waiting(), subscribed: run.subscribed() }).toEqual({
    lines: 1,
    subscribed: false,
  })

  const told = await run.postToolUse()
  expect(told.split("notice: Envoy inbound unavailable")).toHaveLength(2)
  expect(told).toContain(first.path)

  disk.release()
  await run.until("the session to take mail once the older thread can be read", run.subscribed)
  await show(run, next, run.mail("evt-after", "sent while the thread could not be read"))
  expect(await run.relay(unrecorded)).toBe("done")
  const after = await run.postToolUse()
  expect(after).toContain("notice: Envoy inbound restored")
  expect(after).not.toContain("notice: Envoy inbound unavailable")
})
