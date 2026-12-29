import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { messageFor } from "@legion/envoy-client/errors"
import { configuredValue } from "../src/claude-session"
import { readSessionNoticeSync, removeSessionNotice, sessionNoticeFile } from "../src/session-state"

scrubProcessStreams()

interface PromptNoticePayload {
  readonly sessionId: string
  readonly hookEventName: string
}

function promptNoticePayload(raw: unknown): PromptNoticePayload {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error(`expected a JSON object, received ${JSON.stringify(raw)}`)
  }
  const { session_id: sessionId, hook_event_name: hookEventName } = raw as Record<string, unknown>
  if (typeof sessionId !== "string" || sessionId.length === 0) {
    throw new Error(`session_id must be a non-empty string, received ${JSON.stringify(sessionId)}`)
  }
  if (typeof hookEventName !== "string" || hookEventName.length === 0) {
    throw new Error(
      `hook_event_name must be a non-empty string, received ${JSON.stringify(hookEventName)}`,
    )
  }
  return { sessionId, hookEventName }
}

try {
  const pluginData = configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (pluginData !== undefined) {
    const { sessionId, hookEventName } = promptNoticePayload(JSON.parse(await Bun.stdin.text()))
    const file = sessionNoticeFile(pluginData, sessionId)
    const text = readSessionNoticeSync(file)
    if (text !== undefined) {
      await Bun.write(
        Bun.stdout,
        JSON.stringify({
          hookSpecificOutput: {
            hookEventName,
            additionalContext: text,
          },
        }),
      )
      await removeSessionNotice(file)
    }
  }
} catch (error) {
  process.stderr.write(`envoy: could not read a pending notice — ${messageFor(error)}\n`)
}
