import type { ModContentBlock } from "../hooks/mod-protocol"

const COMMAND_CAVEAT_TAG = "local-command-caveat"
const COMMAND_OUTPUT_TAGS = ["local-command-stdout", "local-command-stderr"] as const

export function claudeRowText(value: unknown): string {
  if (typeof value === "string") return value
  if (!Array.isArray(value)) return ""
  const pieces: string[] = []
  for (const item of value as readonly unknown[]) {
    if (typeof item === "string") {
      pieces.push(item)
      continue
    }
    if (typeof item !== "object" || item === null) continue
    const block = item as Record<string, unknown>
    const text = block["text"]
    const type = block["type"]
    if (typeof text === "string") pieces.push(text)
    else if (typeof type === "string") pieces.push(`[${type}]`)
  }
  return pieces.join("\n")
}

function taggedValue(text: string, tag: string): string | undefined {
  const open = `<${tag}>`
  const from = text.indexOf(open)
  if (from === -1) return undefined
  const to = text.indexOf(`</${tag}>`, from + open.length)
  if (to === -1) return undefined
  return text.slice(from + open.length, to).trim()
}

function holdsTag(value: string, tag: string): boolean {
  return value.includes(`<${tag}>`) || value.includes(`</${tag}>`)
}

function wholeTagged(text: string, tag: string): string | undefined {
  const whole = text.trim()
  const open = `<${tag}>`
  const close = `</${tag}>`
  if (!whole.startsWith(open) || !whole.endsWith(close)) return undefined
  const value = whole.slice(open.length, whole.length - close.length)
  return holdsTag(value, tag) ? undefined : value.trim()
}

export function claudeEchoedCommandLine(content: readonly ModContentBlock[]): string | undefined {
  const text = claudeRowText(content)
  const name = taggedValue(text, "command-name")
  if (name === undefined || name === "") return undefined
  const args = taggedValue(text, "command-args") ?? ""
  return args === "" ? name : `${name} ${args}`
}

export function claudeCommandOutput(content: readonly ModContentBlock[]): string | undefined {
  const text = claudeRowText(content)
  for (const tag of COMMAND_OUTPUT_TAGS) {
    const value = wholeTagged(text, tag)
    if (value !== undefined) return value
  }
  return undefined
}

export function isCommandBookkeeping(content: readonly ModContentBlock[]): boolean {
  return (
    wholeTagged(claudeRowText(content), COMMAND_CAVEAT_TAG) !== undefined ||
    claudeCommandOutput(content) !== undefined
  )
}

const BASH_INPUT_TAG = "bash-input"

const BASH_OUTPUT_TAGS = ["bash-stdout", "bash-stderr"] as const
const BASH_EXIT_CODE = /^<bash-exit-code>-?\d+<\/bash-exit-code>$/

const PERSISTED_OUTPUT_OPEN = "<persisted-output>"
const PERSISTED_OUTPUT_CLOSE = "</persisted-output>"

const BASH_OUTPUT_ENTITY = /&(?:amp|lt|gt);/g
const BASH_OUTPUT_ENTITY_CHARACTER: Readonly<Record<string, string>> = {
  "&amp;": "&",
  "&gt;": ">",
  "&lt;": "<",
}

function withoutEntities(value: string): string {
  return value.replace(
    BASH_OUTPUT_ENTITY,
    (entity) => BASH_OUTPUT_ENTITY_CHARACTER[entity] ?? entity,
  )
}

const PASTED_CONTENT_START = "<pasted_content "
const PASTED_CONTENT_OPEN = '<pasted_content id="'
const PASTED_CONTENT_OPEN_END = '">\n'
const PASTED_CONTENT_ID = /^[0-9a-f]{4}$/

function withoutPastedContent(value: string): string {
  const text = value.replace(/^\n+/, "")
  if (!text.startsWith(PASTED_CONTENT_START)) return value
  const pieces: string[] = []
  let kept = 0
  let from = 0
  for (;;) {
    const open = text.indexOf(PASTED_CONTENT_OPEN, from)
    if (open === -1) break
    const idAt = open + PASTED_CONTENT_OPEN.length
    const id = text.slice(idAt, idAt + 4)
    if (!PASTED_CONTENT_ID.test(id) || !text.startsWith(PASTED_CONTENT_OPEN_END, idAt + 4)) {
      from = idAt
      continue
    }
    const words = idAt + 4 + PASTED_CONTENT_OPEN_END.length
    const close = `</pasted_content id="${id}">`
    const closeAt = text.indexOf(`\n${close}`, words - 1) + 1
    if (closeAt === 0) break
    let before = open
    for (let breaks = 0; breaks < 2 && before > kept && text[before - 1] === "\n"; breaks += 1) {
      before -= 1
    }
    pieces.push(text.slice(kept, before), text.slice(words, closeAt - 1))
    kept = closeAt + close.length
    for (let breaks = 0; breaks < 2 && text[kept] === "\n"; breaks += 1) kept += 1
    from = kept
  }
  pieces.push(text.slice(kept))
  return pieces.join("")
}

