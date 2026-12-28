import { createReadStream } from "node:fs"
import { createInterface } from "node:readline"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"

const ROW_POLL_MS = 50
const ROW_POLL_LONGEST_MS = 1_000

function transcriptRow(line: string): Record<string, unknown> | undefined {
  try {
    const row: unknown = JSON.parse(line)
    return typeof row === "object" && row !== null ? (row as Record<string, unknown>) : undefined
  } catch {
    return undefined
  }
}

function heldRowId(row: Record<string, unknown>): unknown {
  const attachment = row["attachment"]
  return typeof attachment === "object" && attachment !== null && "rowUuid" in attachment
    ? attachment.rowUuid
    : undefined
}

/**
 * Whether the conversation that Claude Code resumes from the transcript at `path` holds one of
 * `rows`. A turn that Claude Code took back can leave its rows in the file, off the chain of parents
 * that leads to the newest row.
 */
export async function conversationHolds(path: string, rows: ReadonlySet<string>): Promise<boolean> {
  const parents = new Map<string, unknown>()
  const wanted = new Set<unknown>(rows)
  let newest: unknown
  try {
    const lines = createInterface({ input: createReadStream(path, "utf8"), crlfDelay: Infinity })
    for await (const line of lines) {
      const row = transcriptRow(line)
      const uuid = row?.["uuid"]
      if (row === undefined || typeof uuid !== "string" || row["isSidechain"] === true) continue
      if (wanted.has(heldRowId(row))) wanted.add(uuid)
      parents.set(uuid, row["parentUuid"] ?? row["logicalParentUuid"])
      newest = uuid
    }
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
  for (let at = newest; typeof at === "string"; ) {
    if (wanted.has(at)) return true
    const parent = parents.get(at)
    parents.delete(at)
    at = parent
  }
  return false
}

async function searchFrom(
  path: string,
  texts: readonly string[],
  from: number,
): Promise<{ readonly found: boolean; readonly end: number }> {
  const overlap = Math.max(...texts.map((text) => text.length)) - 1
  let end = from
  let tail = Buffer.alloc(0)
  for await (const chunk of createReadStream(path, { start: from })) {
    const bytes = Buffer.concat([tail, chunk as Buffer])
    if (texts.some((text) => bytes.includes(text))) return { found: true, end }
    end += (chunk as Buffer).length
    tail = bytes.subarray(-overlap)
  }
  return { found: false, end: end - tail.length }
}

/**
 * Waits until the transcript that `find` answers holds one of `rows`, for `timeoutMs` at most, and
 * answers whether it does. Claude Code writes a row on its own time, up to about 0.1 seconds after
 * the request that carried it.
 */
export async function rowReachesDisk(
  find: () => Promise<string | undefined>,
  rows: readonly string[],
  timeoutMs: number,
): Promise<boolean> {
  if (rows.length === 0) return false
  const until = performance.now() + timeoutMs
  let searched: { readonly path: string; readonly end: number } | undefined
  for (let wait = ROW_POLL_MS; ; wait = Math.min(wait * 2, ROW_POLL_LONGEST_MS)) {
    const path = await find()
    if (path !== undefined) {
      const from = searched?.path === path ? searched.end : 0
      const search = await searchFrom(path, rows, from)
      if (search.found) return true
      searched = { path, end: search.end }
    }
    if (performance.now() + wait > until) return false
    await delay(wait)
  }
}
