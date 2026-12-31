import { expect, test } from "bun:test"
import {
  mkdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { basename, join } from "node:path"
import { addCardMarks } from "@legion/envoy-client/host/card-correlation"
import { identityFromCard } from "@legion/envoy-client/host/legacy-takeover"
import { span } from "@legion/test-fixtures/wait"
import { codexInboxDirectory, inboxContext, putInbox, takeInbox } from "../src/codex/codex-inbox"
import {
  codexConversations,
  compacted,
  hookContextRow,
  inputRows,
  NO_ANSWER,
  type RelayedFrame,
  type Rollout,
  type RolloutRow,
  turnStarted,
  typedRows,
  userRow,
} from "./codex-record-fixture"
import { ISSUE_MESSAGE_TOPIC } from "./dispatch-frames"

const open = codexConversations()

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const FORK = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const BACK_ONCE = "01a2b5db-0565-7460-a468-dcea635978fe"
const BACK_TWICE = "01a2b5e1-9773-7183-b963-f5d38c7c3d98"
const SEND = "019c0000-0000-7000-8000-000000000001"

test("no card is shown again from before a go-back, between two of them, or before a compaction", async () => {
  const run = open(THREAD)
  const cards = {
    kept: run.mail("evt-kept", "shown before the point the person went back to"),
    rewound: run.mail("evt-rewound", "shown after that point"),
    between: run.mail("evt-between", "shown between the two go-backs"),
    compactedAway: run.mail("evt-compacted", "shown before the compaction"),
    unseen: run.mail("evt-unseen", "never shown"),
  }
  const first = run.rollout({ made: 1 })
  first.append(...inputRows(run.card(cards.kept)))
  const base = first.here()
  first.append(...inputRows(run.card(cards.rewound)))
  const second = run.rollout({ made: 2, suffix: BACK_ONCE, base })
  second.append(...inputRows(run.card(cards.between)))
  const third = run.rollout({ made: 3, suffix: BACK_TWICE, base: second.here() })
  third.append(...inputRows(run.card(cards.compactedAway)), compacted)
  await run.start(third)
  expect(await run.fates(cards)).toEqual({
    kept: "done",
    rewound: "done",
    between: "done",
    compactedAway: "done",
    unseen: "queued",
  })
})

test("a person's message that Codex wrote after two go-backs is not shown again after a kill before its record", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  first.append(...typedRows("Start here."))
  await run.start(first)
  const second = run.rollout({ made: 2, suffix: BACK_ONCE, base: first.here() })
  const third = run.rollout({ made: 3, suffix: BACK_TWICE, base: second.here() })
  const asked = run.person(SEND, "Ship it.")
  run.send(asked)
  const queued = await run.nextRun()
  await run.kill()
  third.append(...inputRows(queued.message, queued.clientId))
  await run.start(first)
  expect(await run.relay(asked)).toBe("done")
})

test("a turn that starts after a go-back is seen with no new SessionStart, so a card waits for the hook", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const second = run.rollout({ made: 2, suffix: BACK_ONCE, base: first.here() })
  second.append(turnStarted)
  run.send(run.mail("evt-live", "the build is green"))
  await run.until(
    "the card to wait for the hook or be handed to codex queue",
    () => run.waiting() > 0 || run.queuedRuns() > 0,
  )
  expect(run.queuedRuns()).toBe(0)
})

test("a fork is not shown what it inherited, and is shown what its source got later or had taken back", async () => {
  const run = open(FORK, { follows: [ISSUE_MESSAGE_TOPIC] })
  const messages = {
    early: run.mail("evt-early", "shown before the source went back"),
    recent: run.mail("evt-recent", "shown after the source went back"),
    marked: run.mail("evt-marked", "shown to the source with its marks"),
    hooked: run.mail("evt-hooked", "shown to the source by a hook, after a person's words"),
    later: run.topicPost("evt-later", "shown to the source after the fork"),
    takenBack: run.mail("evt-taken-back", "rewound in the source before the fork"),
    quoted: run.mail("evt-quoted", "only quoted by that person"),
  }
  const sourceCard = (frame: RelayedFrame): string => run.card(frame).replaceAll(FORK, THREAD)
  const source = run.rollout({ thread: THREAD, made: 1 })
  source.append(...inputRows(run.card(messages.early)))
  const kept = source.here()
  source.append(...inputRows(run.card(messages.takenBack)))
  const back = run.rollout({ thread: THREAD, made: 2, suffix: BACK_ONCE, base: kept })
  back.append(...inputRows(run.card(messages.recent)))
  const marked = sourceCard(messages.marked)
  const named = identityFromCard({ sessionId: THREAD, journalId: THREAD }, marked)
  if (named === undefined) throw new Error("the source's card names no message")
  back.append(...inputRows(addCardMarks(marked, named, "the source's secret")))
  const inbox = codexInboxDirectory(run.state, THREAD)
  const words = `Is this one yours?\n\n${sourceCard(messages.quoted)}`
  await putInbox(inbox, { content: words, dispatchMessageId: SEND })
  await putInbox(inbox, { content: sourceCard(messages.hooked), eventId: "evt-hooked" })
  const taken = await takeInbox(inbox, "hook")
  back.append(hookContextRow(inboxContext(taken.map(({ item }) => item))))
  const fork = run.rollout({ made: 3, base: back.here(), forkedFrom: THREAD })
  back.append(...inputRows(run.card(messages.later)))
  await run.start(fork)
  expect(await run.fates(messages)).toEqual({
    early: "done",
    recent: "done",
    marked: "done",
    hooked: "done",
    later: "queued",
    takenBack: "queued",
    quoted: "queued",
  })
})

