import { expect, test } from "bun:test"
import {
  decideTake,
  type HookFact,
  OTHER_HOOKS_MAX_MS,
  type PlaceFact,
  type TakeAnswer,
  type TakeFacts,
  type TurnFact,
} from "../src/codex/codex-take-rule"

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
const taken = (turn: TurnFact, ...hooks: readonly HookFact[]): PlaceFact => ({
  kind: "taken",
  hooks,
  turn,
})

const WAITS: TakeFacts = {
  row: "absent",
  place: { kind: "waiting" },
  thread: "current",
  isPod: false,
  role: "none",
}

const cases: readonly (readonly [string, Partial<TakeFacts>, TakeAnswer])[] = [
  ["waits in the inbox", {}, "again"],
  [
    "has its row, whatever its hook and the session do",
    { row: "found", place: taken("not known", RUNS), thread: "older", role: "not known" },
    "shown",
  ],
  ["cannot be looked up", { row: "not known", place: taken("over", NO_NOTE) }, "wait"],
  ["is with a hook that runs", { place: taken("over", RUNS) }, "wait"],
  ["was with a hook that ended without its note", { place: taken("open", NO_NOTE) }, "again"],
  ["is with one of two hooks", { place: taken("over", NO_NOTE, RUNS) }, "wait"],
  ["was with a finished hook in an open turn", { place: taken("open", finished()) }, "wait"],
  [
    "was with a finished hook whose Codex ended",
    { place: taken("open", finished({ isCodexOver: true })) },
    "again",
  ],
  [
    "was with a finished hook of a recorded call in a turn that is over",
    { place: taken("over", finished({ turn: "over", isCallInRollout: true })) },
    "again",
  ],
  [
    "was with a finished hook in a script just before the limit",
    { place: taken("over", finished({ turn: "over", sinceNoteMs: OTHER_HOOKS_MAX_MS - 1 })) },
    "wait",
  ],
  [
    "was with a finished hook in a script at the limit",
    { place: taken("over", finished({ turn: "over", sinceNoteMs: OTHER_HOOKS_MAX_MS })) },
    "again",
  ],
  [
    "was with a finished hook whose turn is not known",
    { place: taken("over", finished({ turn: "not known", sinceNoteMs: OTHER_HOOKS_MAX_MS })) },
    "wait",
  ],
  ["was taken without a note in an open turn", { place: taken("open") }, "wait"],
  ["was taken without a note in an unknown turn", { place: taken("not known") }, "wait"],
  ["was taken without a note in a turn that is over", { place: taken("over") }, "again"],
]

test.each(cases)("a message that %s", (_, known, expected) => {
  expect(decideTake({ ...WAITS, ...known })).toBe(expected)
})

const standings: readonly (readonly [string, Pick<TakeFacts, "isPod" | "role">, TakeAnswer])[] = [
  ["in a pod", { isPod: true, role: "none" }, "next"],
  ["in a pod whose role is not known", { isPod: true, role: "not known" }, "next"],
  ["with a role", { isPod: false, role: "held" }, "next"],
  ["without a role", { isPod: false, role: "none" }, "leave"],
  ["whose role is not known", { isPod: false, role: "not known" }, "wait"],
]

test.each(standings)("a message of the thread before, in a session %s", (_, standing, expected) => {
  const older = { ...WAITS, ...standing, thread: "older" } as const
  expect(decideTake(older)).toBe(expected)
  expect(decideTake({ ...older, place: taken("open", NO_NOTE) })).toBe(expected)
  expect(decideTake({ ...older, place: taken("over", RUNS) })).toBe("wait")
})
