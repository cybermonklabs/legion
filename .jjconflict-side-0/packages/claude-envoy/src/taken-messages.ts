import { mkdirSync, writeFileSync } from "node:fs"
import { lstat } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { readKeptText } from "./kept-file"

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

function readMark(text: string): true {
  if (text !== "") throw new Error("a take marker is an empty file")
  return true
}

async function isMarked(file: string): Promise<boolean> {
  const marker = await lstat(file).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  })
  if (marker === undefined) return false
  if (!marker.isFile() || (marker.mode & 0o400) === 0) {
    throw new Error(`the take marker ${file} cannot be read`)
  }
  return (await readKeptText(file, readMark)) === true
}

export async function readTakenMessages(
  stateDirectory: string,
  sessionId: string,
  candidates: ReadonlySet<string>,
): Promise<Set<string>> {
  const directory = takenMessagesDirectory(stateDirectory, sessionId)
  const taken = new Set<string>()
  for (const id of candidates) {
    if (id !== "" && (await isMarked(join(directory, takenMarkerName(id))))) taken.add(id)
  }
  return taken
}
