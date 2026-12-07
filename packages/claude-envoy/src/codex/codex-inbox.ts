import { randomBytes } from "node:crypto"
import { mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"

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
 */
export interface CodexInboxItem {
  readonly content: string
  /** The Envoy event this message is, where it is one. */
  readonly eventId?: string
  /** The Dispatch message this is, when it is a person's own message. */
  readonly dispatchMessageId?: string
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
 * taker's directory, where nothing reads it again).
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
  return taken
}

/** The header of the PostToolUse context persisted in Codex's rollout. */
const INBOX_CONTEXT_HEADER =
  "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"

/** How a person's own message starts, before its Dispatch message id. */
const DISPATCH_ITEM_PREFIX = "A person wrote to you from Dispatch (message "

/** `DISPATCH_ITEM_PREFIX` as a pattern that matches only itself. */
const DISPATCH_ITEM_PATTERN = DISPATCH_ITEM_PREFIX.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")

/** Where one message of the context ends: a blank line before a person's message or an Envoy
 *  card, never an arbitrary blank line inside a message's words. */
const ITEM_BOUNDARY = new RegExp(`\\n\\n(?=${DISPATCH_ITEM_PATTERN}|envoy:\\n[ \\t])`)
const DISPATCH_ITEM = new RegExp(`^${DISPATCH_ITEM_PATTERN}([^\\n)]+)\\):\\n`)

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

/** The messages `inboxContext` wrote into `text`, in order, or undefined where `text` is no hook
 *  context. An item read back holds no `eventId`, which the context does not carry. */
export function readInboxContext(text: string): CodexInboxItem[] | undefined {
  const header = `${INBOX_CONTEXT_HEADER}\n\n`
  if (!text.startsWith(header)) return undefined
  return text
    .slice(header.length)
    .split(ITEM_BOUNDARY)
    .map((item): CodexInboxItem => {
      const dispatch = DISPATCH_ITEM.exec(item)
      const dispatchMessageId = dispatch?.[1]
      return dispatch === null || dispatchMessageId === undefined
        ? { content: item }
        : { content: item.slice(dispatch[0].length), dispatchMessageId }
    })
}
