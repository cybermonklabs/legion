import { lstat, readFile } from "node:fs/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { postOf } from "@legion/envoy-client/host/identity"
import { type ProjectedCompletion, projectRecords } from "@legion/envoy-client/host/records"
import { claudeHostRecordsFile, isNativeClaudeSessionId } from "./claude-session"

async function recordsInitialized(file: string): Promise<boolean> {
  try {
    return (await lstat(`${file}.lock`)).size > 0
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
}

function reachedAgent(outcome: ProjectedCompletion["outcome"]): boolean {
  if (outcome.kind === "legacy-unknown") return outcome.evidence.kind !== "command"
  return outcome.kind === "answered-command"
}

export async function readRecordedTakes(
  configDir: string,
  sessionId: string,
): Promise<ReadonlySet<string>> {
  if (!isNativeClaudeSessionId(sessionId)) return new Set()
  return await readRecordedTakesFile(claudeHostRecordsFile(configDir, sessionId), sessionId)
}

export async function readRecordedTakesFile(
  file: string,
  sessionId: string,
): Promise<ReadonlySet<string>> {
  const taken = new Set<string>()
  const text = await readFile(file, "utf8").catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return ""
    throw error
  })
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
    const post = postOf(identity)?.id ?? identity.postId
    if (post !== undefined && (shown === true || reachedAgent(outcome))) taken.add(post)
  }
  return taken
}
