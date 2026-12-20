import { createHash, randomBytes } from "node:crypto"
import { mkdirSync, readdirSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import { mkdir, readdir, readFile, rename, rm, stat, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { comparableLines } from "@legion/contracts/dispatch-text-rules"
import { writeAtomicStateFile } from "../session-state"
import {
  type QueuedTake,
  queuedTakesDirectory,
  readQueuedTakes,
  type TakenMessage,
} from "../taken-messages"
import { record } from "./codex-json"
import { codexSpillDirectory, readSpilledFile, type SpilledEndingAt } from "./codex-spill"

/**
 * The Codex plugin's inbox: messages waiting for the running turn of one session.
 *
 * Codex gives a plugin no way to write into a running conversation, but a `PostToolUse` hook's
 * `additionalContext` reaches the model in its very next request. So a message that arrives while
 * a turn runs is written here as one file, and two parties may take it: the `PostToolUse` hook,
 * which puts it into the turn at the next tool call, and the MCP server, which queues it
 * (`queueMessage`, `./codex-cli`) when the turn ends with it still here. Each takes a message by
 * renaming its file into a directory of its own, so exactly one of them delivers it: `rename`
 * within one directory tree is atomic, and the second rename of the same file fails.
 *
 * Layout under the session's directory: `waiting/<order>-<random>.json` is a message nobody took,
 * `taken/` holds what the hook took and `queued/` what the server queued. `contexts/` holds each
 * context this plugin's hooks handed Codex, by the digest of its text and the byte its rollout
 * ended at when the hook wrote it, `sent/` each line the server queued, by the client id it gave
 * the line, and `following/` when the server followed the session
 * (`inboxDeliveries`); they are kept and removed together.
 */
export interface CodexInboxItem {
  readonly content: string
  /** The Envoy event this message is, where it is one. */
  readonly eventId?: string
  /** The Dispatch message this is, when it is a person's own message. */
  readonly dispatchMessageId?: string
  /** The Dispatch message this card delivers, where its delivery named one: a person's Send the
   *  session takes as a card (`ChannelNotification.dispatchMessageId`). It tags the card's row on
   *  the live view and, unlike `dispatchMessageId`, never changes inboxContext's wording. */
  readonly cardDispatchMessageId?: string
  /** A take for either a person turn or a card. It never changes inboxContext's wording. */
  readonly take?: TakenMessage
  /** The rest of a context of this plugin's own SessionStart hooks that did not fit under Codex's
   *  cap (`startContext`): its row is that hook's. */
  readonly start?: true
}

export type CodexInboxTaker = "hook" | "server"

const TAKEN_DIRECTORY: Record<CodexInboxTaker, string> = { hook: "taken", server: "queued" }

export function codexInboxDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, "codex-inbox", encodeURIComponent(sessionId))
}

/** A file name for a new line: it sorts after every name chosen before it in this process. */
let lastOrder = 0
export function inboxItemName(): string {
  const order = Math.max(Date.now(), lastOrder + 1)
  lastOrder = order
  return `${String(order).padStart(15, "0")}-${randomBytes(4).toString("hex")}.json`
}

/** How the name of a line a SessionStart hook left (`startContext`) ends. */
const START_LINE_SUFFIX = ".start.json"

/** Writes `item` as a waiting message named `name` and answers the name, which `takenBy` and
 *  `withdrawWaiting` look up. The file is renamed into place whole, so a reader never sees half of
 *  it. A caller that must be ready for the line before anyone can see it chooses `name` first. */
export async function putInbox(
  directory: string,
  item: CodexInboxItem,
  name: string = inboxItemName(),
): Promise<string> {
  const waiting = join(directory, "waiting")
  await mkdir(waiting, { recursive: true, mode: 0o700 })
  const temporary = join(directory, `.${name}.tmp`)
  await writeFile(temporary, JSON.stringify(item), { mode: 0o600 })
  await rename(temporary, join(waiting, name))
  return name
}

export async function takenBy(
  directory: string,
  name: string,
): Promise<CodexInboxTaker | undefined> {
  for (const taker of ["hook", "server"] as const) {
    try {
      await readFile(join(directory, TAKEN_DIRECTORY[taker], name))
      return taker
    } catch {
      // Not taken by this one.
    }
  }
  return undefined
}

