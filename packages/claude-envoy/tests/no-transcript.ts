import type { ClaudeUserTurnRouterOptions } from "../src/user-turn-router"

/** A session whose transcript is never looked into. */
export const NO_TRANSCRIPT: Pick<ClaudeUserTurnRouterOptions, "holdsRow" | "rowOnDisk"> = {
  holdsRow: async () => false,
  rowOnDisk: async () => undefined,
}
