import { constants, type Stats } from "node:fs"
import { type FileHandle, open, realpath } from "node:fs/promises"
import { basename, join, sep } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { rolloutThreadId } from "./codex-rollout-name"
import { threadIdShape } from "./codex-thread-id"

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
const END_CHUNK_BYTES = 256 * 1024
const END_LINE_MAX_BYTES = 1024 * 1024
const ROLLOUT_DIRECTORIES = ["sessions", "archived_sessions"] as const
const COMPRESSED = ".zst"
const TURN_START_WAIT_MS = 2_000
const TURN_START_LOOK_MS = 100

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

export async function lastInRollout<T>(
  path: string,
  read: (line: string) => T | undefined,
): Promise<T | undefined> {
  const file = await open(path, "r")
  try {
    let end = (await file.stat()).size
    let carry = Buffer.alloc(0)
    let dropping = false
    while (end > 0) {
      const length = Math.min(end, END_CHUNK_BYTES)
      const chunk = Buffer.alloc(length)
      await file.read(chunk, 0, length, end - length)
      end -= length
      const joined = dropping ? chunk : Buffer.concat([chunk, carry])
      const firstNewline = end === 0 ? -1 : joined.indexOf(10)
      if (firstNewline < 0 && end > 0) {
        if (!dropping && joined.length > END_LINE_MAX_BYTES) dropping = true
        carry = dropping ? Buffer.alloc(0) : joined
        continue
      }
      const stop = dropping ? Math.max(joined.lastIndexOf(10), 0) : joined.length
      dropping = false
      const whole = joined
        .subarray(firstNewline + 1, Math.max(stop, firstNewline + 1))
        .toString("utf8")
        .split("\n")
      carry = firstNewline < 0 ? Buffer.alloc(0) : joined.subarray(0, firstNewline)
      for (let index = whole.length - 1; index >= 0; index--) {
        const found = read(whole[index] ?? "")
        if (found !== undefined) return found
      }
    }
    return undefined
  } finally {
    await file.close().catch(() => undefined)
  }
}

interface TurnStart {
  readonly turnId?: unknown
  readonly trigger?: unknown
  readonly at?: number
}

function turnStart(line: string): TurnStart | undefined {
  if (!line.includes('"task_started"')) return undefined
  let row: ReturnType<typeof jsonObject>
  try {
    row = jsonObject(JSON.parse(line))
  } catch {
    return {}
  }
  const payload = jsonObject(row?.["payload"])
  if (payload?.["type"] !== "task_started") return undefined
  const trigger = jsonObject(payload["turn_attribution"])?.["turn_trigger"]
  return { turnId: payload["turn_id"], trigger, at: Date.parse(String(row?.["timestamp"])) }
}

export async function isPersonsTurn(
  path: string,
  turnId: string,
  pause: () => Promise<unknown> = () => delay(TURN_START_LOOK_MS),
): Promise<boolean> {
  const deadline = performance.now() + TURN_START_WAIT_MS
  for (;;) {
    const newest = await lastInRollout(path, turnStart)
    if (newest?.turnId === turnId) return newest.trigger === "user"
    if (performance.now() >= deadline) {
      throw new Error(
        `Codex wrote no start of turn ${turnId} to ${path} within ${TURN_START_WAIT_MS} ms`,
      )
    }
    await pause()
  }
}

async function firstTurn(path: string): Promise<TurnStart | undefined> {
  const { file } = await openRollout(path)
  try {
    for await (const line of file.readLines()) {
      const start = turnStart(line)
      if (start !== undefined) return start
    }
    return undefined
  } finally {
    await file.close().catch(() => undefined)
  }
}

export async function personBeganAt(
  path: string,
  pause: () => Promise<unknown> = () => delay(TURN_START_LOOK_MS),
): Promise<number | undefined> {
  const deadline = performance.now() + TURN_START_WAIT_MS
  for (;;) {
    const first = await firstTurn(path).catch(() => undefined)
    if (first?.turnId !== undefined) return first.trigger === "user" ? first.at : undefined
    if (performance.now() >= deadline) return undefined
    await pause()
  }
}

export async function lastTurnNames(path: string, thread: string): Promise<boolean> {
  const isNamed = await lastInRollout(path, (line) => {
    if (line.includes(thread)) return true
    return turnStart(line) === undefined ? undefined : false
  })
  return isNamed === true
}

