import type { CodexTurn } from "./codex-record-rows"
import type { InboxEntry, QueuedCopy, Whereabouts } from "./codex-whereabouts"

export const OTHER_HOOKS_MAX_MS = 10 * 60_000

export type HookFact =
  | { readonly state: "runs" | "ended without its note" }
  | {
      readonly state: "finished"
      readonly isCodexOver: boolean
      readonly turn: "open" | "over" | "not known"
      readonly isCallInRollout: boolean
      readonly sinceNoteMs: number
    }

function canBringNoRow(hook: HookFact): boolean {
  if (hook.state !== "finished") return hook.state === "ended without its note"
  if (hook.isCodexOver) return true
  return hook.turn === "over" && (hook.isCallInRollout || hook.sinceNoteMs >= OTHER_HOOKS_MAX_MS)
}

export function isWithHook(
  hooks: readonly HookFact[],
  turn: CodexTurn["state"] | undefined,
): boolean {
  if (hooks.length === 0) return turn === undefined || turn === "running"
  return !hooks.every(canBringNoRow)
}

export type CopyAnswer =
  | Extract<Whereabouts, { readonly kind: "shown" }>
  | { readonly kind: "wait" | "stays" }
  | { readonly kind: "give"; readonly wasGiven: boolean }
  | { readonly kind: "join"; readonly held: InboxEntry; readonly isSame: boolean }
  | {
      readonly kind: "take away"
      readonly held: InboxEntry
      readonly isSame: boolean
      readonly lane: "waiting" | "taken"
    }
  | { readonly kind: "take out"; readonly copy: QueuedCopy }

export type AskedSession = "own session" | "session before"

export function decideCopy(where: Whereabouts, asked: AskedSession): CopyAnswer {
  const isOwn = asked === "own session"
  switch (where.kind) {
    case "shown":
      return where
    case "nowhere":
      return where.wasGiven ? { kind: "wait" } : { kind: "give", wasGiven: false }
    case "not known":
      return { kind: "wait" }
    case "in our inbox": {
      const { held, isSame, lane } = where
      return lane === "taken" && isOwn
        ? { kind: "join", held, isSame }
        : { kind: "take away", held, isSame, lane }
    }
    case "with codex":
      if (where.spot === "hook" && isOwn) {
        return { kind: "join", held: where.held, isSame: where.isSame }
      }
      if (where.spot !== "queue") return { kind: "wait" }
      if (!isOwn) return { kind: "stays" }
      return where.isUnserved ? { kind: "take out", copy: where } : { kind: "wait" }
  }
}

export interface SessionStanding {
  readonly isPod: boolean
  readonly role: "held" | "none" | "not known"
}

export type MoveAnswer = "next" | "leave" | "wait"

export function decideMove({ isPod, role }: SessionStanding): MoveAnswer {
  if (isPod || role === "held") return "next"
  return role === "none" ? "leave" : "wait"
}

export type EntryAnswer = "shown" | "again" | MoveAnswer

export function decideEntry(
  where: Whereabouts,
  { thread, ...standing }: SessionStanding & { readonly thread: "current" | "older" },
): EntryAnswer {
  if (where.kind === "shown") return "shown"
  if (where.kind !== "in our inbox") return "wait"
  if (thread === "older") return decideMove(standing)
  return where.lane === "taken" ? "again" : "wait"
}
