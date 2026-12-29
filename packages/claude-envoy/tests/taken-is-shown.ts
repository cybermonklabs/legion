import type { CodexDeliveryOptions } from "../src/codex/codex-delivery"
import { decideTake, type TakeFacts } from "../src/codex/codex-take-rule"

export function takenIsShownIn(
  standing: () => Pick<TakeFacts, "isPod" | "role">,
): CodexDeliveryOptions["answer"] {
  return async (current, { thread, takes }) =>
    decideTake({
      row: takes === undefined ? "absent" : "found",
      place: { kind: "waiting" },
      thread: thread === current ? "current" : "older",
      ...standing(),
    })
}

export const takenIsShown = takenIsShownIn(() => ({ isPod: true, role: "none" }))
