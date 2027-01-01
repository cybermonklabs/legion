import { expect, test } from "bun:test"
import { join } from "node:path"
import { cardTo, give, LAST, NATIVE, NEXT, startWithTurn, THREAD } from "./codex-native-session"
import {
  codexConversations,
  PROGRAMS_THREAD,
  type RolloutRow,
  type RolloutStart,
  toolCallRow,
  toolResultRow,
  turnEnded,
  turnStarted,
  turnStartedBy,
  writeRollout,
} from "./codex-record-fixture"
import { A, B, sharedCodexFixture } from "./codex-shared-fixture"

const open = codexConversations()
const { startSharedAppServer } = sharedCodexFixture()

const byPerson = [turnStartedBy("user"), turnEnded]
const byQueue = [turnStartedBy("queue"), turnEnded]
const NAMES_BOTH_PATHS = { paths: ["legacy", "native"] } as const

interface OtherThread {
  readonly what: string
  readonly source: "fork" | "resume" | "startup"
  readonly start?: Partial<RolloutStart>
  readonly before?: readonly RolloutRow[]
  readonly newer?: readonly RolloutRow[]
  readonly turns: readonly RolloutRow[]
}

const turnThatNamesNext = [
  turnStartedBy("user"),
  toolCallRow(),
  toolResultRow(JSON.stringify({ threadId: NEXT })),
  turnEnded,
]

const OTHERS: readonly OtherThread[] = [
  { what: "a thread that a person resumes", source: "resume", turns: [...byPerson, ...byQueue] },
  {
    what: "a fork with the turns of its source",
    source: "fork",
    start: { forkedFrom: THREAD },
    turns: [...byPerson, ...byPerson],
  },
  {
    what: "a thread that a program begins",
    source: "startup",
    start: { client: PROGRAMS_THREAD },
    turns: byQueue,
  },
  {
    what: "a thread whose first turn comes from Codex's queue",
    source: "startup",
    turns: [...byQueue, ...byPerson],
  },
  {
    what: "a thread whose first turn has no time",
    source: "startup",
    turns: [{ ...turnStartedBy("user"), at: null }, turnEnded],
  },
  {
    what: "a thread that begins after a turn whose end has no time",
    source: "startup",
    before: [turnStartedBy("user"), { ...turnEnded, at: null }],
    turns: byPerson,
  },
  {
    what: "a thread that the old one's last turn names",
    source: "startup",
    before: turnThatNamesNext,
    turns: byPerson,
  },
  {
    what: "a thread that the old one's last turn names in a newer rollout file",
    source: "startup",
    newer: turnThatNamesNext,
    turns: byPerson,
  },
]

test.each(OTHERS)("$what ends no other session, and replaces none", async (row) => {
  const { run, journal } = await startWithTurn(open(THREAD, { signsIn: true }))
  journal.append(...(row.before ?? []))
  if (row.newer !== undefined) {
    run.rollout({ made: 2, suffix: LAST, base: journal.here() }).append(...row.newer)
  }
  const next = run.rollout({ made: 3, ...row.start, thread: NEXT })
  next.append(...row.turns)
  await run.record(next, row.source === "fork", row.source)
  await run.until("the next session's path to open", () => run.native.hasOpened(NEXT))
  await run.until("the old session to close", async () => {
    const { libraries } = await run.native.look()
    return libraries[0]?.isClosed === true
  })
  const { libraries, requests } = await run.native.look()
  expect(requests.at(-1)).toEqual({ session: NEXT, request: NAMES_BOTH_PATHS })
  expect(libraries[0]).toMatchObject({ session: THREAD, hasEnded: false })
})

test("a thread that begins while the old one runs a turn does not end it, and its waiting card goes back to Envoy", async () => {
  const { run, journal } = await startWithTurn(open(THREAD, { signsIn: true }))
  journal.append(turnStarted)
  const card = give(run, THREAD, "m-1", cardTo(THREAD, "card-1"))
  await run.until("the card to wait for the hook", () => run.waiting() === 1)
  const next = run.rollout({ thread: NEXT, made: 2 })
  next.append(...byPerson)
  await run.record(next)
  expect(await card.word()).toBe("not-now")
  await run.until("the next session's path to open", () => run.native.hasOpened(NEXT))
  const { libraries, requests } = await run.native.look()
  expect(requests.at(-1)).toEqual({ session: NEXT, request: NAMES_BOTH_PATHS })
  expect(libraries[0]).toMatchObject({ session: THREAD, hasEnded: false })
  expect(run.queuedRuns()).toBe(0)
})

test("a thread that a person begins on a shared Codex server leaves the session of the other terminal open", async () => {
  const codex = await startSharedAppServer(1, { native: NATIVE })
  const begin = async (thread: string, made: number): Promise<void> => {
    const rollout = writeRollout(join(codex.root, "codex-home"), { thread, made })
    rollout.append(...byPerson)
    rollout.close()
    await codex.record(thread, `terminal-${made}`, "startup", rollout.path)
    await codex.until(`the path of thread ${made} to open`, () => codex.native.hasOpened(thread))
  }
  await begin(A, 1)
  await begin(B, 2)
  const { libraries, requests } = await codex.native.look()
  expect(requests).toEqual([
    { session: A, request: NAMES_BOTH_PATHS },
    { session: B, request: NAMES_BOTH_PATHS },
  ])
  expect(libraries.map(({ session, isClosed }) => [session, isClosed])).toEqual([
    [A, false],
    [B, false],
  ])
})
