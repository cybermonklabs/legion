import { createHash, randomBytes } from "node:crypto"
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import { lstat, mkdir, readdir, readFile, rename, rm, stat, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { z } from "zod"
import { writeAtomicStateFile } from "../session-state"
import type { TakenMessage } from "../taken-messages"
import { escapeMarkers, hookContextEntry } from "./codex-message-id"

export interface CodexInboxItem {
  readonly content: string
  readonly eventId?: string | undefined
  readonly dispatchMessageId?: string | undefined
  readonly dispatchAttempt?: number | undefined
  readonly cardDispatchMessageId?: string | undefined
  readonly take?: TakenMessage | undefined
  /** True for a status line, which only the `PostToolUse` hook takes and no sweep queues. */
  readonly status?: true
}

const InboxItemSchema = z.object({
  content: z.string(),
  eventId: z.string().optional(),
  dispatchMessageId: z.string().optional(),
  dispatchAttempt: z.number().int().positive().optional(),
  status: z.literal(true).optional(),
  cardDispatchMessageId: z.string().optional(),
  take: z.object({ sessionId: z.string(), messageId: z.string() }).optional(),
})

export type CodexInboxTaker = "hook" | "server"
export type InboxAdmission = "take" | "skip" | "retry"

const TAKEN_DIRECTORY: Record<CodexInboxTaker, string> = { hook: "taken", server: "queued" }

export function codexInboxDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, "codex-inbox", encodeURIComponent(sessionId))
}

let lastOrder = 0
export function inboxItemName(): string {
  const order = Math.max(Date.now(), lastOrder + 1)
  lastOrder = order
  return `${String(order).padStart(15, "0")}-${randomBytes(4).toString("hex")}.json`
}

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
    } catch {}
  }
  return undefined
}

export async function returnDropped(directory: string, name: string): Promise<void> {
  await mkdir(join(directory, "waiting"), { recursive: true, mode: 0o700 })
  try {
    await rename(join(directory, TAKEN_DIRECTORY.hook, name), join(directory, "waiting", name))
  } catch {}
}

export async function hookTakeState(
  directory: string,
  name: string,
): Promise<CodexInboxTaker | "waiting" | undefined> {
  const taken = await takenBy(directory, name)
  if (taken !== undefined) return taken
  try {
    await lstat(join(directory, "waiting", name))
    return "waiting"
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return takenBy(directory, name)
  }
}

export async function withdrawWaiting(directory: string, name: string): Promise<boolean> {
  try {
    await rm(join(directory, "waiting", name))
    return true
  } catch {
    return false
  }
}

export async function retryHookTake(directory: string, name: string): Promise<void> {
  await rename(join(directory, TAKEN_DIRECTORY.hook, name), join(directory, "waiting", name))
}

export async function discardWaiting(
  directory: string,
  keep: (name: string) => boolean | Promise<boolean> = () => false,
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
    if (!name.endsWith(".json") || (await keep(name))) continue
    try {
      await rm(join(waiting, name))
      removed++
    } catch {}
  }
  return removed
}

export const HOOK_CONTEXT_MAX_BYTES = 8_000

export async function takeInbox(
  directory: string,
  taker: CodexInboxTaker,
  maxContextBytes?: number,
  prepareTake?: (
    name: string,
    item: CodexInboxItem,
  ) => Promise<void | false | (() => Promise<void>)>,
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
    let release: (() => Promise<void>) | undefined
    if (maxContextBytes !== undefined || admit !== undefined || prepareTake !== undefined || taker === "server") {
      let waitingItem: CodexInboxItem
      try {
        waitingItem = InboxItemSchema.parse(JSON.parse(await readFile(join(waiting, name), "utf8")))
      } catch {
        continue
      }
      const item = waitingItem
      if (taker === "server" && item.status === true) continue
      const items = [...taken.map(({ item }) => item), item]
      if (maxContextBytes !== undefined && Buffer.byteLength(inboxContext(items)) > maxContextBytes)
        break
      try {
        const prepared = await prepareTake?.(name, item)
        if (prepared === false) continue
        if (typeof prepared === "function") release = prepared
      } catch {
        process.stderr.write(
          "envoy: could not prepare the Codex hook take; the message is still waiting\n",
        )
        break
      }
      if (admit !== undefined && waitingItem.dispatchMessageId !== undefined) {
        destination = join(directory, "checking")
        await mkdir(destination, { recursive: true, mode: 0o700 })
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
      try {
        await release?.()
      } catch (error) {
        const reason = error instanceof Error ? error.message : String(error)
        process.stderr.write(
          `envoy: could not release a Codex hook take after its move failed: ${reason}\n`,
        )
      }
      continue
    }
    let item: CodexInboxItem
    try {
      item = InboxItemSchema.parse(JSON.parse(await readFile(join(destination, name), "utf8")))
    } catch {
      continue
    }
    const admission =
      admit !== undefined && item.dispatchMessageId !== undefined ? admit(item, name) : "take"
    if (admission === "retry") {
      await rename(join(destination, name), join(waiting, name))
      break
    }
    if (destination !== completed) await rename(join(destination, name), join(completed, name))
    if (admission === "take") taken.push({ item, name })
  }
  if (taker === "hook" && taken.length > 0) {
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

const UNDECIDED_ADMISSION_MS = 15_000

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
  } catch {}
}

const INBOX_CONTEXT_HEADER =
  "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"

