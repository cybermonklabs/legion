import { createHash, randomBytes } from "node:crypto"
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import { mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { writeAtomicStateFile } from "../session-state"
import type { TakenMessage } from "../taken-messages"

/**
 * The Codex plugin's inbox: messages waiting for the running turn of one session.
 *
 * Codex gives a plugin no way to write into a running conversation, but a `PostToolUse` hook's
 * `additionalContext` reaches the model in its very next request. So a message that arrives while
 * a turn runs is written here as one file, and two parties may take it: the `PostToolUse` hook,
 * which puts it into the turn at the next tool call, and the MCP server, which hands it to
 * `codex queue` when the turn ends with it still here. Each takes a message by renaming its file
 * into a directory of its own, so exactly one of them delivers it: `rename` within one directory
 * tree is atomic, and the second rename of the same file fails.
 *
 * Layout under the session's directory: `waiting/<order>-<random>.json` is a message nobody took,
 * `taken/` holds what the hook took and `queued/` what the server handed to `codex queue`.
 * `contexts/` and `sent/` hold what the session was handed, by the text Codex received, and
 * `sent/` the take of each message `codex queue` was handed, which the session records where it
 * took the message (`inboxDeliveries`).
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
  /**
   * True for a status line of the plugin's own, which asks nothing of the model
   * (`ChannelNotification.status`): only the `PostToolUse` hook takes it, at the next tool call,
   * and the server never queues it as a turn (`takeInbox`).
   */
  readonly status?: true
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
 * resume`, for one). `keep` names the files to leave.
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
    if (!name.endsWith(".json") || keep(name)) continue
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
 * The most a `PostToolUse` hook hands Codex at once, in bytes of `inboxContext`'s text. Codex
 * caps a hook's `additionalContext` at 2,500 tokens by default (`hooks/src/output_spill.rs` in
 * 0.154.0); past it the model gets a preview and the rest goes to a file, while the message would
 * count as delivered whole. A token of a tokenizer like the one Codex's models use rarely covers
 * fewer than about three and a half bytes of English, so 8,000 bytes leaves room under the cap for
 * ordinary text. A message dense in rare characters can still run past it.
 */
export const HOOK_CONTEXT_MAX_BYTES = 8_000

/**
 * Takes waiting messages for `taker`, oldest first, and answers them. A message another taker
 * renamed first is skipped, as is one whose file cannot be read once taken (it is left in the
 * taker's directory, where nothing reads it again). The server leaves a status line
 * (`CodexInboxItem.status`) waiting for the hook.
 *
 * With `maxContextBytes`, it stops at the first message that would take `inboxContext`'s text past
 * that many bytes, and leaves it and every later one waiting, in order, for `codex queue` at the
 * turn's end, which takes a message of any length.
 */
export async function takeInbox(
  directory: string,
  taker: CodexInboxTaker,
  maxContextBytes?: number,
): Promise<{ readonly name: string; readonly item: CodexInboxItem }[]> {
  const waiting = join(directory, "waiting")
  let names: string[]
  try {
    names = (await readdir(waiting)).filter((name) => name.endsWith(".json")).sort()
  } catch {
    return []
  }
  if (names.length === 0) return []
  const destination = join(directory, TAKEN_DIRECTORY[taker])
  await mkdir(destination, { recursive: true, mode: 0o700 })
  const taken: { name: string; item: CodexInboxItem }[] = []
  for (const name of names) {
    // The server queues what it takes as a turn of its own, and a status line must start none:
    // it waits for the hook, which hands it to the model at the next tool call.
    if (maxContextBytes !== undefined || taker === "server") {
      let waitingItem: unknown
      try {
        waitingItem = JSON.parse(await readFile(join(waiting, name), "utf8"))
      } catch {
        continue
      }
      if (typeof (waitingItem as CodexInboxItem | null)?.content !== "string") continue
      if (taker === "server" && (waitingItem as CodexInboxItem).status === true) continue
      if (maxContextBytes !== undefined) {
        const items = [...taken.map(({ item }) => item), waitingItem as CodexInboxItem]
        if (Buffer.byteLength(inboxContext(items)) > maxContextBytes) break
      }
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
      await recordContext(
        directory,
        taken.map(({ item }) => item),
      )
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error)
      process.stderr.write(`envoy: codex inbox: a hook context's record was not kept: ${reason}\n`)
    }
  }
  return taken
}

