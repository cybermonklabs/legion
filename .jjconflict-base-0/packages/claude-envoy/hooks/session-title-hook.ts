import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { messageFor } from "@legion/envoy-client/errors"
import { recordChosenTitle } from "../src/session-state"

scrubProcessStreams()

interface ChosenTitlePayload {
  readonly sessionId: string
  readonly title: string | undefined
}

function chosenTitlePayload(raw: unknown): ChosenTitlePayload {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error(`expected a JSON object, received ${JSON.stringify(raw)}`)
  }
  const { session_id: sessionId, session_title: title } = raw as Record<string, unknown>
  if (typeof sessionId !== "string" || sessionId.length === 0) {
    throw new Error(`session_id must be a non-empty string, received ${JSON.stringify(sessionId)}`)
  }
  if (title !== undefined && typeof title !== "string") {
    throw new Error(`session_title must be a string, received ${JSON.stringify(title)}`)
  }
  return { sessionId, title }
}

try {
  const { sessionId, title } = chosenTitlePayload(JSON.parse(await Bun.stdin.text()))
  await recordChosenTitle(sessionId, title)
} catch (error) {
  process.stderr.write(`envoy: could not record the session title — ${messageFor(error)}\n`)
}
