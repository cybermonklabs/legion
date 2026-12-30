import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  appendFileSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs"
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
import {
  recordTakenMessage,
  type TakenMessage,
  takenMarkerName,
  takenMessagesDirectory,
} from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import { blockedPaths } from "./blocked-paths"
import {
  codexConversations,
  hookContextRow,
  inputRows,
  type PersonOptions,
  type RelayedFrame,
  type RolloutRow,
  turnInterrupted,
  typedRows,
} from "./codex-record-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const FORK = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const SECOND_FORK = "01a2b5e1-9773-7183-b963-f5d38c7c3d98"
const TAKEN = "019c0000-0000-7000-8000-000000000001"
const ATTRIBUTED = "019c0000-0000-7000-8000-000000000002"
const ACCEPTED = "019c0000-0000-7000-8000-000000000003"
const COMMAND = "019c0000-0000-7000-8000-000000000004"
const HOUR = 3_600_000
const OLD_TOPIC = "notifications.team.old.all"
const ROLLBACK_TOPIC = "notifications.team.rollback.all"

const RESUME = { stream_id: "stream-1", seq: 7 }

const queueHistory = (directory: string, text: string): string =>
  join(directory, "sent", `${createHash("sha256").update(text).digest("hex")}.json`)

const FILE_STATES = {
  "can be read": () => undefined,
  "cannot be read at the first start": (file, disk) => disk.block(file),
  "is gone": (file) => rmSync(file),
  "is damaged": (file) => writeFileSync(file, "{"),
} as const satisfies Record<string, (file: string, disk: ReturnType<typeof blockedPaths>) => void>

function recordOldRun(
  directory: string,
  text: string,
  item: CodexInboxItem,
  take: TakenMessage,
  at: number,
): void {
  recordQueued(directory, text, item, at)
  const file = queueHistory(directory, text)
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

test.each([
  ["can be read", "done"],
  ["cannot be read at the first start", "done"],
  ["is gone", "queued"],
  ["is damaged", "queued"],
] as const)(
  "where the queue history of a person's message that Codex showed %s, a copy of the message is %s",
  async (state, fate) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    const words = "The words whose queue history is on disk."
    mkdirSync(join(run.state, "turns"))
    writeFileSync(
      userTurnStateFile(run.state, THREAD),
      JSON.stringify({ handled: [`${ATTRIBUTED}#1`], commands: [], rows: [] }),
    )
    const queuedAt = Date.now() - 2_000
    const inbox = codexInboxDirectory(run.state, THREAD)
    const item = { content: words, eventId: `event-${ATTRIBUTED}`, dispatchMessageId: ATTRIBUTED }
    recordQueued(inbox, words, item, queuedAt)
    journal.append(...inputRows(words, Bun.randomUUIDv7("hex", queuedAt + 50), queuedAt + 100))
    const disk = blockedPaths()
    FILE_STATES[state](queueHistory(inbox, words), disk)

    await run.start(journal)
    await disk.releaseSlowly()
    await run.until("the session to register", run.subscribed)
    expect(await run.relay(run.person(ATTRIBUTED, words))).toBe(fate)
  },
)

test.each([
  ["can be read", "done"],
  ["cannot be read at the first start", "done"],
  ["is gone", "queued"],
  ["is damaged", "queued"],
] as const)(
  "where the file with the whole words of another agent's long card %s, a copy of the card is %s",
  async (state, fate) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    const long = run.mail("evt-long", LONG)
    const files = join(run.state, "codex-long-messages")
    journal.append(...inputRows(fitArgument(run.card(long), files)))
    const [file = ""] = readdirSync(files)
    const disk = blockedPaths()
    FILE_STATES[state](join(files, file), disk)

    await run.start(journal)
    await disk.releaseSlowly()
    await run.until("the session to register", run.subscribed)
    expect(await run.relay(long)).toBe(fate)
  },
)

test.each(["github", "slack"])(
  "an older %s card hides the same source event under another envelope id",
  async (source) => {
    const topic = `notifications.${source}.acme.widgets.pr.7`
    const run = open(THREAD, { follows: [topic] })
    const journal = run.rollout({ made: 1 })
    const shownAt = Date.now() - HOUR
    const card = (eventId: string, sourceEventId: string): RelayedFrame => ({
      subject: topic,
      payload: JSON.stringify({
        event_id: eventId,
        source,
        source_event_id: sourceEventId,
        topic,
        dedupe_key: `${source}.${sourceEventId}`,
        issued_at: shownAt,
        payload_summary: "CI passed on the head",
      }),
    })
    const shown = card("first-envelope", "source-event")
    journal.append(...inputRows(run.card(shown)))
    await writeReplayState(replayStateFile(run.state, THREAD), {
      ledger: [{ event_id: "first-envelope", dedupe_key: `${source}.source-event`, at: shownAt }],
    })

    await run.start(journal)
    const frames = {
      sameEnvelope: shown,
      sameEvent: card("second-envelope", "source-event"),
      otherEvent: card("third-envelope", "another-event"),
    }
    expect(await run.fates(frames)).toEqual({
      sameEnvelope: "done",
      sameEvent: "done",
      otherEvent: "queued",
    })
  },
)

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
  ["at the upgrade", "can be read"],
  ["at an upgrade that cannot read its queue history at once", "cannot be read at the first start"],
  ["at a later start without the earlier release's queue records", "is gone"],
] as const)(
  "Codex takes a queued post that is only a pasted card for no card %s, and the plugin's own card of a message for one",
  async (_, state) => {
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

    const disk = blockedPaths()
    if (state === "cannot be read at the first start") disk.block(queueHistory(inbox, pasted))
    await run.start(journal)
    await disk.releaseSlowly()
    await run.until("the session to register", run.subscribed)
    if (state === "is gone") {
      await run.kill()
      rmSync(inbox, { recursive: true })
      await run.start(journal)
    }
    expect(await run.fates(frames)).toEqual({ event: "queued", post: "done", ownByTopic: "done" })
  },
)

