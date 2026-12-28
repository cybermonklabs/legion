import { createReadStream } from "node:fs"
import { createInterface } from "node:readline"
import { hasErrnoCode } from "@legion/envoy-client/errors"

function transcriptRow(line: string): Record<string, unknown> | undefined {
  try {
    const row: unknown = JSON.parse(line)
    return typeof row === "object" && row !== null ? (row as Record<string, unknown>) : undefined
  } catch {
    return undefined
  }
}

/**
 * Whether the conversation that Claude Code resumes from the transcript at `path` holds one of
 * `rows`. A turn that Claude Code took back can leave its rows in the file, off the chain of parents
 * that leads to the newest row.
 */
export async function conversationHolds(path: string, rows: ReadonlySet<string>): Promise<boolean> {
  const parents = new Map<string, unknown>()
  let newest: string | undefined
  let isWritten = false
  try {
    const lines = createInterface({ input: createReadStream(path, "utf8"), crlfDelay: Infinity })
    for await (const line of lines) {
      const row = transcriptRow(line)
      const uuid = row?.["uuid"]
      if (row === undefined || typeof uuid !== "string" || row["isSidechain"] === true) continue
      if (rows.has(uuid)) isWritten = true
      parents.set(uuid, row["parentUuid"] ?? row["logicalParentUuid"] ?? row["parentUuid"])
      newest = uuid
    }
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
  if (!isWritten) return false
  let at: unknown = newest
  while (typeof at === "string") {
    if (rows.has(at) || !parents.has(at) || parents.get(at) === undefined) return true
    const parent = parents.get(at)
    parents.delete(at)
    at = parent
  }
  return false
}