async function rolloutsNamed(
  home: string,
  pattern: string,
  named: (file: string) => boolean,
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
      if (!named(basename(path))) continue
      if (!(await realpath(path)).startsWith(`${root}${sep}`)) {
        throw new Error(`the Codex rollout ${path} is a link out of ${root}`)
      }
      found.push(path)
    }
  }
  return found.sort((left, right) => (basename(left) < basename(right) ? -1 : 1))
}

export function rolloutHead(
  row: Readonly<Record<string, unknown>> | undefined,
): CodexRolloutHead | undefined {
  if (row?.["type"] !== "session_meta") return undefined
  const payload = jsonObject(row["payload"])
  const thread = payload?.["id"]
  if (typeof thread !== "string") return undefined
  const own = { thread }
  const named = payload?.["history_base"]
  if (named === undefined || named === null) return own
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
    ...own,
    base: {
      rolloutId,
      endOrdinalExclusive: endOrdinalExclusive as number,
      endByteOffset: endByteOffset as number,
    },
  }
}

function readRow(line: string): ReturnType<typeof jsonObject> {
  try {
    return jsonObject(JSON.parse(line))
  } catch {
    return undefined
  }
}

async function readRolloutHead(path: string): Promise<CodexRolloutHead | undefined> {
  const { file, stamp } = await openRollout(path)
  try {
    const pieces: Buffer[] = []
    for (let at = 0; at < stamp.size; ) {
      const piece = await readExactly(file, at, Math.min(HEAD_CHUNK_BYTES, stamp.size - at))
      const end = piece.indexOf(10)
      pieces.push(end === -1 ? piece : piece.subarray(0, end))
      if (end !== -1) return rolloutHead(readRow(Buffer.concat(pieces).toString()))
      at += piece.length
    }
    return undefined
  } finally {
    await file.close()
  }
}

export function isRolloutOf(file: string, threadId: string): boolean {
  return rolloutThreadId(file) === threadId.toLowerCase()
}

export async function threadRollouts(
  home: string,
  threadId: string,
  refusesCompressed = false,
): Promise<readonly string[]> {
  if (!threadIdShape(threadId)) return []
  const paths = await rolloutsNamed(
    home,
    `**/rollout-*-${threadId}*.jsonl{,${COMPRESSED}}`,
    (file) => isRolloutOf(file, threadId),
  )
  const plain = paths.filter((path) => !path.endsWith(COMPRESSED))
  if (refusesCompressed) {
    const names = new Set(plain.map((path) => basename(path)))
    for (const path of paths) if (!names.has(basename(path, COMPRESSED))) refuseCompressed(path)
  }
  const own: string[] = []
  for (const path of plain) {
    const head = await readRolloutHead(path)
    if (head === undefined || head.thread === threadId) own.push(path)
  }
  return own
}

export function refuseCompressed(path: string): void {
  if (path.endsWith(COMPRESSED)) {
    throw new Error(`Codex has compressed the rollout ${path}, and this plugin does not read it`)
  }
}

export async function presentRollouts(
  home: string,
  files: ReadonlySet<string>,
): Promise<ReadonlyMap<string, string>> {
  const paths = await rolloutsNamed(home, `**/*.jsonl{,${COMPRESSED}}`, (file) =>
    files.has(basename(file, COMPRESSED)),
  )
  return new Map(paths.toReversed().map((path) => [basename(path, COMPRESSED), path]))
}

export async function ancestorRollout(
  home: string,
  rolloutId: string,
): Promise<string | undefined> {
  const paths = await rolloutsNamed(
    home,
    `**/rollout-*${rolloutId}.jsonl{,${COMPRESSED}}`,
    (file) => {
      const stem = basename(basename(file, COMPRESSED), ".jsonl")
      return (
        stem.endsWith(`_${rolloutId}`) || (stem.endsWith(`-${rolloutId}`) && !stem.includes("_"))
      )
    },
  )
  const [path = paths[0], second] = paths.filter((path) => !path.endsWith(COMPRESSED))
  if (second !== undefined) throw new Error(`two Codex rollouts are named ${rolloutId}`)
  if (path !== undefined) refuseCompressed(path)
  return path
}
