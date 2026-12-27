import { mkdirSync, writeFileSync } from "node:fs"
import { lstat, readFile } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { type ProjectedCompletion, projectRecords } from "@legion/envoy-client/host/records"
import { isNativeClaudeSessionId } from "./claude-session"

export interface TakenMessage {
  readonly sessionId: string
  readonly messageId: string
}

export const TAKEN_SUFFIX = ".taken"

export const QUEUED_SUFFIX = ".queued"

export function takenMessagesDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, "turns", `${encodeURIComponent(sessionId)}${TAKEN_SUFFIX}`)
}

export function takenMarkerName(messageId: string): string {
  return `${encodeURIComponent(messageId)}${TAKEN_SUFFIX}`
}

export async function recordTakenMessage(
  stateDirectory: string,
  { sessionId, messageId }: TakenMessage,
): Promise<void> {
  if (
    typeof sessionId !== "string" ||
    sessionId === "" ||
    typeof messageId !== "string" ||
    messageId === ""
  ) {
    throw new Error("a take needs a session and message id")
  }
  const directory = takenMessagesDirectory(stateDirectory, sessionId)
  mkdirSync(directory, { recursive: true, mode: 0o700 })
  try {
    writeFileSync(join(directory, takenMarkerName(messageId)), "", { flag: "wx", mode: 0o600 })
  } catch (error) {
    if (!hasErrnoCode(error, "EEXIST")) throw error
  }
}

async function validMarker(directory: string, name: string): Promise<void> {
  const marker = await lstat(join(directory, name))
  if (!marker.isFile() || marker.size !== 0 || (marker.mode & 0o400) === 0) {
    throw new Error(`${directory} holds an unreadable or invalid take marker`)
  }
  if ((await readFile(join(directory, name))).byteLength !== 0) {
    throw new Error(`${directory} holds an invalid take marker`)
  }
}

export async function readTakenMessages(
  stateDirectory: string,
  sessionId: string,
  candidates: ReadonlySet<string>,
): Promise<Set<string>> {
  const directory = takenMessagesDirectory(stateDirectory, sessionId)
  const taken = new Set<string>()
  for (const id of candidates) {
    if (id === "") continue
    try {
      await validMarker(directory, takenMarkerName(id))
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      throw error
    }
    taken.add(id)
  }
  return taken
}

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

/** The person's messages that a Claude session's host records show the agent saw or answered. */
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
  const lines = text.slice(0, text.lastIndexOf("\n") + 1).match(/[^\n]*\n/g)
  if (lines === null) {
    if (await recordsInitialized(file)) throw new Error("the host records are missing")
    return taken
  }
  const view = projectRecords({ sessionId, journalId: sessionId }, lines)
  if (view.kind !== "found") {
    throw new Error(view.kind === "unavailable" ? view.reason : "the host records are missing")
  }
  for (const { identity, outcome, shown } of view.value.completions) {
    if (identity.person?.resource !== "message") continue
    if (shown === true || reachedAgent(outcome)) taken.add(identity.person.id)
  }
  return taken
}