test("a go-back inside a fork to before the fork keeps what the fork inherited from being shown again", async () => {
  const run = open(FORK)
  const cards = {
    inherited: run.mail("evt-inherited", "shown to the source before the fork"),
    later: run.mail("evt-later", "shown to the source after the fork"),
  }
  const source = run.rollout({ thread: THREAD, made: 1 })
  const beforeInherited = source.here()
  source.append(...inputRows(run.card(cards.inherited)))
  run.rollout({ made: 2, base: source.here(), forkedFrom: THREAD })
  source.append(...inputRows(run.card(cards.later)))
  const back = run.rollout({ made: 3, suffix: BACK_ONCE, base: beforeInherited })
  await run.start(back)
  expect(await run.fates(cards)).toEqual({ inherited: "done", later: "queued" })
})

const DAMAGE: Readonly<Record<string, (path: string, whole: Buffer) => void>> = {
  "is missing": (path) => rmSync(path),
  "cannot be read as a file": (path) => {
    rmSync(path)
    mkdirSync(path)
  },
  "ends before the point its successor names": (path, whole) =>
    writeFileSync(path, whole.subarray(0, Math.floor(whole.length / 2))),
  "holds a row that is not JSON": (path, whole) => {
    const broken = Buffer.from(whole)
    broken[whole.indexOf("\n") + 1] = "x".charCodeAt(0)
    writeFileSync(path, broken)
  },
}

test.each(Object.keys(DAMAGE))(
  "a fork takes no mail while a rollout behind it %s, and shows nothing again once it can be read",
  async (damage) => {
    const run = open(FORK)
    const inherited = run.mail("evt-inherited", "shown to the source before the fork")
    const source = run.rollout({ thread: THREAD, made: 1 })
    source.append(...inputRows(run.card(inherited)))
    const back = run.rollout({ thread: THREAD, made: 2, suffix: BACK_ONCE, base: source.here() })
    const fork = run.rollout({ made: 3, base: back.here(), forkedFrom: THREAD })
    const whole = readFileSync(source.path)
    const spoil = DAMAGE[damage]
    if (spoil === undefined) throw new Error(`no damage named ${damage}`)
    spoil(source.path, whole)

    await run.start(fork)
    const sent = run.send(inherited)
    await run.until(
      "the card to be handed over or answered, or word that the session takes no mail",
      () => run.queuedRuns() > 0 || sent.answers().includes("done") || run.takesNoMail(),
    )
    expect(run.queuedRuns()).toBe(0)
    expect(sent.answers()).not.toContain("done")

    rmSync(source.path, { recursive: true, force: true })
    writeFileSync(source.path, whole)
    await run.until("the session to take mail once its history can be read", run.subscribed)
    expect(await run.relay(inherited)).toBe("done")
  },
)

test("a fork takes mail once a broken row behind it is put right in the same file", async () => {
  const run = open(FORK)
  const inherited = run.mail("evt-inherited", "shown to the source before the fork")
  const source = run.rollout({ thread: THREAD, made: 1 })
  source.append(...inputRows(run.card(inherited)))
  source.append(...typedRows("Go on. ".repeat(1_000)))
  const fork = run.rollout({ made: 2, base: source.here(), forkedFrom: THREAD })
  const whole = readFileSync(source.path)
  DAMAGE["holds a row that is not JSON"]?.(source.path, whole)
  await run.start(fork)
  expect(run.takesNoMail()).toBe(true)

  writeFileSync(source.path, whole)
  await run.until("the session to take mail once its history can be read", run.subscribed)
  expect(await run.relay(inherited)).toBe("done")
})

