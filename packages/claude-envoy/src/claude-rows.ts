// The rows Claude Code writes of its own bookkeeping, parsed (INFRA-1026).
//
// One command a person runs writes three rows by the `command` door - the caveat, the echo of
// what was typed, and the output - and two readers of this plugin parse them. The live view draws
// the echo row as the plain command line a person typed, drops the caveat, which would otherwise
// show a reader raw tags inside the agent's conversation, and draws the output as Claude Code's
// own words without its tags (`./agent-stream-claude`). The session reads the output row to
// answer the person who sent the command, since most commands resolve `$.command.run` with no
// output in the result at all (`./mod-session`, `runCommand`).
//
// A `!` command a person runs in bash mode writes two rows by the same door: the person's line
// (`claudeBashCommandLine`) and what it printed (`claudeBashOutput`), which is Claude Code's.
//
// A picture a person sent writes a row of the same kind: Claude Code's notes of where it put each
// picture's bytes and of the sizes it showed it at (`claudePictureNotes`). The live view drops the
// notes of where, as it drops the command's bookkeeping, and draws the notes of sizes alone as
// Claude Code's own words.
//
// A line a person types while a turn is running arrives wrapped in framing of Claude Code's own
// (`claudeMidTurnMessage`), and the live view draws the person's words out of it and none of the
// wrapper.
import type { ModContentBlock } from "../hooks/mod-protocol"

/**
 * The tags Claude Code wraps its own bookkeeping of a slash command in.
 *
 * Measured on 2.1.310: a command a person runs writes three rows by the `command` door - the
 * caveat row, which says the command's output went to the person rather than to the model and
 * carries `isMeta: true`; the echo row, which holds what was typed; and the output row. The
 * output row's `message.type` is `user` in some runs and `system` (`name: "local_command"`) in
 * others, so its text is the only safe discriminator
 * (`/legion/scratch/tmp/infra-1026-spike/config/projects/-legion-scratch-tmp-infra-1026-proof-work/22a2c318-8433-4659-9568-a5ce1a873926.jsonl:42-44`,
 * this plugin's own mod running `/usage`).
 *
 * Claude Code files any user row whose last text starts with one of these tags under the
 * `command` door, keeping the row's own origin, so a person's words after a tag they quoted come
 * in by that door too. A row is Claude Code's own only where its whole text is the one tag
 * (`wholeTagged`).
 */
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

/** The words of the rendering Claude Code records beside an attachment row (`rendered`): an array
 *  of message bodies, each a string or text blocks alone, a line each; undefined for any other
 *  shape. */
export function claudeRenderedText(value: unknown): string | undefined {
  if (!Array.isArray(value)) return undefined
  let content = ""
  for (const block of value as readonly unknown[]) {
    const body =
      typeof block === "object" && block !== null
        ? (block as Record<string, unknown>)["content"]
        : undefined
    if (typeof body === "string" && body !== "") {
      content = content === "" ? body : `${content}\n${body}`
    } else if (Array.isArray(body) && body.length > 0) {
      for (const rawPart of body as readonly unknown[]) {
        const part =
          typeof rawPart === "object" && rawPart !== null
            ? (rawPart as Record<string, unknown>)
            : undefined
        const text = part?.["text"]
        if (part?.["type"] !== "text" || typeof text !== "string" || text === "") return undefined
        content = content === "" ? text : `${content}\n${text}`
      }
    } else return undefined
  }
  return content === "" ? undefined : content
}

/** The value one of a row's tags holds, trimmed: the recorded row indents every tag after the
 *  first, so the whitespace around a value is the row's layout and not part of it. */
function taggedValue(text: string, tag: string): string | undefined {
  const open = `<${tag}>`
  const from = text.indexOf(open)
  if (from === -1) return undefined
  const to = text.indexOf(`</${tag}>`, from + open.length)
  if (to === -1) return undefined
  return text.slice(from + open.length, to).trim()
}

/** Whether `value` holds the open or close tag of `tag`: the value of a tag in a row Claude Code
 *  writes itself never does, and one that does is a person's words between two tags they
 *  quoted. */