/**
 * Takes the one line `name` out of `directory`'s waiting lines, where nothing took it yet: answers
 * whether it was still waiting, so a caller refuses its write only when no taker can deliver it.
 */
export async function withdrawWaiting(directory: string, name: string): Promise<boolean> {
  try {
    await rm(join(directory, "waiting", name))
    return true
  } catch {
    return false
  }
}

/**
 * Removes the messages waiting in `directory` that no write of this process waits for: lines an
 * earlier server of the session left when it stopped. Each one's write never resolved, so the
 * Envoy frame it carried was never answered and Envoy sends it again to whoever binds the session
 * next; delivering the file as well would give the session the message twice (after `codex
 * resume`, for one). `keep` names the files to leave. A line a SessionStart hook left carries no
 * frame that anything sends again, so it stays.
 */
export async function discardWaiting(
  directory: string,
  keep: (name: string) => boolean = () => false,
): Promise<number> {
  const waiting = join(directory, "waiting")
  let names: string[]
  try {
    names = await readdir(waiting)
  } catch {
    return 0
  }
  let removed = 0
  for (const name of names) {
    if (!name.endsWith(".json") || name.endsWith(START_LINE_SUFFIX) || keep(name)) continue
    try {
      await rm(join(waiting, name))
      removed++
    } catch {
      // Taken by the hook or the sweep meanwhile.
    }
  }
  return removed
}

/**
 * The most a hook of this plugin hands Codex as one context, in bytes. Codex counts a hook's
 * `additionalContext` as its UTF-8 bytes divided by four, rounded up, and past 2,500 of those
 * tokens it hands the model a preview and a file path in place of the text
 * (`DEFAULT_HOOK_OUTPUT_TOKEN_LIMIT`, `hooks/src/output_spill.rs:13`, and `approx_token_count`,
 * `utils/string/src/truncate.rs:6`, `:94-96`, at rust-v0.171.0; the same 2,500 tokens at
 * `output_spill.rs:12` in rust-v0.154.0). So 10,000 bytes is the most it hands on whole.
 */
export const HOOK_CONTEXT_MAX_BYTES = 10_000

/**
 * Takes waiting messages for `taker`, oldest first, and answers them. A message another taker
 * renamed first is skipped, as is one whose file cannot be read once taken (it is left in the
 * taker's directory, where nothing reads it again).
 *
 * With `maxContextBytes`, it stops at the first message that would take `inboxContext`'s text past
 * that many bytes, and leaves it and every later one waiting, in order, for the queue at the
 * turn's end, which takes a message of any length. With `startLinesOnly`, it takes only the lines
 * a SessionStart hook left (`startContext`). The hook's record of the context it takes them into
 * is bound to the session's rollout `rollout` (`recordContext`).
 */
export async function takeInbox(
  directory: string,
  taker: CodexInboxTaker,
  maxContextBytes?: number,
  startLinesOnly = false,
  rollout?: string,
): Promise<{ readonly name: string; readonly item: CodexInboxItem }[]> {
  const waiting = join(directory, "waiting")
  let names: string[]
  try {
    names = (await readdir(waiting))
      .filter((name) =>
        startLinesOnly ? name.endsWith(START_LINE_SUFFIX) : name.endsWith(".json"),
      )
      .sort()
  } catch {
    return []
  }
  if (names.length === 0) return []
  const destination = join(directory, TAKEN_DIRECTORY[taker])
  await mkdir(destination, { recursive: true, mode: 0o700 })
  const taken: { name: string; item: CodexInboxItem }[] = []
  for (const name of names) {
    if (maxContextBytes !== undefined) {
      let waitingItem: unknown
      try {
        waitingItem = JSON.parse(await readFile(join(waiting, name), "utf8"))
      } catch {
        continue
      }
      if (typeof (waitingItem as CodexInboxItem | null)?.content !== "string") continue
      const items = [...taken.map(({ item }) => item), waitingItem as CodexInboxItem]
      if (Buffer.byteLength(inboxContext(items)) > maxContextBytes) break
    }
    try {
      await rename(join(waiting, name), join(destination, name))
    } catch {
      continue
    }
    try {
      const parsed: unknown = JSON.parse(await readFile(join(destination, name), "utf8"))
      if (
        typeof parsed === "object" &&
        parsed !== null &&
        typeof (parsed as CodexInboxItem).content === "string"
      ) {
        taken.push({ item: parsed as CodexInboxItem, name })
      }
    } catch {
      // Unreadable once taken: nothing else will try it.
    }
  }
  if (taker === "hook" && taken.length > 0) {
    // Kept before the hook prints the context, so before Codex writes it into the rollout. The
    // messages are taken whether or not the record is kept: a context with no record shows as
    // one row of the hook's, and the messages still reach the model.
    try {
      const items = taken.map(({ item }) => item)
      await recordContext(directory, inboxContext(items), { items }, rollout)
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error)
      process.stderr.write(`envoy: codex inbox: a hook context's record was not kept: ${reason}\n`)
    }
  }
  return taken
}