function shownStdout(stdout: string): string {
  const value = withoutPastedContent(stdout)
  if (!value.startsWith(PERSISTED_OUTPUT_OPEN)) return withoutEntities(value)
  const inside = value.slice(PERSISTED_OUTPUT_OPEN.length)
  const close = inside.lastIndexOf(PERSISTED_OUTPUT_CLOSE)
  return close === -1
    ? inside
    : inside.slice(0, close) + inside.slice(close + PERSISTED_OUTPUT_CLOSE.length)
}

export function claudeBashCommandLine(
  content: readonly ModContentBlock[],
): { readonly at: number; readonly line: string } | undefined {
  const at = content.findLastIndex((block) => block.type === "text")
  const text = content[at]?.["text"]
  const command = typeof text === "string" ? wholeTagged(text, BASH_INPUT_TAG) : undefined
  return command === undefined ? undefined : { at, line: `!${command}` }
}

export function claudeBashOutput(content: readonly ModContentBlock[]): string | undefined {
  const row = claudeRowText(content).trim()
  const values: (string | undefined)[] = []
  let at = 0
  for (const tag of BASH_OUTPUT_TAGS) {
    const open = `<${tag}>`
    if (!row.startsWith(open, at)) {
      values.push(undefined)
      continue
    }
    const close = `</${tag}>`
    const end = row.indexOf(close, at + open.length)
    if (end === -1) return undefined
    const value = row.slice(at + open.length, end)
    if (value.includes(open)) return undefined
    values.push(value)
    at = end + close.length
  }
  const [stdout, stderr] = values
  if (stdout === undefined && stderr === undefined) return undefined
  if (at < row.length && !BASH_EXIT_CODE.test(row.slice(at))) return undefined
  return [
    stdout === undefined ? undefined : shownStdout(stdout),
    stderr === undefined ? undefined : withoutEntities(withoutPastedContent(stderr)),
  ]
    .flatMap((value) => (value === undefined || value.trim() === "" ? [] : [value.trim()]))
    .join("\n")
}

const NOTE_OPEN = "[Image: "
const BARE_PATH_OPEN = "[Image source: /"
const PATH_OPEN = "source: /"
const SIZES_JOIN = ", original "
const SIZES_OPEN = "original "
const SIZES_DISPLAYED = ", displayed at "
const SIZES_MULTIPLY = ". Multiply coordinates by "
const SIZES_CLOSE = " to map to original image."

function digitsEnd(text: string, start: number): number {
  let at = start
  while (at < text.length && text.charCodeAt(at) >= 48 && text.charCodeAt(at) <= 57) at++
  return at > start ? at : -1
}

function dimensionsEnd(text: string, start: number): number {
  const width = digitsEnd(text, start)
  if (width === -1 || text[width] !== "x") return -1
  return digitsEnd(text, width + 1)
}

function isSizes(text: string): boolean {
  if (!text.startsWith(SIZES_OPEN)) return false
  const original = dimensionsEnd(text, SIZES_OPEN.length)
  if (original === -1 || !text.startsWith(SIZES_DISPLAYED, original)) return false
  const displayed = dimensionsEnd(text, original + SIZES_DISPLAYED.length)
  if (displayed === -1 || !text.startsWith(SIZES_MULTIPLY, displayed)) return false
  const whole = digitsEnd(text, displayed + SIZES_MULTIPLY.length)
  if (whole === -1 || text[whole] !== ".") return false
  const fraction = digitsEnd(text, whole + 1)
  return (
    fraction === whole + 3 &&
    text.length === fraction + SIZES_CLOSE.length &&
    text.endsWith(SIZES_CLOSE)
  )
}