test.each([
  ["its source", "can be read"],
  ["its source", "cannot be read at the first start"],
  ["the source of its source", "can be read"],
] as const)(
  "a fork takes a queued post of %s that is only a pasted card for no card, where the queue history %s",
  async (whose, state) => {
    const run = open(FORK)
    const event = run.mail("evt-pasted", "the build is green")
    const pasted = run.card(event)
    const inbox = codexInboxDirectory(run.state, THREAD)
    const queuedAt = Date.now() - 2_000
    const item = { content: pasted, dispatchMessageId: ATTRIBUTED }
    recordOldRun(inbox, pasted, item, { sessionId: THREAD, messageId: ATTRIBUTED }, queuedAt)
    let source = run.rollout({ thread: THREAD, made: 1 })
    source.append(...inputRows(pasted, Bun.randomUUIDv7("hex", queuedAt + 50), queuedAt + 100))
    if (whose === "the source of its source") {
      source = run.rollout({
        thread: SECOND_FORK,
        made: 2,
        base: source.here(),
        forkedFrom: source.thread,
      })
    }
    const fork = run.rollout({ made: 3, base: source.here(), forkedFrom: source.thread })
    const disk = blockedPaths()
    FILE_STATES[state](queueHistory(inbox, pasted), disk)

    await run.start(fork)
    await disk.releaseSlowly()
    await run.until("the session to register", run.subscribed)
    expect(await run.relay(event)).toBe("queued")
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

test.each(["is gone", "is damaged"] as const)(
  "Codex retains its takeover's follows and relay position when the old list %s",
  async (state) => {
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

    FILE_STATES[state](file)
    await run.start(journal)
    const first = run.firstRegistration()
    expect(first?.topics).toContain(OLD_TOPIC)
    expect(first?.delivery.resume).toEqual(RESUME)
  },
)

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

const OLDER_FILES = {
  "list of deliveries": (state: string) => replayStateFile(state, THREAD),
  "list of attempts": (state: string) => userTurnStateFile(state, THREAD),
  "mark of a taken message": (state: string) =>
    join(takenMessagesDirectory(state, THREAD), takenMarkerName(TAKEN)),
} as const

async function shownBeforeUpgrade(older: keyof typeof OLDER_FILES) {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const shown = run.mail("evt-shown", "the build is green")
  journal.append(...inputRows(run.card(shown)))
  await writeReplayState(replayStateFile(run.state, THREAD), { ledger: [] })
  await recordTakenMessage(run.state, { sessionId: THREAD, messageId: TAKEN })
  writeFileSync(
    userTurnStateFile(run.state, THREAD),
    JSON.stringify({ handled: [`${TAKEN}#1`], commands: [], rows: [] }),
  )
  return { run, journal, shown, file: OLDER_FILES[older](run.state) }
}

const olderFiles = Object.keys(OLDER_FILES) as readonly (keyof typeof OLDER_FILES)[]

test.each(olderFiles)(
  "Codex registers nothing while the earlier release's %s cannot be read",
  async (older) => {
    const { run, journal, shown, file } = await shownBeforeUpgrade(older)
    const disk = blockedPaths()
    disk.block(file)
    await run.start(journal)
    expect({ subscriptions: run.subscribed(), registrations: run.registrations.length }).toEqual({
      subscriptions: false,
      registrations: 0,
    })

    await disk.releaseSlowly()
    await run.until("the session to register once the old state is readable", run.subscribed)
    expect(await run.relay(shown)).toBe("done")
  },
)

test.each([
  ...olderFiles.map((older) => [older, "is damaged", "{"] as const),
  ["list of attempts", "names one without its number", '{"handled":["an-attempt"]}'],
] as const)("Codex takes its mail where the earlier release's %s %s", async (older, _, damage) => {
  const { run, journal, shown, file } = await shownBeforeUpgrade(older)
  writeFileSync(file, damage)
  await run.start(journal)
  expect(run.subscribed()).toBe(true)
  expect(await run.relay(shown)).toBe("done")
})
