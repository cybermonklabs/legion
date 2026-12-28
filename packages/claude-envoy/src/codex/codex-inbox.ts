import { createHash, randomBytes } from "node:crypto"
import { mkdirSync, readdirSync, readFileSync, renameSync, writeFileSync } from "node:fs"
import { lstat, mkdir, readdir, readFile, rename, rm, stat, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { comparableLines } from "@legion/contracts/dispatch-text-rules"
import { hasErrnoCode } from "@legion/envoy-client/errors"
import { writeAtomicStateFile } from "../session-state"
import {
  type QueuedTake,
  queuedTakesDirectory,
  readQueuedTakes,
  type TakenMessage,
} from "../taken-messages"
import { record } from "./codex-json"
import { codexSpillDirectory, readSpilledFile, type SpilledEndingAt } from "./codex-spill"

export interface CodexInboxItem {
  readonly content: string
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly dispatchAttempt?: number
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly status?: true
  readonly start?: true
}

export type CodexInboxTaker = "hook" | "server"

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

const START_LINE_SUFFIX = ".start.json"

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
    if (!name.endsWith(".json") || name.endsWith(START_LINE_SUFFIX) || (await keep(name))) continue
    try {
      await rm(join(waiting, name))
      removed++
    } catch {}
  }
  return removed
}

export const HOOK_CONTEXT_MAX_BYTES = 10_000

type PrepareHookTake = (
  name: string,
  item: CodexInboxItem,
) => Promise<void | false | (() => Promise<void>)>

