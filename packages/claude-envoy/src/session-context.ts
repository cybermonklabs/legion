import { open, readFile } from "node:fs/promises"
import { type ModSessionContext, sessionContextsInText } from "../hooks/mod-protocol"
import { findClaudeTranscript } from "./claude-session"

interface ContextRow {
  readonly parent: string | undefined
  readonly contexts: readonly ModSessionContext[]
}

function textValues(value: unknown): string[] {
  if (typeof value === "string") return [value]
  if (Array.isArray(value)) return value.flatMap(textValues)
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(textValues)
  return []
}

export function readSessionContextJournal(text: string, sessionID: string): {
  readonly contexts: ModSessionContext[]
  readonly missing: ModSessionContext[]
} {
  if (!text.includes("<legion-context>")) return { contexts: [], missing: [] }
  const contexts = new Map<string, ModSessionContext>()
  const rows = new Map<string, ContextRow>()
  let leaf: string | undefined
  const complete = text.slice(0, text.lastIndexOf("\n") + 1)
  for (const line of complete.split("\n")) {
    if (line.length === 0) continue
    const value: unknown = JSON.parse(line)
    if (typeof value !== "object" || value === null) {
      throw new Error("Claude transcript row is not an object")
    }
    const data = value as Record<string, unknown>
    if (data["sessionId"] !== sessionID || data["isSidechain"] === true) continue
    if (typeof data["uuid"] !== "string") continue
    if (!["user", "assistant", "system", "attachment"].includes(String(data["type"]))) continue
    const saved = data["type"] === "assistant" ? [] : textValues(data).flatMap(sessionContextsInText)
    for (const context of saved) {
      const before = contexts.get(context.id)
      if (before !== undefined && before.content !== context.content) {
        throw new Error(`Claude context ${context.id} has different content`)
      }
      contexts.set(context.id, context)
    }
    const parent = data["subtype"] === "compact_boundary" || data["isCompactSummary"] === true
      ? undefined
      : typeof data["parentUuid"] === "string" ? data["parentUuid"] : undefined
    rows.set(data["uuid"], { parent, contexts: saved })
    leaf = data["uuid"]
  }
  const active = new Set<string>()
  const visited = new Set<string>()
  while (leaf !== undefined && !visited.has(leaf)) {
    visited.add(leaf)
    const row = rows.get(leaf)
    if (row === undefined) break
    for (const context of row.contexts) active.add(context.id)
    leaf = row.parent
  }
  const journal = [...contexts.values()]
  return { contexts: journal, missing: journal.filter((context) => !active.has(context.id)) }
}

/** The launcher saves the native transcript, but not plugin-data or the mod's store. The row
 * itself therefore holds both content and identity. fsync fences the daemon acknowledgement. */
export function createSessionContextWriter(options: {
  readonly configDir: string
  readonly sessionID: string
  readonly append: (context: ModSessionContext) => Promise<{ readonly uuid: string }>
}): (context: ModSessionContext) => Promise<void> {
  let tail = Promise.resolve()
  return (context) => {
    const save = tail.then(async () => {
      if (context.id.length === 0 || context.content.length === 0) {
        throw new Error("Claude context needs a nonempty id and content")
      }
      const transcript = await findClaudeTranscript(options.configDir, options.sessionID, true)
      if (transcript === undefined) throw new Error("Claude context has no native transcript to journal into")
      const before = readSessionContextJournal(await readFile(transcript, "utf8"), options.sessionID)
      const saved = before.contexts.find((row) => row.id === context.id)
      if (saved !== undefined && saved.content !== context.content) {
        throw new Error(`Claude context ${context.id} has different content`)
      }
      if (saved === undefined) await options.append(context)
      const file = await open(transcript, "r+")
      try {
        const written = readSessionContextJournal(await file.readFile("utf8"), options.sessionID).contexts
        if (!written.some((row) => row.id === context.id && row.content === context.content)) {
          throw new Error(`Claude context ${context.id} is not in the native transcript`)
        }
        await file.sync()
      } finally {
        await file.close()
      }
    })
    tail = save.catch(() => undefined)
    return save
  }
}
