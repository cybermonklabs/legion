import { readdir } from "node:fs/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import {
  readTakenMessages,
  TAKEN_SUFFIX,
  takenMarkerName,
  takenMessagesDirectory,
} from "../src/taken-messages"

/** Every take the marker directory of `sessionId` under `stateDirectory` holds, read as an
 *  answers reader reads a candidate's marker (`readTakenMessages`), with every name the directory
 *  lists as a candidate: a name that is no marker of a message id fails, and so does a marker that
 *  is not an empty private file. A session with no directory holds none. */
export async function recordedTakes(
  stateDirectory: string,
  sessionId: string,
): Promise<Set<string>> {
  const directory = takenMessagesDirectory(stateDirectory, sessionId)
  let names: string[]
  try {
    names = await readdir(directory)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return new Set()
    throw error
  }
  const candidates = new Set<string>()
  for (const name of names) {
    const id = name.endsWith(TAKEN_SUFFIX)
      ? decodeURIComponent(name.slice(0, -TAKEN_SUFFIX.length))
      : ""
    if (id === "" || takenMarkerName(id) !== name) {
      throw new Error(`${directory} holds an invalid take marker`)
    }
    candidates.add(id)
  }
  return readTakenMessages(stateDirectory, sessionId, candidates)
}