/** Puts the line `name` the server took out of `directory`'s waiting lines back among them, in
 *  its place, for the next take: its queue failed, and no write waits to be sent again. */
export async function returnToWaiting(directory: string, name: string): Promise<void> {
  await rename(join(directory, TAKEN_DIRECTORY.server, name), join(directory, "waiting", name))
}

/** The header of the PostToolUse context persisted in Codex's rollout. */
const INBOX_CONTEXT_HEADER =
  "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"

/** How a person's own message starts, before its Dispatch message id. */
const DISPATCH_ITEM_PREFIX = "A person wrote to you from Dispatch (message "

/** One message as `inboxContext` writes it. */
function inboxLine(item: CodexInboxItem): string {
  return item.dispatchMessageId === undefined
    ? item.content
    : `${DISPATCH_ITEM_PREFIX}${item.dispatchMessageId}):\n${item.content}`
}

/** The text a `PostToolUse` hook hands Codex for messages it took: each message whole, in order,
 *  under one line saying where they came from. A person's own message says it is theirs, since
 *  Codex frames hook text as an instruction rather than as something a person typed. */
export function inboxContext(items: readonly CodexInboxItem[]): string {
  return [INBOX_CONTEXT_HEADER, ...items.map(inboxLine)].join("\n\n")
}

/** What a SessionStart context cut short (`startContext`) ends with. */
const START_CONTINUED =
  "\n\n[The rest of this text did not fit in one hook's context: it reaches this session as a later message.]"

/** `text` cut where its first part takes at most `budget` bytes: at its last line break there,
 *  which neither part keeps, where it has one, else after its last whole character there. */
function cutAt(text: string, budget: number): { readonly start: string; readonly rest: string } {
  if (Buffer.byteLength(text) <= budget) return { rest: "", start: text }
  const bytes = Buffer.from(text)
  let end = budget
  while (end > 0 && ((bytes[end] ?? 0) & 0xc0) === 0x80) end--
  const start = bytes.subarray(0, end).toString("utf8")
  const lineBreak = start.lastIndexOf("\n")
  return lineBreak > 0
    ? { rest: text.slice(lineBreak + 1), start: start.slice(0, lineBreak) }
    : { rest: text.slice(start.length), start }
}

/**
 * The context a SessionStart hook of this plugin hands Codex for the session of the inbox
 * `directory`, whose whole text is `text`, recorded as this plugin's own (`inboxDeliveries`) before
 * the hook prints it, bound to the session's rollout `rollout` (`recordContext`). Past
 * `HOOK_CONTEXT_MAX_BYTES` it is the start of `text` that fits, cut at a line, with a line saying
 * the rest follows. The rest waits here as lines that each fit whole in one hook's context, which
 * the next `UserPromptSubmit` or `PostToolUse` hook puts into the session, as many as fit at each,
 * and which the server queues at a turn's end with every other.
 *
 * A rest that cannot be put here throws, with none of its lines left waiting, so the hook hands
 * Codex the whole text, which Codex keeps in a file the model can read. A record that cannot be
 * kept does not: the cut context still goes out, and its row names no sender.
 */
