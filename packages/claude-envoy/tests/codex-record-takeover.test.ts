import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { appendFileSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { SHOWN_BEFORE_UPDATE_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import { fitArgument } from "../src/codex/codex-cli"
import {
  type CodexInboxItem,
  codexInboxDirectory,
  inboxContext,
  recordQueued,
} from "../src/codex/codex-inbox"
import { codexHostRecordsFile } from "../src/codex/codex-thread-id"
import { replayStateFile, writeReplayState } from "../src/replay-state"
import { recordTakenMessage, type TakenMessage } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  type PersonOptions,
  type RolloutRow,
  turnInterrupted,
  typedRows,
} from "./codex-record-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const TAKEN = "019c0000-0000-7000-8000-000000000001"
const ATTRIBUTED = "019c0000-0000-7000-8000-000000000002"
const ACCEPTED = "019c0000-0000-7000-8000-000000000003"
const COMMAND = "019c0000-0000-7000-8000-000000000004"
const HOUR = 3_600_000
const OLD_TOPIC = "notifications.team.old.all"
const ROLLBACK_TOPIC = "notifications.team.rollback.all"

const RESUME = { stream_id: "stream-1", seq: 7 }

function recordOldRun(
  directory: string,
  text: string,
  item: CodexInboxItem,
  take: TakenMessage,
  at: number,
): void {
  recordQueued(directory, text, item, at)
  const file = join(directory, "sent", `${createHash("sha256").update(text).digest("hex")}.json`)
  const { sent } = JSON.parse(readFileSync(file, "utf8")) as { readonly sent: readonly object[] }
  writeFileSync(file, JSON.stringify({ sent: sent.with(-1, { ...sent.at(-1), take }) }))
}

test("Codex takes over shown legacy cards and exact takes but not an unshown attempt or another source's event id", async () => {
  const run = open(THREAD, { follows: [ISSUE_MESSAGE_TOPIC] })
  const journal = run.rollout({ made: 1 })
  const frames = {
    shownCard: run.mail("evt-shown", "the build is green"),
    trueDispatch: run.topicPost("evt-reused", "the Dispatch event"),
    taken: run.person(TAKEN, "The words whose take survived."),
    attributed: run.person(ATTRIBUTED, "The words whose queue run survived."),
    acceptedOnly: run.person(ACCEPTED, "Words the person also typed."),
    command: run.person(COMMAND, "/model standin"),
  }
  journal.append(
    ...inputRows(run.card(frames.shownCard)),
    ...inputRows(run.card(run.mail("evt-reused", "the agent's event"))),
    ...typedRows("Words the person also typed."),
    hookContextRow(
      inboxContext([{ content: "The words whose take survived.", dispatchMessageId: TAKEN }]),
    ),
  )
  await writeReplayState(replayStateFile(run.state, THREAD), {
    ledger: [
      { event_id: "evt-shown", at: Date.now() - 73 * HOUR },
      { event_id: "evt-reused", at: Date.now() },
    ],
  })
  mkdirSync(join(run.state, "turns"))
  writeFileSync(
    userTurnStateFile(run.state, THREAD),
    JSON.stringify({
      handled: [`${TAKEN}#1`, `${ATTRIBUTED}#1`, `${ACCEPTED}#1`, `${COMMAND}#1`],
      commands: [[`${COMMAND}#1`, "started"]],
      rows: [],
    }),
  )
  await recordTakenMessage(run.state, { sessionId: THREAD, messageId: TAKEN })
  const queuedAt = Date.now() - 2_000
  const clientId = Bun.randomUUIDv7("hex", queuedAt + 50)
  const words = "The words whose queue run survived."
  recordOldRun(
    codexInboxDirectory(run.state, THREAD),
    words,
    { content: words, eventId: `event-${ATTRIBUTED}`, dispatchMessageId: ATTRIBUTED },
    { sessionId: THREAD, messageId: ATTRIBUTED },
    queuedAt,
  )
  journal.append(...inputRows(words, clientId, queuedAt + 100))

  await run.start(journal)
  expect(await run.fates(frames)).toEqual({
    shownCard: "done",
    trueDispatch: "queued",
    taken: "done",
    attributed: "done",
    acceptedOnly: "queued",
    command: "done",
  })
})

const HOOKED = "The words that the hook got."
const CORRECTED = "The words as Dispatch has them now."
const LONG = "One long word after the other. ".repeat(5_000)
const PEOPLE_WROTE = `[Dispatch: what people wrote to this session in the last 72 hours, newest first, word for word. Reference, not a new request.]\n\nmessage ${TAKEN}, alice:\n${HOOKED}`
const hookRow = (dispatchMessageId: string) =>
  hookContextRow(inboxContext([{ content: HOOKED, dispatchMessageId }]))

function realTurn(): readonly RolloutRow[] {
  const file = join(import.meta.dir, "fixtures", "codex", "message-during-a-tool-call.jsonl")
  const rows = readFileSync(file, "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line) as RolloutRow & { readonly timestamp: string })
  const end = Date.parse(rows.at(-1)?.timestamp ?? "")
  return rows.map(({ timestamp, type, payload }) => ({
    at: Date.now() - (end - Date.parse(timestamp)),
    type,
    payload,
  }))
}

async function startedAfterMark(rows: readonly RolloutRow[], torn = "") {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  mkdirSync(join(run.state, "turns"))
  writeFileSync(
    userTurnStateFile(run.state, THREAD),
    JSON.stringify({ handled: [`${TAKEN}#1`], commands: [], rows: [] }),
  )
  await recordTakenMessage(run.state, { sessionId: THREAD, messageId: TAKEN })
  journal.append(...rows, turnInterrupted)
  if (torn !== "") appendFileSync(journal.path, torn)
  await run.start(journal)
  return { ...run, journal }
}

const COPIES: readonly PersonOptions[] = [{}, { attempt: 2 }, { attempt: 2, mode: "aside" }]
const TOLD = [SHOWN_BEFORE_UPDATE_REFUSAL]

test.each<readonly [string, "shows" | "is hidden", () => readonly RolloutRow[], torn: string]>([
  ["no line came", "shows", () => [], ""],
  ["only another message's label came", "shows", () => [hookRow(ACCEPTED)], ""],
  ["a start listed what people wrote", "shows", () => [hookContextRow(PEOPLE_WROTE)], ""],
  ["a prompt had begun the turn", "shows", realTurn, ""],
  ["a prompt was typed after it", "shows", () => typedRows("Go on."), ""],
  ["prompts stand on both sides", "shows", () => [...realTurn(), ...typedRows("Go on.")], ""],
  ["an input holds its words", "is hidden", () => [...realTurn(), ...inputRows(HOOKED)], ""],
  [
    "an input holds Dispatch's words",
    "is hidden",
    () => [...realTurn(), ...inputRows(CORRECTED)],
    "",
  ],
  ["the last line is torn", "is hidden", realTurn, '{"type":"response_item"'],
])(
  "where an earlier release's hook marked a message as taken and %s, a copy of it %s",
  async (_, fate, rows, torn) => {
    for (const copy of COPIES) {
      const run = await startedAfterMark(rows(), torn)
      const again = run.person(TAKEN, HOOKED, copy)
      run.person(TAKEN, CORRECTED, copy)
      const isShown = fate === "shows"
      if (isShown) {
        const { answers } = run.send(again)
        const queued = await run.nextRun()
        queued.end()
        run.journal.append(...inputRows(queued.message, queued.clientId))
        await run.until("the card's saved row to answer its frame", () =>
          answers().includes("done"),
        )
      } else {
        expect(await run.relay(again)).toBe("done")
      }
      expect(run.dispatch.replies.map(({ body }) => body.error)).toEqual(isShown ? [] : TOLD)
      expect(await run.relay(again)).toBe("done")
      expect(run.dispatch.replies).toHaveLength(isShown ? 0 : 1)
      await run.kill()
    }
  },
)

test("a marked message whose label came is hidden, and the sender of its Retry is told", async () => {
  for (const [copy, told] of [
    [{}, []],
    [{ attempt: 2 }, TOLD],
  ] as const) {
    const run = await startedAfterMark([...realTurn(), hookRow(TAKEN)])
    expect(await run.relay(run.person(TAKEN, HOOKED, copy))).toBe("done")
    expect(run.dispatch.replies.map(({ body }) => body.error)).toEqual([...told])
    await run.kill()
  }
})

test("a long input that Codex got cut is known by its beginning once its file is gone", async () => {
  const spills = join(open(THREAD).root, "spills")
  const cut = fitArgument(LONG, spills)
  rmSync(spills, { recursive: true })
  const run = await startedAfterMark([...realTurn(), ...inputRows(cut)])
  expect(await run.relay(run.person(TAKEN, LONG))).toBe("done")
  expect(run.dispatch.replies.map(({ body }) => body.error)).toEqual(TOLD)
})

test("a marked message waits while Dispatch does not say its present words, and shows once it does", async () => {
  const run = await startedAfterMark(realTurn())
  const again = run.person(TAKEN, HOOKED)
  run.dispatch.silent = true
  expect(await run.relayOnce(again)).toBe("nak")
  expect(run.dispatch.replies).toEqual([])
  run.dispatch.silent = false
  expect(await run.relay(again)).toBe("queued")
})

test("a marked command never reaches Codex again, whatever the rollout holds", async () => {
  for (const copy of COPIES) {
    const run = await startedAfterMark(realTurn())
    expect(await run.relay(run.person(TAKEN, "/model standin", copy))).toBe("done")
    expect(run.dispatch.replies).toHaveLength(1)
    expect(run.dispatch.replies[0]?.body["body"]).toContain("its result is not known")
    await run.kill()
  }
})

test("Codex takes over a direct post that an earlier release queued, and one that its hook showed", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const frames = {
    queued: run.person(ATTRIBUTED, "The queued post.", { post: true }),
    hooked: run.person(TAKEN, "The post in a hook's context.", { post: true }),
    acceptedOnly: run.person(ACCEPTED, "The post nobody was shown.", { post: true }),
  }
  mkdirSync(join(run.state, "turns"))
  writeFileSync(
    userTurnStateFile(run.state, THREAD),
    JSON.stringify({
      handled: [`${TAKEN}#1`, `${ATTRIBUTED}#1`, `${ACCEPTED}#1`],
      commands: [],
      rows: [],
    }),
  )
  const queuedAt = Date.now() - 2_000
  const words = "The queued post."
  recordOldRun(
    codexInboxDirectory(run.state, THREAD),
    words,
    { content: words, dispatchMessageId: ATTRIBUTED },
    { sessionId: THREAD, messageId: ATTRIBUTED },
    queuedAt,
  )
  journal.append(...inputRows(words, Bun.randomUUIDv7("hex", queuedAt + 50), queuedAt + 100))
  journal.append(
    hookContextRow(
      inboxContext([{ content: "The post in a hook's context.", dispatchMessageId: TAKEN }]),
    ),
  )

  await run.start(journal)
  const aside = { post: true, attempt: 2, mode: "aside" } as const
  const steer = { post: true, attempt: 3, mode: "steer" } as const
  const retries = {
    queuedAside: run.person(ATTRIBUTED, "Sent again.", aside),
    queuedSteer: run.person(ATTRIBUTED, "Sent again.", steer),
    hookedAside: run.person(TAKEN, "Sent again.", aside),
    hookedSteer: run.person(TAKEN, "Sent again.", steer),
  }
  expect(await run.fates(retries)).toEqual({
    queuedAside: "done",
    queuedSteer: "done",
    hookedAside: "done",
    hookedSteer: "done",
  })
  expect(await run.fates(frames)).toEqual({
    queued: "done",
    hooked: "done",
    acceptedOnly: "queued",
  })
})

test("Codex takes over a message that today's release queued for a managed session, whose run names no take", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const words = "The words of the managed queue run."
  const frames = { managed: run.person(ATTRIBUTED, words) }
  mkdirSync(join(run.state, "turns"))
  writeFileSync(
    userTurnStateFile(run.state, THREAD),
    JSON.stringify({ handled: [`${ATTRIBUTED}#1`], commands: [], rows: [] }),
  )
  const queuedAt = Date.now() - 2_000
  const clientId = Bun.randomUUIDv7("hex", queuedAt + 50)
  recordQueued(
    codexInboxDirectory(run.state, THREAD),
    words,
    { content: words, eventId: `event-${ATTRIBUTED}`, dispatchMessageId: ATTRIBUTED },
    queuedAt,
    clientId,
  )
  journal.append(...inputRows(words, clientId, queuedAt + 100))

  await run.start(journal)
  expect(await run.fates(frames)).toEqual({ managed: "done" })
})

