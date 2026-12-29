import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { messageFor } from "@legion/envoy-client/errors"
import { configuredValue } from "../src/claude-session"
import {
  claimSessionNotice,
  releaseSessionNotice,
  removeSessionNotice,
  sessionNoticeFile,
} from "../src/session-state"

scrubProcessStreams()

interface PromptNoticePayload {
  readonly sessionId: string
  readonly hookEventName: "UserPromptSubmit"
}

function promptNoticePayload(raw: unknown): PromptNoticePayload {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error("expected a JSON object")
  }
  const { session_id: sessionId, hook_event_name: hookEventName } = raw as Record<string, unknown>
  if (typeof sessionId !== "string" || sessionId.length === 0) {
    throw new Error("session_id must be a non-empty string")
  }
  if (hookEventName !== "UserPromptSubmit") {
    throw new Error("hook_event_name must be UserPromptSubmit")
  }
  return { sessionId, hookEventName }
}

try {
  const pluginData = configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (pluginData !== undefined) {
    const { sessionId, hookEventName } = promptNoticePayload(JSON.parse(await Bun.stdin.text()))
    const file = sessionNoticeFile(pluginData, sessionId)
    const claim = claimSessionNotice(file)
    if (claim !== undefined) {
      try {
        await Bun.write(
          Bun.stdout,
          JSON.stringify({
            systemMessage: claim.text,
            hookSpecificOutput: {
              hookEventName,
              additionalContext: claim.text,
            },
          }),
        )
      } catch (writeError) {
        // Output failed — park the notice at the retry path so the next prompt
        // picks it up. Do not rename back to the original path because a new
        // episode may have been written there.
        releaseSessionNotice(claim.claimed, claim.original)
        throw writeError
      }
      await removeSessionNotice(claim.claimed)
    }
  }
} catch (error) {
  process.stderr.write(`envoy: could not read a pending notice — ${messageFor(error)}\n`)
}
