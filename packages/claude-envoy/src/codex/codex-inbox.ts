import { createHash, randomBytes, randomUUID } from "node:crypto"
import {
  mkdirSync,
  readdirSync,
  readFileSync,
  renameSync,
  rmdirSync,
  rmSync,
  writeFileSync,
} from "node:fs"
import { lstat, mkdir, readdir, rename, rm, writeFile } from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import {
  type HandledIdentity,
  HandledIdentitySchema,
  MAY_BE_A_REPEAT,
  REPEAT_LINES,
  sayingRepeat,
} from "@legion/envoy-client/host/identity"
import type { StatusLine } from "@legion/envoy-client/host/records-outage"
import { z } from "zod"
import type { CameBy } from "../came-by-move"
import { readKeptFile, readKeptFileSync } from "../kept-file"
import { writeAtomicStateFile } from "../session-state"
import { recordTakenMessage, type TakenMessage } from "../taken-messages"
import { hasProcessEnded } from "./codex-process-reads"
import { claimRuns } from "./codex-run-claims"
import { hasCodexHostRecords } from "./codex-thread-id"

export interface CodexInboxItem {
  readonly content: string
  readonly eventId?: string
  readonly dispatchMessageId?: string
  readonly dispatchAttempt?: number
  readonly cardDispatchMessageId?: string
  readonly take?: TakenMessage
  readonly identity?: HandledIdentity
  readonly cardIdentity?: HandledIdentity
  /** True for a status line, which only a hook takes and no sweep queues. */
  readonly status?: true
  readonly shell?: true
  readonly githubWithheld?: true
  readonly retentionGap?: true
  readonly gapShown?: true
  readonly line?: StatusLine
  readonly cameBy?: CameBy
  readonly mayBeRepeat?: true
}

export const asPossibleRepeat = (item: CodexInboxItem): CodexInboxItem => ({
  ...item,
  mayBeRepeat: true,
})

export const withRepeatOf = (item: CodexInboxItem, other: CodexInboxItem): CodexInboxItem =>
  other.mayBeRepeat === true ? asPossibleRepeat(item) : item

export const shownContent = ({ content, mayBeRepeat }: CodexInboxItem): string =>
  mayBeRepeat === true ? sayingRepeat(content) : content

export const itemIdentity = ({
  identity,
  cardIdentity,
}: CodexInboxItem): HandledIdentity | undefined => identity ?? cardIdentity

export type CodexInboxTaker = "hook" | "server"

const TAKEN_DIRECTORY: Record<CodexInboxTaker, string> = { hook: "taken", server: "queued" }

interface InboxTake {
  readonly as: CodexInboxTaker
  readonly accepts: (item: CodexInboxItem) => boolean
}

const TAKES: Record<CodexInboxTaker | "prompt hook", InboxTake> = {
  hook: { as: "hook", accepts: () => true },
  "prompt hook": { as: "hook", accepts: ({ status }) => status === true },
  server: { as: "server", accepts: ({ status }) => status !== true },
}

const INBOXES = "codex-inbox"

export function codexInboxDirectory(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, INBOXES, encodeURIComponent(sessionId))
}

export async function recordCodexTake(stateDirectory: string, take: TakenMessage): Promise<void> {
  if (!hasCodexHostRecords(stateDirectory, take.sessionId)) {
    await recordTakenMessage(stateDirectory, take)
  }
}

let lastOrder = 0
export function inboxItemName(): string {
  const order = Math.max(Date.now(), lastOrder + 1)
  lastOrder = order
  return `${String(order).padStart(15, "0")}-${randomBytes(4).toString("hex")}.json`
}

