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

/** A marker per Dispatch delivery the session received, by its post's id: a list from a process of
 *  a build before `targeted_comments` marks no comment targeted, and this record holds such an item
 *  back as the mark would until the session takes it. */
export const RECEIVED_SUFFIX = ".received"

interface MarkerKind {
  readonly suffix: string
  readonly noun: string
}

const TAKE: MarkerKind = { suffix: TAKEN_SUFFIX, noun: "take" }

const RECEIVED: MarkerKind = { suffix: RECEIVED_SUFFIX, noun: "received delivery" }

function markersDirectory(stateDirectory: string, sessionId: string, kind: MarkerKind): string {
  return join(stateDirectory, "turns", `${encodeURIComponent(sessionId)}${kind.suffix}`)
}

export function takenMessagesDirectory(stateDirectory: string, sessionId: string): string {
  return markersDirectory(stateDirectory, sessionId, TAKE)
}

export function receivedDeliveriesDirectory(stateDirectory: string, sessionId: string): string {
  return markersDirectory(stateDirectory, sessionId, RECEIVED)
}

export function takenMarkerName(messageId: string): string {
  return `${encodeURIComponent(messageId)}${TAKEN_SUFFIX}`
}

async function recordMarker(
  stateDirectory: string,
  { sessionId, messageId }: TakenMessage,
  kind: MarkerKind,
): Promise<void> {
  if (
    typeof sessionId !== "string" ||
    sessionId === "" ||
    typeof messageId !== "string" ||
    messageId === ""
  ) {
    throw new Error(`a ${kind.noun} needs a session and message id`)
  }
  const directory = markersDirectory(stateDirectory, sessionId, kind)
  mkdirSync(directory, { recursive: true, mode: 0o700 })
  try {
    writeFileSync(join(directory, `${encodeURIComponent(messageId)}${kind.suffix}`), "", {
      flag: "wx",
      mode: 0o600,
    })
  } catch (error) {
    if (!hasErrnoCode(error, "EEXIST")) throw error
  }
}

export async function recordTakenMessage(
  stateDirectory: string,
  take: TakenMessage,
): Promise<void> {
  await recordMarker(stateDirectory, take, TAKE)
}

export async function recordReceivedDelivery(
  stateDirectory: string,
  delivery: TakenMessage,
): Promise<void> {
  await recordMarker(stateDirectory, delivery, RECEIVED)
}

async function validMarker(directory: string, name: string, kind: MarkerKind): Promise<void> {
  const marker = await lstat(join(directory, name))
  if (!marker.isFile() || marker.size !== 0 || (marker.mode & 0o400) === 0) {
    throw new Error(`${directory} holds an unreadable or invalid ${kind.noun} marker`)
  }
  if ((await readFile(join(directory, name))).byteLength !== 0) {
    throw new Error(`${directory} holds an invalid ${kind.noun} marker`)
  }
}

async function readMarkers(
  stateDirectory: string,
  sessionId: string,
  candidates: ReadonlySet<string>,
  kind: MarkerKind,
): Promise<Set<string>> {
  const directory = markersDirectory(stateDirectory, sessionId, kind)
  const marked = new Set<string>()
  for (const id of candidates) {
    if (id === "") continue
    try {
      await validMarker(directory, `${encodeURIComponent(id)}${kind.suffix}`, kind)
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      throw error
    }
    marked.add(id)
  }
  return marked
}

export async function readTakenMessages(
  stateDirectory: string,
  sessionId: string,
  candidates: ReadonlySet<string>,
): Promise<Set<string>> {
  return readMarkers(stateDirectory, sessionId, candidates, TAKE)
}

export async function readReceivedDeliveries(
  stateDirectory: string,
  sessionId: string,
  candidates: ReadonlySet<string>,
): Promise<Set<string>> {
  return readMarkers(stateDirectory, sessionId, candidates, RECEIVED)
}
