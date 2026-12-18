// A take is independent of the turns JSON snapshot: the server and short-lived hooks may write
// different ids at the same time. Each empty, immutable file is one take, published by O_EXCL.
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs"
import { lstat, readFile } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"

export interface TakenMessage {
  readonly sessionId: string
  readonly messageId: string
}

/** The suffix of a session's take directory under `turns/`, and of each take marker in it. */
export const TAKEN_SUFFIX = ".taken"

/** The suffix of a Codex thread's directory under `turns/` where the plugin of an earlier
 *  release kept each message it queued with a take (`readQueuedTakes`). This release writes none;
 *  the stale-session sweep removes them with the session's other entries. */
export const QUEUED_SUFFIX = ".queued"

export function takenMessagesDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, "turns", `${encodeURIComponent(sessionId)}${TAKEN_SUFFIX}`)
}

/** The directory of the Codex thread `thread`'s queued takes (`readQueuedTakes`), beside its
 *  take directory. */
export function queuedTakesDirectory(stateDirectory: string, thread: string): string {
  return join(stateDirectory, "turns", `${encodeURIComponent(thread)}${QUEUED_SUFFIX}`)
}

/** One message the earlier release handed `codex queue` with a take: the argument it handed it,
 *  the rollout's size in bytes before the run, its place among the thread's records, and the
 *  take. */
export interface QueuedTake {
  readonly argument: string
  readonly afterByte: number
  readonly order: number
  readonly take: TakenMessage
}

function queuedTake(value: unknown): QueuedTake | undefined {
  if (typeof value !== "object" || value === null) return undefined
  const { argument, afterByte, order, take } = value as Record<string, unknown>
  const { sessionId, messageId } = (
    typeof take === "object" && take !== null ? take : {}
  ) as Record<string, unknown>
  return typeof argument === "string" &&
    typeof afterByte === "number" &&
    Number.isSafeInteger(afterByte) &&
    afterByte >= 0 &&
    typeof order === "number" &&
    Number.isSafeInteger(order) &&
    order >= 0 &&
    typeof sessionId === "string" &&
    sessionId !== "" &&
    typeof messageId === "string" &&
    messageId !== ""
    ? { afterByte, argument, order, take: { messageId, sessionId } }
    : undefined
}

/**
 * The records in `directory` (`queuedTakesDirectory`), in their order, as the release that wrote
 * them read them back (its `codexTakes`): none where the directory is missing, and undefined where
 * it cannot be read, a record is malformed or two share a place, which that release took as no
 * record at all.
 */
export function readQueuedTakes(directory: string): readonly QueuedTake[] | undefined {
  let names: string[]
  try {
    names = readdirSync(directory)
  } catch (error) {
    return hasErrnoCode(error, "ENOENT") ? [] : undefined
  }
  const records: QueuedTake[] = []
  for (const name of names) {
    if (!name.endsWith(".json")) continue
    let record: QueuedTake | undefined
    try {
      record = queuedTake(JSON.parse(readFileSync(join(directory, name), "utf8")))
    } catch {
      return undefined
    }
    if (record === undefined) return undefined
    records.push(record)
  }
  records.sort((a, b) => a.order - b.order)
  return records.some((record, index) => index > 0 && records[index - 1]?.order === record.order)
    ? undefined
    : records
}

/** The name of `messageId`'s take marker in its session's take directory. The suffix keeps "."
 *  and ".." ids inside the directory too. */
export function takenMarkerName(messageId: string): string {
  return `${encodeURIComponent(messageId)}${TAKEN_SUFFIX}`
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

/** The take markers of `candidates`, the messages a reader asks about, in `sessionId`'s take
 *  directory: missing means not taken, so a session's older takes cost a lookup nothing. Any
 *  malformed or unreadable marker of a candidate rejects, so its caller can exclude targeted items
 *  without changing unrelated reference-list items. */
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