function holdsTag(value: string, tag: string): boolean {
  return value.includes(`<${tag}>`) || value.includes(`</${tag}>`)
}

/** The value `text` holds where all of it, but the whitespace around it, is the one tag `tag` -
 *  the shape of a row Claude Code writes itself - trimmed as `taggedValue` trims; `undefined`
 *  where the text holds anything beside that tag, as a person's words after a tag they quoted,
 *  or where the value holds the tag's own open or close tag (`holdsTag`). */
function wholeTagged(text: string, tag: string): string | undefined {
  const whole = text.trim()
  const open = `<${tag}>`
  const close = `</${tag}>`
  if (!whole.startsWith(open) || !whole.endsWith(close)) return undefined
  const value = whole.slice(open.length, whole.length - close.length)
  return holdsTag(value, tag) ? undefined : value.trim()
}

/**
 * The plain command line a row of the `command` door echoes, or `undefined` where the row is not
 * the echo of a command a person ran.
 *
 * Measured on 2.1.310: the echo row holds one text block naming `<command-name>/usage</command-
 * name>`, `<command-message>usage</command-message>` and `<command-args></command-args>`,
 * newline-separated, each tag on its own line (same transcript as
 * `COMMAND_OUTPUT_TAGS`). The command line is the name, and the arguments after a space
 * where there are any - `/clear`, `/effort low` - which is what the person typed and all of the
 * command the live view shows.
 */
export function claudeEchoedCommandLine(content: readonly ModContentBlock[]): string | undefined {
  const text = claudeRowText(content)
  const name = taggedValue(text, "command-name")
  if (name === undefined || name === "") return undefined
  const args = taggedValue(text, "command-args") ?? ""
  return args === "" ? name : `${name} ${args}`
}

/**
 * What the output row of a slash command printed, or `undefined` where the row is not an output
 * row. A row that is one and holds nothing answers `""`: the command printed nothing, which is
 * itself the answer the person who sent it gets.
 *
 * Measured on 2.1.310: the row holds one text block wrapped in
 * `<local-command-stdout>…</local-command-stdout>` (`<local-command-stderr>` where the command
 * wrote to stderr), and most commands put their whole output there and nowhere else -
 * `/effort low` resolves `$.command.run` with `{}` and writes
 * `<local-command-stdout>Set effort level to low …</local-command-stdout>` 158 ms later
 * (`/legion/scratch/tmp/infra-1026-spike/logs/mod3-q2-310.jsonl:98-102`). Every writer of the row
 * measured in the 2.1.310 bundle writes one of the two tags and nothing beside it, so a row
 * holding more is a person's words (`COMMAND_OUTPUT_TAGS`).
 */
export function claudeCommandOutput(content: readonly ModContentBlock[]): string | undefined {
  const text = claudeRowText(content)
  for (const tag of COMMAND_OUTPUT_TAGS) {
    const value = wholeTagged(text, tag)
    if (value !== undefined) return value
  }
  return undefined
}

/** Whether a row's whole text is Claude Code's bookkeeping of a slash command rather than
 *  anything a person wrote: the caveat it records before the command runs, or the command's own
 *  output. By the `command` door the live view draws the output as Claude Code's words
 *  (`claudeCommandOutput`) before it asks this, so there it drops only the caveat; by any other
 *  door it drops both, whose raw tags published would show a reader inside the agent's
 *  conversation. */
export function isCommandBookkeeping(content: readonly ModContentBlock[]): boolean {
  return (
    wholeTagged(claudeRowText(content), COMMAND_CAVEAT_TAG) !== undefined ||
    claudeCommandOutput(content) !== undefined
  )
}

/** The tag the row of a person's `!` command holds the command in. */
const BASH_INPUT_TAG = "bash-input"

/** The tags of the row Claude Code writes of what a `!` command printed, in the order it writes
 *  them: stdout, stderr, or both, then the exit code where it writes one (`claudeBashOutput`). */
const BASH_OUTPUT_TAGS = ["bash-stdout", "bash-stderr"] as const
const BASH_EXIT_CODE = /^<bash-exit-code>-?\d+<\/bash-exit-code>$/

