import { open, readFile } from "node:fs/promises"
import { type ModSessionContext, sessionContextsInText } from "../hooks/mod-protocol"
import { findClaudeTranscript } from "./claude-session"

interface ContextRow {
  readonly parent: string | undefined
  readonly contexts: readonly ModSessionContext[]
}

export function readSessionContextJournal(text: string, sessionID: string): {
  readonly contexts: ModSessionContext[]
  readonly missing: ModSessionContext[]
} {
  const contexts = new Map<string, ModSessionContext>()
  const rows = new Map<string, ContextRow>()
  let leaf: string | undefined
  const complete = text.slice(0, text.lastIndexOf("\n") + 1)
  for (const line of complete.split("\n")) {
    if (line.length === 0) continue
    const value: unknown = JSON.parse(line)
    if (typeof value !== "object" || value === null) throw new Error("Claude transcript row is not an object")
    const data = value as Record<string, unknown>
    if (data["sessionId"] !== sessionID || data["isSidechain"] === true) continue
    if (typeof data["uuid"] !== "string") continue
    if (data["type"] !== "user" && data["type"] !== "assistant" && data["type"] !== "system") continue
    const message = data["message"]
    const content = typeof message === "object" && message !== null && "content" in message ? message.content : undefined
    const texts = typeof content === "string" ? [content] : Array.isArray(content)
      ? content.flatMap((block: unknown) => typeof block === "object" && block !== null && "type" in block && block.type === "text" && "text" in block && typeof block.text === "string" ? [block.text] : [])
      : []
    const saved = data["type"] === "user" ? texts.flatMap(sessionContextsInText) : []
    for (const context of saved) {
      const before = contexts.get(context.id)
      if (before !== undefined && before.content !== context.content) throw new Error(`Claude context ${context.id} has different content`)
      contexts.set(context.id, context)
    }
    const parent = typeof data["parentUuid"] === "string" ? data["parentUuid"] : typeof data["logicalParentUuid"] === "string" ? data["logicalParentUuid"] : undefined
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
  return { contexts: [...contexts.values()], missing: [...contexts.values()].filter((context) => !active.has(context.id)) }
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
      if (context.id.length === 0 || context.content.length === 0) throw new Error("Claude context needs a nonempty id and content")
      const transcript = await findClaudeTranscript(options.configDir, options.sessionID, true)
      if (transcript === undefined) throw new Error("Claude context has no native transcript to journal into")
      const before = readSessionContextJournal(await readFile(transcript, "utf8"), options.sessionID)
      const saved = before.contexts.find((row) => row.id === context.id)
      if (saved !== undefined && saved.content !== context.content) throw new Error(`Claude context ${context.id} has different content`)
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