/** The header of the PostToolUse context persisted in Codex's rollout. */
const INBOX_CONTEXT_HEADER =
  "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"

/** How a person's own message starts, before its Dispatch message id. */
const DISPATCH_ITEM_PREFIX = "A person wrote to you from Dispatch (message "

/** The text a `PostToolUse` hook hands Codex for messages it took: each message whole, in order,
 *  under one line saying where they came from. A person's own message says it is theirs, since
 *  Codex frames hook text as an instruction rather than as something a person typed. */
export function inboxContext(items: readonly CodexInboxItem[]): string {
  return [
    INBOX_CONTEXT_HEADER,
    ...items.map((item) =>
      item.dispatchMessageId === undefined
        ? item.content
        : `${DISPATCH_ITEM_PREFIX}${item.dispatchMessageId}):\n${item.content}`,
    ),
  ].join("\n\n")
}

/**
 * The longest a `codex queue` run is let go on before it is killed (`queueMessage`,
 * `./codex-cli`), and so the latest after the plugin started handing a message over that Codex
 * makes the message's client id.
 */
export const QUEUE_RUN_MAX_MS = 30_000

/** What this plugin handed `codex queue` as one text: whose message it was, the take the session
 *  records where it took it, and whether `fitArgument` (`./codex-cli`) cut it, so that the text
 *  ends with the line naming the file that holds all of it. */
export interface CodexQueuedDelivery {
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly cut?: true
}

/** One message handed to `codex queue`, with when the plugin started handing it over. */
interface SentRecord extends CodexQueuedDelivery {
  readonly at: number
}

/**
 * What the inbox of one session handed Codex, read back by the text Codex received, so that a row
 * of the session's rollout is named from the delivery that made it and never from its words: a
 * person can type or paste every word this plugin writes, a card, a Dispatch item's line, a hook
 * context's header, and none of the evidence kept here.
 */
export interface CodexDeliveries {
  /** The messages the hook handed Codex, in order, as the context `text`, or undefined where this
   *  session's hook handed it no such text. */
  context(text: string): readonly CodexInboxItem[] | undefined
  /** Whose message the user message `text` with the client id `clientId` is, and the take its row
   *  records, where this plugin handed it to `codex queue`, or undefined where it did not. */
  queued(text: string, clientId: string | undefined): CodexQueuedDelivery | undefined
}

/** The deliveries of a session this plugin handed nothing. */
export const NO_DELIVERIES: CodexDeliveries = {
  context: () => undefined,
  queued: () => undefined,
}

/** The name a record of `text` is kept under: the sha256 of the text, which is read once. */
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

/** Keeps the messages `items` that one hook context handed Codex, as `inboxContext` wrote them,
 *  under the digest of that text. Two contexts of the same text hold the same messages. */
async function recordContext(directory: string, items: readonly CodexInboxItem[]): Promise<void> {
  await writeAtomicStateFile(
    join(directory, "contexts", `${digestOf(inboxContext(items))}.json`),
    JSON.stringify({ items }),
  )
}

/**
 * Keeps that this plugin is about to hand `codex queue` the text `text` for `item`, at `at`, under
 * the session's inbox `directory`, before the run starts, so the record is there before Codex can
 * write the message into the rollout. The record holds the item's take, which the session records
 * where the rollout holds the row Codex wrote for that run (`inboxDeliveries`), live and at each
 * later read of the rollout. Each text's records are one file, rewritten whole and synchronously,
 * so two writes of one process never interleave.
 */
export function recordQueued(
  directory: string,
  text: string,
  item: CodexInboxItem,
  at: number = Date.now(),
): void {
  const sentDirectory = join(directory, "sent")
  mkdirSync(sentDirectory, { recursive: true, mode: 0o700 })
  const file = join(sentDirectory, `${digestOf(text)}.json`)
  const kept = record(readRecord(file))?.["sent"]
  const sent: SentRecord[] = [
    ...(Array.isArray(kept) ? (kept as SentRecord[]) : []),
    {
      at,
      ...(text === item.content ? {} : { cut: true as const }),
      ...(item.eventId === undefined ? {} : { eventId: item.eventId }),
      ...(item.dispatchMessageId === undefined
        ? {}
        : { dispatchMessageId: item.dispatchMessageId }),
      ...(item.cardDispatchMessageId === undefined
        ? {}
        : { cardDispatchMessageId: item.cardDispatchMessageId }),
      ...(item.take === undefined ? {} : { take: item.take }),
    },
  ]
  const temporary = join(sentDirectory, `.${randomBytes(4).toString("hex")}.tmp`)
  writeFileSync(temporary, JSON.stringify({ sent }), { mode: 0o600 })
  renameSync(temporary, file)
}

