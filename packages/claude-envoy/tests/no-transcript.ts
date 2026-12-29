import type { ClaudeUserTurnRouterOptions } from "../src/user-turn-router"

export const NO_TRANSCRIPT: Pick<ClaudeUserTurnRouterOptions, "holdsRow" | "rowOnDisk"> = {
  holdsRow: async () => false,
  rowOnDisk: async () => undefined,
}
