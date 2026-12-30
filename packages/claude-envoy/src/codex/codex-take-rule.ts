export const OTHER_HOOKS_MAX_MS = 10 * 60_000

export type TurnFact = "open" | "over" | "not known"

export type HookFact =
  | { readonly state: "runs" | "ended without its note" }
  | {
      readonly state: "finished"
      readonly isCodexOver: boolean
      readonly turn: TurnFact
      readonly isCallInRollout: boolean
      readonly sinceNoteMs: number
    }

export type PlaceFact =
  | { readonly kind: "waiting" }
  | { readonly kind: "taken"; readonly hooks: readonly HookFact[]; readonly turn: TurnFact }

export interface TakeFacts {
  readonly row: "found" | "absent" | "not known"
  readonly place: PlaceFact
  readonly thread: "current" | "older"
  readonly isPod: boolean
  readonly role: "held" | "none" | "not known"
}

export type TakeAnswer = "shown" | "wait" | "again" | "next" | "leave"

function canBringNoRow(hook: HookFact): boolean {
  if (hook.state !== "finished") return hook.state === "ended without its note"
  if (hook.isCodexOver) return true
  return hook.turn === "over" && (hook.isCallInRollout || hook.sinceNoteMs >= OTHER_HOOKS_MAX_MS)
}

function isWithCodex(place: PlaceFact): boolean {
  if (place.kind === "waiting") return false
  return place.hooks.length === 0 ? place.turn !== "over" : !place.hooks.every(canBringNoRow)
}

export function decideTake({ row, place, thread, isPod, role }: TakeFacts): TakeAnswer {
  if (row === "found") return "shown"
  if (row === "not known" || isWithCodex(place)) return "wait"
  if (thread === "current") return "again"
  if (isPod || role === "held") return "next"
  return role === "none" ? "leave" : "wait"
}
