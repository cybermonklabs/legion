import { randomBytes } from "node:crypto"
import { lstatSync, mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { basename, dirname, join } from "node:path"

/** The longest message handed Codex as one input. Codex refuses an input of more than 2^20
 *  characters (`MAX_USER_INPUT_TEXT_CHARS`, protocol/src/user_input.rs:11), and a refused queue
 *  would fail on every resend of its frame; a message much longer than a page is kept whole in a
 *  file instead. */
const QUEUE_ARGUMENT_MAX_BYTES = 96 * 1024
/** How much of a longer message is quoted before the line naming the file holding all of it. */
const QUEUE_HEAD_CHARS = 8_000
/** The line `fitArgument` ends a message it cut with, around the message's size in bytes and the
 *  file that holds all of it. */
const SPILL_LINE = ["[This message is ", " bytes long; the whole of it is in ", ".]"] as const

/** What `fitArgument` writes after the start it keeps of a message it cut: a blank line, then the
 *  line naming the message's size in bytes and the file `file` that holds all of it. */
export function spilledEnding(bytes: number, file: string): string {
  return `\n\n${SPILL_LINE[0]}${bytes}${SPILL_LINE[1]}${file}${SPILL_LINE[2]}`
}

/** Where a text ends with `spilledEnding`: the index its blank line starts at, and the size in
 *  bytes and the file its last line names. */
export interface SpilledEndingAt {
  readonly start: number
  readonly bytes: number
  readonly file: string
}

/** The `spilledEnding` `text` ends with, or undefined where it ends with none: a blank line, then
 *  a last line that is the spill line's words around one or more ASCII digits and a file of at
 *  least one character. The last line runs from the last line break to the text's end, so it is
 *  found with one `lastIndexOf` and read forward once: a text that holds many starts of the line
 *  and no end of one is read in time that grows with its length. */
export function readSpilledEnding(text: string): SpilledEndingAt | undefined {
  const lineBreak = text.lastIndexOf("\n")
  if (lineBreak < 1 || text[lineBreak - 1] !== "\n") return undefined
  if (!text.startsWith(SPILL_LINE[0], lineBreak + 1)) return undefined
  const digits = lineBreak + 1 + SPILL_LINE[0].length
  let digitsEnd = digits
  // The size is ASCII digits only, 0x30 to 0x39, as a pattern's `\d` reads them.
  while (text.charCodeAt(digitsEnd) >= 0x30 && text.charCodeAt(digitsEnd) <= 0x39) digitsEnd += 1
  if (digitsEnd === digits || !text.startsWith(SPILL_LINE[1], digitsEnd)) return undefined
  const file = digitsEnd + SPILL_LINE[1].length
  const fileEnd = text.length - SPILL_LINE[2].length
  if (fileEnd <= file || !text.endsWith(SPILL_LINE[2])) return undefined
  return {
    bytes: Number(text.slice(digits, digitsEnd)),
    file: text.slice(file, fileEnd),
    start: lineBreak - 1,
  }
}

/** The whole text `fitArgument` wrote to the file `ending` names, where that file still holds a
 *  text of the size `ending` names that opens with `head`, the start the argument kept; undefined
 *  where the file is gone or holds anything else. A caller reads only an ending whose text this
 *  plugin queued itself, since any other names a path of someone else's choosing. */
export function readSpilledText(ending: SpilledEndingAt, head: string): string | undefined {
  let text: string
  try {
    text = readFileSync(ending.file, "utf8")
  } catch {
    return undefined
  }
  return Buffer.byteLength(text) === ending.bytes && text.startsWith(head) ? text : undefined
}

/** The directory under the plugin's state directory `stateDirectory` that the plugin's queue
 *  spills a long text to (`fitArgument`). */
export function codexSpillDirectory(stateDirectory: string): string {
  return join(stateDirectory, "codex-long-messages")
}

/** The name `fitArgument` gives a file it spills to: when, in Unix milliseconds, and four random
 *  bytes. */
const SPILL_FILE_NAME = /^\d+-[0-9a-f]{8}\.txt$/

/** The `spilledEnding` `text` ends with, where it names a regular file in `directory` of the name
 *  `fitArgument` gives one, of the size the ending names, that holds a text opening with the
 *  start `text` keeps. Any other path is one a writer of the text chose, so it is neither read
 *  nor trusted. */
export function readSpilledFile(text: string, directory: string): SpilledEndingAt | undefined {
  const ending = readSpilledEnding(text)
  if (
    ending === undefined ||
    dirname(ending.file) !== directory ||
    !SPILL_FILE_NAME.test(basename(ending.file))
  ) {
    return undefined
  }
  try {
    const stat = lstatSync(ending.file)
    if (!stat.isFile() || stat.size !== ending.bytes) return undefined
  } catch {
    return undefined
  }
  return readSpilledText(ending, text.slice(0, ending.start)) === undefined ? undefined : ending
}

/**
 * `text` as one input the plugin queues: itself, or, past the bound, its start and a line naming a
 * file under `spillDirectory` that holds the whole of it. Throws when it is too long and there is
 * nowhere to put it.
 */
export function fitArgument(text: string, spillDirectory: string | undefined): string {
  if (Buffer.byteLength(text) <= QUEUE_ARGUMENT_MAX_BYTES) return text
  if (spillDirectory === undefined) {
    throw new Error(`the message is ${Buffer.byteLength(text)} bytes, over what one queue takes`)
  }
  mkdirSync(spillDirectory, { mode: 0o700, recursive: true })
  const file = join(spillDirectory, `${Date.now()}-${randomBytes(4).toString("hex")}.txt`)
  writeFileSync(file, text, { mode: 0o600 })
  return `${text.slice(0, QUEUE_HEAD_CHARS)}${spilledEnding(Buffer.byteLength(text), file)}`
}
