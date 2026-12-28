/**
 * Session title hook for the dispatch plugin.
 * Records the user's chosen title for the dispatch command's session title.
 *
 * Origin: packages/claude-envoy/hooks/session-title-hook.ts
 */
import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { messageFor } from "@legion/envoy-client/errors"
import { configuredValue } from "../src/claude-session"
import {
  removeChosenTitle,
  sessionTitleFile,
  writeChosenTitle,
} from "../src/session-state"

scrubProcessStreams()

interface ChosenTitlePayload {
  readonly sessionId: string
  readonly title: string | undefined
}

function chosenTitlePayload(raw: unknown): ChosenTitlePayload {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error(`expected a JSON object, received ${JSON.stringify(raw)}`)
  }
  if (!("session_id" in raw) || typeof raw.session_id !== "string" || raw.session_id.length === 0) {
    throw new Error(
      `session_id must be a non-empty string, received ${JSON.stringify("session_id" in raw ? raw.session_id : undefined)}`,
    )
  }
  const title = "session_title" in raw ? raw.session_title : undefined
  if (title !== undefined && typeof title !== "string") {
    throw new Error(`session_title must be a string, received ${JSON.stringify(title)}`)
  }
  return { sessionId: raw.session_id, title: typeof title === "string" ? title : undefined }
}

async function recordChosenTitle(
  sessionId: string,
  title: string | undefined,
): Promise<void> {
  const pluginData = configuredValue(process.env["CLAUDE_PLUGIN_DATA"])
  if (pluginData === undefined) return
  const file = sessionTitleFile(pluginData, sessionId)
  const chosen = configuredValue(title)
  if (chosen === undefined) await removeChosenTitle(file)
  else await writeChosenTitle(file, chosen)
}

try {
  const { sessionId, title } = chosenTitlePayload(JSON.parse(await Bun.stdin.text()))
  await recordChosenTitle(sessionId, title)
} catch (error) {
  process.stderr.write(`dispatch: could not record the session title — ${messageFor(error)}\n`)
}
