import { lstat, readFile } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { type ProjectedCompletion, projectRecords } from "@legion/envoy-client/host/records"
import { isNativeClaudeSessionId } from "./claude-session"

async function recordsInitialized(file: string): Promise<boolean> {
  try {
    return (await lstat(`${file}.lock`)).size > 0
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
}

/** A command shows no row and an earlier release's take names none, so the outcome itself decides. */
function reachedAgent(outcome: ProjectedCompletion["outcome"]): boolean {
  if (outcome.kind === "legacy-unknown") return outcome.evidence.kind !== "command"
  if (outcome.kind !== "answered-command") return false
  const { commandOutcome } = outcome.answer
  return commandOutcome === "completed" || commandOutcome === "failed"
}

/** The messages and comments of Dispatch that a Claude session's host records show the agent saw or answered. */
export async function readRecordedTakes(
  configDir: string,
  sessionId: string,
): Promise<ReadonlySet<string>> {
  if (!isNativeClaudeSessionId(sessionId)) return new Set()
  return await readRecordedTakesFile(
    join(configDir, `envoy-host-records-${sessionId}.jsonl`),
    sessionId,
  )
}

/** Reads only the complete lines of a host record file, so a hook waits for no lock and no save. */
export async function readRecordedTakesFile(
  file: string,
  sessionId: string,
): Promise<ReadonlySet<string>> {
  const taken = new Set<string>()
  const text = await readFile(file, "utf8").catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return ""
    throw error
  })
  // The pod keeper writes bare newline padding when acquiring a session so stored lengths strictly grow.
  const lines = (text.slice(0, text.lastIndexOf("\n") + 1).match(/[^\n]*\n/g) ?? []).filter(
    (line) => line !== "\n",
  )
  if (lines.length === 0) {
    if (await recordsInitialized(file)) throw new Error("the host records are missing")
    return taken
  }
  const view = projectRecords({ sessionId, journalId: sessionId }, lines)
  if (view.kind !== "found") {
    throw new Error(view.kind === "unavailable" ? view.reason : "the host records are missing")
  }
  for (const { identity, outcome, shown } of view.value.completions) {
    if (identity.person === undefined) continue
    if (shown === true || reachedAgent(outcome)) taken.add(identity.person.id)
  }
  return taken
}