export function inboxItemTime(name: string): number {
  return Number.parseInt(name, 10)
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

const gapName = (eventId: string): string => `0-retention-${inputDigest(eventId)}.json`

export async function putGapLine(
  directory: string,
  eventId: string,
  content: string,
): Promise<void> {
  const name = gapName(eventId)
  if ((await hookTakeState(directory, name)) !== undefined) return
  await putInbox(directory, { eventId, content, status: true, retentionGap: true }, name)
}

export async function gapLineShown(directory: string, eventId: string): Promise<boolean> {
  const item = await readKeptFile(join(directory, TAKEN_DIRECTORY.hook, gapName(eventId)), asItem)
  return item?.gapShown === true && item.eventId === eventId
}

export function statusLineShown(directory: string, name: string, item: CodexInboxItem): void {
  if (item.retentionGap === true) {
    writeRecord(join(directory, TAKEN_DIRECTORY.hook), name, { ...item, gapShown: true })
  }
  forgetHookTakes(directory, name)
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
  return await readKeptFile(join(directory, "waiting", name), asItem)
}

const NotedProcess = z.object({ pid: z.number().int().positive(), started: z.string() })

const HookTakeNote = z.object({
  hook: NotedProcess,
  codex: NotedProcess.extend({ generation: z.string().optional() }),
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

function namesInSync(directory: string): readonly string[] {
  try {
    return readdirSync(directory)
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

export function forgetHookTakes(directory: string, name: string): void {
  releaseHookTake(directory, name, "forget")
}

function releaseHookTake(directory: string, name: string, action: "forget" | "retry"): void {
  const takes = join(directory, "takes")
  const notes = namesInSync(join(takes, name))
  const others = namesInSync(takes).filter((other) => other !== name)
  const used = new Set(others.flatMap((other) => namesInSync(join(takes, other))))
  for (const note of notes) {
    if (!used.has(note)) rmSync(join(directory, "finished", note), { force: true })
  }
  if (action === "retry") {
    renameSync(join(directory, TAKEN_DIRECTORY.hook, name), join(directory, "waiting", name))
  }
  for (const note of notes) rmSync(join(takes, name, note), { force: true })
  try {
    rmdirSync(join(takes, name))
  } catch (error) {
    if (!hasErrnoCode(error, "ENOENT") && !hasErrnoCode(error, "ENOTEMPTY")) throw error
  }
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
  releaseHookTake(directory, name, "retry")
}

async function outageLines(
  directory: string,
  lane: "taken" | "waiting",
  { of, session }: StatusLine,
  since = 0,
): Promise<readonly { readonly name: string; readonly line: StatusLine }[]> {
  const place = join(directory, lane)
  const names = (await namesIn(place)).filter((name) => inboxItemTime(name) >= since)
  const lines = await Promise.all(
    names.map(async (name) => {
      const item = await readKeptFile(join(place, name), asItem).catch(() => undefined)
      const line = item?.line
      return line?.of === of && line.session === session ? [{ name, line }] : []
    }),
  )
  return lines.flat()
}

export async function hasReadOutage(directory: string, about: StatusLine): Promise<boolean> {
  const { outage } = about
  const taken = await outageLines(directory, "taken", about, outage)
  return taken.some(({ line }) => line.outage === outage && !line.isOver)
}

export async function withdrawUnreadLines(directory: string, about: StatusLine): Promise<void> {
  for (const { name, line } of await outageLines(directory, "waiting", about)) {
    if (!line.isOver) await withdrawWaiting(directory, name)
  }
}

async function linesWithHooks(directory: string): Promise<readonly NamedItem[]> {
  return (await itemsWithHooks(directory)).filter(({ item }) => item.status === true)
}

async function dropWhereOver(
  directory: string,
  { name, item: { line } }: NamedItem,
): Promise<boolean> {
  if (line === undefined || line.of === "listener" || line.isOver) return false
  const isEnd = (other: { readonly line: StatusLine }): boolean =>
    other.line.isOver && other.line.outage === line.outage
  const ends = (await outageLines(directory, "waiting", line)).filter(isEnd)
  const taken = await outageLines(directory, "taken", line, line.outage)
  if (ends.length === 0 && !taken.some(isEnd)) return false
  forgetHookTakes(directory, name)
  rmSync(join(directory, TAKEN_DIRECTORY.hook, name), { force: true })
  if (!(await hasReadOutage(directory, line))) {
    for (const end of ends) await withdrawWaiting(directory, end.name)
  }
  return true
}

async function returnLostLines(directory: string): Promise<void> {
  try {
    for (const lost of await linesWithHooks(directory)) {
      const takes = await hookTakes(directory, lost.name)
      const ended = await Promise.all(takes.map(({ hook }) => hasProcessEnded(hook)))
      if (ended.length === 0 || !ended.every(Boolean)) continue
      if (
        lost.item.retentionGap &&
        lost.item.eventId &&
        (await gapLineShown(directory, lost.item.eventId))
      ) {
        forgetHookTakes(directory, lost.name)
        continue
      }
      if (!(await dropWhereOver(directory, lost))) retryHookTake(directory, lost.name)
    }
  } catch (error) {
    sayUnread(join(directory, "takes"), error)
  }
}

export function markPossibleRepeat(directory: string, name: string): void {
  const taken = join(directory, TAKEN_DIRECTORY.hook, name)
  const item: CodexInboxItem = JSON.parse(readFileSync(taken, "utf8"))
  const temporary = join(directory, `.${name}.tmp`)
  writeFileSync(temporary, JSON.stringify(asPossibleRepeat(item)), { mode: 0o600 })
  renameSync(temporary, taken)
}

export function returnServerTake(directory: string, name: string): void {
  renameSync(join(directory, TAKEN_DIRECTORY.server, name), join(directory, "waiting", name))
}

function keepUntilShown(item: CodexInboxItem | undefined): boolean {
  return item?.status === true && (item.githubWithheld || item.retentionGap || item.shell) === true
}

export async function discardWaiting(
  directory: string,
  keep: (name: string, item?: CodexInboxItem) => boolean | Promise<boolean> = () => false,
): Promise<number> {
  const lines = await linesWithHooks(directory).catch((error: unknown) => {
    sayUnread(join(directory, "takes"), error)
    return []
  })
  for (const { name, item } of lines) {
    if (!keepUntilShown(item)) forgetHookTakes(directory, name)
  }
  const waiting = join(directory, "waiting")
  let names: string[]
  try {
    names = await readdir(waiting)
  } catch {
    return 0
  }
  let removed = 0
  for (const name of names) {
    if (!name.endsWith(".json")) continue
    const item = await readWaiting(directory, name).catch((error: unknown) => {
      sayUnread(join(waiting, name), error)
      return null
    })
    if (item === null) continue
    if (keepUntilShown(item)) continue
    if (await keep(name, item)) continue
    try {
      await rm(join(waiting, name))
      removed++
    } catch {}
  }
  return removed
}

export async function discardStatusLines(directory: string): Promise<void> {
  await returnLostLines(directory)
  await discardWaiting(directory, async (_name, item) => {
    if (item?.status !== true) return true
    return item.line?.isOver === true && (await hasReadOutage(directory, item.line))
  })
}

export const HOOK_CONTEXT_MAX_BYTES = 10_000

const unread = new Set<string>()

function sayUnread(path: string, error: unknown): void {
  if (unread.has(path)) return
  unread.add(path)
  process.stderr.write(`envoy: mail waits until it can be read — ${messageFor(error)}\n`)
}

export async function takeInbox(
  directory: string,
  taker: keyof typeof TAKES,
  maxContextBytes?: number,
  prepareTake?: (
    name: string,
    item: CodexInboxItem,
  ) => Promise<void | false | (() => Promise<void>)>,
  returnTake: (name: string, item: CodexInboxItem) => Promise<void> = async (name) =>
    retryHookTake(directory, name),
): Promise<{ readonly name: string; readonly item: CodexInboxItem }[]> {
  const { as, accepts } = TAKES[taker]
  if (as === "hook") await returnLostLines(directory)
  const waiting = join(directory, "waiting")
  let names: readonly string[]
  try {
    names = (await namesIn(waiting)).filter((name) => name.endsWith(".json")).sort()
  } catch (error) {
    sayUnread(waiting, error)
    return []
  }
  if (names.length === 0) return []
  const destination = join(directory, TAKEN_DIRECTORY[as])
  await mkdir(destination, { recursive: true, mode: 0o700 })
  const taken: { name: string; item: CodexInboxItem }[] = []
  for (const name of names) {
    let item: CodexInboxItem | undefined
    try {
      item = await readWaiting(directory, name)
    } catch (error) {
      sayUnread(join(waiting, name), error)
      continue
    }
    if (item === undefined || !accepts(item)) continue
    const items = [...taken.map(({ item }) => item), item]
    if (maxContextBytes !== undefined && Buffer.byteLength(inboxContext(items)) > maxContextBytes)
      break
    let release: (() => Promise<void>) | undefined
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
    taken.push({ item, name })
  }
  if (as === "hook" && taken.length > 0) {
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
        ? shownContent(item)
        : `${dispatchItemLabel(item)}\n${shownContent(item)}`,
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
  followed(at: number): boolean
  reminded(clientId: string): boolean
}

export const NO_DELIVERIES: CodexDeliveries = {
  context: () => undefined,
  followed: () => false,
  queued: () => undefined,
  reminded: () => false,
}

export function inputDigest(text: string): string {
  return createHash("sha256").update(text).digest("hex")
}

const SentFile = z.object({ sent: z.array(z.unknown()) })

const ContextFile = z.object({ items: z.array(z.unknown()) })

const asSent = (value: unknown): readonly unknown[] => SentFile.parse(value).sent

function writeRecord(directory: string, name: string, value: unknown): void {
  const temporary = join(directory, `.${randomBytes(4).toString("hex")}.tmp`)
  writeFileSync(temporary, JSON.stringify(value), { mode: 0o600 })
  renameSync(temporary, join(directory, name))
}

async function recordContext(directory: string, items: readonly CodexInboxItem[]): Promise<void> {
  await writeAtomicStateFile(
    join(directory, "contexts", `${inputDigest(inboxContext(items))}.json`),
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
  const name = `${inputDigest(text)}.json`
  const kept = (readKeptFileSync(join(sentDirectory, name), asSent) ?? []) as readonly SentRecord[]
  const { identity } = item
  const own =
    identity?.person === undefined ? undefined : { runId: runId ?? randomUUID(), identity }
  const sent: SentRecord[] = [
    ...kept.filter((entry) => runId === undefined || entry?.runId !== runId),
    {
      at,
      ...(clientId === undefined ? {} : { clientId }),
      ...(text === shownContent(item) ? {} : { cut: true as const }),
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
  writeRecord(sentDirectory, name, { sent })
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

export async function sentRuns(directory: string): Promise<readonly (OwnRun | LegacyRun)[]> {
  const sentDirectory = join(directory, "sent")
  const runs: (OwnRun | LegacyRun)[] = []
  for (const name of await namesIn(sentDirectory)) {
    const digest = /^([0-9a-f]{64})\.json$/.exec(name)?.[1]
    if (digest === undefined) continue
    const sent = await readKeptFile(join(sentDirectory, name), asSent)
    for (const [index, entry] of (sent ?? []).entries()) {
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

const openFollowings = new Set<string>()

function unlessCode(code: string, act: () => void): void {
  try {
    act()
  } catch (error) {
    if (!hasErrnoCode(error, code)) throw error
  }
}

export function recordFollowing(directory: string): () => void {
  const followings = join(directory, "following")
  const from = Date.now()
  const name = `${from}-${randomBytes(4).toString("hex")}.json`
  const file = join(followings, name)
  for (const each of [dirname(directory), directory, followings]) {
    unlessCode("EEXIST", () => mkdirSync(each, { mode: 0o700 }))
  }
  writeRecord(followings, name, { from })
  openFollowings.add(file)
  return () => {
    if (!openFollowings.delete(file)) return
    unlessCode("ENOENT", () =>
      writeFileSync(file, JSON.stringify({ from, until: Date.now() }), { flag: "r+" }),
    )
  }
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

const withOwnRepeatLines = (text: string): string =>
  REPEAT_LINES.reduce((words, line) => words.replaceAll(line, MAY_BE_A_REPEAT), text)

function indexedContext(
  directory: string,
  digest: string,
  text: string,
): readonly CodexInboxItem[] | undefined {
  const items = readKeptFileSync(join(directory, "contexts", `${digest}.json`), (value) =>
    ContextFile.parse(value).items.map(asItem),
  )
  const isSame =
    items !== undefined && withOwnRepeatLines(inboxContext(items)) === withOwnRepeatLines(text)
  return isSame ? items : undefined
}

export function contextOfAnyThread(
  stateDirectory: string,
  text: string,
): readonly CodexInboxItem[] | undefined {
  const inboxes = join(stateDirectory, INBOXES)
  const digest = inputDigest(text)
  return namesInSync(inboxes)
    .values()
    .map((name) => {
      try {
        return indexedContext(join(inboxes, name), digest, text)
      } catch (error) {
        if (error instanceof Error && hasErrnoCode(error.cause, "ENOTDIR")) return undefined
        throw error
      }
    })
    .find((items) => items !== undefined)
}

export function inboxDeliveries(
  directory: string,
  reminded: (clientId: string) => boolean = () => false,
): CodexDeliveries {
  const followings = join(directory, "following")
  const ended = new Map<string, { readonly from: number; readonly until: number }>()
  const following = (name: string, at: number): boolean => {
    let span = ended.get(name)
    if (span === undefined) {
      const file = join(followings, name)
      const { from, until } = readKeptFileSync(file, record) ?? {}
      if (typeof from !== "number") return false
      if (typeof until !== "number") return at > from && openFollowings.has(file)
      span = { from, until }
      ended.set(name, span)
    }
    return at > span.from && at < span.until
  }
  return {
    context: (text) =>
      text.startsWith(INBOX_CONTEXT_HEADER)
        ? indexedContext(directory, inputDigest(text), text)
        : undefined,
    queued(text, clientId) {
      const digest = inputDigest(text)
      const sent = readKeptFileSync(join(directory, "sent", `${digest}.json`), asSent)
      if (sent === undefined) return undefined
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
    followed(at) {
      let names: string[]
      try {
        names = readdirSync(followings)
      } catch {
        return false
      }
      return names.some((name) => name.endsWith(".json") && following(name, at))
    },
    reminded,
  }
}

export function viewDeliveries(
  directory: string,
  reminded?: (clientId: string) => boolean,
): CodexDeliveries {
  const kept = inboxDeliveries(directory, reminded)
  const orNone = <Value>(read: () => Value | undefined): Value | undefined => {
    try {
      return read()
    } catch {
      return undefined
    }
  }
  return {
    context: (text) => orNone(() => kept.context(text)),
    followed: (at) => orNone(() => kept.followed(at)) ?? false,
    queued: (text, clientId) => orNone(() => kept.queued(text, clientId)),
    reminded: (clientId) => orNone(() => kept.reminded(clientId)) ?? false,
  }
}
