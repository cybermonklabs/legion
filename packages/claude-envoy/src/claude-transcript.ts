import { createHash } from "node:crypto"
import { constants, type Stats } from "node:fs"
import { type FileHandle, lstat, open, readdir, stat, unlink } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { AGENT_STREAM_LIMITS, AGENT_STREAM_REPLAY_TIMEOUT_MS } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type { AgentStreamHistoryRead } from "@legion/pi-shared/agent-stream"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import {
  CLAUDE_PROVIDER,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStream,
  type ClaudeAppendEvent,
  type ClaudeRowIdentity,
  type ClaudeRowSender,
  type ClaudeStreamMessage,
  claudeResponseStreamId,
  claudeRowStreamId,
  claudeStepStreamId,
  partOf,
  type StreamInput,
  writtenCardText,
} from "./agent-stream-claude"
import { WORK_ROWS_MAX } from "./agent-work"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { ClaudePlan, claudePromptTurn, PLAN_TOOLS, type PlanView } from "./claude-plan"
import { claudeEchoedCommandLine, claudeMidTurnMessage } from "./claude-rows"
import { findClaudeTranscript, isNativeClaudeSessionId, readClaudeProject } from "./claude-session"
import { type ClaudeToolRecord, claudeToolRecord } from "./claude-tool-kinds"
import {
  advanceTimeline,
  claudeResponseRow,
  claudeTimelineRow,
  readClaudeTranscriptEvent,
  responseBlockShows,
  type TimelineChain,
} from "./claude-transcript-events"
import { paneCardText } from "./legion-inbox"

export const TRANSCRIPT_READ_FAILED =
  "the live view could not read this Claude session's transcript"

export const CHILD_RECORD_READ_FAILED = "the live view could not read this Claude subagent's record"

export interface TranscriptClock {
  now(): number
  sleep(ms: number): Promise<void>
}

const REAL_TIME: TranscriptClock = {
  now: () => performance.now(),
  sleep: (ms) => delay(ms),
}

export interface ClaudeChildRecord {
  readonly agentId: string
  readonly path: string
}

interface TranscriptOptions {
  readonly configDir: string
  readonly sessionId: string
  readonly child?: ClaudeChildRecord
  readonly appendMessages: ClaudeAgentStream["appendMessages"]
  readonly canShowNativeAppend: ClaudeAgentStream["canShowNativeAppend"]
  readonly tagFor?: (uuid: string) => string | undefined
  readonly warn: (text: string) => void
  readonly clock?: TranscriptClock
}

type TranscriptRead = AgentStreamHistoryRead<NativeMessage, StreamInput>

export interface ClaudeTranscriptRead extends TranscriptRead {
  readonly liveFrom: (through: number) => number
  readonly responseKeys: () => ReadonlyMap<string, string>
}

export interface ClaudeTranscript {
  read(): Promise<ClaudeTranscriptRead | undefined>
  noteRow(identity: ClaudeRowIdentity): void
  placeOf(uuid: string): number | undefined
  readIdentities(): Promise<void>
}

type JsonObject = Record<string, unknown>

function isObject(value: unknown): value is JsonObject {
  return typeof value === "object" && value !== null && !Array.isArray(value)
}

function isBlock(value: unknown): value is ModContentBlock {
  return isObject(value) && typeof value["type"] === "string"
}

function contentOf(value: unknown): ModContentBlock[] {
  if (typeof value === "string") return [{ text: value, type: "text" }]
  return Array.isArray(value) ? value.filter(isBlock) : []
}

interface RowRange {
  readonly start: number
  readonly bytes: number
}

const READ_FLAGS = constants.O_RDONLY | constants.O_NONBLOCK
const ANNOTATION_WRITE_FLAGS =
  constants.O_WRONLY |
  constants.O_APPEND |
  constants.O_CREAT |
  constants.O_NOFOLLOW |
  constants.O_NONBLOCK
const ANCHOR_BYTES = 4 * 1024
const ANNOTATION_SUFFIX = ".envoy-stream.jsonl"

interface ByteAnchor {
  readonly start: number
  readonly data: Buffer
}

interface FileVersion {
  readonly stamp: Stats
  readonly anchors: readonly ByteAnchor[]
}

interface JsonlIndex<Row> extends FileVersion {
  readonly complete: number
  readonly rows: Map<string, Row>
  readonly leaf: string | undefined
}

async function bytesAt(file: FileHandle, { start, bytes }: RowRange): Promise<Buffer> {
  const buffer = Buffer.allocUnsafe(bytes)
  let used = 0
  while (used < bytes) {
    const { bytesRead } = await file.read(buffer, used, bytes - used, start + used)
    if (bytesRead === 0) throw new Error("the transcript ended during a read")
    used += bytesRead
  }
  return buffer
}

async function captureAnchors(file: FileHandle, size: number): Promise<ByteAnchor[]> {
  const bytes = Math.min(size, ANCHOR_BYTES * 3)
  if (bytes === 0) return []
  if (size === bytes) return [{ data: await bytesAt(file, { bytes, start: 0 }), start: 0 }]
  const end = size - ANCHOR_BYTES
  const anchors: ByteAnchor[] = []
  for (const start of [0, Math.floor(end / 2), end]) {
    anchors.push({ data: await bytesAt(file, { bytes: ANCHOR_BYTES, start }), start })
  }
  return anchors
}

async function matchesAnchors(file: FileHandle, anchors: readonly ByteAnchor[]): Promise<boolean> {
  for (const { start, data } of anchors) {
    if (!data.equals(await bytesAt(file, { bytes: data.length, start }))) return false
  }
  return true
}

function rowDigest(body: Buffer): string {
  return createHash("sha256").update(body).digest("base64")
}

function sameFile(left: Stats, right: Stats): boolean {
  return left.dev === right.dev && left.ino === right.ino
}

function sameSizeAndTimes(left: Stats, right: Stats): boolean {
  return (
    left.size === right.size && left.mtimeMs === right.mtimeMs && left.ctimeMs === right.ctimeMs
  )
}

type VersionState = "current" | "changing" | "stale"

async function versionState(
  path: string,
  { stamp, anchors }: FileVersion,
  file?: FileHandle,
  previous?: FileVersion,
): Promise<VersionState> {
  const current = await stat(path)
  if (!sameFile(current, stamp) || current.size < stamp.size) return "stale"
  if (sameSizeAndTimes(current, stamp)) return "current"
  const handle = file ?? (await open(path, READ_FLAGS))
  try {
    if (file === undefined && !sameFile(await handle.stat(), stamp)) return "stale"
    if (!(await matchesAnchors(handle, anchors))) return "stale"
    if (previous !== undefined && !(await matchesAnchors(handle, previous.anchors))) return "stale"
    const after = await stat(path)
    if (!sameFile(after, current) || after.size < current.size) return "stale"
    if (current.size === stamp.size) return "changing"
    return after.size > current.size || sameSizeAndTimes(after, current) ? "current" : "changing"
  } finally {
    if (file === undefined) await handle.close()
  }
}

function parseRow(line: string): JsonObject | undefined {
  try {
    const row: unknown = JSON.parse(line)
    if (isObject(row)) return row
  } catch {}
  return undefined
}

