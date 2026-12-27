import { constants, type Stats } from "node:fs"
import { type FileHandle, open, realpath } from "node:fs/promises"
import { basename, join, sep } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { threadIdShape } from "./codex-thread-id"

/** Where a rollout goes on from: another rollout, up to a row that this one replaces. */
export interface CodexHistoryBase {
  readonly rolloutId: string
  readonly endOrdinalExclusive: number
  readonly endByteOffset: number
}

export interface CodexRolloutHead {
  readonly thread: string
  readonly base?: CodexHistoryBase
}

const READ_FLAGS = constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOFOLLOW
const HEAD_CHUNK_BYTES = 64 * 1024
const ROLLOUT_DIRECTORIES = ["sessions", "archived_sessions"] as const

export function jsonObject(value: unknown): Readonly<Record<string, unknown>> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined
}

export async function openRollout(
  path: string,
): Promise<{ readonly file: FileHandle; readonly stamp: Stats }> {
  const file = await open(path, READ_FLAGS)
  try {
    const stamp = await file.stat()
    if (!stamp.isFile()) throw new Error(`the Codex rollout ${path} is not a regular file`)
    return { file, stamp }
  } catch (error) {
    await file.close()
    throw error
  }
}

export async function readExactly(file: FileHandle, at: number, length: number): Promise<Buffer> {
  const bytes = Buffer.allocUnsafe(length)
  for (let used = 0; used < length; ) {
    const { bytesRead } = await file.read(bytes, used, length - used, at + used)
    if (bytesRead === 0) throw new Error("the Codex rollout ended before the bytes it should hold")
    used += bytesRead
  }
  return bytes
}

/** Rollout files whose names match, none of them a link out of the Codex home. */
async function rolloutsNamed(
  home: string,
  pattern: string,
  named: (stem: string) => boolean,
): Promise<readonly string[]> {
  const found: string[] = []
  for (const directory of ROLLOUT_DIRECTORIES) {
    const cwd = join(home, directory)
    const root = await realpath(cwd).catch((error: unknown) => {
      if (hasErrnoCode(error, "ENOENT")) return undefined
      throw error
    })
    if (root === undefined) continue
    const scan = new Bun.Glob(pattern).scan({ absolute: true, cwd, onlyFiles: false })
    for await (const path of scan) {
      if (!named(basename(path, ".jsonl"))) continue
      if (!(await realpath(path)).startsWith(`${root}${sep}`)) {
        throw new Error(`the Codex rollout ${path} is a link out of ${root}`)
      }
      found.push(path)
    }
  }
  return found.sort((left, right) => (basename(left) < basename(right) ? -1 : 1))
}

/** What a rollout's first row says of its thread and history, where that row is Codex's own. */
export function rolloutHead(
  row: Readonly<Record<string, unknown>> | undefined,
): CodexRolloutHead | undefined {
  if (row?.["type"] !== "session_meta") return undefined
  const payload = jsonObject(row["payload"])
  const thread = payload?.["id"]
  if (typeof thread !== "string") return undefined
  const named = payload?.["history_base"]
  if (named === undefined || named === null) return { thread }
  const base = jsonObject(named)
  const rolloutId = base?.["thread_id"]
  const endOrdinalExclusive = base?.["end_ordinal_exclusive"]
  const endByteOffset = base?.["end_byte_offset"]
  if (
    typeof rolloutId !== "string" ||
    !threadIdShape(rolloutId) ||
    !Number.isSafeInteger(endOrdinalExclusive) ||
    !Number.isSafeInteger(endByteOffset)
  ) {
    throw new Error("a Codex rollout names a history it cannot go on from")
  }
  return {
    thread,
    base: {
      rolloutId,
      endOrdinalExclusive: endOrdinalExclusive as number,
      endByteOffset: endByteOffset as number,
    },
  }
}

/** The rollout's first row, or undefined while Codex has not finished writing it. */
export async function readRolloutHead(path: string): Promise<CodexRolloutHead | undefined> {
  const { file, stamp } = await openRollout(path)
  try {
    const pieces: Buffer[] = []
    for (let at = 0; at < stamp.size; ) {
      const piece = await readExactly(file, at, Math.min(HEAD_CHUNK_BYTES, stamp.size - at))
      const end = piece.indexOf(10)
      pieces.push(end === -1 ? piece : piece.subarray(0, end))
      if (end !== -1) return rolloutHead(jsonObject(JSON.parse(Buffer.concat(pieces).toString())))
      at += piece.length
    }
    return undefined
  } finally {
    await file.close()
  }
}

/** Every rollout of the thread, oldest first. Going back starts a new one under the same thread. */
export async function threadRollouts(home: string, threadId: string): Promise<readonly string[]> {
  if (!threadIdShape(threadId)) return []
  const paths = await rolloutsNamed(
    home,
    `**/rollout-*-${threadId}*.jsonl`,
    (stem) => stem.endsWith(`-${threadId}`) || stem.includes(`-${threadId}_`),
  )
  const own: string[] = []
  for (const path of paths) {
    const head = await readRolloutHead(path)
    if (head === undefined || head.thread === threadId) own.push(path)
  }
  return own
}

/** The one rollout that `history_base` names, by the id at the end of its file's name. */
export async function ancestorRollout(home: string, rolloutId: string): Promise<string> {
  const [path, second] = await rolloutsNamed(
    home,
    `**/rollout-*${rolloutId}.jsonl`,
    (stem) =>
      stem.endsWith(`_${rolloutId}`) || (stem.endsWith(`-${rolloutId}`) && !stem.includes("_")),
  )
  if (path === undefined)
    throw new Error(`the Codex rollout ${rolloutId} behind this one is missing`)
  if (second !== undefined) throw new Error(`two Codex rollouts are named ${rolloutId}`)
  return path
}