export async function startContext(
  directory: string,
  text: string,
  rollout?: string,
): Promise<string> {
  let context = text
  if (Buffer.byteLength(text) > HOOK_CONTEXT_MAX_BYTES) {
    const first = cutAt(text, HOOK_CONTEXT_MAX_BYTES - Buffer.byteLength(START_CONTINUED))
    const lineBudget = HOOK_CONTEXT_MAX_BYTES - Buffer.byteLength(inboxContext([{ content: "" }]))
    const put: string[] = []
    try {
      for (let rest = first.rest; rest !== ""; ) {
        const line = cutAt(rest, lineBudget)
        put.push(
          await putInbox(
            directory,
            { content: line.start, start: true },
            inboxItemName().replace(/\.json$/, START_LINE_SUFFIX),
          ),
        )
        rest = line.rest
      }
    } catch (error) {
      for (const name of put) await withdrawWaiting(directory, name)
      throw error
    }
    context = `${first.start}${START_CONTINUED}`
  }
  try {
    await recordContext(directory, context, { start: true }, rollout)
  } catch (error) {
    const reason = error instanceof Error ? error.message : String(error)
    process.stderr.write(`envoy: codex inbox: a start context's record was not kept: ${reason}\n`)
  }
  return context
}

/** What this plugin queued as one line: whose message it was, the take the session records where
 *  it took it, whether `fitArgument` (`./codex-spill`) cut it, so that the text ends with the line
 *  naming the file that holds all of it, and whether it is the rest of a SessionStart context. */
export interface CodexQueuedDelivery {
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly cut?: true
  readonly start?: true
}

/** A hook context this plugin's hooks wrote: the messages the `PostToolUse` hook took, in order,
 *  or `start` for a context of its SessionStart hooks, which carries no message. */
export type CodexHookContext = readonly CodexInboxItem[] | "start"

/**
 * What the inbox of one session handed Codex, read back from what the plugin recorded as it
 * delivered, so that a row of the session's rollout is named from the delivery that made it and
 * never from its words: a person can type or paste every word this plugin writes, a card, a
 * Dispatch item's line, a hook context's header, and none of the evidence kept here.
 */
export interface CodexDeliveries {
  /** The hook context `text`, which starts at byte `start` of the rollout, where this plugin's
   *  hooks wrote it, else undefined. */
  context(text: string, start: number): CodexHookContext | undefined
  /** Whose message the user message `text`, with the client id `clientId`, which starts at byte
   *  `start` of the rollout, is, and the take its row records, where this plugin queued it;
   *  `QUEUED_UNDER_REUSED_ID` where this plugin's record under that client id was kept for other
   *  words or named an earlier row; else undefined. */
  queued(
    text: string,
    clientId: string | undefined,
    start: number,
  ): CodexQueuedDelivery | typeof QUEUED_UNDER_REUSED_ID | undefined
  /** Whether this plugin followed the session at the Unix millisecond `at`. */
  followed(at: number): boolean
  /** The ending `text` ends with that names a file this plugin spilled a queued text to
   *  (`fitArgument`, `./codex-spill`), once that file holds a text of the size the ending names
   *  that opens with `text`'s start; else undefined. */
  spilled(text: string): SpilledEndingAt | undefined
}

/** What `CodexDeliveries.queued` answers for a line whose client id this plugin's record names
 *  with other words, or that comes after the row the record named: a client chose the same id for
 *  its own line, which Codex keeps as it is given, so no record names the line. */
export const QUEUED_UNDER_REUSED_ID = "reused-client-id"

/** The deliveries of a session this plugin handed nothing. */
export const NO_DELIVERIES: CodexDeliveries = {
  context: () => undefined,
  followed: () => false,
  queued: () => undefined,
  spilled: () => undefined,
}

/** The sha256 of `text`: the name a record of a hook context's text is kept under, and what a
 *  record of a queued line keeps of the text it queued. */
function digestOf(text: string): string {
  return createHash("sha256").update(text).digest("hex")
}

function readRecord(file: string): unknown {
  try {
    return JSON.parse(readFileSync(file, "utf8"))
  } catch {
    return undefined
  }
}