class TranscriptChanged extends Error {
  constructor(message = "the transcript changed during indexing") {
    super(message)
  }
}

function indexingFailure(state: Exclude<VersionState, "current">): Error {
  return state === "changing"
    ? new TranscriptChanged()
    : new Error("the transcript changed during indexing")
}

interface IndexWalk<Row> {
  begin(previous: JsonlIndex<Row> | undefined): void
  row(row: Row, data: JsonObject, replaced: Row | undefined): void
  end(index: JsonlIndex<Row>): void
}

async function refreshIndex<Row>(
  path: string,
  cached: JsonlIndex<Row> | undefined,
  describe: (data: JsonObject, range: RowRange, body: Buffer) => readonly [string, Row] | undefined,
  walk?: IndexWalk<Row>,
): Promise<JsonlIndex<Row>> {
  const file = await open(path, READ_FLAGS)
  try {
    const stamp = await file.stat()
    if (!stamp.isFile()) throw new Error("the transcript is not a regular file")
    let previous: JsonlIndex<Row> | undefined
    if (cached !== undefined && sameFile(stamp, cached.stamp)) {
      if (sameSizeAndTimes(stamp, cached.stamp)) {
        const state = await versionState(path, cached, file)
        if (state === "current") return cached
        throw indexingFailure(state)
      }
      if (stamp.size > cached.stamp.size && (await matchesAnchors(file, cached.anchors))) {
        previous = cached
      }
    }
    const anchors = await captureAnchors(file, stamp.size)
    walk?.begin(previous)
    const updates = new Map<string, Row>()
    let leaf = previous?.leaf
    let complete = previous?.complete ?? 0
    let offset = previous?.stamp.size ?? 0
    if (offset < stamp.size) {
      const buffer = Buffer.allocUnsafe(Math.min(256 * 1024, stamp.size - offset))
      while (offset < stamp.size) {
        const { bytesRead } = await file.read(
          buffer,
          0,
          Math.min(buffer.length, stamp.size - offset),
          offset,
        )
        if (bytesRead === 0) break
        const chunk = buffer.subarray(0, bytesRead)
        let from = 0
        for (let end = chunk.indexOf(10); end !== -1; end = chunk.indexOf(10, from)) {
          const range = { bytes: offset + end - complete, start: complete }
          complete = offset + end + 1
          const body = range.start < offset ? await bytesAt(file, range) : chunk.subarray(from, end)
          from = end + 1
          const data = parseRow(body.toString("utf8"))
          if (data === undefined) continue
          const row = describe(data, range, body)
          if (row === undefined) continue
          walk?.row(row[1], data, updates.get(row[0]) ?? previous?.rows.get(row[0]))
          updates.set(row[0], row[1])
          leaf = row[0]
        }
        offset += bytesRead
      }
    }
    const version = { anchors, stamp }
    const state =
      offset === stamp.size ? await versionState(path, version, file, previous) : "stale"
    if (state !== "current") throw indexingFailure(state)
    const rows = previous?.rows
    if (rows !== undefined) for (const [uuid, row] of updates) rows.set(uuid, row)
    const index = { ...version, complete, leaf, rows: rows ?? updates }
    walk?.end(index)
    return index
  } finally {
    await file.close()
  }
}

const REREAD_PAUSE_MS = 10
export const CHANGE_WAIT_MS = (AGENT_STREAM_REPLAY_TIMEOUT_MS * 3) / 4

interface ChangeWait {
  expired(): boolean
  pause(): Promise<void>
}

function changeWait(clock: TranscriptClock): ChangeWait {
  const start = clock.now()
  return {
    expired: () => clock.now() >= start + CHANGE_WAIT_MS,
    pause: () => clock.sleep(REREAD_PAUSE_MS),
  }
}

async function refreshIndexAcrossAppends<Row>(
  path: string,
  label: string,
  cached: JsonlIndex<Row> | undefined,
  describe: (data: JsonObject, range: RowRange, body: Buffer) => readonly [string, Row] | undefined,
  wait: ChangeWait,
  walk?: IndexWalk<Row>,
): Promise<JsonlIndex<Row>> {
  for (;;) {
    try {
      return await refreshIndex(path, cached, describe, walk)
    } catch (error) {
      if (!(error instanceof TranscriptChanged)) throw error
    }
    if (wait.expired()) {
      throw new TranscriptChanged(
        `${label} changed during indexing and stayed changed past the read's ${CHANGE_WAIT_MS} ms wait`,
      )
    }
    await wait.pause()
  }
}

type SettledState = Exclude<VersionState, "changing"> | "unsettled"

async function stateAcrossAppends(
  path: string,
  version: FileVersion,
  wait: ChangeWait,
  file?: FileHandle,
): Promise<SettledState> {
  for (;;) {
    const state = await versionState(path, version, file)
    if (state !== "changing") return state
    if (wait.expired()) return "unsettled"
    await wait.pause()
  }
}

function unsettledReason(file: string): string {
  return `${file} stayed changed in place, without growing, past the read's ${CHANGE_WAIT_MS} ms wait`
}

type AppendEvent = Extract<ModEvent, { kind: "append" }>
type AppendType = "user" | "attachment" | "system"

interface IndexedAssistant {
  readonly id: string
  readonly model: string | undefined
  readonly index: number | undefined
  readonly summarized: boolean
  readonly shows: boolean
  readonly calls?: readonly (readonly [id: string, name: string | undefined])[]
}

interface IndexedAppend {
  readonly type: AppendType
  readonly door: AppendEvent["door"]
  readonly requiresVisibility: boolean
  readonly claimable?: true
  readonly cardOrigin?: string
  readonly onlyClaimed?: true
  readonly onlyRecorded?: true
  readonly results?: readonly { readonly index: number; readonly toolCallId: string }[]
  readonly sourceToolAssistantUuid?: string
}

interface NativeRow extends RowRange {
  readonly uuid: string
  readonly digest: string
  readonly time: number | undefined
  readonly takesPlace: boolean
  readonly parent: string | undefined
  readonly assistant?: IndexedAssistant
  readonly append?: IndexedAppend
  readonly eventOrigin?: string
  readonly compact?: true
  readonly summaryFor?: string
  readonly turnStart?: true
}

interface ResponseGroup {
  readonly id: string
  readonly model: string | undefined
  readonly rows: { readonly row: NativeRow; readonly index: number; readonly summarized: boolean }[]
  shows: boolean
  identity?: ClaudeRowIdentity
}

type NativeMessage = {
  readonly timestamp: number | undefined
} & (
  | { readonly role: "assistant"; readonly streamId: string; readonly group: ResponseGroup }
  | {
      readonly role: "user"
      readonly streamId: string
      readonly tag: string
      readonly row: NativeRow
      readonly card?: true
      readonly sender?: ClaudeRowSender
    }
  | {
      readonly role: "toolResult"
      readonly row: NativeRow
      readonly toolCallId: string
      readonly toolName: string | undefined
      readonly index: number
    }
  | {
      readonly role: "event"
      readonly id: string
      readonly origin: string
      readonly row: NativeRow
      readonly summary?: NativeRow | undefined
      readonly card?: true
      readonly sender?: ClaudeRowSender
    }
)

