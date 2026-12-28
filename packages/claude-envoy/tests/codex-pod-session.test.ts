import { expect, test } from "bun:test"
import { mkdirSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"
import { ROLE_TOPIC_PREFIX } from "@legion/contracts"
import { deliverSubject } from "@legion/envoy-client/consumer-delivery"
import { span } from "@legion/test-fixtures/wait"
import { roleStateFile } from "../src/session-identity"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  type RelayedFrame,
  type Rollout,
  turnStarted,
  writeRollout,
} from "./codex-record-fixture"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const open = codexConversations()
const { startSharedAppServer } = sharedCodexFixture()

const POD_SESSION = "019c0000-1234-7000-8000-000000000001"
const FIRST = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const SEND = "019c0000-0000-7000-8000-000000000001"
const ROLE = "team.keeper"

type Conversation = ReturnType<typeof open>

const openPod = (): Conversation =>
  open(FIRST, { podSession: POD_SESSION, follows: [ISSUE_MESSAGE_TOPIC] })

async function show(run: Conversation, journal: Rollout, frame: RelayedFrame): Promise<void> {
  const sent = run.send(frame)
  const queued = await run.nextRun()
  expect(queued.thread).toBe(journal.thread)
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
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

test("a /new goes on with the pod's session, and each message that waits or comes during it shows once, in the new thread", async () => {
  const run = openPod()
  const role = roleStateFile(run.state, POD_SESSION)
  mkdirSync(dirname(role), { recursive: true })
  writeFileSync(role, JSON.stringify({ session_id: POD_SESSION, role: ROLE }))
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const handled = run.mail("evt-handled", "shown in the first thread")
  await show(run, first, handled)
  const frames = {
    waiting: run.mail("evt-waiting", "in the first thread's queue at the /new"),
    asked: run.person(SEND, "Ship it."),
    direct: run.mail("evt-direct", "to the session during the /new"),
    toRole: run.mail("evt-role", "to the role during the /new", `${ROLE_TOPIC_PREFIX}${ROLE}`),
    toTopic: run.topicPost("evt-topic", "to the topic during the /new"),
  }
  const waiting = []
  for (const frame of [frames.waiting, frames.asked]) {
    waiting.push(run.send(frame))
    const queued = await run.nextRun()
    queued.end()
    expect(queued.thread).toBe(FIRST)
  }

  const next = run.rollout({ thread: NEXT, made: 2 })
  const before = run.registrations.at(-1)?.instance
  const claims = run.roleClaims.length
  await run.record(next)
  for (const frame of [frames.direct, frames.toRole, frames.toTopic]) run.send(frame)
  let runs = 3
  await run.until("the new thread to register and take its role back", async () => {
    for (; run.queuedRuns() > runs; runs += 1) (await run.nextRun()).end()
    const moved = run.registrations.at(-1)?.instance !== before
    return moved && run.subscribed() && run.roleClaims.length > claims
  })
  expect(waiting.flatMap((sent) => sent.answers())).not.toContain("done")

  for (const frame of Object.values(frames)) await show(run, next, frame)
  const shown = run.queuedRuns()
  expect(await run.fates({ handled, ...frames })).toEqual({
    handled: "done",
    waiting: "done",
    asked: "done",
    direct: "done",
    toRole: "done",
    toTopic: "done",
  })
  expect(run.queuedRuns()).toBe(shown)
  expect(run.releases).toEqual([])
  expect(run.roleClaims.at(-1)).toMatchObject({ role: ROLE, session_id: POD_SESSION })
  expect(run.registrations.at(-1)?.topics).toContain(ISSUE_MESSAGE_TOPIC)
})

test("in the shared app server, the next thread gets what still waits as the older one unloads, and nothing that it handled", async () => {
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
  const answers = (reply: string): number =>
    run.hub.published.filter(({ subject, payload }) => subject === reply && payload === "done")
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
  send(2, "_INBOX.waiting", 1)
  await queuedIn(first, "_INBOX.waiting")

  const relay = deliverSubject(POD_SESSION)
  const [older] = run.hub.openSubscribers(relay)
  await run.record(B, "beta", "startup", next.path)
  await run.end(A)
  await run.until("the next thread to take over the session's mail", () =>
    run.hub.openSubscribers(relay).some((subscriber) => subscriber !== older),
  )
  expect(run.hub.mostSubscribers.get(relay)).toBe(1)
  expect(answers("_INBOX.waiting")).toBe(0)

  send(2, "_INBOX.waiting", 2)
  next.append(...inputRows(await queuedIn(next, "_INBOX.waiting")))
  await run.until("the waiting message's answer", () => answers("_INBOX.waiting") > 0)
  const handled = answers("_INBOX.handled")
  send(3, "_INBOX.handled", 2)
  await run.until(
    "the repeat to be answered or queued again",
    () => answers("_INBOX.handled") > handled || runsOf("_INBOX.handled").length > 1,
  )
  expect(runsOf("_INBOX.handled").map(({ thread }) => thread)).toEqual([A])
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
  const kept = join(run.root, "kept.jsonl")
  renameSync(first.path, kept)
  mkdirSync(first.path)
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

  rmSync(first.path, { recursive: true })
  renameSync(kept, first.path)
  await run.until("the session to take mail once the older thread can be read", run.subscribed)
  await show(run, next, run.mail("evt-after", "sent while the thread could not be read"))
  expect(await run.relay(unrecorded)).toBe("done")
  const told = await run.postToolUse()
  expect(told.split("notice: Envoy inbound unavailable")).toHaveLength(2)
  expect(told).toContain(first.path)
})
