import { mkdirSync, writeFileSync } from "node:fs"
import { lstat, readFile } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"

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
