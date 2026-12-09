// A take is independent of the turns JSON snapshot: the server and short-lived hooks may write
// different ids at the same time. Each empty, immutable file is one take, published by O_EXCL.
import { mkdirSync, writeFileSync } from "node:fs"
import { lstat, readdir, readFile } from "node:fs/promises"
import { join } from "node:path"

export interface TakenMessage {
  readonly sessionId: string
  readonly messageId: string
}

export function takenMessagesDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, "turns", `${encodeURIComponent(sessionId)}.taken`)
}

/** The suffix keeps "." and ".." ids inside the directory too. */
function markerName(messageId: string): string {
  return `${encodeURIComponent(messageId)}.taken`
}

function hasCode(error: unknown, code: string): boolean {
  return typeof error === "object" && error !== null && "code" in error && error.code === code
}

/** Publishes the marker before returning: a delivery settled after this call can never leave a
 *  later answers reader without its take. The promise keeps callers' existing error handling. */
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
    writeFileSync(join(directory, markerName(messageId)), "", { flag: "wx", mode: 0o600 })
  } catch (error) {
    if (!hasCode(error, "EEXIST")) throw error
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

/** Missing means empty. Any malformed or unreadable marker read rejects, so its caller can
 *  exclude targeted items without changing unrelated reference-list items. With `candidates`,
 *  only those messages' markers are read: a session's older takes cost a lookup nothing. */
export async function readTakenMessages(
  stateDirectory: string,
  sessionId: string,
  candidates?: ReadonlySet<string>,
): Promise<Set<string>> {
  const directory = takenMessagesDirectory(stateDirectory, sessionId)
  const taken = new Set<string>()
  if (candidates !== undefined) {
    for (const id of candidates) {
      if (id === "") continue
      try {
        await validMarker(directory, markerName(id))
      } catch (error) {
        if (hasCode(error, "ENOENT")) continue
        throw error
      }
      taken.add(id)
    }
    return taken
  }
  let names: string[]
  try {
    names = await readdir(directory)
  } catch (error) {
    if (hasCode(error, "ENOENT")) return taken
    throw error
  }
  for (const name of names) {
    if (!name.endsWith(".taken")) throw new Error(`${directory} holds an invalid take marker`)
    const id = decodeURIComponent(name.slice(0, -".taken".length))
    if (id === "" || markerName(id) !== name) {
      throw new Error(`${directory} holds an invalid take marker`)
    }
    await validMarker(directory, name)
    taken.add(id)
  }
  return taken
}