const DISPATCH_ITEM_PREFIX = "A person wrote to you from Dispatch (message "

const continuesCharacter = (byte: number | undefined): boolean =>
  byte !== undefined && (byte & 0xc0) === 0x80

/**
 * A status line one hook context can carry, its middle cut out when it is longer. No sweep queues a
 * status line, so one the hook could never take would hold back every line behind it.
 */
export function fitStatusLine(content: string): string {
  const bytes = Buffer.from(content)
  const room = HOOK_CONTEXT_MAX_BYTES - Buffer.byteLength(inboxContext([{ content: "" }]))
  if (bytes.length <= room) return content
  const mark = ` [... cut here; ${bytes.length} bytes in all ...] `
  const half = Math.floor((room - Buffer.byteLength(mark)) / 2)
  let headEnd = half
  while (continuesCharacter(bytes[headEnd])) headEnd -= 1
  let tailStart = bytes.length - half
  while (continuesCharacter(bytes[tailStart])) tailStart += 1
  return `${bytes.toString("utf8", 0, headEnd)}${mark}${bytes.toString("utf8", tailStart)}`
}

function dispatchItemLabel({ dispatchMessageId, dispatchAttempt }: CodexInboxItem): string {
  const attempt = dispatchAttempt === undefined ? "" : `, attempt ${dispatchAttempt}`
  return `${DISPATCH_ITEM_PREFIX}${dispatchMessageId}${attempt}):`
}
export function inboxContext(items: readonly CodexInboxItem[]): string {
  return [
    INBOX_CONTEXT_HEADER,
    ...items.map((item) =>
      item.dispatchMessageId === undefined
        ? escapeMarkers(item.content)
        : item.dispatchAttempt === undefined
          ? hookContextEntry(item.dispatchMessageId, item.content)
          : `${dispatchItemLabel(item)}\n${hookContextEntry(item.dispatchMessageId, item.content)}`,
    ),
  ].join("\n\n")
}

export const QUEUE_RUN_MAX_MS = 30_000

export interface CodexQueuedDelivery {
  readonly eventId?: string
  readonly clientId?: string
  readonly dispatchMessageId?: string
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly cut?: true
}

interface SentRecord extends CodexQueuedDelivery {
  readonly at: number
}

export interface CodexDeliveries {
  context(text: string): readonly CodexInboxItem[] | undefined
  queued(text: string, clientId: string | undefined): CodexQueuedDelivery | undefined
}

export const NO_DELIVERIES: CodexDeliveries = {
  context: () => undefined,
  queued: () => undefined,
}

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

async function recordContext(directory: string, items: readonly CodexInboxItem[]): Promise<void> {
  await writeAtomicStateFile(
    join(directory, "contexts", `${digestOf(inboxContext(items))}.json`),
    JSON.stringify({ items }),
  )
}

export function recordQueued(
  directory: string,
  text: string,
  item: CodexInboxItem,
  at: number = Date.now(),
  clientId?: string,
): void {
  const sentDirectory = join(directory, "sent")
  mkdirSync(sentDirectory, { recursive: true, mode: 0o700 })
  const file = join(sentDirectory, `${digestOf(text)}.json`)
  const kept = record(readRecord(file))?.["sent"]
  const sent: SentRecord[] = [
    ...(Array.isArray(kept) ? (kept as SentRecord[]) : []),
    {
      at,
      ...(clientId === undefined ? {} : { clientId }),
      ...(text === item.content ? {} : { cut: true as const }),
      ...(item.eventId === undefined ? {} : { eventId: item.eventId }),
      ...(item.dispatchMessageId === undefined
        ? {}
        : { dispatchMessageId: item.dispatchMessageId }),
      ...(item.cardDispatchMessageId === undefined
        ? {}
        : { cardDispatchMessageId: item.cardDispatchMessageId }),
      ...(item.take === undefined || clientId !== undefined ? {} : { take: item.take }),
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

export function inboxDeliveries(directory: string): CodexDeliveries {
  return {
    context(text) {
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
      if (clientId === undefined) return undefined
      const made = uuidV7Time(clientId)
      if (made === undefined) return undefined
      const sent = record(readRecord(join(directory, "sent", `${digestOf(text)}.json`)))?.["sent"]
      if (!Array.isArray(sent)) return undefined
      const records = sent.map(record)
      const exact = records.find((entry) => entry?.["clientId"] === clientId)
      const fields =
        exact ??
        records.findLast((entry) => {
          const at = entry?.["at"]
          return (
            entry?.["clientId"] === undefined &&
            typeof at === "number" &&
            made >= at &&
            made <= at + QUEUE_RUN_MAX_MS
          )
        })
      if (fields === undefined) return undefined
      const eventId = fields["eventId"]
      const dispatchMessageId = fields["dispatchMessageId"]
      const cardDispatchMessageId = fields["cardDispatchMessageId"]
      const take = takenMessage(fields["take"])
      return {
        ...(exact === undefined ? {} : { clientId }),
        ...(fields["cut"] === true ? { cut: true as const } : {}),
        ...(typeof eventId === "string" ? { eventId } : {}),
        ...(typeof dispatchMessageId === "string" ? { dispatchMessageId } : {}),
        ...(typeof cardDispatchMessageId === "string" ? { cardDispatchMessageId } : {}),
        ...(take === undefined ? {} : { take }),
      }
    },
  }
}