function claimedCardText(content: readonly ModContentBlock[]): string | undefined {
  return paneCardText(content) ?? writtenCardText(content)
}

function nativeAppend(
  data: JsonObject,
  type: AppendType,
  uuid: string,
  time: number | undefined,
  child: boolean,
): { readonly event: AppendEvent; readonly requiresVisibility: boolean } | undefined {
  if (data["isCompactSummary"] === true) return undefined
  const isMeta = data["isMeta"] === true
  let content: ModContentBlock[]
  let door: AppendEvent["door"]
  let requiresVisibility = false
  if (type === "user") {
    const message = data["message"]
    if (!isObject(message) || message["role"] !== "user") return undefined
    content = contentOf(message["content"])
    const results = content.filter((block) => block.type === "tool_result")
    if (results.length > 0) {
      content = results
      door = "tool-result"
    } else {
      const command = claudeEchoedCommandLine(content)
      const standaloneText = content.length === 1 ? content[0]?.["text"] : undefined
      const source = data["promptSource"]
      requiresVisibility =
        source === "plugin" ||
        (source === undefined &&
          typeof standaloneText === "string" &&
          standaloneText.trimStart().startsWith("<system-reminder>") &&
          claudeMidTurnMessage(standaloneText) === undefined)
      const lastText = content.findLast((block) => block.type === "text")?.["text"]
      door =
        command !== undefined ||
        (typeof lastText === "string" && /^<(?:bash-|local-command-)/.test(lastText))
          ? "command"
          : "prompt"
    }
  } else if (type === "system" && data["subtype"] === "local_command") {
    content = contentOf(data["content"])
    door = "command"
  } else if (type === "attachment") {
    const attachment = data["attachment"]
    if (!isObject(attachment) || attachment["type"] !== "queued_command") return undefined
    const rendered = data["rendered"]
    const first: unknown = Array.isArray(rendered) ? rendered[0] : undefined
    content = isObject(first) ? contentOf(first["content"]) : []
    const text = content[0]?.["text"]
    if (typeof text !== "string" || claudeMidTurnMessage(text) === undefined) return undefined
    door = "delivery"
  } else {
    return undefined
  }
  const submitted = type === "user" && typeof data["promptSource"] === "string"
  return {
    event: {
      door,
      ...(time !== undefined && { at: time }),
      kind: "append",
      message: { ...(isMeta && { isMeta }), content, role: "user", type },
      origin:
        isObject(data["origin"]) && typeof data["origin"]["kind"] === "string"
          ? (data["origin"] as unknown as AppendEvent["origin"])
          : { kind: child ? "engine" : "unclassified" },
      ...(submitted && { submitted }),
      uuid,
    },
    requiresVisibility,
  }
}

function describeAssistant(data: JsonObject): IndexedAssistant | undefined {
  const response = claudeResponseRow(data)
  if (response === undefined) return undefined
  let shows = false
  let calls: [string, string | undefined][] | undefined
  for (const block of response.blocks) {
    shows ||= responseBlockShows(block)
    if (block["type"] === "tool_use" && typeof block["id"] === "string") {
      const name = block["name"]
      calls ??= []
      calls.push([block["id"], typeof name === "string" ? name : undefined])
    }
  }
  return {
    ...(calls === undefined ? {} : { calls }),
    id: response.id,
    index: typeof data["apiBlockIndex"] === "number" ? data["apiBlockIndex"] : undefined,
    model: response.model,
    shows,
    summarized: data["thinkingDisplay"] === "summarized",
  }
}

function rowMessage(messages: Iterable<StreamInput>): StreamInput | undefined {
  for (const message of messages) {
    if (message.role === "user" || message.role === "event") return message
  }
  return undefined
}

function describeNativeRow(
  data: JsonObject,
  range: RowRange,
  body: Buffer,
  options: TranscriptOptions,
  tagOf: (uuid: string) => string | undefined,
): readonly [string, NativeRow] | undefined {
  const timeline = claudeTimelineRow(data, options.sessionId, options.child?.agentId)
  if (timeline === undefined) return undefined
  const { compaction, event: projected, takesPlace, time, type, uuid } = timeline
  const { parentUuid, logicalParentUuid } = data
  const parent =
    typeof parentUuid === "string"
      ? parentUuid
      : typeof logicalParentUuid === "string"
        ? logicalParentUuid
        : undefined
  const turnStart = claudePromptTurn(data)?.turn === "started"
  const row = {
    ...range,
    digest: rowDigest(body),
    parent,
    takesPlace,
    time,
    uuid,
    ...(turnStart && { turnStart: true as const }),
  }
  if (compaction === "boundary") {
    return [uuid, { ...row, compact: true, eventOrigin: "Claude Code compaction" }]
  }
  if (compaction === "summary" && typeof parentUuid === "string") {
    return [uuid, { ...row, summaryFor: parentUuid }]
  }
  if (projected !== undefined) return [uuid, { ...row, eventOrigin: projected.origin }]
  if (type === "assistant") {
    const assistant = describeAssistant(data)
    return [uuid, assistant === undefined ? row : { ...row, assistant }]
  }
  const input = nativeAppend(data, type, uuid, time, options.child !== undefined)
  if (input === undefined) return [uuid, row]
  const { event, requiresVisibility } = input
  const append: IndexedAppend = { door: event.door, requiresVisibility, type }
  if (event.door !== "tool-result") {
    const tag = tagOf(uuid)
    const message = rowMessage(options.appendMessages(event, time, "metadata", undefined, tag))
    const claimedCard = claimedCardText(event.message.content)
    const card =
      claimedCard === undefined
        ? undefined
        : rowMessage(options.appendMessages(event, time, "metadata", claimedCard, tag))
    return [
      uuid,
      {
        ...row,
        append: {
          ...append,
          ...(card !== undefined && { claimable: true as const }),
          ...(card?.role === "event" && { cardOrigin: card.origin }),
          ...(message === undefined && card !== undefined && { onlyClaimed: true as const }),
          ...(message === undefined && card === undefined && { onlyRecorded: true as const }),
        },
        ...(message?.role === "event" && { eventOrigin: message.origin }),
      },
    ]
  }
  const results = event.message.content.flatMap((block, index) => {
    for (const message of options.appendMessages(
      { ...event, message: { ...event.message, content: [block] } },
      time,
      "metadata",
    )) {
      if (message.role === "toolResult" && message.toolCallId !== undefined)
        return [{ index, toolCallId: message.toolCallId }]
    }
    return []
  })
  if (results.length === 0) return [uuid, row]
  const source = data["sourceToolAssistantUUID"]
  const sourceToolAssistantUuid =
    typeof source === "string" && source === parentUuid ? source : undefined
  return [
    uuid,
    {
      ...row,
      append: {
        ...append,
        results,
        ...(sourceToolAssistantUuid !== undefined && { sourceToolAssistantUuid }),
      },
    },
  ]
}

