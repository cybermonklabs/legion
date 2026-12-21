import { join } from "node:path"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"

export function goalPromptMarker(sessionId: string): string {
  return join(sessionDirectory(process.env, sessionId), "goal-prompt-pending")
}