function record(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined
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

/**
 * When the version-7 UUID `id` was made, in Unix milliseconds (its first 48 bits, RFC 9562
 * section 5.7), or undefined for any other id. `codex queue` gives the message it queues a client
 * id it makes with `Uuid::now_v7()` (tui/src/session_queue_commands.rs in Codex 0.154.0), which
 * the UserMessage keeps as `client_id`; a message a person types at Codex's terminal carries a
 * version-4 one, and Codex's own input, such as a realtime delegation, none.
 */
export function uuidV7Time(id: string): number | undefined {
  if (id.length !== 36 || id[14] !== "7" || [8, 13, 18, 23].some((at) => id[at] !== "-")) {
    return undefined
  }
  const hex = `${id.slice(0, 8)}${id.slice(9, 13)}`
  for (const character of hex) {
    if (!"0123456789abcdefABCDEF".includes(character)) return undefined
  }
  return Number.parseInt(hex, 16)
}

/**
 * What the inbox at `directory` handed its session (`CodexDeliveries`), read from its records at
 * each ask, so a record kept after a first ask is found at the next one and a restart reads what
 * the live process read. A user message is a queued one where a record of its very text names a
 * run that started at most `QUEUE_RUN_MAX_MS` before Codex made the message's version-7 client
 * id, and not after. The runs of one session never overlap: the delivery hands Codex one message
 * at a time and waits for each `codex queue` to exit (`./codex-delivery`, `./codex-cli`), and a
 * run makes its id after its record is kept. So of the records of one text, the latest that
 * started at or before the id was made is that message's run, also where two messages of the
 * same text were queued within `QUEUE_RUN_MAX_MS`. A person who types the same text gets an id of
 * another version.
 */
export function inboxDeliveries(directory: string): CodexDeliveries {
  return {
    context(text) {
      // Every context `inboxContext` writes opens with its header, so a text that does not is
      // none of this session's, and no record is read for it.
      if (!text.startsWith(INBOX_CONTEXT_HEADER)) return undefined
      const items = record(readRecord(join(directory, "contexts", `${digestOf(text)}.json`)))?.[
        "items"
      ]
      if (!Array.isArray(items)) return undefined
      const read: CodexInboxItem[] = []
      for (const item of items) {
        const fields = record(item)
        if (typeof fields?.["content"] !== "string") return undefined
        read.push(fields as unknown as CodexInboxItem)
      }
      return inboxContext(read) === text ? read : undefined
    },
    queued(text, clientId) {
      const made = clientId === undefined ? undefined : uuidV7Time(clientId)
      if (made === undefined) return undefined
      const sent = record(readRecord(join(directory, "sent", `${digestOf(text)}.json`)))?.["sent"]
      if (!Array.isArray(sent)) return undefined
      // The latest run that started at or before the id was made is the one that made it.
      for (let index = sent.length - 1; index >= 0; index--) {
        const entry = sent[index]
        const fields = record(entry)
        const at = fields?.["at"]
        if (typeof at !== "number" || made < at || made > at + QUEUE_RUN_MAX_MS) continue
        const eventId = fields?.["eventId"]
        const dispatchMessageId = fields?.["dispatchMessageId"]
        const cardDispatchMessageId = fields?.["cardDispatchMessageId"]
        const take = takenMessage(fields?.["take"])
        return {
          ...(fields?.["cut"] === true ? { cut: true as const } : {}),
          ...(typeof eventId === "string" ? { eventId } : {}),
          ...(typeof dispatchMessageId === "string" ? { dispatchMessageId } : {}),
          ...(typeof cardDispatchMessageId === "string" ? { cardDispatchMessageId } : {}),
          ...(take === undefined ? {} : { take }),
        }
      }
      return undefined
    },
  }
}