/** Writes `value` to `file` whole and synchronously: a temporary file renamed into place. */
function writeRecord(file: string, value: unknown): void {
  mkdirSync(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = join(dirname(file), `.${randomBytes(4).toString("hex")}.tmp`)
  writeFileSync(temporary, JSON.stringify(value), { mode: 0o600 })
  renameSync(temporary, file)
}

/**
 * Keeps `value`, what the hook context `text` carries, in the inbox `directory`, bound to that
 * context: under the digest of `text` and the byte the session's rollout `rollout` ends at before
 * the hook prints the context, so Codex writes the context at or after that byte. A hook handed no
 * rollout keeps nothing, since a record bound to no byte would name every context of its words,
 * and nor does one whose rollout this plugin followed and is missing from its path now: it has
 * moved away, and where it ends is unknown.
 */
async function recordContext(
  directory: string,
  text: string,
  value: { readonly items: readonly CodexInboxItem[] } | { readonly start: true },
  rollout: string | undefined,
): Promise<void> {
  if (rollout === undefined) return
  let end = 0
  try {
    end = (await stat(rollout)).size
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error
    // A rollout Codex has not written yet holds no byte before the context; the plugin follows
    // only a rollout it found (`recordFollowing`).
    if (await followedBefore(directory)) return
  }
  await writeAtomicStateFile(
    join(directory, "contexts", digestOf(text), `${end}-${randomBytes(4).toString("hex")}.json`),
    JSON.stringify(value),
  )
}

/** Whether the inbox `directory` keeps a record that this plugin followed its session
 *  (`recordFollowing`). */
async function followedBefore(directory: string): Promise<boolean> {
  try {
    return (await readdir(join(directory, "following"))).some((name) => name.endsWith(".json"))
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return false
    throw error
  }
}

/**
 * Keeps that this plugin is about to queue the text `text` for `item`, under the client id
 * `clientId` it gives the line, in the session's inbox `directory`, before the queue starts, so
 * the record is there before Codex can write the line into the rollout, where the line carries
 * that id. The record holds the digest of `text`, which names the line only where its words are
 * those, and the item's take, which the session records where the rollout holds the line
 * (`inboxDeliveries`), live and at each later read of the rollout. It names the first such line
 * alone: a client that reads the id from the rollout can queue the same words under it again.
 */
export function recordQueued(
  directory: string,
  clientId: string,
  text: string,
  item: CodexInboxItem,
): void {
  writeRecord(join(directory, "sent", `${clientId}.json`), {
    digest: digestOf(text),
    ...(text === item.content ? {} : { cut: true }),
    ...(item.eventId === undefined ? {} : { eventId: item.eventId }),
    ...(item.dispatchMessageId === undefined ? {} : { dispatchMessageId: item.dispatchMessageId }),
    ...(item.cardDispatchMessageId === undefined
      ? {}
      : { cardDispatchMessageId: item.cardDispatchMessageId }),
    ...(item.take === undefined ? {} : { take: item.take }),
    ...(item.start === undefined ? {} : { start: true }),
  })
}

/**
 * Records that this process follows the session of the inbox `directory` from `at`, as the
 * process that started at `started` (`processStarted`), and answers the end, which records when it
 * stopped. A record with no end covers the time since `at` only while that process runs.
 */
export function recordFollowing(
  directory: string,
  started: string,
  at: number = Date.now(),
): () => void {
  const file = join(
    directory,
    "following",
    `${String(at).padStart(15, "0")}-${randomBytes(4).toString("hex")}.json`,
  )
  const span = { from: at, pid: process.pid, started }
  writeRecord(file, span)
  return () => writeRecord(file, { ...span, until: Date.now() })
}

function takenMessage(value: unknown): TakenMessage | undefined {
  const fields = record(value)
  const sessionId = fields?.["sessionId"]
  const messageId = fields?.["messageId"]
  return typeof sessionId === "string" &&
    sessionId !== "" &&
    typeof messageId === "string" &&
    messageId !== ""
    ? { messageId, sessionId }
    : undefined
}

function inboxItem(value: unknown): CodexInboxItem | undefined {
  const fields = record(value)
  return typeof fields?.["content"] === "string" ? (fields as unknown as CodexInboxItem) : undefined
}

/** The items of a context record, or undefined where any is no item. */
function inboxItems(value: unknown): CodexInboxItem[] | undefined {
  if (!Array.isArray(value)) return undefined
  const items: CodexInboxItem[] = []
  for (const entry of value) {
    const item = inboxItem(entry)
    if (item === undefined) return undefined
    items.push(item)
  }
  return items
}

/**
 * When the version-7 UUID `id` was made, in Unix milliseconds (its first 48 bits, RFC 9562
 * section 5.7), or undefined for any other id. A line queued with `thread/queue/add` carries the
 * client id its sender gave it as the UserMessage's `client_id`: this plugin's own (`queueMessage`,
 * `./codex-cli`) or the one `codex queue` makes with `Uuid::now_v7()`
 * (tui/src/session_queue_commands.rs:57 at rust-v0.171.0). A message a person types at Codex's
 * terminal carries a version-4 one, and Codex's own input, such as a realtime delegation, none.
 */
export function uuidV7Time(id: string): number | undefined {
  return /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(id)
    ? Number.parseInt(`${id.slice(0, 8)}${id.slice(9, 13)}`, 16)
    : undefined
}

/**
 * What the inbox of the session `sessionId` under the plugin's state directory `stateDirectory`
 * handed its session (`CodexDeliveries`), read from its records at each ask, so a record kept
 * after a first ask is found at the next one and a restart reads what the live process read. The
 * reader of a rollout asks of each row in the rollout's order, with the byte it starts at, and a
 * row asked of again, as a page of earlier turns asks, gets the answer it got the first time.
 *
 * - A line this plugin queued is named by its record under the very client id the line carries,
 *   with no window of time, where the record's digest is that of the line's words, and only the
 *   first such line: a later line under that id, or one with other words, is a client's that
 *   reused the id (`QUEUED_UNDER_REUSED_ID`).
 * - Else a line the plugin of an earlier release queued with a take is named by that release's
 *   record (`readQueuedTakes`), by its own rule: each user row, in the rollout's order, takes the
 *   first record, by place, that no row took yet, that was kept with the rollout no longer than
 *   the row's first byte and whose argument has the row's comparable lines. That release kept the
 *   take of a person's Send and of a card carrying a Dispatch message, not which of the two it
 *   queued, so the row is the person's message, tagged with it.
 * - A hook context is named by a record of its text that this plugin's hook bound to it: each
 *   record names the first context of its words that starts at or after the byte the rollout
 *   ended at when the hook wrote it, so a context of the same words that another plugin wrote
 *   before the record keeps none. Else, where it opens as `inboxContext` writes, a context is
 *   named by the run of `taken/` files, in their order, whose context `inboxContext` would write
 *   is that text, as an earlier release's hook left them.
 * - The session was followed at a time where a record of following covers it: one with an end
 *   until that end, one with none while its process runs, which only `running` tells.
 * - A text ends with a spilled file's line where that file is one `fitArgument` wrote under the
 *   state directory and still holds the text (`readSpilledFile`, `./codex-spill`).
 */
export function inboxDeliveries(
  stateDirectory: string,
  sessionId: string,
  running: (pid: number, started: string) => boolean = () => false,
): CodexDeliveries {
  const directory = codexInboxDirectory(stateDirectory, sessionId)
  const queuedTakes = queuedTakesDirectory(stateDirectory, sessionId)
  let earlier: { key: string; record: QueuedTake }[] | undefined
  let lastRow = -1
  const named = new Map<number, TakenMessage>()
  const earlierRelease = (text: string, start: number): TakenMessage | undefined => {
    if (start <= lastRow) return named.get(start)
    lastRow = start
    earlier ??= (readQueuedTakes(queuedTakes) ?? []).map((record) => ({
      key: comparableLines(record.argument).join("\n"),
      record,
    }))
    const key = comparableLines(text).join("\n")
    const index = earlier.findIndex((entry) => entry.record.afterByte <= start && entry.key === key)
    const [taken] = index < 0 ? [] : earlier.splice(index, 1)
    if (taken === undefined) return undefined
    named.set(start, taken.record.take)
    return taken.record.take
  }
  const takenItems = new Map<string, CodexInboxItem | undefined>()
  const takenRun = (text: string): readonly CodexInboxItem[] | undefined => {
    let names: string[]
    try {
      names = readdirSync(join(directory, "taken"))
        .filter((name) => name.endsWith(".json"))
        .sort()
    } catch {
      return undefined
    }
    const items = names.map((name) => {
      if (!takenItems.has(name)) {
        takenItems.set(name, inboxItem(readRecord(join(directory, "taken", name))))
      }
      return takenItems.get(name)
    })
    for (let first = 0; first < items.length; first++) {
      let written = INBOX_CONTEXT_HEADER
      for (let last = first; last < items.length; last++) {
        const item = items[last]
        if (item === undefined) break
        written = `${written}\n\n${inboxLine(item)}`
        if (written === text) return items.slice(first, last + 1) as CodexInboxItem[]
        if (!text.startsWith(written)) break
      }
    }
    return undefined
  }
  const claimed = new Set<string>()
  const answered = new Map<string, CodexHookContext | undefined>()
  const recorded = (text: string, start: number): CodexHookContext | undefined => {
    const folder = join(directory, "contexts", digestOf(text))
    let names: string[]
    try {
      names = readdirSync(folder).filter((name) => name.endsWith(".json"))
    } catch {
      return undefined
    }
    const records = names
      .map((name) => ({ from: Number.parseInt(name, 10), name }))
      .filter(({ from }) => Number.isSafeInteger(from) && from >= 0)
      .sort((left, right) => left.from - right.from)
    for (const { from, name } of records) {
      if (from > start) break
      const file = join(folder, name)
      if (claimed.has(file)) continue
      const kept = record(readRecord(file))
      const items = inboxItems(kept?.["items"])
      const named =
        kept?.["start"] === true
          ? "start"
          : items !== undefined && inboxContext(items) === text
            ? items
            : undefined
      if (named === undefined) continue
      claimed.add(file)
      return named
    }
    return undefined
  }
  /** The byte of the row each `sent/` record named, by the client id it is kept under. */
  const sentRows = new Map<string, number>()
  return {
    context(text, start) {
      const key = `${start}:${digestOf(text)}`
      if (answered.has(key)) return answered.get(key)
      const named =
        recorded(text, start) ??
        (text.startsWith(INBOX_CONTEXT_HEADER) ? takenRun(text) : undefined)
      answered.set(key, named)
      return named
    },
    queued(text, clientId, start) {
      // Asked of every user row, so the earlier release's rule sees each row it saw.
      const take = earlierRelease(text, start)
      if (clientId === undefined || uuidV7Time(clientId) === undefined) return undefined
      const fields = record(readRecord(join(directory, "sent", `${clientId}.json`)))
      if (fields === undefined) {
        return take === undefined ? undefined : { dispatchMessageId: take.messageId, take }
      }
      if (fields["digest"] !== digestOf(text)) return QUEUED_UNDER_REUSED_ID
      if ((sentRows.get(clientId) ?? start) !== start) return QUEUED_UNDER_REUSED_ID
      sentRows.set(clientId, start)
      const eventId = fields["eventId"]
      const dispatchMessageId = fields["dispatchMessageId"]
      const cardDispatchMessageId = fields["cardDispatchMessageId"]
      const sentTake = takenMessage(fields["take"])
      return {
        ...(fields["cut"] === true ? { cut: true as const } : {}),
        ...(typeof eventId === "string" ? { eventId } : {}),
        ...(typeof dispatchMessageId === "string" ? { dispatchMessageId } : {}),
        ...(typeof cardDispatchMessageId === "string" ? { cardDispatchMessageId } : {}),
        ...(sentTake === undefined ? {} : { take: sentTake }),
        ...(fields["start"] === true ? { start: true as const } : {}),
      }
    },
    followed(at) {
      let names: string[]
      try {
        names = readdirSync(join(directory, "following"))
      } catch {
        return false
      }
      return names.some((name) => {
        if (!name.endsWith(".json")) return false
        const span = record(readRecord(join(directory, "following", name)))
        const { from, until, pid, started } = span ?? {}
        if (typeof from !== "number" || at < from) return false
        if (typeof until === "number") return at <= until
        return typeof pid === "number" && typeof started === "string" && running(pid, started)
      })
    },
    spilled: (text) => readSpilledFile(text, codexSpillDirectory(stateDirectory)),
  }
}