test("a fork takes mail although the first row of the rollout behind it is broken", async () => {
  const run = open(FORK)
  const cards = {
    inherited: run.mail("evt-inherited", "shown to the source before the fork"),
    unseen: run.mail("evt-unseen", "never shown"),
  }
  const source = run.rollout({ thread: THREAD, made: 1 })
  source.append(...inputRows(run.card(cards.inherited)))
  const fork = run.rollout({ made: 2, base: source.here(), forkedFrom: THREAD })
  const broken = readFileSync(source.path)
  broken[0] = "x".charCodeAt(0)
  writeFileSync(source.path, broken)
  await run.start(fork)
  expect(run.takesNoMail()).toBe(false)
  expect(await run.fates(cards)).toEqual({ inherited: "done", unseen: "queued" })
})

test("a fork takes mail although the rollout behind it names a history that nothing can go on from", async () => {
  const run = open(FORK)
  const cards = {
    inherited: run.mail("evt-inherited", "shown to the source before the fork"),
    unseen: run.mail("evt-unseen", "never shown"),
  }
  const source = run.rollout({
    thread: THREAD,
    made: 1,
    base: { thread_id: "no thread", end_ordinal_exclusive: 0, end_byte_offset: 0 },
  })
  source.append(...inputRows(run.card(cards.inherited)))
  await run.start(run.rollout({ made: 2, base: source.here(), forkedFrom: THREAD }))
  expect(run.takesNoMail()).toBe(false)
  expect(await run.fates(cards)).toEqual({ inherited: "done", unseen: "queued" })
  const rollout = realpathSync(source.path)
  expect(run.logs(`the start of the Codex rollout ${rollout} is damaged`)).toBe(true)
})

type Conversation = ReturnType<typeof open>

async function handed(
  run: Conversation,
  card: RelayedFrame,
): Promise<{ readonly answers: () => string[]; readonly rows: readonly RolloutRow[] }> {
  const before = run.queuedRuns()
  const { answers } = run.send(card)
  await run.until(
    "the card to be handed to Codex, or word that it waits for the session's history",
    () => run.queuedRuns() > before || run.waitsForRecords(),
  )
  expect(run.queuedRuns()).toBe(before + 1)
  const queued = await run.nextRun()
  queued.end()
  return { answers, rows: inputRows(queued.message, queued.clientId) }
}

async function shown(run: Conversation, journal: Rollout, card: RelayedFrame): Promise<void> {
  const { answers, rows } = await handed(run, card)
  journal.append(...rows)
  await run.until("the shown card's answer", () => answers().includes("done"))
}

function archived(run: Conversation, { path }: Rollout): string {
  const archive = join(run.home, "archived_sessions")
  mkdirSync(archive, { recursive: true })
  return join(archive, basename(path))
}

test("a rollout archived while Codex writes to it still answers for its rows, also after a restart", async () => {
  const run = open(THREAD)
  const cards = {
    before: run.mail("evt-before", "shown before the move"),
    after: run.mail("evt-after", "shown after the move"),
    unrecorded: run.mail("evt-unrecorded", "shown after the move, with a kill before its record"),
  }
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  await shown(run, journal, cards.before)

  renameSync(journal.path, archived(run, journal))
  await shown(run, journal, cards.after)
  expect(await run.relay(cards.before)).toBe("done")

  const { rows } = await handed(run, cards.unrecorded)
  await run.kill()
  journal.append(...rows)
  await run.start(journal)
  expect(await run.fates(cards)).toEqual({ before: "done", after: "done", unrecorded: "done" })
})

const LEFT_BEHIND: Readonly<
  Record<string, (run: Conversation, journal: Rollout, whole: Buffer) => void>
> = {
  "nothing in its place": () => undefined,
  "a copy at its old path": (_run, { path }, whole) => writeFileSync(path, whole),
  "a copy in the archive": (run, journal, whole) => writeFileSync(archived(run, journal), whole),
}

test.each(Object.keys(LEFT_BEHIND))(
  "each card still reaches Codex once its rollout is deleted, but the lost file's rows answer nothing, with %s",
  async (left) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    await shown(run, journal, run.mail("evt-before", "shown before the deletion"))
    const whole = readFileSync(journal.path)
    rmSync(journal.path)
    const leave = LEFT_BEHIND[left]
    if (leave === undefined) throw new Error(`nothing named ${left} to leave behind`)
    leave(run, journal, whole)

    const { answers, rows } = await handed(run, run.mail("evt-after", "shown after the deletion"))
    journal.append(...rows)
    await run.until("the lost file's row to be refused", run.waitsForRecords)
    await span(1_000, "an answer that must not come leaves no later fact to wait for")
    expect(answers()).not.toContain("done")
    expect(run.queuedRuns()).toBe(2)

    run.send(run.mail("evt-next", "sent after a row that nothing confirms"))
    expect((await run.nextRun()).message).toContain("sent after a row that nothing confirms")
  },
)

