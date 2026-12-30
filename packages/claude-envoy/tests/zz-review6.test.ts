import { expect, test } from "bun:test"
import { mkdirSync, readdirSync, renameSync, rmdirSync, writeFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { span } from "@legion/test-fixtures/wait"
import { codexInboxDirectory, recordQueued } from "../src/codex/codex-inbox"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import { roleStateFile } from "../src/session-identity"
import { userTurnStateFile } from "../src/user-turn-state"
import {
  codexConversations,
  inputRows,
  type RelayedFrame,
  type Rollout,
  turnInterrupted,
  turnStarted,
} from "./codex-record-fixture"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"
const PERSON = "019c0000-0000-7000-8000-000000000002"
const HOUR = 3_600_000

test("G1 a managed worker's card that waits in Codex's queue is not queued again after the plugin alone was killed", async () => {
  const run = open(THREAD, { managed: true })
  const journal = run.rollout({ made: 1 })
  journal.append(turnStarted)
  const env = { ...run.managedRole(journal), ...run.nativeQueue() }
  await run.start(journal, { env })
  const frame = run.mail("evt-card", "the build is green")
  const sent = run.send(frame)
  const first = await run.nextNativeRun()
  await span(3_000, "an answer")
  console.log("G1 first", first.message.includes("the build is green"), JSON.stringify(sent.answers()))
  await run.kill()
  let again: { message: string; clientId: string } | undefined
  void run.nextNativeRun().then((one) => (again = one), () => undefined)
  await run.start(journal, { env })
  const repeat = run.send(frame)
  await span(12_000, "a second submission")
  console.log("G1 again", again?.message.includes("the build is green"), again?.clientId === first.clientId, JSON.stringify(repeat.answers()))
  expect(again).toBeUndefined()
}, 60_000)

for (const source of ["github", "slack"] as const) {
  test(`G2 an older ${source} card hides the same source event under another envelope id`, async () => {
    const topic = `notifications.${source}.cybermonklabs.legion.pr.1`
    const run = open(THREAD, { follows: [topic] })
    const journal = run.rollout({ made: 1 })
    const event = (eventId: string, of: string): RelayedFrame => ({
      subject: topic,
      payload: JSON.stringify({
        event_id: eventId,
        source,
        source_event_id: of,
        topic,
        dedupe_key: `${source}.${of}`,
        issued_at: Date.now() - HOUR,
        payload_summary: "CI passed on the head",
      }),
    })
    journal.append(...inputRows(run.card(event("first-envelope", "source-event"))))
    await writeReplayState(replayStateFile(run.state, THREAD), {
      ledger: [{ event_id: "first-envelope", dedupe_key: `${source}.source-event`, at: Date.now() - HOUR }],
    })
    await run.start(journal)
    const fates = await run.fates({
      sameEnvelope: event("first-envelope", "source-event"),
      sameEvent: event("second-envelope", "source-event"),
      otherEvent: event("third-envelope", "another-event"),
    })
    console.log("G2", source, JSON.stringify(fates))
    expect(fates).toEqual({ sameEnvelope: "done", sameEvent: "done", otherEvent: "queued" })
  }, 60_000)
}

for (const blocked of [false, true]) {
  test(`G3 a person's message that today's release queued stays handled, its queue history ${blocked ? "unreadable at the first start only" : "readable"}`, async () => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    const words = "The words whose queue run survived."
    mkdirSync(join(run.state, "turns"), { recursive: true })
    writeFileSync(
      userTurnStateFile(run.state, THREAD),
      JSON.stringify({ handled: [`${PERSON}#1`], commands: [], rows: [] }),
    )
    const at = Date.now() - 2_000
    const inbox = codexInboxDirectory(run.state, THREAD)
    recordQueued(inbox, words, { content: words, eventId: `event-${PERSON}`, dispatchMessageId: PERSON }, at)
    journal.append(...inputRows(words, Bun.randomUUIDv7("hex", at + 50), at + 100))
    const [name] = readdirSync(join(inbox, "sent"))
    const file = join(inbox, "sent", name ?? "")
    if (blocked) {
      renameSync(file, join(inbox, "kept.json"))
      mkdirSync(file)
    }
    await run.start(journal)
    console.log("G3", blocked, "takes no mail:", run.takesNoMail())
    if (blocked) {
      rmdirSync(file)
      renameSync(join(inbox, "kept.json"), file)
    }
    await run.until("the session to register", run.subscribed)
    const fate = await run.relay(run.person(PERSON, words))
    console.log("G3", blocked, fate)
    expect(fate).toBe("done")
  }, 60_000)
}

test("G5 with a role, a card in the queue of an interrupted thread shows once over a /new and a resume", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  const file = roleStateFile(run.state, THREAD)
  mkdirSync(dirname(file), { recursive: true })
  writeFileSync(file, JSON.stringify({ session_id: THREAD, role: "team.keeper" }))
  await run.start(first)
  const holds = ({ thread }: Rollout) =>
    run.until("the role", () => run.subscribed(thread) && run.roleClaims.at(-1)?.session_id === thread)
  await holds(first)
  first.append(turnStarted, turnInterrupted)
  const frame = run.mail("evt-interrupted", "the build is green")
  const sent = run.send(frame)
  const queued = await run.nextRun()
  queued.end()
  await span(3_000, "an answer")
  console.log("G5 before /new", JSON.stringify(sent.answers()), "waits in Codex:", queued.waits())

  const next = run.rollout({ thread: NEXT, made: 2 })
  await run.record(next)
  await holds(next)
  const item = JSON.parse(frame.payload)
  const subject = legacyAgentSubject(NEXT)
  const copy = {
    subject,
    payload: JSON.stringify({ ...item, topic: subject, dedupe_key: `agent.takeover.${item.event_id}` }),
    scopeSubject: frame.subject,
  }
  const moved = run.send(copy)
  let second: { thread: string | undefined; message: string } | undefined
  void run.nextRun().then((one) => {
    second = one
    one.end()
    next.append(...inputRows(one.message, one.clientId))
  }, () => undefined)
  await span(12_000, "a showing in the next session")
  console.log("G5 after /new", second?.thread === NEXT, JSON.stringify(moved.answers()), "still waits in the first thread:", queued.waits())
  expect({ showsInNext: second !== undefined, waitsInFirst: queued.waits() }).not.toEqual({ showsInNext: true, waitsInFirst: true })
}, 60_000)
