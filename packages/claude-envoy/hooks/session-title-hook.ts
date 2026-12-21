// Keep the Dispatch client out of the prompt's usual path. Only an architect whose startup
// did not find a goal needs the heavier context hook before its first model request.
import { unlinkSync } from "node:fs"
import { extname, join } from "node:path"
import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { recordChosenTitle } from "../src/session-state"
import { goalPromptMarker } from "./goal-prompt"

scrubProcessStreams()

interface ChosenTitlePayload {
  readonly sessionId: string
  readonly title: string | undefined
  readonly prompt: unknown
}

function chosenTitlePayload(raw: unknown): ChosenTitlePayload {
  if (typeof raw !== "object" || raw === null || Array.isArray(raw)) {
    throw new Error(`expected a JSON object, received ${JSON.stringify(raw)}`)
  }
  const { session_id: sessionId, session_title: title, prompt } = raw as Record<string, unknown>
  if (typeof sessionId !== "string" || sessionId.length === 0) {
    throw new Error(`session_id must be a non-empty string, received ${JSON.stringify(sessionId)}`)
  }
  if (title !== undefined && typeof title !== "string") {
    throw new Error(`session_title must be a string, received ${JSON.stringify(title)}`)
  }
  return { sessionId, title, prompt }
}

const text = await Bun.stdin.text()
try {
  const { sessionId, title, prompt } = chosenTitlePayload(JSON.parse(text))
  await recordChosenTitle(sessionId, title).catch((error: unknown) => {
    process.stderr.write(`envoy: could not record the session title — ${messageFor(error)}\n`)
  })
  if (
    process.env["LEGION_ROLE"] === "architect" &&
    typeof prompt === "string" &&
    !/^\/rename(?:\s|$)/.test(prompt)
  ) {
    let pending = false
    try {
      unlinkSync(goalPromptMarker(sessionId))
      pending = true
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
    }
    if (pending) {
      const entry = join(import.meta.dir, `session-hook${extname(Bun.main)}`)
      await Bun.spawn([process.execPath, entry, "goal-context"], {
        stdin: Buffer.from(text),
        stdout: "inherit",
        stderr: "inherit",
      }).exited
    }
  }
} catch (error) {
  process.stderr.write(`envoy: could not record the session title — ${messageFor(error)}\n`)
}
