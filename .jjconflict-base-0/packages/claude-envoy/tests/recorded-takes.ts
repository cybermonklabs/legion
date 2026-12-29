import { readdir } from "node:fs/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import {
  readTakenMessages,
  TAKEN_SUFFIX,
  takenMarkerName,
  takenMessagesDirectory,
} from "../src/taken-messages"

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