test("a card whose rollout is moved away and back is answered once it is back, the next one goes on meanwhile, and neither shows twice", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const cards = {
    moved: run.mail("evt-moved", "shown while the rollout is away"),
    behind: run.mail("evt-behind", "sent while the rollout is away"),
  }
  const sessions = join(run.home, "sessions")
  const away = join(run.root, "sessions-away")
  const moved = await handed(run, cards.moved)
  renameSync(sessions, away)
  journal.append(...moved.rows)
  await run.until("the moved file's row to be refused", run.waitsForRecords)

  const behind = run.send(cards.behind)
  const queued = await run.nextRun()
  queued.end()
  journal.append(...inputRows(queued.message, queued.clientId))
  expect([...moved.answers(), ...behind.answers()]).not.toContain("done")

  renameSync(away, sessions)
  await run.until("the moved card's answer", () => moved.answers().includes("done"))
  await run.until("the next card's answer", () => behind.answers().includes("done"))
  expect(await run.fates(cards)).toEqual({ moved: "done", behind: "done" })
  expect(run.queuedRuns()).toBe(2)
  expect(run.completions()).toHaveLength(2)
})

const OWN_DAMAGE: Readonly<Record<string, (path: string, whole: Buffer) => void>> = {
  "is missing": (path) => rmSync(path),
  "cannot be read as a file": (path) => {
    rmSync(path)
    mkdirSync(path)
  },
  "has lost the rows that the records name": (path, whole) =>
    writeFileSync(path, whole.subarray(0, whole.indexOf("\n") + 1)),
}

test.each(Object.keys(OWN_DAMAGE))(
  "after a restart, a card is not shown again while the thread's own rollout %s",
  async (damage) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    await run.start(journal)
    await shown(run, journal, run.mail("evt-recorded", "shown, and recorded"))
    const unrecorded = run.mail("evt-unrecorded", "shown, with a kill before its record")
    const { rows } = await handed(run, unrecorded)
    await run.kill()
    journal.append(...rows)
    const whole = readFileSync(journal.path)
    const spoil = OWN_DAMAGE[damage]
    if (spoil === undefined) throw new Error(`no damage named ${damage}`)
    spoil(journal.path, whole)

    await run.start(journal)
    const sent = run.send(unrecorded)
    await run.until(
      "the card to be handed over or answered, or word that it waits for the session's history",
      () =>
        run.queuedRuns() > 2 ||
        sent.answers().includes("done") ||
        run.takesNoMail() ||
        run.waitsForRecords(),
    )
    expect(run.queuedRuns()).toBe(2)
    expect(sent.answers()).not.toContain("done")

    rmSync(journal.path, { recursive: true, force: true })
    writeFileSync(journal.path, whole)
    await run.until("the session to take mail once its history can be read", run.subscribed)
    expect(await run.relay(unrecorded)).toBe("done")
  },
)

test("a fork's cutoff holds in its source once that is archived and goes on", async () => {
  const run = open(FORK)
  const inherited = run.mail("evt-inherited", "shown to the source before the fork")
  const source = run.rollout({ thread: THREAD, made: 1 })
  source.append(...inputRows(run.card(inherited)))
  const fork = run.rollout({ made: 2, base: source.here(), forkedFrom: THREAD })
  await run.start(fork)
  renameSync(source.path, archived(run, source))

  const asked = run.person(SEND, "Ship it.")
  await run.handOver(asked, NO_ANSWER)
  source.append(userRow("Ship it."))
  expect(await run.fates({ inherited, asked })).toEqual({ inherited: "done", asked: "queued" })
})

test("a row of an archived rollout stays the message it was recorded for, and answers no other with its words", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  await run.start(journal)
  const older = run.person(SEND, "Ship it.")
  const newer = run.person("019c0000-0000-7000-8000-000000000002", "Ship it.")
  const first = await run.handOver(older, NO_ANSWER)
  await run.handOver(newer, NO_ANSWER)
  await run.kill()
  journal.append(userRow(first.message))
  await run.start(journal)
  expect(await run.relay(older)).toBe("done")

  await run.kill()
  renameSync(journal.path, archived(run, journal))
  await run.start(journal, { preload: run.clockAhead() })
  expect(await run.fates({ older, newer })).toEqual({ older: "done", newer: "queued" })
})

test("a running turn stays known once the rollout that a go-back started is deleted", async () => {
  const run = open(THREAD)
  const first = run.rollout({ made: 1 })
  await run.start(first)
  const second = run.rollout({ made: 2, suffix: BACK_ONCE, base: first.here() })
  second.append(turnStarted)
  run.send(run.mail("evt-before", "sent before the deletion"))
  await run.until("the first card to wait for the hook", () => run.waiting() > 0)

  rmSync(second.path)
  run.send(run.mail("evt-after", "sent after the deletion"))
  await run.until(
    "the second card to wait for the hook or be handed to codex queue",
    () => run.waiting() > 1 || run.queuedRuns() > 0,
  )
  expect(run.queuedRuns()).toBe(0)
})