/** The tags Claude Code puts around a `!` command's stdout where the output was too long for
 *  the row and it saved the whole of it to a file (`claudeBashOutput`). */
const PERSISTED_OUTPUT_OPEN = "<persisted-output>"
const PERSISTED_OUTPUT_CLOSE = "</persisted-output>"

/** The entities Claude Code writes `&`, `<` and `>` as in a `!` command's output, and the
 *  character each stands for (`claudeBashOutput`). */
const BASH_OUTPUT_ENTITY = /&(?:amp|lt|gt);/g
const BASH_OUTPUT_ENTITY_CHARACTER: Readonly<Record<string, string>> = {
  "&amp;": "&",
  "&gt;": ">",
  "&lt;": "<",
}

/** `value` with each entity turned back into its character in one pass, as Claude Code's own
 *  view turns them back, so `&amp;lt;` reads `&lt;`. */
function withoutEntities(value: string): string {
  return value.replace(
    BASH_OUTPUT_ENTITY,
    (entity) => BASH_OUTPUT_ENTITY_CHARACTER[entity] ?? entity,
  )
}

/** The tags Claude Code wraps a `!` command's stdout and stderr in where the command was sent as
 *  pasted text (`withoutPastedContent`): a value that starts with `PASTED_CONTENT_START` is read
 *  for blocks, each `PASTED_CONTENT_OPEN`, an id of four lowercase hex digits
 *  (`PASTED_CONTENT_ID`), `PASTED_CONTENT_OPEN_END`, the words, a line break and the close tag
 *  naming the same id. */
const PASTED_CONTENT_START = "<pasted_content "
const PASTED_CONTENT_OPEN = '<pasted_content id="'
const PASTED_CONTENT_OPEN_END = '">\n'
const PASTED_CONTENT_ID = /^[0-9a-f]{4}$/

/** `value` as Claude Code's own view reads it before anything else: one that starts, after its
 *  line breaks, with `PASTED_CONTENT_START` has each whole block in it stand as its words, with up
 *  to two line breaks on either side taken off with it, and any other is left as it is. A block
 *  whose id is not four hex digits, or whose open tag is not followed by a line break, is read on
 *  past; one with no close tag ends the reading. Each search starts where the last one ended, so
 *  the time grows with the value's length. */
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

/** A stdout value as Claude Code's own view of the row shows it: its pasted blocks read first
 *  (`withoutPastedContent`), then a saved output is the one that starts with the opening tag,
 *  and keeps every word as written but that tag and the last closing tag; any other has its
 *  entities turned back (`withoutEntities`). */
function shownStdout(stdout: string): string {
  const value = withoutPastedContent(stdout)
  if (!value.startsWith(PERSISTED_OUTPUT_OPEN)) return withoutEntities(value)
  const inside = value.slice(PERSISTED_OUTPUT_OPEN.length)
  const close = inside.lastIndexOf(PERSISTED_OUTPUT_CLOSE)
  return close === -1
    ? inside
    : inside.slice(0, close) + inside.slice(close + PERSISTED_OUTPUT_CLOSE.length)
}

/**
 * The line a person typed in bash mode, `!` and the command, and which block of the row holds
 * it, or `undefined` where the row is not the row of a `!` command.
 *
 * Measured in the 2.1.310 bundle: the row is the person's input whose last text block is
 * `<bash-input>CMD</bash-input>` and nothing else, after any blocks the person put before it (a
 * pasted picture). A last text block holding more is a person's words after a tag they quoted,
 * which Claude Code files under the same door.
 */
export function claudeBashCommandLine(
  content: readonly ModContentBlock[],
): { readonly at: number; readonly line: string } | undefined {
  const at = content.findLastIndex((block) => block.type === "text")
  const text = content[at]?.["text"]
  const command = typeof text === "string" ? wholeTagged(text, BASH_INPUT_TAG) : undefined
  return command === undefined ? undefined : { at, line: `!${command}` }
}