function activeRows(native: JsonlIndex<NativeRow>, child: boolean): Iterable<NativeRow> {
  let inFileOrder = true
  if (!child) {
    let parent: string | undefined
    for (const row of native.rows.values()) {
      if (row.parent !== parent) {
        inFileOrder = false
        break
      }
      parent = row.uuid
    }
    inFileOrder &&= parent === native.leaf
  }
  if (inFileOrder) return { [Symbol.iterator]: () => native.rows.values() }
  const chain: NativeRow[] = []
  const visited = new Set<string>()
  const seenResults = new Set<string>()
  let parentAt: ParentAt | undefined
  let leaf = resumedLeaf(native)
  while (leaf !== undefined) {
    let row = visited.has(leaf) ? undefined : native.rows.get(leaf)
    if (row === undefined) {
      parentAt ??= parentByTime(native, visited)
      row = parentAt(chain.at(-1))
    }
    if (row === undefined) break
    visited.add(row.uuid)
    chain.push(row)
    for (const result of row.append?.results ?? []) seenResults.add(result.toolCallId)
    leaf = row.parent
  }
  if (chain.length === native.rows.size) return chain.reverse()

  const lastBatchResult = new Map<string, number>()
  for (const row of chain) {
    const source = row.append?.sourceToolAssistantUuid
    if (source === undefined || !visited.has(source)) continue
    const call = native.rows.get(source)?.assistant
    if (call === undefined) continue
    lastBatchResult.set(call.id, Math.max(lastBatchResult.get(call.id) ?? 0, row.start))
  }
  if (lastBatchResult.size === 0) return chain.reverse()

  const chainLength = chain.length
  for (const row of native.rows.values()) {
    const { append } = row
    const source = append?.sourceToolAssistantUuid
    if (append?.results === undefined || source === undefined || !visited.has(source)) continue
    if (visited.has(row.uuid)) continue
    const call = native.rows.get(source)
    if (call === undefined || call.start >= row.start) continue
    const response = call.assistant
    if (response?.calls === undefined || row.start >= (lastBatchResult.get(response.id) ?? 0)) {
      continue
    }
    const { calls } = response
    const results = append.results.filter(({ toolCallId }) => {
      if (seenResults.has(toolCallId) || !calls.some(([id]) => id === toolCallId)) return false
      seenResults.add(toolCallId)
      return true
    })
    if (results.length === 0) continue
    chain.push(
      results.length === append.results.length ? row : { ...row, append: { ...append, results } },
    )
  }
  if (chain.length === chainLength) return chain.reverse()
  return chain.sort((left, right) => left.start - right.start)
}

function resumedLeaf({ leaf, rows }: JsonlIndex<NativeRow>): string | undefined {
  if (leaf === undefined) return undefined
  const children = new Map<string, NativeRow[]>()
  for (const row of rows.values()) {
    if (row.parent === undefined) continue
    const siblings = children.get(row.parent)
    if (siblings === undefined) children.set(row.parent, [row])
    else siblings.push(row)
  }
  const seen = new Set([leaf])
  const below = [...(children.get(leaf) ?? [])]
  let newest: NativeRow | undefined
  for (let row = below.pop(); row !== undefined; row = below.pop()) {
    if (seen.has(row.uuid)) continue
    seen.add(row.uuid)
    below.push(...(children.get(row.uuid) ?? []))
    const later =
      newest === undefined ||
      ((row.time ?? Number.NEGATIVE_INFINITY) - (newest.time ?? Number.NEGATIVE_INFINITY) ||
        row.start - newest.start) > 0
    if (later) newest = row
  }
  return newest?.uuid ?? leaf
}

const PARENT_BY_TIME_MS = 5_000

type TimedRow = NativeRow & { readonly time: number }
type ParentAt = (child: NativeRow | undefined) => NativeRow | undefined

function parentByTime({ rows }: JsonlIndex<NativeRow>, walked: ReadonlySet<string>): ParentAt {
  const byTime = [...rows.values()]
    .filter((row): row is TimedRow => row.time !== undefined)
    .reverse()
    .sort((left, right) => left.time - right.time)
  const takenFrom = byTime.map((_, index) => index)
  return (child) => {
    const time = child?.time
    if (time === undefined) return undefined
    let low = 0
    let high = byTime.length
    while (low < high) {
      const middle = (low + high) >>> 1
      if ((byTime[middle]?.time ?? time) <= time) low = middle + 1
      else high = middle
    }
    let found = low - 1
    for (let row = byTime[found]; row !== undefined && walked.has(row.uuid); row = byTime[found]) {
      found = (takenFrom[found] ?? 0) - 1
    }
    for (let index = low - 1; index > found; ) {
      const next = (takenFrom[index] ?? 0) - 1
      takenFrom[index] = found + 1
      index = next
    }
    const row = byTime[found]
    return row !== undefined && time - row.time <= PARENT_BY_TIME_MS ? row : undefined
  }
}

interface TimelinePlaces {
  readonly places: ReadonlyMap<string, number>
  readonly liveFrom: (through: number) => number
}

function timelinePlaces(
  native: JsonlIndex<NativeRow>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): TimelinePlaces {
  const places = new Map<string, number>()
  const chains = new Float64Array(native.rows.size * 3)
  const chain: TimelineChain = { lastSlot: undefined, placed: undefined }
  let offset = 0
  for (const row of native.rows.values()) {
    const kept = identityOf(row.uuid)?.place
    const place = advanceTimeline(chain, kept, row.takesPlace, row.time)
    if (kept !== undefined || row.takesPlace) places.set(row.uuid, place)
    chains[offset++] = row.start
    chains[offset++] = chain.lastSlot ?? Number.NaN
    chains[offset++] = chain.placed ?? Number.NaN
  }
  return {
    places,
    liveFrom(through) {
      for (let at = chains.length - 3; at >= 0; at -= 3) {
        if (!((chains[at] ?? Number.POSITIVE_INFINITY) < through)) continue
        const lastSlot = chains[at + 1]
        const placed = chains[at + 2]
        return advanceTimeline(
          {
            lastSlot: Number.isNaN(lastSlot) ? undefined : lastSlot,
            placed: Number.isNaN(placed) ? undefined : placed,
          },
          undefined,
          false,
          undefined,
        )
      }
      return Number.NEGATIVE_INFINITY
    },
  }
}

function responseKeysOf(messages: readonly NativeMessage[]): Map<string, string> {
  const keys = new Map<string, string>()
  for (const message of messages) {
    if (
      message.role !== "assistant" ||
      message.streamId !== claudeResponseStreamId(message.group.id)
    ) {
      continue
    }
    for (const { row } of message.group.rows) keys.set(row.uuid, message.streamId)
  }
  return keys
}