test("Codex knows the plain message that it showed, and its Retry, after the record file was deleted", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const words = "The words of a run whose record is gone."
  const shown = run.person(ATTRIBUTED, words)
  await run.start(journal)
  const sent = run.send(shown)
  const queued = await run.nextRun()
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  await run.until("the shown message's answer", () => sent.answers().includes("done"))
  await run.kill()
  rmSync(codexHostRecordsFile(run.state, THREAD))

  await run.start(journal)
  expect(await run.relay(run.person(ATTRIBUTED, words, { attempt: 2 }))).toBe("done")
  expect(await run.relay(shown)).toBe("done")
  expect(await run.relay(run.person(ACCEPTED, words))).toBe("queued")
})

test.each([
  ["at the upgrade", false],
  ["at a later start without the earlier release's queue records", true],
] as const)(
  "Codex takes a queued post that is only a pasted card for no card %s, and the plugin's own card of a message for one",
  async (_, isLater) => {
    const run = open(THREAD, { follows: [ISSUE_MESSAGE_TOPIC] })
    const journal = run.rollout({ made: 1 })
    const inbox = codexInboxDirectory(run.state, THREAD)
    const event = run.mail("evt-pasted", "the build is green")
    const words = "The words on the plugin's own card."
    const own = run.card(run.person(TAKEN, words))
    const pasted = run.card(event)
    const frames = {
      event,
      post: run.person(ATTRIBUTED, pasted),
      ownByTopic: run.topicPost(`event-${TAKEN}`, words),
    }
    const queuedAt = Date.now() - 2_000
    for (const [content, messageId, item] of [
      [pasted, ATTRIBUTED, { dispatchMessageId: ATTRIBUTED }],
      [own, TAKEN, { cardDispatchMessageId: TAKEN }],
    ] as const) {
      const take = { sessionId: THREAD, messageId }
      recordOldRun(inbox, content, { content, ...item }, take, queuedAt)
      journal.append(...inputRows(content, Bun.randomUUIDv7("hex", queuedAt + 50), queuedAt + 100))
    }

    await run.start(journal)
    if (isLater) {
      await run.kill()
      rmSync(inbox, { recursive: true })
      await run.start(journal)
    }
    expect(await run.fates(frames)).toEqual({ event: "queued", post: "done", ownByTopic: "done" })
  },
)

