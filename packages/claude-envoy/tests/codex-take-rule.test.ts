import { expect, test } from "bun:test"
import {
  type AskedSession,
  type CopyAnswer,
  decideCopy,
  decideEntry,
  type EntryAnswer,
  type HookFact,
  isWithHook,
  OTHER_HOOKS_MAX_MS,
  type SessionStanding,
} from "../src/codex/codex-take-rule"
import type { InboxEntry, Whereabouts } from "../src/codex/codex-whereabouts"

const RUNS: HookFact = { state: "runs" }
const NO_NOTE: HookFact = { state: "ended without its note" }
const finished = (
  known: Partial<Extract<HookFact, { readonly state: "finished" }>> = {},
): HookFact => ({
  state: "finished",
  isCodexOver: false,
  turn: "open",
  isCallInRollout: false,
  sinceNoteMs: 0,
  ...known,
})

type Turn = Parameters<typeof isWithHook>[1]

const hookCases: readonly (readonly [string, readonly HookFact[], Turn, boolean])[] = [
  ["a hook that runs", [RUNS], "ended", true],
  ["a hook that ended without its note", [NO_NOTE], "running", false],
  ["one of two hooks", [NO_NOTE, RUNS], "ended", true],
  ["a finished hook in an open turn", [finished()], "running", true],
  ["a finished hook whose Codex ended", [finished({ isCodexOver: true })], "running", false],
  [
    "a finished hook of a recorded call in a turn that is over",
    [finished({ turn: "over", isCallInRollout: true })],
    "ended",
    false,
  ],
  [
    "a finished hook in a script just before the limit",
    [finished({ turn: "over", sinceNoteMs: OTHER_HOOKS_MAX_MS - 1 })],
    "ended",
    true,
  ],
  [
    "a finished hook in a script at the limit",
    [finished({ turn: "over", sinceNoteMs: OTHER_HOOKS_MAX_MS })],
    "ended",
    false,
  ],
  [
    "a finished hook whose turn is not known",
    [finished({ turn: "not known", sinceNoteMs: OTHER_HOOKS_MAX_MS })],
    "ended",
    true,
  ],
  ["a hook that left no note, in an open turn", [], "running", true],
  ["a hook that left no note, in an unknown turn", [], undefined, true],
  ["a hook that left no note, in a turn that is over", [], "ended", false],
  ["a hook that left no note, in an interrupted turn", [], "interrupted", false],
]

test.each(hookCases)("a message taken by %s", (_, hooks, turn, expected) => {
  expect(isWithHook(hooks, turn)).toBe(expected)
})

const held: InboxEntry = {
  inbox: "/inbox",
  entry: "1.json",
  thread: "thread",
  item: { content: "words" },
}
const queued = (isUnserved: boolean): Extract<Whereabouts, { readonly spot: "queue" }> => ({
  kind: "with codex",
  spot: "queue",
  isSame: true,
  isUnserved,
  thread: "thread",
  input: { id: "queued-1", clientId: undefined, text: "words" },
  held: {
    id: "run-1",
    at: 1,
    identity: { sessionId: "session", source: "dispatch" },
    thread: "thread",
    digest: "digest",
    process: { pid: 1 },
  },
})
const inbox = (lane: "waiting" | "taken"): Whereabouts => ({
  kind: "in our inbox",
  lane,
  isSame: true,
  held,
})
const withHook: Whereabouts = { kind: "with codex", spot: "hook", isSame: false, held }
const nowhere: Whereabouts = { kind: "nowhere", wasGiven: true }
const unread: Whereabouts = { kind: "not known", reason: "the queue was not read" }
const shown: Whereabouts = { kind: "shown", isSame: true }

const answers = (own: CopyAnswer, before: CopyAnswer): Record<AskedSession, CopyAnswer> => ({
  "own session": own,
  "session before": before,
})
const takeAway = (lane: "waiting" | "taken") =>
  ({ kind: "take away", held, isSame: true, lane }) as const
const WAIT = { kind: "wait" } as const

const copies: readonly (readonly [string, Whereabouts, Record<AskedSession, CopyAnswer>])[] = [
  ["was shown", shown, answers(shown, shown)],
  [
    "is nowhere",
    nowhere,
    answers({ kind: "give", wasGiven: true }, { kind: "give", wasGiven: true }),
  ],
  ["cannot be looked for everywhere", unread, answers(WAIT, WAIT)],
  ["waits in the inbox", inbox("waiting"), answers(takeAway("waiting"), takeAway("waiting"))],
  [
    "was with a hook that can bring no row",
    inbox("taken"),
    answers({ kind: "join", held, isSame: true }, takeAway("taken")),
  ],
  ["is with a hook", withHook, answers({ kind: "join", held, isSame: false }, WAIT)],
  [
    "is being added to Codex's queue",
    { kind: "with codex", spot: "running add", isSame: true },
    answers(WAIT, WAIT),
  ],
  [
    "is in a turn that runs",
    { kind: "with codex", spot: "open turn", isSame: true },
    answers(WAIT, WAIT),
  ],
  ["waits in Codex's queue", queued(false), answers(WAIT, { kind: "stays" })],
  [
    "waits in the queue of a thread that Codex no longer serves",
    queued(true),
    answers({ kind: "take out", copy: queued(true) }, { kind: "stays" }),
  ],
]

test.each(copies)("a copy of a message that %s", (_, where, expected) => {
  expect({
    "own session": decideCopy(where, "own session"),
    "session before": decideCopy(where, "session before"),
  }).toEqual(expected)
})

const entries: readonly (readonly [string, Whereabouts, EntryAnswer])[] = [
  ["waits in the inbox", inbox("waiting"), "wait"],
  ["was with a hook that can bring no row", inbox("taken"), "again"],
  ["is with a hook", withHook, "wait"],
  ["cannot be looked up", unread, "wait"],
  ["was moved", nowhere, "wait"],
  ["has its row", shown, "shown"],
]
const ALONE: SessionStanding = { isPod: false, role: "none" }

test.each(entries)("a message of the thread that is served, which %s", (_, where, expected) => {
  expect(decideEntry(where, { ...ALONE, thread: "current" })).toBe(expected)
})

const standings: readonly (readonly [string, SessionStanding, EntryAnswer])[] = [
  ["in a pod", { isPod: true, role: "none" }, "next"],
  ["in a pod whose role is not known", { isPod: true, role: "not known" }, "next"],
  ["with a role", { isPod: false, role: "held" }, "next"],
  ["without a role", ALONE, "leave"],
  ["whose role is not known", { isPod: false, role: "not known" }, "wait"],
]

test.each(standings)("a message of the thread before, in a session %s", (_, standing, expected) => {
  const older = { ...standing, thread: "older" } as const
  expect({
    waiting: decideEntry(inbox("waiting"), older),
    taken: decideEntry(inbox("taken"), older),
    withHook: decideEntry(withHook, older),
    shown: decideEntry(shown, older),
  }).toEqual({ waiting: expected, taken: expected, withHook: "wait", shown: "shown" })
})