function transcriptMessages(
  native: JsonlIndex<NativeRow>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
  tagOf: (uuid: string) => string | undefined,
  options: TranscriptOptions,
): NativeMessage[] {
  const chain = activeRows(native, options.child !== undefined)
  const summaries = new Map<string, NativeRow>()
  for (const row of chain) if (row.summaryFor !== undefined) summaries.set(row.summaryFor, row)
  const groups = new Map<string, ResponseGroup>()
  const responses = new Map<string, ResponseGroup>()
  const tools = new Map<string, string>()
  for (const row of chain) {
    const assistant = row.assistant
    if (assistant === undefined) continue
    const { calls, id, index, model, shows, summarized } = assistant
    let group = groups.get(id)
    if (group === undefined) {
      group = { id, model, rows: [], shows }
      groups.set(id, group)
      responses.set(row.uuid, group)
    }
    group.shows ||= shows
    const identity = identityOf(row.uuid)
    if (group.identity === undefined && identity?.stepId !== undefined) group.identity = identity
    for (const [call, name] of calls ?? []) {
      if (name !== undefined) tools.set(call, name)
    }
    group.rows.push({ index: index ?? group.rows.length, row, summarized })
  }

  const messages: NativeMessage[] = []
  const usedSteps = new Set<string>()
  for (const row of chain) {
    const group = responses.get(row.uuid)
    const append = row.append
    const timestamp = row.time
    const recorded =
      append !== undefined && append.results === undefined ? identityOf(row.uuid) : undefined
    if (append !== undefined && recorded?.sender !== undefined) {
      const { card, sender, visible } = recorded
      if (
        (append.requiresVisibility && visible !== true) ||
        !options.canShowNativeAppend(row.uuid, append.door, visible)
      ) {
        continue
      }
      messages.push(
        sender.role === "user"
          ? {
              ...(card === true && { card }),
              role: "user",
              row,
              sender,
              streamId: claudeRowStreamId("user", row.uuid),
              tag: row.uuid,
              timestamp,
            }
          : {
              ...(card === true && { card }),
              id: row.uuid,
              origin: sender.origin,
              role: "event",
              row,
              sender,
              timestamp,
            },
      )
      continue
    }
    if (append?.onlyRecorded === true) continue
    const claimed = append?.claimable === true && identityOf(row.uuid)?.card === true
    const delivered = claimed && tagOf(row.uuid) !== undefined
    const cardOrigin = claimed && !delivered ? append?.cardOrigin : undefined
    if (row.eventOrigin !== undefined && !delivered) {
      const shown = identityOf(row.uuid)?.visible
      if (
        append !== undefined &&
        ((options.child !== undefined && append.requiresVisibility && shown !== true) ||
          !options.canShowNativeAppend(row.uuid, append.door, shown))
      ) {
        continue
      }
      if (row.compact === true && native.leaf === row.uuid) continue
      messages.push({
        role: "event",
        id: row.uuid,
        origin: row.eventOrigin,
        row,
        timestamp,
        ...(summaries.has(row.uuid) && { summary: summaries.get(row.uuid) }),
      })
      continue
    }
    if (group === undefined && append === undefined) continue
    if (append?.onlyClaimed === true && !delivered && cardOrigin === undefined) continue
    const stepId = group?.identity?.stepId
    const kept = stepId !== undefined && !usedSteps.has(stepId) ? group?.identity : undefined
    const identity = group === undefined ? identityOf(row.uuid) : kept
    if (group !== undefined) {
      if (!group.shows) continue
      if (kept?.stepId !== undefined) usedSteps.add(kept.stepId)
      messages.push({
        group,
        role: "assistant",
        streamId:
          kept?.stepId === undefined
            ? claudeResponseStreamId(group.id)
            : claudeStepStreamId(kept.stepId),
        timestamp,
      })
    } else if (append !== undefined) {
      const visible = identity?.visible ?? (tagOf(row.uuid) === undefined ? undefined : true)
      if (
        (append.requiresVisibility && visible !== true) ||
        !options.canShowNativeAppend(row.uuid, append.door, visible)
      ) {
        continue
      }
      if (delivered) {
        messages.push({
          card: true,
          role: "user",
          row,
          streamId: claudeRowStreamId("user", row.uuid),
          tag: row.uuid,
          timestamp,
        })
      } else if (cardOrigin !== undefined) {
        messages.push({
          card: true,
          id: row.uuid,
          origin: cardOrigin,
          role: "event",
          row,
          timestamp,
        })
      } else if (append.results === undefined) {
        messages.push({
          role: "user",
          row,
          streamId: claudeRowStreamId("user", row.uuid),
          tag: row.uuid,
          timestamp,
        })
      } else {
        for (const { index, toolCallId } of append.results) {
          messages.push({
            index,
            role: "toolResult",
            row,
            timestamp,
            toolCallId,
            toolName: tools.get(toolCallId),
          })
        }
      }
    }
  }
  return messages
}

class IndexedRowChanged extends Error {}

async function readRow(file: FileHandle, row: NativeRow): Promise<JsonObject> {
  const body = await bytesAt(file, row)
  if (rowDigest(body) !== row.digest) throw new IndexedRowChanged()
  const data = parseRow(body.toString("utf8"))
  if (data === undefined) throw new Error("an indexed row could not be read")
  return data
}

async function assistantParts(
  takeBody: (row: NativeRow) => Promise<JsonObject>,
  group: ResponseGroup,
): Promise<ClaudeStreamMessage["content"]> {
  const content: Exclude<ClaudeStreamMessage["content"], string>[number][] = []
  let hiddenThinkingShown = false
  for (const { row, summarized } of group.rows.toSorted(
    (left, right) => left.index - right.index,
  )) {
    const data = await takeBody(row)
    const message = data["message"]
    if (!isObject(message) || data["uuid"] !== row.uuid || message["id"] !== group.id) {
      throw new Error("an indexed response could not be read")
    }
    for (const block of contentOf(message["content"])) {
      if (block.type === "text" && typeof block["text"] === "string") {
        if (block["text"] !== "") content.push({ text: block["text"], type: "text" })
      } else if (block.type === "thinking" || block.type === "redacted_thinking") {
        const thinking = summarized && block["thinking"]
        if (typeof thinking === "string" && thinking !== "") {
          content.push({ thinking, type: "thinking" })
        } else if (!hiddenThinkingShown) {
          hiddenThinkingShown = true
          content.push({ thinking: CLAUDE_THINKING_HIDDEN, type: "thinking" })
        }
      } else if (block.type === "tool_use" && typeof block["id"] === "string") {
        content.push(partOf(block))
      }
    }
  }
  return content
}

const PLAN_EDITS: ReadonlySet<string | undefined> = new Set(["TaskCreate", "TaskUpdate"])
const PLAN_ANSWERS_KEPT = AGENT_STREAM_LIMITS.historyMessages + 2

export const PLAN_CHECKPOINT_ROWS = 64
export const PLAN_CHECKPOINTS_MAX = 256
export const PLAN_CHECKPOINT_BYTES = 2 * 1024 * 1024

interface PlanCheckpoint {
  readonly at: number
  readonly plan: ClaudePlan
  readonly bytes: number
}

interface PlanMark {
  readonly rows: number
  readonly checkpoints: readonly PlanCheckpoint[]
  readonly every: number
  readonly bytes: number
  readonly plan: ClaudePlan
  readonly calls: ReadonlySet<string>
  readonly broken: boolean
}

export class PlanIndex {
  readonly rows: NativeRow[] = []
  of: ReadonlyMap<string, NativeRow> | undefined
  broken = false
  #checkpoints: PlanCheckpoint[] = [{ at: 0, bytes: 0, plan: new ClaudePlan() }]
  #calls = new Set<string>()
  #plan = new ClaudePlan()
  #every: number
  #bytes = 0
  readonly #most: number
  readonly #budget: number
  readonly #at: Map<NativeRow, number> | undefined
  #mark: PlanMark | undefined

