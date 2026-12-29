import { constants, type Stats } from "node:fs"
import { type FileHandle, open, realpath } from "node:fs/promises"
import { basename, join, sep } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { threadIdShape } from "./codex-thread-id"

export interface CodexHistoryBase {
  readonly rolloutId: string
  readonly endOrdinalExclusive: number
  readonly endByteOffset: number
}

export interface CodexRolloutHead {
  readonly thread: string
  readonly forkedFrom?: string
  readonly base?: CodexHistoryBase
}

const READ_FLAGS = constants.O_RDONLY | constants.O_NONBLOCK | constants.O_NOFOLLOW
const HEAD_CHUNK_BYTES = 64 * 1024
const ROLLOUT_DIRECTORIES = ["sessions", "archived_sessions"] as const
const COMPRESSED = ".zst"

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

export function rolloutHead(
  row: Readonly<Record<string, unknown>> | undefined,
): CodexRolloutHead | undefined {
  if (row?.["type"] !== "session_meta") return undefined
  const payload = jsonObject(row["payload"])
  const thread = payload?.["id"]
  if (typeof thread !== "string") return undefined
  const forkedFrom = payload?.["forked_from_id"]
  const own = { thread, ...(typeof forkedFrom === "string" ? { forkedFrom } : {}) }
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

async function readRolloutHead(path: string): Promise<CodexRolloutHead | undefined> {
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

export function isRolloutOf(file: string, threadId: string): boolean {
  const stem = basename(file, ".jsonl")
  return stem.endsWith(`-${threadId}`) || stem.includes(`-${threadId}_`)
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
    (name) => isRolloutOf(basename(name, `.jsonl${COMPRESSED}`), threadId),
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

export async function isForkOf(home: string, rollout: string, source: string): Promise<boolean> {
  const seen = new Set<string>()
  for (let path: string | undefined = rollout; path !== undefined; ) {
    const head: CodexRolloutHead | undefined = await readRolloutHead(path)
    const from = head?.forkedFrom
    if (from === source) return true
    if (from === undefined || seen.has(from)) return false
    seen.add(from)
    path = (await threadRollouts(home, from))[0]
  }
  return false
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
  const paths = await rolloutsNamed(
    home,
    `**/*.jsonl{,${COMPRESSED}}`,
    (stem) => files.has(`${stem}.jsonl`) || files.has(basename(stem, COMPRESSED)),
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
    (name) => {
      const stem = basename(name, `.jsonl${COMPRESSED}`)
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