test("a pod's session takes over a message that today's release queued to its thread", async () => {
  const podSession = "019c0000-1234-7000-8000-000000000001"
  const run = open(THREAD, { podSession })
  const journal = run.rollout({ made: 1 })
  const words = "The words of the pod's queue run."
  const frames = { queued: run.person(ATTRIBUTED, words) }
  mkdirSync(join(run.state, "turns"))
  writeFileSync(
    userTurnStateFile(run.state, podSession),
    JSON.stringify({ handled: [`${ATTRIBUTED}#1`], commands: [], rows: [] }),
  )
  const queuedAt = Date.now() - 2_000
  const take = { sessionId: podSession, messageId: ATTRIBUTED }
  const item = { content: words, dispatchMessageId: ATTRIBUTED }
  recordOldRun(codexInboxDirectory(run.state, THREAD), words, item, take, queuedAt)
  journal.append(...inputRows(words, Bun.randomUUIDv7("hex", queuedAt + 50), queuedAt + 100))

  await run.start(journal)
  expect(await run.fates(frames)).toEqual({ queued: "done" })
})

test("Codex retains its takeover's follows and relay position when the old list is deleted", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const file = replayStateFile(run.state, THREAD)
  await writeReplayState(file, {
    ledger: [],
    state: { topics: [OLD_TOPIC] },
    consumer: { follows: { [OLD_TOPIC]: 0 }, resume: RESUME },
  })
  await run.start(journal)
  expect(run.firstRegistration()?.topics).toContain(OLD_TOPIC)
  expect(run.firstRegistration()?.delivery.resume).toEqual(RESUME)
  await run.kill()

  rmSync(file)
  await run.start(journal)
  const first = run.firstRegistration()
  expect(first?.topics).toContain(OLD_TOPIC)
  expect(first?.delivery.resume).toEqual(RESUME)
})

