/**
 * Lightweight transcript scanning for the mod-writer's durability reconciliation.
 *
 * These functions mirror the matching rules in envoy-channel-server.ts
 * (claudeTimelineRow + receiptEntryMatch) without importing from src/,
 * so the hook bundle stays self-contained.
 *
 * The rendered Envoy ID is the `id:` field in the TOON-encoded YAML preamble
 * that renderInbound (envoy-client/delivery.ts) writes for every inbound
 * envelope.  Its value is `envelope.event_id ?? "unknown"`, always on its own
 * indented line: `\n  id: <eventId>\n`.
 */
import type { Dirent } from "node:fs"
import { createReadStream } from "node:fs"
import { readdir, stat } from "node:fs/promises"
import { join } from "node:path"
import { createInterface } from "node:readline"

const NATIVE_SESSION_ID = /^[\w-]+$/

const TIMELINE_TYPES: Readonly<Record<string, true>> = {
  assistant: true,
  attachment: true,
  system: true,
  user: true,
}

/** Is this a main-timeline row for the given session? */
function isTimeline(row: Record<string, unknown>, sessionId: string): boolean {
  if (row["sessionId"] !== sessionId) return false
  if (row["isSidechain"] === true) return false
  if (row["agentId"] !== undefined) return false
  const { type, uuid } = row
  if (typeof type !== "string" || !Object.hasOwn(TIMELINE_TYPES, type)) return false
  if (typeof uuid !== "string" || uuid === "") return false
  return true
}

function parseLine(line: string): Record<string, unknown> | undefined {
  try {
    const v = JSON.parse(line) as unknown
    if (typeof v === "object" && v !== null && !Array.isArray(v))
      return v as Record<string, unknown>
  } catch {
    /* partial / corrupt */
  }
  return undefined
}

// ---------------------------------------------------------------------------
// Transcript path discovery
// ---------------------------------------------------------------------------

export async function findTranscript(
  configDir: string,
  sessionId: string,
): Promise<string | undefined> {
  if (!NATIVE_SESSION_ID.test(sessionId)) return undefined
  const projects = join(configDir, "projects")
  let entries: Dirent[]
  try {
    entries = await readdir(projects, { withFileTypes: true })
  } catch {
    return undefined
  }
  const filename = `${sessionId}.jsonl`
  for (const entry of entries) {
    if (!entry.isDirectory() && !entry.isSymbolicLink()) continue
    const candidate = join(projects, entry.name, filename)
    try {
      if ((await stat(candidate)).isFile()) return candidate
    } catch {
      /* not here */
    }
  }
  return undefined
}

// ---------------------------------------------------------------------------
// UUID presence check — exact identity
// ---------------------------------------------------------------------------

export async function checkUuidInTranscript(
  path: string,
  sessionId: string,
  uuid: string,
): Promise<boolean> {
  const rl = createInterface({ input: createReadStream(path, "utf8"), crlfDelay: Infinity })
  try {
    for await (const line of rl) {
      if (!line.includes(uuid)) continue
      const data = parseLine(line)
      if (data === undefined) continue
      if (!isTimeline(data, sessionId)) continue
      if (data["uuid"] === uuid) return true
    }
  } finally {
    rl.close()
  }
  return false
}

// ---------------------------------------------------------------------------
// Rendered Envoy ID match — exact event identity in content
// ---------------------------------------------------------------------------

/**
 * The rendered envelope always includes `\n  id: <eventId>\n` in the
 * TOON-encoded YAML preamble.  This is the canonical identity anchor
 * for a durable write.  We match the YAML field literally rather than
 * searching for the eventId as arbitrary text, so that a substring of
 * one eventId that appears inside another field or value does not match.
 */
function renderedIdLine(eventId: string): string {
  return `\n  id: ${eventId}\n`
}

/** Does a content field or content-block array contain the rendered id line? */
function fieldContainsRenderedId(field: unknown, needle: string): boolean {
  if (typeof field === "string") return field.includes(needle)
  if (!Array.isArray(field)) return false
  for (const block of field as unknown[]) {
    if (typeof block !== "object" || block === null) continue
    const b = block as Record<string, unknown>
    for (const key of ["text", "content"]) {
      if (typeof b[key] === "string" && (b[key] as string).includes(needle)) return true
    }
  }
  return false
}

/** Does any content location in a transcript row contain the rendered id line? */
function entryContainsRenderedId(data: Record<string, unknown>, needle: string): boolean {
  const message = data["message"]
  if (typeof message === "object" && message !== null) {
    if (fieldContainsRenderedId((message as Record<string, unknown>)["content"], needle)) return true
  }
  const pp = data["pluginPrompt"]
  if (typeof pp === "object" && pp !== null) {
    const t = (pp as Record<string, unknown>)["text"]
    if (typeof t === "string" && t.includes(needle)) return true
  }
  const attachment = data["attachment"]
  if (typeof attachment === "object" && attachment !== null) {
    if (fieldContainsRenderedId((attachment as Record<string, unknown>)["content"], needle)) return true
  }
  const rendered = data["rendered"]
  if (Array.isArray(rendered)) {
    for (const item of rendered as unknown[]) {
      if (typeof item === "object" && item !== null) {
        if (fieldContainsRenderedId((item as Record<string, unknown>)["content"], needle)) return true
      }
    }
  }
  return false
}

export type DurableWrite =
  | { readonly as: "row"; readonly uuid: string }
  | { readonly as: "prompt" }

/**
 * Scan the transcript for a main-timeline row whose rendered content carries
 * the exact Envoy event ID in its `id:` YAML field.
 *
 * Returns `{as: "row", uuid}` for an attachment-type hit, `{as: "prompt"}`
 * for a user-type hit, or `undefined` when no match exists.
 */
export async function findDurableWriteInTranscript(
  path: string,
  sessionId: string,
  eventId: string,
): Promise<DurableWrite | undefined> {
  const needle = renderedIdLine(eventId)
  const rl = createInterface({ input: createReadStream(path, "utf8"), crlfDelay: Infinity })
  try {
    for await (const line of rl) {
      if (!line.includes(eventId)) continue
      const data = parseLine(line)
      if (data === undefined) continue
      if (!isTimeline(data, sessionId)) continue
      if (!entryContainsRenderedId(data, needle)) continue
      const type = data["type"]
      if (type === "user") return { as: "prompt" }
      const uuid = data["uuid"]
      if (typeof uuid === "string") return { as: "row", uuid }
    }
  } finally {
    rl.close()
  }
  return undefined
}