  constructor(
    options: {
      readonly every?: number
      readonly most?: number
      readonly bytes?: number
      readonly anyOrder?: true
    } = {},
  ) {
    this.#every = options.every ?? PLAN_CHECKPOINT_ROWS
    this.#most = options.most ?? PLAN_CHECKPOINTS_MAX
    this.#budget = options.bytes ?? PLAN_CHECKPOINT_BYTES
    this.#at = options.anyOrder ? new Map() : undefined
  }

  get every(): number {
    return this.#every
  }

  get checkpoints(): readonly PlanCheckpoint[] {
    return this.#checkpoints
  }

  get bytes(): number {
    return this.#bytes
  }

  take(row: NativeRow): boolean {
    let planned = row.turnStart === true
    const calls = row.assistant?.calls?.filter(
      ([, name]) => name !== undefined && PLAN_TOOLS.has(name),
    )
    const results = row.append?.results?.filter(({ toolCallId }) => this.#calls.has(toolCallId))
    if (!planned && !calls?.length && !results?.length) return false
    this.#markOnce()
    for (const [id] of calls ?? []) {
      rememberBounded(this.#calls, id, WORK_ROWS_MAX)
      planned = true
    }
    for (const { toolCallId } of results ?? []) {
      this.#calls.delete(toolCallId)
      planned = true
    }
    return planned
  }

  fold(row: NativeRow, data: JsonObject | undefined): void {
    this.#markOnce()
    const at = this.rows.length
    if (at > 0 && at % this.#every === 0) this.#checkpoint(at)
    this.rows.push(row)
    this.#at?.set(row, at)
    if (row.turnStart === true) this.#plan.turnStarted()
    else if (data !== undefined) this.#plan.row(data)
  }

  position(row: NativeRow): number | undefined {
    if (this.#at !== undefined) return this.#at.get(row)
    let low = 0
    let high = this.rows.length - 1
    while (low <= high) {
      const middle = (low + high) >>> 1
      const found = this.rows[middle]
      if (found === undefined) return undefined
      if (found.start === row.start) return found === row ? middle : undefined
      if (found.start < row.start) low = middle + 1
      else high = middle - 1
    }
    return undefined
  }

  from(target: number): PlanCheckpoint {
    let low = 0
    let high = this.#checkpoints.length - 1
    while (low < high) {
      const middle = (low + high + 1) >>> 1
      if ((this.#checkpoints[middle]?.at ?? Number.POSITIVE_INFINITY) <= target) low = middle
      else high = middle - 1
    }
    return this.#checkpoints[low] ?? { at: 0, bytes: 0, plan: new ClaudePlan() }
  }

  commit(of: ReadonlyMap<string, NativeRow>): void {
    this.of = of
    this.#mark = undefined
  }

  rollback(): void {
    const mark = this.#mark
    if (mark === undefined) return
    this.rows.length = mark.rows
    this.#checkpoints = [...mark.checkpoints]
    this.#every = mark.every
    this.#bytes = mark.bytes
    this.#plan = mark.plan
    this.#calls = new Set(mark.calls)
    this.broken = mark.broken
    this.#mark = undefined
  }

  #markOnce(): void {
    this.#mark ??= {
      broken: this.broken,
      bytes: this.#bytes,
      calls: new Set(this.#calls),
      checkpoints: [...this.#checkpoints],
      every: this.#every,
      plan: this.#plan.clone(),
      rows: this.rows.length,
    }
  }

  #checkpoint(at: number): void {
    const plan = this.#plan.clone()
    const bytes = plan.weight(this.#checkpoints.at(-1)?.plan)
    this.#checkpoints.push({ at, bytes, plan })
    this.#bytes += bytes
    while (
      this.#checkpoints.length > 1 &&
      (this.#checkpoints.length > this.#most || this.#bytes > this.#budget)
    ) {
      this.#every *= 2
      let previous: ClaudePlan | undefined
      this.#bytes = 0
      this.#checkpoints = this.#checkpoints
        .filter((checkpoint) => checkpoint.at % this.#every === 0)
        .map((checkpoint) => {
          const weight = checkpoint.plan.weight(previous)
          previous = checkpoint.plan
          this.#bytes += weight
          return { ...checkpoint, bytes: weight }
        })
    }
  }
}

async function rebuiltPlans(file: FileHandle, native: JsonlIndex<NativeRow>): Promise<PlanIndex> {
  const plans = new PlanIndex({ anyOrder: true })
  for (const row of native.rows.values()) {
    if (!plans.take(row)) continue
    plans.fold(row, row.turnStart === true ? undefined : await readRow(file, row))
  }
  plans.commit(native.rows)
  return plans
}

function planFold(plans: PlanIndex, readBody: (row: NativeRow) => Promise<JsonObject>) {
  let plan: ClaudePlan | undefined
  let next = 0
  const answers = new Map<string, PlanView | null>()
  const answer = (id: string, view: PlanView | undefined): void =>
    rememberBoundedEntry(answers, id, view ?? null, PLAN_ANSWERS_KEPT)
  return async (
    row: NativeRow,
    toolCallId: string,
    data: JsonObject,
  ): Promise<PlanView | undefined> => {
    if (answers.has(toolCallId)) return answers.get(toolCallId) ?? undefined
    const target = plans.position(row)
    if (target === undefined) return undefined
    if (plan === undefined || target < next || target - next > plans.every) {
      const checkpoint = plans.from(target)
      plan = checkpoint.plan.clone()
      next = checkpoint.at
    }
    for (; next <= target; next += 1) {
      const planned = plans.rows[next]
      if (planned === undefined) break
      if (planned.turnStart === true) {
        plan.turnStarted()
        continue
      }
      plan.row(planned === row ? data : await readBody(planned), answer)
      for (const { toolCallId: id } of planned.append?.results ?? []) {
        if (!answers.has(id)) answer(id, undefined)
      }
    }
    return answers.get(toolCallId) ?? undefined
  }
}

function indexedBodies(
  file: FileHandle,
  options: TranscriptOptions,
  tagOf: (uuid: string) => string | undefined,
  plans: PlanIndex | undefined,
  candidates: readonly NativeMessage[] | undefined,
) {
  const upcoming = new Set<NativeRow>()
  if (plans !== undefined && candidates !== undefined) {
    for (const candidate of candidates) {
      if (candidate.role === "assistant") {
        for (const { row } of candidate.group.rows) upcoming.add(row)
      } else {
        upcoming.add(candidate.row)
      }
    }
  }
  const pending = new Map<NativeRow, JsonObject>()
  let pendingBytes = 0
  const takeBody = async (row: NativeRow): Promise<JsonObject> => {
    upcoming.delete(row)
    const saved = pending.get(row)
    if (saved === undefined) return readRow(file, row)
    pending.delete(row)
    pendingBytes -= row.bytes
    return saved
  }
  const planned =
    plans === undefined
      ? undefined
      : planFold(plans, async (row) => {
          const saved = pending.get(row)
          if (saved !== undefined) return saved
          const data = await readRow(file, row)
          if (upcoming.has(row) && pendingBytes + row.bytes <= AGENT_STREAM_LIMITS.historyBytes) {
            pending.set(row, data)
            pendingBytes += row.bytes
          }
          return data
        })
  let lastAppend:
    | {
        readonly row: NativeRow
        readonly event: AppendEvent
        readonly record: ClaudeToolRecord | undefined
      }
    | undefined
  return async (message: NativeMessage): Promise<StreamInput> => {
    if (message.role === "assistant") {
      const { group, role, streamId, timestamp } = message
      return {
        content: await assistantParts(takeBody, group),
        ...(group.model === undefined ? {} : { model: group.model }),
        provider: CLAUDE_PROVIDER,
        role,
        streamId,
        timestamp,
      }
    }
    const { row, timestamp } = message
    if (message.role === "event" && row.append === undefined) {
      if (row.compact) {
        const summary =
          message.summary === undefined ? undefined : await readRow(file, message.summary)
        const saved = summary?.["message"]
        const content =
          isObject(saved) && typeof saved["content"] === "string" ? saved["content"] : undefined
        return {
          eventKind: "compaction",
          role: "event",
          id: message.id,
          origin: message.origin,
          timestamp,
          ...(content === undefined ? {} : { content }),
        }
      }
      const event = readClaudeTranscriptEvent(
        await readRow(file, row),
        message.id,
        timestamp,
        options.child !== undefined,
      )
      if (event === undefined) throw new Error("an indexed event no longer produces a message")
      return event
    }
    const { append } = row
    if (append === undefined) throw new Error("an indexed append has no body")
    if (lastAppend?.row !== row) {
      const data = await takeBody(row)
      const input = nativeAppend(data, append.type, row.uuid, row.time, options.child !== undefined)
      if (data["uuid"] !== row.uuid || input === undefined) {
        throw new Error("an indexed append could not be read")
      }
      const view =
        message.role === "toolResult" && planned !== undefined && PLAN_EDITS.has(message.toolName)
          ? await planned(row, message.toolCallId, data)
          : undefined
      const record = claudeToolRecord(data, (id) =>
        message.role === "toolResult" && id === message.toolCallId ? view : undefined,
      )
      lastAppend = { event: input.event, record, row }
    }
    let event: ClaudeAppendEvent = lastAppend.event
    if (message.role === "toolResult") {
      const block = event.message.content[message.index]
      if (block === undefined || block["tool_use_id"] !== message.toolCallId) {
        throw new Error("an indexed tool result could not be read")
      }
      const tool = message.toolName
      event = {
        ...event,
        message: { ...event.message, content: [block] },
        origin: { kind: "tool", ...(tool === undefined ? {} : { tool }) },
        ...(lastAppend.record === undefined ? {} : { result: lastAppend.record }),
      }
    }
    const claimedCard =
      message.role !== "toolResult" && message.card === true
        ? claimedCardText(event.message.content)
        : undefined
    for (const body of options.appendMessages(
      event,
      timestamp,
      undefined,
      claimedCard,
      tagOf(row.uuid),
      message.role === "toolResult" ? undefined : message.sender,
    )) {
      return body
    }
    throw new Error("an indexed append no longer produces a message")
  }
}

function readSender(value: unknown): ClaudeRowSender | undefined {
  if (!isObject(value)) return undefined
  if (value["role"] === "user") return { role: "user" }
  const { origin } = value
  return value["role"] === "event" && typeof origin === "string"
    ? { origin, role: "event" }
    : undefined
}

function describeIdentity(data: JsonObject): readonly [string, ClaudeRowIdentity] | undefined {
  const { at, card, dispatchMessageId, place, stepId, uuid, visible } = data
  if (typeof uuid !== "string" || typeof at !== "number" || !Number.isFinite(at)) return undefined
  const sender = readSender(data["sender"])
  return [
    uuid,
    {
      at,
      ...(card === true && { card }),
      ...(typeof dispatchMessageId === "string" && { dispatchMessageId }),
      ...(typeof place === "number" && Number.isFinite(place) && { place }),
      ...(sender !== undefined && { sender }),
      ...(typeof stepId === "string" && { stepId }),
      uuid,
      ...(typeof visible === "boolean" && { visible }),
    },
  ]
}

export async function pruneClaudeTranscriptAnnotations(configDir: string): Promise<void> {
  const projects = join(configDir, "projects")
  const entries = await readdir(projects, { withFileTypes: true })
  const candidates = new Map<string, { index: string; before: Stats }>()
  for (const entry of entries) {
    if (!entry.isFile() || !entry.name.startsWith(".") || !entry.name.endsWith(ANNOTATION_SUFFIX)) {
      continue
    }
    const sessionId = entry.name.slice(1, -ANNOTATION_SUFFIX.length)
    if (!isNativeClaudeSessionId(sessionId)) continue
    const index = join(projects, entry.name)
    const before = await lstat(index).catch(() => undefined)
    if (before?.isFile()) candidates.set(`${sessionId}.jsonl`, { index, before })
  }
  if (candidates.size === 0) return

  for (const entry of entries) {
    try {
      const listing = readClaudeProject<string[]>(projects, entry, readdir)
      if (listing === undefined) continue
      const names = await listing
      if (names === undefined) continue
      for (const name of names) candidates.delete(name)
    } catch {
      return
    }
    if (candidates.size === 0) return
  }

  for (const { index, before } of candidates.values()) {
    try {
      const after = await lstat(index)
      if (sameFile(before, after) && sameSizeAndTimes(before, after)) await unlink(index)
    } catch {}
  }
}

export function createClaudeTranscript(options: TranscriptOptions): ClaudeTranscript {
  const { child, clock = REAL_TIME, configDir, sessionId } = options
  const projects = join(configDir, "projects")
  const index = join(projects, `.${sessionId}${ANNOTATION_SUFFIX}`)
  if (child === undefined) void pruneClaudeTranscriptAnnotations(configDir).catch(() => {})
  let pending = new Map<string, ClaudeRowIdentity>()
  let writing: ReadonlyMap<string, ClaudeRowIdentity> | undefined
  let reading: Promise<ClaudeTranscriptRead | undefined> | undefined
  let seenTranscript = child !== undefined
  let path: string | undefined
  let native: JsonlIndex<NativeRow> | undefined
  let identities: JsonlIndex<ClaudeRowIdentity> | undefined
  let identitiesInFlight: ReadonlyMap<string, ClaudeRowIdentity> | undefined
  let plans: PlanIndex | undefined
  let planCommits = 0
  const planWalk: IndexWalk<NativeRow> | undefined =
    child !== undefined
      ? undefined
      : {
          begin(previous) {
            if (previous === undefined || plans?.of !== previous.rows) plans = new PlanIndex()
            else plans.rollback()
          },
          row(row, data, replaced) {
            const current = plans
            if (current === undefined || current.broken) return
            const was = replaced !== undefined && current.position(replaced) !== undefined
            const planned = current.take(row)
            if (replaced !== undefined && (was || planned)) current.broken = true
            else if (planned) current.fold(row, data)
          },
          end(index) {
            plans?.commit(index.rows)
            planCommits += 1
          },
        }

  async function plansFor(
    file: FileHandle,
    snapshot: JsonlIndex<NativeRow>,
  ): Promise<PlanIndex | undefined> {
    if (child !== undefined) return undefined
    const current = plans
    if (current !== undefined && current.of === snapshot.rows && !current.broken) return current
    const commits = planCommits
    const rebuilt = await rebuiltPlans(file, snapshot)
    if (commits === planCommits && native?.rows === snapshot.rows) plans = rebuilt
    return rebuilt
  }

  const identityIn = (
    uuid: string,
    inFlight: ReadonlyMap<string, ClaudeRowIdentity> | undefined,
    annotations: JsonlIndex<ClaudeRowIdentity> | undefined,
  ): ClaudeRowIdentity | undefined =>
    pending.get(uuid) ?? writing?.get(uuid) ?? inFlight?.get(uuid) ?? annotations?.rows.get(uuid)

  async function locateTranscript(): Promise<string | undefined> {
    if (path !== undefined) return path
    const found =
      child === undefined ? await findClaudeTranscript(configDir, sessionId, true) : await childAt()
    path ??= found
    return path
  }

  async function childAt(): Promise<string | undefined> {
    if (child === undefined) return undefined
    const found = await stat(child.path).catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return undefined
      throw error
    })
    if (found === undefined) return undefined
    if (!found.isFile()) throw new Error("the subagent's transcript is not a regular file")
    return child.path
  }

  const flush = async (): Promise<void> => {
    const batch = pending
    pending = new Map()
    writing = batch
    let waitingForOwner = false
    try {
      const source = await locateTranscript()
      const owner =
        source === undefined
          ? undefined
          : await stat(source).catch((error: NodeJS.ErrnoException) => {
              if (error.code !== "ENOENT") throw error
              if (path === source) path = undefined
              return undefined
            })
      if (owner === undefined) {
        waitingForOwner = true
      } else {
        if (!owner.isFile()) throw new Error("the native transcript is not a regular file")
        const lines = [...batch.values()].map((entry) => JSON.stringify(entry)).join("\n")
        const file = await open(index, ANNOTATION_WRITE_FLAGS, 0o600)
        try {
          await file.writeFile(`${lines}\n`)
        } finally {
          await file.close()
        }
      }
    } catch {
      options.warn("the live view could not write this Claude session's row identities")
    } finally {
      writing = undefined
    }
    const moreArrived = pending.size > 0
    if (waitingForOwner) {
      for (const [uuid, identity] of pending) batch.set(uuid, identity)
      while (batch.size > AGENT_STREAM_LIMITS.historyMessages) {
        const oldest = batch.keys().next()
        if (oldest.done) break
        batch.delete(oldest.value)
      }
      pending = batch
    }
    if (moreArrived) void flush()
  }

  const readFailed = child === undefined ? TRANSCRIPT_READ_FAILED : CHILD_RECORD_READ_FAILED
  const sourceName = child === undefined ? "the transcript" : "the subagent's record"

  const warnRead = (error: unknown): undefined => {
    options.warn(`${readFailed} — ${messageFor(error)}`)
    return undefined
  }

  async function refreshIdentities(wait: ChangeWait): Promise<void> {
    if (child !== undefined) return
    const inFlight = writing
    try {
      identities = await refreshIndexAcrossAppends(
        index,
        "the row-identity index",
        identities,
        describeIdentity,
        wait,
      )
    } catch (error) {
      const failure = error as NodeJS.ErrnoException
      if (failure.code !== "ENOENT" || identities !== undefined) throw error
    }
    identitiesInFlight = inFlight
  }

  async function read(): Promise<ClaudeTranscriptRead | undefined> {
    const wait = changeWait(clock)
    const source = await locateTranscript()
    if (source === undefined) {
      if (seenTranscript) throw new Error("the native transcript is missing")
      return {
        liveFrom: () => Number.POSITIVE_INFINITY,
        messages: [],
        responseKeys: () => new Map(),
        withMessageBodies: (use) =>
          use(async () => {
            throw new Error("an empty transcript has no indexed body")
          }),
      }
    }
    seenTranscript = true
    if (writing === undefined && pending.size > 0) void flush()
    await refreshIdentities(wait)
    const inFlight = identitiesInFlight
    const annotations = identities
    const identityOf = (uuid: string): ClaudeRowIdentity | undefined =>
      identityIn(uuid, inFlight, annotations)
    const tagOf = (uuid: string): string | undefined =>
      options.tagFor?.(uuid) ?? identityOf(uuid)?.dispatchMessageId
    const snapshot = await refreshIndexAcrossAppends(
      source,
      sourceName,
      native,
      (data, range, body) => describeNativeRow(data, range, body, options, tagOf),
      wait,
      planWalk,
    ).catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") path = undefined
      native = undefined
      throw error
    })
    native = snapshot
    const rejectSnapshot = (): undefined => {
      if (native?.rows === snapshot.rows) native = undefined
      return undefined
    }
    const refuseSnapshot = (state: Exclude<SettledState, "current">): undefined => {
      rejectSnapshot()
      if (state === "stale") return undefined
      return warnRead(new TranscriptChanged(unsettledReason(sourceName)))
    }
    const { liveFrom, places } = timelinePlaces(snapshot, identityOf)
    const messages = transcriptMessages(snapshot, identityOf, tagOf, options)
    let responseKeys: Map<string, string> | undefined
    return {
      dispatchMessageIdOf: (message) =>
        message.role !== "user" || message.tag === undefined ? undefined : tagOf(message.tag),
      positionOf: (message) => {
        const row = message.role === "assistant" ? message.group.rows[0]?.row : message.row
        const at = row === undefined ? undefined : places.get(row.uuid)
        return at === undefined ? undefined : { at }
      },
      liveFrom,
      messages,
      responseKeys: () => {
        responseKeys ??= responseKeysOf(messages)
        return responseKeys
      },
      async withMessageBodies(use, candidates) {
        try {
          const file = await open(source, READ_FLAGS)
          try {
            if (!sameFile(await file.stat(), snapshot.stamp)) return rejectSnapshot()
            const before = await stateAcrossAppends(source, snapshot, wait, file)
            if (before !== "current") return refuseSnapshot(before)
            const result = await use(
              indexedBodies(file, options, tagOf, await plansFor(file, snapshot), candidates),
            )
            if (annotations !== undefined) {
              const state = await stateAcrossAppends(index, annotations, wait)
              if (state === "stale") return undefined
              if (state === "unsettled") {
                return warnRead(new TranscriptChanged(unsettledReason("the row-identity index")))
              }
            }
            const after = await stateAcrossAppends(source, snapshot, wait, file)
            return after === "current" ? result : refuseSnapshot(after)
          } finally {
            await file.close()
          }
        } catch (error) {
          if (error instanceof IndexedRowChanged) return rejectSnapshot()
          return warnRead(error)
        }
      },
    }
  }

  return {
    noteRow(identity) {
      if (child !== undefined || !isNativeClaudeSessionId(sessionId)) return
      pending.set(identity.uuid, identity)
      if (writing === undefined) void flush()
    },
    placeOf(uuid) {
      return identityIn(uuid, identitiesInFlight, identities)?.place
    },
    readIdentities() {
      return refreshIdentities(changeWait(clock)).catch(warnRead)
    },
    read() {
      if (reading !== undefined) return reading
      reading = read()
        .catch(warnRead)
        .finally(() => {
          reading = undefined
        })
      return reading
    },
  }
}