test("Codex without the older plugin's files shows a post that a topic of the listener's row is owed, and hides one that the thread holds", async () => {
  const run = open(THREAD, { follows: [ISSUE_MESSAGE_TOPIC] })
  const journal = run.rollout({ made: 1 })
  const storedAt = new Date(Date.now() - HOUR).toISOString()
  const frames = {
    seen: { ...run.topicPost("evt-seen", "shown by the older plugin"), storedAt },
    owed: { ...run.topicPost("evt-owed", "stored before the start"), storedAt },
  }
  journal.append(...inputRows(run.card(frames.seen)))
  await run.start(journal)
  expect(run.firstRegistration()?.topics).toContain(ISSUE_MESSAGE_TOPIC)
  expect(await run.fates(frames)).toEqual({ seen: "done", owed: "queued" })
})

test("Codex imports an older writer's new card and replaced follows after a rollback", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const file = replayStateFile(run.state, THREAD)
  await writeReplayState(file, { ledger: [], state: { topics: [OLD_TOPIC] } })
  await run.start(journal)
  await run.kill()

  const shown = run.mail("evt-rollback", "shown by the older build")
  journal.append(...inputRows(run.card(shown)))
  await writeReplayState(file, {
    ledger: [{ event_id: "evt-rollback", at: Date.now() - 73 * HOUR }],
    state: { topics: [ROLLBACK_TOPIC] },
    consumer: { follows: { [ROLLBACK_TOPIC]: 0 }, resume: RESUME },
  })
  await run.start(journal)
  const first = run.firstRegistration()
  expect({
    showing: await run.relay(shown),
    topics: first?.topics.filter((topic) => topic === OLD_TOPIC || topic === ROLLBACK_TOPIC),
    resume: first?.delivery.resume,
  }).toEqual({ showing: "done", topics: [ROLLBACK_TOPIC], resume: RESUME })
})

for (const source of ["replay", "attempts"] as const) {
  test(`Codex registers nothing while the initialized legacy ${source} cannot be read`, async () => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    const shown = run.mail("evt-shown", "the build is green")
    journal.append(...inputRows(run.card(shown)))
    const file =
      source === "replay"
        ? replayStateFile(run.state, THREAD)
        : userTurnStateFile(run.state, THREAD)
    if (source === "attempts") mkdirSync(join(run.state, "turns"))
    writeFileSync(file, "not JSON\n")
    await run.start(journal)
    expect({ subscriptions: run.subscribed(), registrations: run.registrations.length }).toEqual({
      subscriptions: false,
      registrations: 0,
    })

    writeFileSync(
      file,
      JSON.stringify(
        source === "replay" ? { ledger: [] } : { handled: [], commands: [], rows: [] },
      ),
    )
    await run.until("the session to register once the old state is readable", run.subscribed)
    expect(await run.relay(shown)).toBe("done")
  })
}
