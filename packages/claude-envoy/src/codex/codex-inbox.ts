import { createHash, randomBytes, randomUUID } from "node:crypto"
import {
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { lstat, mkdir, readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { basename, join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { type HandledIdentity, HandledIdentitySchema } from "@legion/envoy-client/host/identity"
import { z } from "zod"
import { readKeptFile } from "../kept-file"
import { writeAtomicStateFile } from "../session-state"
import type { TakenMessage } from "../taken-messages"
import { claimRuns } from "./codex-run-claims"

export interface CodexInboxItem {
  readonly content: string
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly dispatchAttempt?: number
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly identity?: HandledIdentity
  readonly cardIdentity?: HandledIdentity
  /** True for a status line, which only the `PostToolUse` hook takes and no sweep queues. */
  readonly status?: true
}

export const itemIdentity = ({
  identity,
  cardIdentity,
}: CodexInboxItem): HandledIdentity | undefined => identity ?? cardIdentity

export type CodexInboxTaker = "hook" | "server"

const TAKEN_DIRECTORY: Record<CodexInboxTaker, string> = { hook: "taken", server: "queued" }

const INBOXES = "codex-inbox"

export function codexInboxDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, INBOXES, encodeURIComponent(sessionId))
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

async function isThere(file: string): Promise<boolean> {
  try {
    await lstat(file)
    return true
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT")) throw error
    return false
  }
}

export async function takenBy(
  directory: string,
  name: string,
): Promise<CodexInboxTaker | undefined> {
  for (const taker of ["hook", "server"] as const) {
    if (await isThere(join(directory, TAKEN_DIRECTORY[taker], name))) return taker
  }
  return undefined
}

export async function hookTakeState(
  directory: string,
  name: string,
): Promise<CodexInboxTaker | "waiting" | undefined> {
  const taken = await takenBy(directory, name)
  if (taken !== undefined) return taken
  if (await isThere(join(directory, "waiting", name))) return "waiting"
  return await takenBy(directory, name)
}

export async function withdrawWaiting(directory: string, name: string): Promise<boolean> {
  try {
    await rm(join(directory, "waiting", name))
    return true
  } catch {
    return false
  }
}

export async function readWaiting(
  directory: string,
  name: string,
): Promise<CodexInboxItem | undefined> {
  try {
    const text = await readFile(join(directory, "waiting", name), "utf8")
    const item = JSON.parse(text) as CodexInboxItem | null
    return typeof item?.content === "string" ? item : undefined
  } catch {
    return undefined
  }
}

const NotedProcess = z.object({ pid: z.number().int().positive(), started: z.string() })

const HookTakeNote = z.object({
  hook: NotedProcess,
  codex: NotedProcess,
  turnId: z.string().nullable(),
  toolUseId: z.string().nullable(),
})

const HookFinishedNote = z.object({ at: z.number() })

export interface HookTake extends z.output<typeof HookTakeNote> {
  readonly id: string
}

export async function noteHookTake(
  directory: string,
  name: string,
  { id, ...note }: HookTake,
): Promise<() => Promise<void>> {
  const file = join(directory, "takes", name, `${id}.json`)
  await writeAtomicStateFile(file, JSON.stringify(note))
  return () => rm(file, { force: true })
}

const finishedNote = (directory: string, id: string): string =>
  join(directory, "finished", `${id}.json`)

export async function noteHookFinished(
  directory: string,
  id: string,
  at: number = Date.now(),
): Promise<void> {
  await writeAtomicStateFile(finishedNote(directory, id), JSON.stringify({ at }))
}

export async function hookFinishedAt(directory: string, id: string): Promise<number | undefined> {
  return (await readKeptFile(finishedNote(directory, id), (note) => HookFinishedNote.parse(note)))
    ?.at
}

async function namesIn(directory: string): Promise<readonly string[]> {
  try {
    return await readdir(directory)
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  }
}

export async function hookTakes(directory: string, name: string): Promise<readonly HookTake[]> {
  const notes = join(directory, "takes", name)
  const files = (await namesIn(notes)).filter((file) => file.endsWith(".json"))
  const takes = await Promise.all(
    files.map(async (file): Promise<HookTake[]> => {
      const note = await readKeptFile(join(notes, file), (value) => HookTakeNote.parse(value))
      return note === undefined ? [] : [{ id: basename(file, ".json"), ...note }]
    }),
  )
  return takes.flat()
}

export async function forgetHookTakes(directory: string, name: string): Promise<void> {
  const takes = join(directory, "takes")
  const notes = await namesIn(join(takes, name))
  await rm(join(takes, name), { recursive: true, force: true })
  const others = await Promise.all(
    (await namesIn(takes)).map((other) => namesIn(join(takes, other))),
  )
  const used = new Set(others.flat())
  await Promise.all(
    notes
      .filter((note) => !used.has(note))
      .map((note) => rm(join(directory, "finished", note), { force: true })),
  )
}

interface NamedItem {
  readonly name: string
  readonly item: CodexInboxItem
}

const KeptItem = z.object({ content: z.string() }).passthrough()

const asItem = (value: unknown): CodexInboxItem => KeptItem.parse(value) as CodexInboxItem

async function itemsNamed(
  directory: string,
  names: readonly string[],
): Promise<readonly NamedItem[]> {
  const items = await Promise.all(
    names.map(async (name): Promise<NamedItem[]> => {
      const item = await readKeptFile(join(directory, name), asItem)
      return item === undefined ? [] : [{ name, item }]
    }),
  )
  return items.flat()
}

export async function itemsWithHooks(directory: string): Promise<readonly NamedItem[]> {
  return await itemsNamed(
    join(directory, TAKEN_DIRECTORY.hook),
    await namesIn(join(directory, "takes")),
  )
}

export async function waitingItems(directory: string): Promise<readonly NamedItem[]> {
  const waiting = join(directory, "waiting")
  const names = await namesIn(waiting)
  return await itemsNamed(waiting, names.filter((name) => name.endsWith(".json")).sort())
}

export function retryHookTake(directory: string, name: string): void {
  rmSync(join(directory, "takes", name), { recursive: true, force: true })
  renameSync(join(directory, TAKEN_DIRECTORY.hook, name), join(directory, "waiting", name))
}

export function returnServerTake(directory: string, name: string): void {
  renameSync(join(directory, TAKEN_DIRECTORY.server, name), join(directory, "waiting", name))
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

export const HOOK_CONTEXT_MAX_BYTES = 10_000

export async function takeInbox(
  directory: string,
  taker: CodexInboxTaker,
  maxContextBytes?: number,
  prepareTake?: (
    name: string,
    item: CodexInboxItem,
  ) => Promise<void | false | (() => Promise<void>)>,
  returnTake: (name: string, item: CodexInboxItem) => Promise<void> = async (name) =>
    retryHookTake(directory, name),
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
    let release: (() => Promise<void>) | undefined
    if (maxContextBytes !== undefined || prepareTake !== undefined || taker === "server") {
      let waitingItem: unknown
      try {
        waitingItem = JSON.parse(await readFile(join(waiting, name), "utf8"))
      } catch {
        continue
      }
      const item = waitingItem as CodexInboxItem
      if (typeof item?.content !== "string") continue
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
      await recordContext(
        directory,
        taken.map(({ item }) => item),
      )
    } catch (error) {
      const reason = error instanceof Error ? error.message : String(error)
      process.stderr.write(`envoy: codex inbox: a hook context's record was not kept: ${reason}\n`)
      const returned = await Promise.allSettled(
        taken.map(({ name, item }) => returnTake(name, item)),
      )
      if (returned.some(({ status }) => status === "rejected")) {
        process.stderr.write("envoy: could not requeue or release the full Codex hook batch\n")
      }
      throw error
    }
  }
  return taken
}

export const INBOX_CONTEXT_HEADER =
  "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):"

export const DISPATCH_ITEM_PREFIX = "A person wrote to you from Dispatch (message "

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

export interface DispatchItemLabel {
  readonly messageId: string
  readonly attempt?: number | undefined
}

const DISPATCH_ITEM_LABEL =
  /^A person wrote to you from Dispatch \(message ([^\s,)]+)(?:, attempt ([1-9][0-9]*))?\):\n/

export function readDispatchItemLabel(block: string): DispatchItemLabel | undefined {
  const [, messageId, attempt] = DISPATCH_ITEM_LABEL.exec(block) ?? []
  return messageId === undefined
    ? undefined
    : { messageId, ...(attempt === undefined ? {} : { attempt: Number(attempt) }) }
}

export function inboxContext(items: readonly CodexInboxItem[]): string {
  return [
    INBOX_CONTEXT_HEADER,
    ...items.map((item) =>
      item.dispatchMessageId === undefined
        ? item.content
        : `${dispatchItemLabel(item)}\n${item.content}`,
    ),
  ].join("\n\n")
}

export interface CodexQueuedDelivery {
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly cardDispatchMessageId?: string
  readonly cut?: true
}

interface SentRecord extends CodexQueuedDelivery {
  readonly at: number
  readonly clientId?: string
  readonly runId?: string
  readonly identity?: HandledIdentity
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
  let text: string
  try {
    text = readFileSync(file, "utf8")
  } catch (error) {
    if (hasErrnoCode(error, "ENOENT")) return undefined
    throw error
  }
  try {
    return JSON.parse(text)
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
  runId?: string,
): string | undefined {
  const sentDirectory = join(directory, "sent")
  mkdirSync(sentDirectory, { recursive: true, mode: 0o700 })
  const file = join(sentDirectory, `${digestOf(text)}.json`)
  const kept = record(readRecord(file))?.["sent"]
  const { identity } = item
  const own =
    identity?.person === undefined ? undefined : { runId: runId ?? randomUUID(), identity }
  const sent: SentRecord[] = [
    ...(Array.isArray(kept) ? (kept as SentRecord[]) : []).filter(
      (entry) => runId === undefined || entry?.runId !== runId,
    ),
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
      ...own,
    },
  ]
  const temporary = join(sentDirectory, `.${randomBytes(4).toString("hex")}.tmp`)
  writeFileSync(temporary, JSON.stringify({ sent }), { mode: 0o600 })
  renameSync(temporary, file)
  return own?.runId
}

interface SentRun {
  readonly runId: string
  readonly at: number
  readonly digest: string
  readonly clientId?: string
}

interface OwnRun extends SentRun {
  readonly sessionId: string
  readonly identity: HandledIdentity
}

interface LegacyRun extends SentRun {
  readonly messageId: string
  readonly identity?: never
  readonly sessionId?: string
}

const OwnRunSchema = z.object({ runId: z.string().min(1), identity: HandledIdentitySchema })

const unreadSentFiles = new Set<string>()

export async function sentRuns(directory: string): Promise<readonly (OwnRun | LegacyRun)[]> {
  const sentDirectory = join(directory, "sent")
  const names = await readdir(sentDirectory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  const runs: (OwnRun | LegacyRun)[] = []
  for (const name of names) {
    const digest = /^([0-9a-f]{64})\.json$/.exec(name)?.[1]
    if (digest === undefined) continue
    const file = join(sentDirectory, name)
    let sent: unknown[]
    try {
      const value = record(JSON.parse(await readFile(file, "utf8")))?.["sent"]
      if (!Array.isArray(value)) throw new Error("it holds no queue runs")
      sent = value
    } catch (error) {
      if (!unreadSentFiles.has(file)) {
        unreadSentFiles.add(file)
        process.stderr.write(
          `envoy: skipping unreadable Codex queue history ${file} — ${messageFor(error)}\n`,
        )
      }
      continue
    }
    for (const [index, entry] of sent.entries()) {
      const fields = record(entry)
      const at = fields?.["at"]
      const take = takenMessage(fields?.["take"])
      const messageId = take?.messageId ?? fields?.["dispatchMessageId"]
      const clientId = fields?.["clientId"]
      if (typeof at !== "number") continue
      const run = { at, digest, ...(typeof clientId === "string" ? { clientId } : {}) }
      const own = OwnRunSchema.safeParse(entry)
      if (own.success) {
        const { runId, identity } = own.data
        runs.push({ ...run, runId, identity, sessionId: identity.sessionId })
      } else if (typeof messageId === "string" && messageId !== "") {
        runs.push({
          ...run,
          runId: `legacy:${digest}:${index}`,
          messageId,
          ...(take === undefined ? {} : { sessionId: take.sessionId }),
        })
      }
    }
  }
  return runs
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

function indexedContext(
  directory: string,
  digest: string,
  text: string,
): readonly CodexInboxItem[] | undefined {
  const items = record(readRecord(join(directory, "contexts", `${digest}.json`)))?.["items"]
  if (!Array.isArray(items)) return undefined
  const read: CodexInboxItem[] = []
  for (const item of items) {
    const fields = record(item)
    if (typeof fields?.["content"] !== "string") return undefined
    read.push(fields as unknown as CodexInboxItem)
  }
  return inboxContext(read) === text ? read : undefined
}

/** A context that a fork copied is indexed only in the inbox of the thread whose hook printed it. */
export function contextOfAnyThread(
  stateDirectory: string,
  text: string,
): readonly CodexInboxItem[] | undefined {
  const inboxes = join(stateDirectory, INBOXES)
  if (!existsSync(inboxes)) return undefined
  const digest = digestOf(text)
  return readdirSync(inboxes)
    .values()
    .map((name) => indexedContext(join(inboxes, name), digest, text))
    .find((items) => items !== undefined)
}

export function inboxDeliveries(directory: string): CodexDeliveries {
  return {
    context: (text) =>
      text.startsWith(INBOX_CONTEXT_HEADER)
        ? indexedContext(directory, digestOf(text), text)
        : undefined,
    queued(text, clientId) {
      const digest = digestOf(text)
      const sent = record(readRecord(join(directory, "sent", `${digest}.json`)))?.["sent"]
      if (!Array.isArray(sent)) return undefined
      const runs = sent.map(record).flatMap((fields) => {
        const at = fields?.["at"]
        const known = fields?.["clientId"]
        if (fields === undefined || typeof at !== "number") return []
        return [{ at, digest, clientId: typeof known === "string" ? known : undefined, fields }]
      })
      const input = { digest, clientId }
      const fields = claimRuns(runs, [input], (each) => each).get(input)?.fields
      if (fields === undefined) return undefined
      const eventId = fields["eventId"]
      const dispatchMessageId = fields["dispatchMessageId"]
      const cardDispatchMessageId = fields["cardDispatchMessageId"]
      return {
        ...(fields["cut"] === true ? { cut: true as const } : {}),
        ...(typeof eventId === "string" ? { eventId } : {}),
        ...(typeof dispatchMessageId === "string" ? { dispatchMessageId } : {}),
        ...(typeof cardDispatchMessageId === "string" ? { cardDispatchMessageId } : {}),
      }
    },
  }
}

export function viewDeliveries(directory: string): CodexDeliveries {
  const kept = inboxDeliveries(directory)
  const orNone = <Value>(read: () => Value | undefined): Value | undefined => {
    try {
      return read()
    } catch {
      return undefined
    }
  }
  return {
    context: (text) => orNone(() => kept.context(text)),
    queued: (text, clientId) => orNone(() => kept.queued(text, clientId)),
  }
}