/**
 * What a `!` command printed, stdout then stderr, one per line and without the tags, or
 * `undefined` where the row is not that output. A row that holds no words answers `""`.
 *
 * Measured in the 2.1.310 bundle: Claude Code writes the row itself after the person's
 * `<bash-input>` row, one text block
 * `<bash-stdout>OUT</bash-stdout><bash-stderr>ERR</bash-stderr>`, with
 * `<bash-exit-code>N</bash-exit-code>` after them for a command sent from outside the terminal,
 * and stderr alone where it did not run the command or the command failed:
 * `<bash-stderr>Not run: …</bash-stderr>`, `<bash-stderr>Command failed: …</bash-stderr>`. Any
 * other text is no such row (`BASH_OUTPUT_TAGS`, `BASH_EXIT_CODE`), nor is one whose value holds
 * its own tag. The exit code is a number and no words, so it is not shown.
 *
 * Measured in the 2.1.311 bundle: Claude Code writes each value with `&`, `<` and `>` as
 * `&amp;`, `&lt;` and `&gt;` (`processBashCommand`), but a stdout it saved to a file because the
 * output was too long, which is `<persisted-output>` around the path and a preview as printed.
 * Its own view shows the characters again and the saved output without those two tags, and so
 * does this (`shownStdout`). Where the command was sent as pasted text (`processBashCommand`'s
 * `markOutputAsPasted`), it writes each value that holds words as two line breaks, then
 * `<pasted_content id="ID">` and the value on lines of their own, then
 * `</pasted_content id="ID">` and a line break; its own view takes those tags off before it reads
 * a saved output or turns the entities back, and so does this (`withoutPastedContent`).
 */
