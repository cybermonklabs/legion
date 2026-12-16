import { randomBytes } from "node:crypto"
import { mkdir, readdir, readFile, rename, rm, stat, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { z } from "zod"
import type { TakenMessage } from "../taken-messages"
import { escapeMarkers, hookContextEntry } from "./codex-message-id"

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
 * `checking/` holds an undecided admission, `taken/` what the hook took and `queued/` what the
 * server handed to `codex queue`. An undecided admission is never a taken marker, and one whose
 * hook died undecided goes back to `waiting/` (`returnUndecided`), as does a Send whose hook died
 * in `taken/` before it handed Codex its text (`returnDropped`).
 */
export interface CodexInboxItem {
  readonly content: string
  /** The Envoy event this message is, where it is one. */
  readonly eventId?: string | undefined
  /** The Dispatch message this is, when it is a person's own message. */
  readonly dispatchMessageId?: string | undefined
  /** A take for either a person turn or a card. It never changes inboxContext's wording. */
  readonly take?: TakenMessage | undefined
}

/** A line's file as `putInbox` wrote it. A take is read back whole, so the hook that takes the
 *  line, and the server's sweep that queues it, record the take the line was written with. */
const InboxItemSchema = z.object({
  content: z.string(),
  eventId: z.string().optional(),
  dispatchMessageId: z.string().optional(),
  take: z.object({ sessionId: z.string(), messageId: z.string() }).optional(),
})

export type CodexInboxTaker = "hook" | "server"
/** `take` hands the line over; `skip` keeps it out of the hook's text because a live claimant or
 *  native row already has it; `retry` returns it to the waiting lines, untouched by this hook. */
export type InboxAdmission = "take" | "skip" | "retry"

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

/** Returns the line `name`, which a hook moved to `directory`'s `taken/` and died with before it
 *  wrote its completion record, to the waiting lines, in its place in the order, where the next
 *  hook or the server's sweep takes it. Codex throws away a killed hook's text, so the line never
 *  reached the session. */
export async function returnDropped(directory: string, name: string): Promise<void> {
  await mkdir(join(directory, "waiting"), { recursive: true, mode: 0o700 })
  try {
    await rename(join(directory, TAKEN_DIRECTORY.hook, name), join(directory, "waiting", name))
  } catch {
    // Returned already.
  }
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
 *
 * `admit` decides each marked line, by its item and its file's name, while the line is in
 * `checking/`.
 */
export async function takeInbox(
  directory: string,
  taker: CodexInboxTaker,
  maxContextBytes?: number,
  admit?: (item: CodexInboxItem, name: string) => InboxAdmission,
): Promise<{ readonly name: string; readonly item: CodexInboxItem }[]> {
  const waiting = join(directory, "waiting")
  let names: string[]
  try {
    names = (await readdir(waiting)).filter((name) => name.endsWith(".json")).sort()
  } catch {
    return []
  }
  if (names.length === 0) return []
  const completed = join(directory, TAKEN_DIRECTORY[taker])
  await mkdir(completed, { recursive: true, mode: 0o700 })
  const taken: { name: string; item: CodexInboxItem }[] = []
  for (const name of names) {
    let destination = completed
    if (maxContextBytes !== undefined || admit !== undefined) {
      // Waiting files are immutable and whole (`putInbox`). Only a marked Send needs the
      // undecided-admission window; ordinary notices are taken by one atomic rename.
      let waitingItem: CodexInboxItem
      try {
        waitingItem = InboxItemSchema.parse(JSON.parse(await readFile(join(waiting, name), "utf8")))
      } catch {
        continue
      }
      if (maxContextBytes !== undefined) {
        const items = [...taken.map(({ item }) => item), waitingItem]
        if (Buffer.byteLength(inboxContext(items)) > maxContextBytes) break
      }
      if (admit !== undefined && waitingItem.dispatchMessageId !== undefined) {
        destination = join(directory, "checking")
        await mkdir(destination, { recursive: true, mode: 0o700 })
        // A rename keeps the file's times, and `returnUndecided` reads the line's time in
        // checking/ from this one.
        const now = new Date()
        try {
          await utimes(join(waiting, name), now, now)
        } catch {
          continue
        }
      }
    }
    try {
      await rename(join(waiting, name), join(destination, name))
    } catch {
      continue
    }
    let item: CodexInboxItem
    try {
      item = InboxItemSchema.parse(JSON.parse(await readFile(join(destination, name), "utf8")))
    } catch {
      // An unreadable taken file is not a delivery; the durable reservation can recover it.
      continue
    }
    const admission =
      admit !== undefined && item.dispatchMessageId !== undefined ? admit(item, name) : "take"
    if (admission === "retry") {
      // An undecided admission is no delivery: the server may still queue it, and order holds.
      await rename(join(destination, name), join(waiting, name))
      break
    }
    if (destination !== completed) await rename(join(destination, name), join(completed, name))
    if (admission === "take") taken.push({ item, name })
  }
  return taken
}

/**
 * How long a line stays in `checking/` before the server's sweep returns it (`returnUndecided`).
 * Codex kills a `PostToolUse` hook 10 s after it starts it (`timeout` in `codex/hooks/hooks.json`),
 * and the hook dates a line it moves there once it runs, so past this, with a margin for the kill
 * itself, no hook decides the line any more.
 */
const UNDECIDED_ADMISSION_MS = 15_000

/**
 * Returns the line `name` that a hook moved into `directory`'s `checking/` more than
 * `UNDECIDED_ADMISSION_MS` ago and never decided: to `taken/` where `written` says a native row
 * names its Send, as the hook's own `skip` does, else to `waiting/`, in its place in the order,
 * where the next hook or the server's sweep takes it.
 */
export async function returnUndecided(
  directory: string,
  name: string,
  written: (messageId: string) => Promise<boolean>,
): Promise<void> {
  const checking = join(directory, "checking", name)
  let item: CodexInboxItem
  try {
    if (Date.now() - (await stat(checking)).mtimeMs <= UNDECIDED_ADMISSION_MS) return
    item = InboxItemSchema.parse(JSON.parse(await readFile(checking, "utf8")))
  } catch {
    return
  }
  const to =
    item.dispatchMessageId !== undefined && (await written(item.dispatchMessageId))
      ? TAKEN_DIRECTORY.hook
      : "waiting"
  await mkdir(join(directory, to), { recursive: true, mode: 0o700 })
  try {
    await rename(checking, join(directory, to, name))
  } catch {
    // A hook still running past Codex's timeout, whose Codex died and so never killed it, moved it.
  }
}

/** The text a `PostToolUse` hook hands Codex for messages it took: each message whole, in order,
 *  under one line saying where they came from. A person's own message says it is theirs, since
 *  Codex frames hook text as an instruction rather than as something a person typed. A message's
 *  marker lines are escaped (`escapeMarkers`), so only the hook's own frames name a receipt. */
export function inboxContext(items: readonly CodexInboxItem[]): string {
  return [
    "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):",
    ...items.map((item) =>
      item.dispatchMessageId === undefined
        ? escapeMarkers(item.content)
        : hookContextEntry(item.dispatchMessageId, item.content),
    ),
  ].join("\n\n")
}
