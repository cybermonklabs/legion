import { personRowWords } from "../hooks/mod-protocol"
import stored from "./fixtures/claude/stored-rows.json"

const PROMPT_HEAD = "The claude-envoy plugin sent a message:\n"

export type StoredVersion = keyof typeof stored
export const STORED_VERSIONS = Object.keys(stored) as StoredVersion[]
export const QUOTING_VERSIONS = ["2.1.311", "2.1.358"] as const

export type StoredKind = "post" | "card" | "prompt" | "held"

interface StoredLine {
  readonly message?: { readonly content: string | readonly { readonly text: string }[] }
  readonly attachment?: {
    readonly content?: readonly string[]
    readonly heldContent?: readonly string[]
    readonly prompt?: string
  }
}

const LINES: Readonly<Record<StoredVersion, Readonly<Partial<Record<StoredKind, StoredLine>>>>> =
  stored

function storedLine(version: StoredVersion, kind: StoredKind): StoredLine {
  const line = LINES[version][kind]
  if (line === undefined) throw new Error(`no stored ${kind} of ${version}`)
  return line
}

export function storedWords(version: StoredVersion, kind: StoredKind): string {
  const { attachment, message } = storedLine(version, kind)
  const content = message?.content
  const text =
    attachment?.content?.[0] ??
    attachment?.heldContent?.[0] ??
    attachment?.prompt ??
    (typeof content === "string" ? content : content?.[0]?.text)
  if (text === undefined) throw new Error(`the stored ${kind} of ${version} holds no words`)
  return personRowWords(text) ?? text.replace(PROMPT_HEAD, "")
}

function replaced(value: unknown, from: string, to: string): unknown {
  if (typeof value === "string") return value.replace(from, () => to)
  if (Array.isArray(value)) return value.map((item) => replaced(item, from, to))
  if (typeof value !== "object" || value === null) return value
  return Object.fromEntries(
    Object.entries(value).map(([key, item]) => [key, replaced(item, from, to)]),
  )
}

export function storedRow(
  version: StoredVersion,
  kind: StoredKind,
  row: {
    readonly sessionId: string
    readonly uuid: string
    readonly text: string
    readonly at?: number
  },
): Record<string, unknown> {
  const { attachment, ...line } = replaced(
    storedLine(version, kind),
    storedWords(version, kind),
    row.text,
  ) as Record<string, unknown>
  return {
    ...line,
    ...(typeof attachment !== "object" || attachment === null
      ? {}
      : {
          attachment: Object.hasOwn(attachment, "rowUuid")
            ? { ...attachment, rowUuid: row.uuid }
            : { ...attachment, source_uuid: crypto.randomUUID() },
        }),
    sessionId: row.sessionId,
    uuid: row.uuid,
    timestamp: new Date(row.at ?? Date.now()).toISOString(),
  }
}