export async function takeInbox(
  directory: string,
  taker: CodexInboxTaker,
  maxContextBytes?: number,
  select?: boolean | PrepareHookTake,
  rollout?: string,
): Promise<{ readonly name: string; readonly item: CodexInboxItem }[]> {
  const startLinesOnly = select === true
  const prepareTake = typeof select === "function" ? select : undefined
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
    let release: (() => Promise<void>) | undefined
    if (
      maxContextBytes !== undefined ||
      prepareTake !== undefined ||
      taker === "server" ||
      startLinesOnly
    ) {
      let waitingItem: unknown
      try {
        waitingItem = JSON.parse(await readFile(join(waiting, name), "utf8"))
      } catch {
        continue
      }
      const item = waitingItem as CodexInboxItem
      if (typeof item?.content !== "string") continue
      if (taker === "server" && item.status === true) continue
      if (startLinesOnly && item.start !== true) continue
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
    try {
      const parsed: unknown = JSON.parse(await readFile(join(destination, name), "utf8"))
      if (
        typeof parsed === "object" &&
        parsed !== null &&
        typeof (parsed as CodexInboxItem).content === "string"
      ) {
        taken.push({ item: parsed as CodexInboxItem, name })
      }
    } catch {}
  }
  if (taker === "hook" && taken.length > 0) {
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

export async function returnToWaiting(directory: string, name: string): Promise<void> {
  await rename(join(directory, TAKEN_DIRECTORY.server, name), join(directory, "waiting", name))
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

function inboxLine(item: CodexInboxItem): string {
  return item.dispatchMessageId === undefined
    ? item.content
    : `${dispatchItemLabel(item)}\n${item.content}`
}

export function inboxContext(items: readonly CodexInboxItem[]): string {
  return [INBOX_CONTEXT_HEADER, ...items.map(inboxLine)].join("\n\n")
}

const START_CONTINUED =
  "\n\n[The rest of this text did not fit in one hook's context: it reaches this session as a later message.]"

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

export interface CodexQueuedDelivery {
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly cut?: true
  readonly start?: true
}

export const QUEUE_RUN_MAX_MS = 30_000

interface SentRecord extends CodexQueuedDelivery {
  readonly at: number
}

export type CodexHookContext = readonly CodexInboxItem[] | "start"

export interface CodexDeliveries {
  context(text: string, start: number): CodexHookContext | undefined
  queued(
    text: string,
    clientId: string | undefined,
    start: number,
  ): CodexQueuedDelivery | typeof QUEUED_UNDER_REUSED_ID | undefined
  followed(at: number): boolean
  spilled(text: string): SpilledEndingAt | undefined
}

export const QUEUED_UNDER_REUSED_ID = "reused-client-id"

export const NO_DELIVERIES: CodexDeliveries = {
  context: () => undefined,
  followed: () => false,
  queued: () => undefined,
  spilled: () => undefined,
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

function writeRecord(file: string, value: unknown): void {
  mkdirSync(dirname(file), { recursive: true, mode: 0o700 })
  const temporary = join(dirname(file), `.${randomBytes(4).toString("hex")}.tmp`)
  writeFileSync(temporary, JSON.stringify(value), { mode: 0o600 })
  renameSync(temporary, file)
}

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
    if (await followedBefore(directory)) return
  }
  await writeAtomicStateFile(
    join(directory, "contexts", digestOf(text), `${end}-${randomBytes(4).toString("hex")}.json`),
    JSON.stringify(value),
  )
}

async function followedBefore(directory: string): Promise<boolean> {
  try {
    return (await readdir(join(directory, "following"))).some((name) => name.endsWith(".json"))
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return false
    throw error
  }
}

export function recordQueued(
  directory: string,
  clientId: string,
  text: string,
  item: CodexInboxItem,
  receipt: "transcript" | "managed" = "transcript",
): void {
  writeRecord(join(directory, "sent", `${clientId}.json`), {
    digest: digestOf(text),
    ...deliveryFields(text, item),
    ...(receipt === "managed" || item.take === undefined ? {} : { take: item.take }),
  })
}

function deliveryFields(text: string, item: CodexInboxItem): CodexQueuedDelivery {
  return {
    ...(text === item.content ? {} : { cut: true }),
    ...(item.eventId === undefined ? {} : { eventId: item.eventId }),
    ...(item.dispatchMessageId === undefined ? {} : { dispatchMessageId: item.dispatchMessageId }),
    ...(item.cardDispatchMessageId === undefined
      ? {}
      : { cardDispatchMessageId: item.cardDispatchMessageId }),
    ...(item.start === true ? { start: true } : {}),
  }
}

export function recordLegacyQueued(
  directory: string,
  text: string,
  item: CodexInboxItem,
  at: number = Date.now(),
): void {
  const file = join(directory, "sent", `${digestOf(text)}.json`)
  const kept = record(readRecord(file))?.["sent"]
  const entry: SentRecord = {
    at,
    ...deliveryFields(text, item),
    ...(item.take === undefined ? {} : { take: item.take }),
  }
  writeRecord(file, { sent: [...(Array.isArray(kept) ? kept : []), entry] })
}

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

export function uuidV7Time(id: string): number | undefined {
  return /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(id)
    ? Number.parseInt(`${id.slice(0, 8)}${id.slice(9, 13)}`, 16)
    : undefined
}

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
  const legacyContext = (text: string): CodexHookContext | undefined => {
    const file = join(directory, "contexts", `${digestOf(text)}.json`)
    const items = inboxItems(record(readRecord(file))?.["items"])
    return items !== undefined && inboxContext(items) === text ? items : undefined
  }
  const legacyQueue = (digest: string, clientId: string, made: number) => {
    const sent = record(readRecord(join(directory, "sent", `${digest}.json`)))?.["sent"]
    if (!Array.isArray(sent)) return undefined
    const entries = sent.map(record)
    return (
      entries.find((entry) => entry?.["clientId"] === clientId) ??
      entries.findLast((entry) => {
        const at = entry?.["at"]
        return (
          entry?.["clientId"] === undefined &&
          typeof at === "number" &&
          made >= at &&
          made <= at + QUEUE_RUN_MAX_MS &&
          (takenMessage(entry?.["take"]) !== undefined || typeof entry?.["eventId"] === "string")
        )
      })
    )
  }
  const sentRows = new Map<string, number>()
  return {
    context(text, start) {
      const key = `${start}:${digestOf(text)}`
      if (answered.has(key)) return answered.get(key)
      const named =
        recorded(text, start) ??
        (text.startsWith(INBOX_CONTEXT_HEADER) ? (legacyContext(text) ?? takenRun(text)) : undefined)
      answered.set(key, named)
      return named
    },
    queued(text, clientId, start) {
      const take = earlierRelease(text, start)
      const made = clientId === undefined ? undefined : uuidV7Time(clientId)
      if (clientId === undefined || made === undefined) return undefined
      const digest = digestOf(text)
      const exact = record(readRecord(join(directory, "sent", `${clientId}.json`)))
      if (exact !== undefined && exact["digest"] !== digest) return QUEUED_UNDER_REUSED_ID
      const fields = exact ?? legacyQueue(digest, clientId, made)
      if (fields === undefined) {
        return take === undefined ? undefined : { dispatchMessageId: take.messageId, take }
      }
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
