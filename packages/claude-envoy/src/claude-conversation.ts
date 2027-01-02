import { createReadStream } from "node:fs"
import { createInterface } from "node:readline"
import { setTimeout as delay } from "node:timers/promises"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { MOD_PLUGIN_NAME } from "../hooks/mod-protocol"
import { writtenRow } from "./claude-rows"
import { claudeTimelineRow } from "./claude-transcript-events"

const ROW_POLL_MS = 50
const ROW_POLL_LONGEST_MS = 1_000
const SYNTHETIC_MODEL = "<synthetic>"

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
  readonly kind: "model" | "beside" | "user" | "other"
  readonly isAnswer: boolean
}

export interface ClaudeConversation {
  add(line: Readonly<Record<string, unknown>>): void
  holds(row: string): boolean
  wasAnswered(row: string): boolean
  isUnread(row: string): boolean
}

function isModelAnswer(line: Readonly<Record<string, unknown>>): boolean {
  const { isApiErrorMessage, message, type } = line
  const isSynthetic =
    typeof message === "object" &&
    message !== null &&
    "model" in message &&
    message.model === SYNTHETIC_MODEL
  return type === "assistant" && isApiErrorMessage !== true && !isSynthetic
}

function kindOf(type: unknown, isBeside: boolean): ConversationLink["kind"] {
  if (type === "assistant") return "model"
  if (isBeside) return "beside"
  return type === "user" ? "user" : "other"
}

export function claudeConversation(sessionId: string): ClaudeConversation {
  const links = new Map<unknown, ConversationLink>()
  let newest: unknown
  let current: ReadonlySet<unknown> | undefined
  let answered: ReadonlySet<unknown> | undefined
  const above = (row: unknown): unknown => links.get(row)?.parent
  const answerAbove = (row: string): unknown => {
    let at: unknown = row
    for (let left = links.size; left > 0 && links.get(at)?.kind === "beside"; left -= 1) {
      at = above(at)
    }
    return links.get(at)?.kind === "model" ? at : row
  }
  const fromNewest = (): ReadonlySet<unknown> => {
    const rows = new Set<unknown>()
    for (let at = newest; links.has(at) && !rows.has(at); at = above(at)) rows.add(at)
    return rows
  }
  const aboveAnswers = (): ReadonlySet<unknown> => {
    const rows = new Set<unknown>()
    for (const [answer, { isAnswer }] of links) {
      if (!isAnswer) continue
      for (let at = above(answer); links.has(at) && !rows.has(at); at = above(at)) rows.add(at)
    }
    return rows
  }
  return {
    add(line) {
      const { type, uuid } = line
      if (typeof uuid !== "string") return
      const written = writtenRow(line)
      const isBeside =
        written?.isNote !== false && (type === "attachment" || written?.plugin === MOD_PLUGIN_NAME)
      links.set(uuid, {
        parent: line["parentUuid"] ?? line["logicalParentUuid"],
        kind: kindOf(type, isBeside),
        isAnswer: isModelAnswer(line),
      })
      if (claudeTimelineRow(line, sessionId) !== undefined) newest = uuid
      current = undefined
      answered = undefined
    },
    holds(row) {
      current ??= fromNewest()
      return current.has(row) || current.has(answerAbove(row))
    },
    wasAnswered(row) {
      answered ??= aboveAnswers()
      return answered.has(row) || answered.has(answerAbove(row))
    },
    isUnread(row) {
      current ??= fromNewest()
      let stands = false
      for (const at of current) {
        stands ||= at === row
        const kind = links.get(at)?.kind
        if (kind === "model") return stands
        if (kind === "user") return false
      }
      return stands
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