function pictureNote(note: string): { readonly sizes: string } | "path" | undefined {
  if (note.indexOf("]") !== note.length - 1) return undefined
  if (note.startsWith(BARE_PATH_OPEN))
    return note.length > BARE_PATH_OPEN.length + 1 ? "path" : undefined
  if (!note.startsWith(NOTE_OPEN)) return undefined
  const inner = note.slice(NOTE_OPEN.length, -1)
  if (isSizes(inner)) return { sizes: note }
  if (!inner.startsWith(PATH_OPEN) || inner.length === PATH_OPEN.length) return undefined
  const join = inner.lastIndexOf(SIZES_JOIN)
  if (join <= PATH_OPEN.length) return "path"
  const sizes = inner.slice(join + SIZES_JOIN.length - SIZES_OPEN.length)
  return isSizes(sizes) ? { sizes: `${NOTE_OPEN}${sizes}]` } : "path"
}

export function claudePictureNotes(content: readonly ModContentBlock[]): string | undefined {
  if (content.length === 0) return undefined
  const sizes: string[] = []
  for (const block of content) {
    const text = block.type === "text" ? block["text"] : undefined
    if (typeof text !== "string") return undefined
    const note = pictureNote(text.trim())
    if (note === undefined) return undefined
    if (note !== "path") sizes.push(note.sizes)
  }
  return sizes.join("\n")
}

const MID_TURN_OPEN = "<system-reminder>"
const MID_TURN_CLOSE = "</system-reminder>"
const MID_TURN_ANNOUNCEMENT = "The user sent a new message while you were working:"
const MID_TURN_NOTE = "This is how Claude Code surfaces messages the user sends mid-turn"

export function claudeMidTurnMessage(text: string): string | undefined {
  const body = text.trim()
  if (!body.startsWith(MID_TURN_OPEN) || !body.endsWith(MID_TURN_CLOSE)) return undefined
  const inner = body.slice(MID_TURN_OPEN.length, body.length - MID_TURN_CLOSE.length).trimStart()
  if (!inner.startsWith(MID_TURN_ANNOUNCEMENT)) return undefined
  const note = inner.lastIndexOf(MID_TURN_NOTE)
  if (note < MID_TURN_ANNOUNCEMENT.length) return undefined
  return inner.slice(MID_TURN_ANNOUNCEMENT.length, note).trim()
}

export interface WrittenRow {
  readonly text: string
  readonly plugin: string | undefined
  readonly isNote: boolean
  readonly isHeld: boolean
  readonly isCommandOutput?: true
}

const record = (value: unknown): Readonly<Record<string, unknown>> =>
  typeof value === "object" && value !== null ? (value as Record<string, unknown>) : {}

const lines = (value: unknown): string | undefined =>
  Array.isArray(value) && value.length > 0 && value.every((text) => typeof text === "string")
    ? value.join("\n")
    : undefined

export function writtenRow(row: Readonly<Record<string, unknown>>): WrittenRow | undefined {
  const { type } = row
  const attachment = record(row["attachment"])
  const origin = record(attachment["origin"] ?? row["origin"])
  const named = origin["kind"] === "plugin" ? origin["name"] : attachment["plugin"]
  const plugin = typeof named === "string" ? named : undefined
  if (type === "user") {
    const { role, content } = record(row["message"])
    if (role !== "user") return undefined
    if (
      Array.isArray(content) &&
      content.some((block) => record(block)["type"] === "tool_result")
    ) {
      return undefined
    }
    const text = claudeRowText(content)
    const isCommandOutput =
      plugin === undefined && /^<(?:bash-|local-command-|command-name>)/.test(text.trimStart())
    if (/^<(?:bash-|local-command-|command-name>)/.test(text.trimStart())) return undefined
    return {
      text: claudeMidTurnMessage(text) ?? text,
      plugin,
      isNote: row["isMeta"] === true,
      isHeld: false,
      ...(isCommandOutput ? { isCommandOutput } : {}),
    }
  }
  if (type !== "attachment") return undefined
  if (attachment["type"] === "queued_command") {
    const [first] = Array.isArray(row["rendered"]) ? row["rendered"] : []
    const text = claudeMidTurnMessage(claudeRowText(record(first)["content"]))
    return text === undefined ? undefined : { text, plugin, isNote: false, isHeld: false }
  }
  if (plugin === undefined) return undefined
  const sent = lines(attachment["content"])
  const text = sent ?? lines(attachment["heldContent"])
  return text === undefined ? undefined : { text, plugin, isNote: true, isHeld: sent === undefined }
}