export function claudeBashOutput(content: readonly ModContentBlock[]): string | undefined {
  const row = claudeRowText(content).trim()
  // Each value runs to its first close tag, found from where the value before it ended, so every
  // search moves forward and the time grows with the row's length; a pattern that tries each
  // later close tag in turn scans to the row's end again from each one. A value that runs to its
  // first close tag never holds it, and one holding its own open tag, or a row that goes on in
  // another shape, is a person's words.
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

/**
 * The notes Claude Code writes of a picture a person sent, each the whole text of one block.
 *
 * In the pinned 2.1.311 binary, `T5` at byte 248159044 formats one note per picture:
 * `[Image source: <path>]` where it has the path and no sizes (`WGt`), and otherwise `[Image: `
 * (`i2r`) followed by `source: <path>`, the sizes, or both joined by `, `, then `]`. The sizes
 * read `original WxH, displayed at WxH. Multiply coordinates by N.NN to map to original image.`,
 * whole numbers of pixels and `toFixed(2)` of the original width over the displayed one.
 *
 * A note that names the path holds the picture's local path, which the record leaves out. A note
 * of the sizes alone holds nothing private and is Claude Code's word to the model of how to map
 * coordinates, so the view draws it as Claude Code's row; a note that joins the path and the
 * sizes shows its sizes alone, as that note.
 *
 * `pictureNote` reads a block with string searches and no regular expression, and checks the sizes
 * digit by digit, so its time grows with the block's length and no faster.
 */
const NOTE_OPEN = "[Image: "
const BARE_PATH_OPEN = "[Image source: /"
const PATH_OPEN = "source: /"
const SIZES_JOIN = ", original "
const SIZES_OPEN = "original "
const SIZES_DISPLAYED = ", displayed at "
const SIZES_MULTIPLY = ". Multiply coordinates by "
const SIZES_CLOSE = " to map to original image."

/** The digits of `text` from `start`, at least one: the index after them, or -1. */
function digitsEnd(text: string, start: number): number {
  let at = start
  while (at < text.length && text.charCodeAt(at) >= 48 && text.charCodeAt(at) <= 57) at++
  return at > start ? at : -1
}

/** `WxH` from `start` in `text`: the index after it, or -1. */
function dimensionsEnd(text: string, start: number): number {
  const width = digitsEnd(text, start)
  if (width === -1 || text[width] !== "x") return -1
  return digitsEnd(text, width + 1)
}

/** Whether `text` is exactly the sizes of a note:
 *  `original WxH, displayed at WxH. Multiply coordinates by N.NN to map to original image.` */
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

/** One block's note: `path` for a note that names only the path, the sizes note to show for a
 *  note of the sizes (alone or joined with the path), or undefined for any other text. */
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

/**
 * What a row of Claude Code's picture notes shows: its notes of sizes, one per line, a note that
 * joins the path and the sizes giving its sizes alone, so `""` where every note names only a
 * path; or `undefined` where any block is anything but a text block whose whole text is one of
 * the notes, and the row is no row of picture notes.
 *
 * `hs` at byte 257666393 writes every note of one prompt's pictures into one user row, a text
 * block per note, with `isMeta: true` and `turnCompanion: true`. The live `session.append`
 * projection, `uvr` at byte 260368404, forwards `isMeta` but not `turnCompanion`. This alone says
 * nothing about who wrote the row: the caller must also check its native `isMeta` flag and
 * verified Dispatch tag (`appendMessages`), since a person's literal text of the same shape is
 * still their message.
 */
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

/** The tags and the two fixed sentences the wrapper around a mid-turn message is made of
 *  (`claudeMidTurnMessage`): the opening tag, the announcement, the person's words, Claude
 *  Code's note to the model, the closing tag. */
const MID_TURN_OPEN = "<system-reminder>"
const MID_TURN_CLOSE = "</system-reminder>"
const MID_TURN_ANNOUNCEMENT = "The user sent a new message while you were working:"
const MID_TURN_NOTE = "This is how Claude Code surfaces messages the user sends mid-turn"

/**
 * The words a person typed while a turn was running, read out of the wrapper Claude Code hands
 * them in, or `undefined` where the text is not that wrapper.
 *
 * Measured on 2.1.310: a line typed at the terminal mid-turn reaches the mod as one row by the
 * `delivery` door (`origin.kind: "composer"`, `message.type: "attachment"`,
 * `name: "queued_command"`, `/legion/scratch/tmp/infra-1026-spike/logs/mod2.jsonl:120`) whose
 * single text block is
 *
 *     <system-reminder>
 *     The user sent a new message while you were working:
 *     TYPED-AT-TERMINAL-h1: say the word CEDAR when you can.
 *
 *     This is how Claude Code surfaces messages the user sends mid-turn - within the running
 *     turn, often alongside the next tool result, rather than as a separate conversation turn.
 *     Address the message above as you continue this turn.
 *     </system-reminder>
 *
 * (`/legion/scratch/tmp/t-term-h1/config/projects/-legion-scratch-tmp-t-term-h1-cwd/b6411755-7568-4608-93a5-1db3c839e038.jsonl:70`).
 * Drawn whole, that is tags and a note written to the model where the person wrote one sentence,
 * which is the plumbing the view already drops for a command and for a picture's bytes.
 *
 * The words are found by the wrapper's shape and never by line number, since a person's message
 * runs to as many lines, and as many blank ones, as they typed: everything between the
 * announcement and the note is theirs. The note is looked for from the end, so a person who
 * quotes its first words keeps their own. A wrapper holding no words answers `""`, which shows
 * the reader nothing - right, because none of the framing is anybody's words.
 *
 * A `<system-reminder>` of any other kind answers `undefined` and the view draws it as it draws
 * any other text row today, which this reader leaves alone: measured in the same spike, a peer
 * session's message (`logs/mod3-q1q3q5.jsonl:223`) and the
 * `[SYSTEM NOTIFICATION - NOT USER INPUT]` rows (`logs/mod3-q7-int.jsonl:13`) come by this same
 * `delivery` door, and `<total_tokens>` by the `attachment` door the mod does not watch
 * (`logs/mod2.jsonl:121`).
 */
export function claudeMidTurnMessage(text: string): string | undefined {
  const body = text.trim()
  if (!body.startsWith(MID_TURN_OPEN) || !body.endsWith(MID_TURN_CLOSE)) return undefined
  const inner = body.slice(MID_TURN_OPEN.length, body.length - MID_TURN_CLOSE.length).trimStart()
  if (!inner.startsWith(MID_TURN_ANNOUNCEMENT)) return undefined
  const note = inner.lastIndexOf(MID_TURN_NOTE)
  if (note < MID_TURN_ANNOUNCEMENT.length) return undefined
  return inner.slice(MID_TURN_ANNOUNCEMENT.length, note).trim()
}
