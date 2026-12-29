import { createReadStream } from "node:fs"
import { createInterface } from "node:readline"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { MOD_PLUGIN_NAME } from "../hooks/mod-protocol"
import { writtenRow } from "./claude-rows"
import { claudeTimelineRow } from "./claude-transcript-events"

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

export async function conversationHolds(
  path: string,
  sessionId: string,
  rows: ReadonlySet<string>,
): Promise<boolean> {
  const parents = new Map<string, unknown>()
  const wanted = new Set<unknown>(rows)
  let newest: unknown
  try {
    const lines = createInterface({ input: createReadStream(path, "utf8"), crlfDelay: Infinity })
    for await (const line of lines) {
      const row = transcriptRow(line)
      const uuid = row?.["uuid"]
      if (row === undefined || typeof uuid !== "string") continue
      if (wanted.has(heldRowId(row))) wanted.add(uuid)
      parents.set(uuid, row["parentUuid"] ?? row["logicalParentUuid"])
      if (claudeTimelineRow(row, sessionId) !== undefined) newest = uuid
    }
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return false
    throw error
  }
  for (let at = newest; typeof at === "string" && parents.has(at); ) {
    if (wanted.has(at)) return true
    const parent = parents.get(at)
    parents.delete(at)
    at = parent
  }
  return false
}

interface ConversationLink {
  readonly parent: unknown
  readonly kind: "model" | "beside" | "other"
}

export interface ClaudeConversation {
  add(line: Readonly<Record<string, unknown>>): void
  holds(row: string): boolean
}

/**
 * The conversation that a resumed session goes on with: the chain of parents from the newest line.
 * Claude Code also sends a line that hangs on an answer of the model in that chain, such as a card
 * that came during a tool call and stands beside the call's result.
 */
export function claudeConversation(sessionId: string): ClaudeConversation {
  const links = new Map<unknown, ConversationLink>()
  let newest: unknown
  const above = (row: unknown): unknown => links.get(row)?.parent
  const answerAbove = (row: string): unknown => {
    let at = above(row)
    for (let left = links.size; left > 0 && links.get(at)?.kind === "beside"; left -= 1) {
      at = above(at)
    }
    return links.get(at)?.kind === "model" ? at : row
  }
  return {
    add(line) {
      const { type, uuid } = line
      if (typeof uuid !== "string") return
      const isBeside = type === "attachment" || writtenRow(line)?.plugin === MOD_PLUGIN_NAME
      links.set(uuid, {
        parent: line["parentUuid"] ?? line["logicalParentUuid"],
        kind: type === "assistant" ? "model" : isBeside ? "beside" : "other",
      })
      if (claudeTimelineRow(line, sessionId) !== undefined) newest = uuid
    },
    holds(row) {
      const answer = answerAbove(row)
      let at = newest
      for (let left = links.size; left > 0 && links.has(at); left -= 1) {
        if (at === row || at === answer) return true
        at = above(at)
      }
      return false
    },
  }
}

function isRowOf(line: Buffer, rows: readonly string[]): boolean {
  if (!rows.some((uuid) => line.includes(uuid))) return false
  const row = transcriptRow(line.toString("utf8"))
  return row !== undefined && rows.some((uuid) => uuid === row["uuid"] || uuid === heldRowId(row))
}

async function searchFrom(
  path: string,
  rows: readonly string[],
  from: number,
): Promise<{ readonly found: boolean; readonly end: number }> {
  let end = from
  let begun: Buffer[] = []
  for await (const chunk of createReadStream(path, { start: from })) {
    const bytes = chunk as Buffer
    let start = 0
    for (let at = bytes.indexOf("\n"); at !== -1; at = bytes.indexOf("\n", start)) {
      const line = Buffer.concat([...begun, bytes.subarray(start, at)])
      if (isRowOf(line, rows)) return { found: true, end }
      end += line.length + 1
      begun = []
      start = at + 1
    }
    if (start < bytes.length) begun.push(bytes.subarray(start))
  }
  return { found: false, end }
}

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
