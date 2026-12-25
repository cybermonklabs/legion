import { createHash } from "node:crypto"
import { constants, type Stats } from "node:fs"
import { type FileHandle, lstat, open, readdir, stat, unlink } from "node:fs/promises"
import { dirname, join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { AGENT_STREAM_LIMITS, AGENT_STREAM_REPLAY_TIMEOUT_MS } from "@legion/contracts"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { AgentStreamHistoryRead } from "@legion/pi-shared/agent-stream"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import {
  CLAUDE_PROVIDER,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStream,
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
import { claudeEchoedCommandLine, claudeMidTurnMessage } from "./claude-rows"
import { findClaudeTranscript, isNativeClaudeSessionId, readClaudeProject } from "./claude-session"
import {
  type ClaudeTimelineType,
  claudeResponseRow,
  claudeTimelineRow,
  readClaudeTranscriptEvent,
  responseBlockShows,
  type TimelineChain,
  timelineStep,
} from "./claude-transcript-events"
import { paneCardText } from "./legion-inbox"

export const TRANSCRIPT_READ_FAILED =
  "the live view could not read this Claude session's transcript"

export interface TranscriptClock {
  now(): number
  sleep(ms: number): Promise<void>
}

const REAL_TIME: TranscriptClock = {
  now: () => performance.now(),
  sleep: (ms) => delay(ms),
}

interface TranscriptOptions {
  readonly configDir: string
  readonly sessionId: string
  readonly appendMessages: ClaudeAgentStream["appendMessages"]
  readonly canShowNativeAppend: ClaudeAgentStream["canShowNativeAppend"]
  readonly tagFor?: (uuid: string) => string | undefined
  readonly liveHolds?: (uuid: string) => boolean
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
  readonly checkpoint?: Checkpoint | undefined
}

interface Checkpoint {
  readonly read: boolean
  readonly leaf: string | undefined
  readonly explicit: boolean
  readonly withdrawn: boolean
  readonly last: string | undefined
  readonly newest: string | undefined
  readonly newestStamp: string
}

const UNREAD: Checkpoint = {
  explicit: false,
  last: undefined,
  leaf: undefined,
  newest: undefined,
  newestStamp: "",
  read: false,
  withdrawn: false,
}

type CheckpointFold<Row> = (
  checkpoint: Checkpoint | undefined,
  data: JsonObject,
  row: Row | undefined,
) => Checkpoint | undefined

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

type VersionState = "current" | "changing" | Stale

type Stale = "replaced" | "truncated" | "rewritten"

async function versionState(
  path: string,
  { stamp, anchors }: FileVersion,
  file?: FileHandle,
  previous?: FileVersion,
): Promise<VersionState> {
  const current = await stat(path)
  if (!sameFile(current, stamp)) return "replaced"
  if (current.size < stamp.size) return "truncated"
  if (sameSizeAndTimes(current, stamp)) return "current"
  const handle = file ?? (await open(path, READ_FLAGS))
  try {
    if (file === undefined && !sameFile(await handle.stat(), stamp)) return "replaced"
    if (!(await matchesAnchors(handle, anchors))) return "rewritten"
    if (previous !== undefined && !(await matchesAnchors(handle, previous.anchors))) {
      return "rewritten"
    }
    const after = await stat(path)
    if (!sameFile(after, current)) return "replaced"
    if (after.size < current.size) return "truncated"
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

class TranscriptChanged extends Error {}

function indexingFailure(label: string, state: Exclude<VersionState, "current"> | "short"): Error {
  switch (state) {
    case "changing":
      return new TranscriptChanged(
        `${label}'s times moved during indexing while its size did not grow`,
      )
    case "replaced":
      return new Error(`${label} was replaced during indexing: its path names another file`)
    case "truncated":
      return new Error(
        `${label} was truncated during indexing: it is shorter than at the last look`,
      )
    case "rewritten":
      return new Error(
        `${label} was rewritten in place during indexing: its anchored bytes changed`,
      )
    case "short":
      return new Error(
        `${label}'s reads ended during indexing short of the size the pass began with`,
      )
  }
}

async function refreshIndex<Row>(
  path: string,
  label: string,
  cached: JsonlIndex<Row> | undefined,
  describe: (data: JsonObject, range: RowRange, body: Buffer) => readonly [string, Row] | undefined,
  strict = false,
  fold?: CheckpointFold<Row>,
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
        throw indexingFailure(label, state)
      }
      if (stamp.size > cached.stamp.size && (await matchesAnchors(file, cached.anchors))) {
        previous = cached
      }
    }
    const anchors = await captureAnchors(file, stamp.size)
    const updates = new Map<string, Row>()
    let leaf = previous?.leaf
    let checkpoint = previous?.checkpoint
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
          if (data === undefined) {
            if (strict) throw new Error("the native transcript holds an invalid complete row")
            continue
          }
          const row = describe(data, range, body)
          if (fold !== undefined) checkpoint = fold(checkpoint, data, row?.[1])
          if (row === undefined) continue
          updates.set(row[0], row[1])
          leaf = row[0]
        }
        offset += bytesRead
      }
    }
    const version = { anchors, stamp }
    const state =
      offset === stamp.size ? await versionState(path, version, file, previous) : "short"
    if (state !== "current") throw indexingFailure(label, state)
    const rows = previous?.rows
    if (rows === undefined) return { ...version, checkpoint, complete, leaf, rows: updates }
    for (const [uuid, row] of updates) rows.set(uuid, row)
    return { ...version, checkpoint, complete, leaf, rows }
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
  fold?: CheckpointFold<Row>,
): Promise<JsonlIndex<Row>> {
  for (;;) {
    try {
      return await refreshIndex(path, label, cached, describe, false, fold)
    } catch (error) {
      if (!(error instanceof TranscriptChanged)) throw error
    }
    if (wait.expired()) {
      throw new TranscriptChanged(
        `${label}'s times kept moving during indexing while its size did not grow, past the read's ${CHANGE_WAIT_MS} ms wait`,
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
  readonly id: string | undefined
  readonly displayId?: string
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
  readonly type: ClaudeTimelineType
  readonly digest: string
  readonly time: number | undefined
  readonly stamp?: string
  readonly forkBriefing?: true
  readonly takesPlace: boolean
  readonly parent: string | undefined
  readonly restored?: true
  readonly assistant?: IndexedAssistant
  readonly append?: IndexedAppend
  readonly eventOrigin?: string
  readonly compact?: true
  readonly summaryFor?: string
}

interface ResponseGroup {
  id: string | undefined
  readonly nativeStreamId: string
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
    const legion = data["legion"]
    if (isObject(legion) && legion["repair"] === "lost_row") {
      content = contentOf(attachment["prompt"])
      if (content.length === 0) return undefined
    } else {
      const rendered = data["rendered"]
      const first: unknown = Array.isArray(rendered) ? rendered[0] : undefined
      content = isObject(first) ? contentOf(first["content"]) : []
      const text = content[0]?.["text"]
      if (typeof text !== "string" || claudeMidTurnMessage(text) === undefined) return undefined
    }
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
          : { kind: "unclassified" },
      ...(submitted && { submitted }),
      uuid,
    },
    requiresVisibility,
  }
}

function responseIdOf(message: JsonObject): string | undefined {
  const { id } = message
  return typeof id === "string" && id !== "" ? id : undefined
}

function responseKey(
  uuid: string,
  { id }: IndexedAssistant,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): string {
  if (id !== undefined) return `id:${id}`
  const stepId = identityOf(uuid)?.stepId
  return stepId === undefined ? `row:${uuid}` : `step:${stepId}`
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
  const { id } = response
  const legion = data["legion"]
  const displayId = isObject(legion) ? legion["display_id"] : undefined
  return {
    ...(calls === undefined ? {} : { calls }),
    ...(id === undefined && typeof displayId === "string" && displayId !== "" && { displayId }),
    id,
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
  const timeline = claudeTimelineRow(data, options.sessionId)
  if (timeline === undefined) return undefined
  const { compaction, event: projected, parent, repair, takesPlace, time, type, uuid } = timeline
  const { attachment, parentUuid, timestamp } = data
  const row = {
    ...range,
    digest: rowDigest(body),
    ...(type === "attachment" &&
      isObject(attachment) &&
      attachment["type"] === "fork_briefing" && { forkBriefing: true as const }),
    parent,
    ...(repair === "restored" && { restored: true as const }),
    ...(typeof timestamp === "string" && { stamp: timestamp }),
    takesPlace,
    time,
    type,
    uuid,
  }
  if (repair === "gap") return [uuid, row]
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
  const input = nativeAppend(data, type, uuid, time)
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

function readCheckpoint(
  checkpoint: Checkpoint | undefined,
  data: JsonObject,
  row: NativeRow | undefined,
): Checkpoint | undefined {
  const kept = checkpoint ?? UNREAD
  if (row !== undefined) {
    if (row.forkBriefing === true) return checkpoint
    return {
      ...kept,
      explicit: false,
      last: row.uuid,
      ...(row.compact === true && { leaf: undefined }),
      ...(row.stamp !== undefined &&
        row.stamp > kept.newestStamp && { newest: row.uuid, newestStamp: row.stamp }),
      withdrawn: false,
    }
  }
  if (data["type"] !== "last-prompt" || !Object.hasOwn(data, "leafUuid")) return checkpoint
  const { explicit, leafUuid } = data
  if (typeof leafUuid === "string" && leafUuid !== "") {
    return {
      ...kept,
      explicit: explicit === true || (kept.explicit && kept.leaf === leafUuid),
      leaf: leafUuid,
      read: true,
      withdrawn: false,
    }
  }
  if (leafUuid === null && explicit === true) {
    return { ...kept, explicit: false, leaf: undefined, read: true, withdrawn: true }
  }
  return { ...kept, read: true }
}

function reaches(rows: ReadonlyMap<string, NativeRow>, from: NativeRow, to: string): boolean {
  const seen = new Set<string>()
  for (let at = from.uuid; !seen.has(at); ) {
    if (at === to) return true
    seen.add(at)
    const parent = rows.get(at)?.parent
    if (parent === undefined) return false
    at = parent
  }
  return false
}

function newestDescendant(rows: ReadonlyMap<string, NativeRow>, of: NativeRow): NativeRow {
  const known = new Map<string, boolean>([[of.uuid, true]])
  const descends = (row: NativeRow): boolean => {
    const path: string[] = []
    let found = false
    for (let at: string | undefined = row.uuid; at !== undefined; at = rows.get(at)?.parent) {
      const answer = known.get(at)
      if (answer !== undefined) {
        found = answer
        break
      }
      known.set(at, false)
      path.push(at)
    }
    for (const each of path) known.set(each, found)
    return found
  }
  let newest = of
  let at = ""
  for (const row of rows.values()) {
    if (row.uuid === of.uuid || row.stamp === undefined || row.stamp < at || !descends(row))
      continue
    newest = row
    at = row.stamp
  }
  return newest
}

function nearestTurn(rows: ReadonlyMap<string, NativeRow>, from: NativeRow): NativeRow | undefined {
  const seen = new Set<string>()
  for (let row: NativeRow | undefined = from; row !== undefined && !seen.has(row.uuid); ) {
    if (row.type === "user" || row.type === "assistant") return row
    seen.add(row.uuid)
    row = row.parent === undefined ? undefined : rows.get(row.parent)
  }
  return undefined
}

function resumedLeaf(native: JsonlIndex<NativeRow>): NativeRow | undefined {
  const { checkpoint, rows } = native
  const last = checkpoint?.last === undefined ? undefined : rows.get(checkpoint.last)
  if (last === undefined || checkpoint?.withdrawn === true) return undefined
  const named = checkpoint?.leaf === undefined ? undefined : rows.get(checkpoint.leaf)
  let from: NativeRow
  if (named !== undefined) {
    from =
      checkpoint?.explicit !== true && last.uuid !== named.uuid && reaches(rows, last, named.uuid)
        ? last
        : named
  } else {
    from =
      checkpoint?.read !== true &&
      checkpoint?.newest !== undefined &&
      checkpoint.newest !== last.uuid
        ? newestDescendant(rows, last)
        : last
  }
  const turn = nearestTurn(rows, from)
  if (turn === undefined) return from
  return turn.time === undefined ? undefined : turn
}

function rowsAfterLeaf(
  native: JsonlIndex<NativeRow>,
  leaf: NativeRow,
  walked: Set<string>,
): NativeRow[] {
  const children = new Map<string, NativeRow[]>()
  for (const row of native.rows.values()) {
    if (row.parent === undefined || row.type === "user" || row.type === "assistant") continue
    const siblings = children.get(row.parent)
    if (siblings === undefined) children.set(row.parent, [row])
    else siblings.push(row)
  }
  const after: NativeRow[] = []
  const queue = [leaf.uuid]
  for (let next = queue.shift(); next !== undefined; next = queue.shift()) {
    for (const child of children.get(next) ?? []) {
      if (walked.has(child.uuid)) continue
      walked.add(child.uuid)
      after.push(child)
      queue.push(child.uuid)
    }
  }
  return after.sort(
    (left, right) =>
      (left.time ?? Number.NEGATIVE_INFINITY) - (right.time ?? Number.NEGATIVE_INFINITY) || 0,
  )
}

const MISSING_PARENT_WINDOW_MS = 5_000

function rowBeforeMissingParent(
  native: JsonlIndex<NativeRow>,
  row: NativeRow,
  walked: ReadonlySet<string>,
): NativeRow | undefined {
  if (row.time === undefined) return undefined
  let closest: NativeRow | undefined
  let gap = Number.POSITIVE_INFINITY
  for (const candidate of native.rows.values()) {
    if (walked.has(candidate.uuid) || candidate.time === undefined) continue
    const before = row.time - candidate.time
    if (before < 0 || before > MISSING_PARENT_WINDOW_MS || before >= gap) continue
    closest = candidate
    gap = before
  }
  return closest
}

function activeRows(
  native: JsonlIndex<NativeRow>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): NativeRow[] {
  const leaf = resumedLeaf(native)
  if (leaf === undefined) return []
  const visited = new Set<string>()
  const chain = chainTo(native, leaf, visited, identityOf)
  return chain.concat(rowsAfterLeaf(native, leaf, visited))
}

function chainTo(
  native: JsonlIndex<NativeRow>,
  leaf: NativeRow,
  visited: Set<string>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): NativeRow[] {
  const chain: NativeRow[] = []
  const seenResults = new Set<string>()
  let step: NativeRow | undefined = leaf
  while (step !== undefined) {
    visited.add(step.uuid)
    chain.push(step)
    for (const result of step.append?.results ?? []) seenResults.add(result.toolCallId)
    if (step.parent === undefined) break
    const parent = native.rows.get(step.parent)
    step =
      parent === undefined || visited.has(parent.uuid)
        ? rowBeforeMissingParent(native, step, visited)
        : parent
  }
  const lastBatchResult = new Map<string, number>()
  for (const row of chain) {
    const source = row.append?.sourceToolAssistantUuid
    if (source === undefined || !visited.has(source)) continue
    const call = native.rows.get(source)?.assistant
    if (call === undefined) continue
    const response = responseKey(source, call, identityOf)
    lastBatchResult.set(response, Math.max(lastBatchResult.get(response) ?? 0, row.start))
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
    if (
      response?.calls === undefined ||
      row.start >= (lastBatchResult.get(responseKey(source, response, identityOf)) ?? 0)
    ) {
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

interface TimelinePlaces {
  readonly places: ReadonlyMap<string, number>
  readonly chains: readonly (readonly [start: number, chain: TimelineChain])[]
}

function timelinePlaces(
  native: JsonlIndex<NativeRow>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): TimelinePlaces {
  const places = new Map<string, number>()
  const rests = new Map<string, number>()
  const chains: (readonly [start: number, chain: TimelineChain])[] = []
  let chain: TimelineChain = { lastSlot: undefined, placed: undefined }
  for (const row of native.rows.values()) {
    const kept = identityOf(row.uuid)?.place
    const restsOn = row.parent === undefined ? undefined : rests.get(row.parent)
    const step = timelineStep(
      chain,
      kept,
      row.takesPlace,
      row.time,
      row.restored === true ? { after: restsOn } : undefined,
    )
    chain = step.chain
    if (kept !== undefined || row.takesPlace || step.behind === true) {
      places.set(row.uuid, step.place)
    }
    const rest = step.slot ? restsOn : step.place
    if (rest !== undefined) rests.set(row.uuid, rest)
    chains.push([row.start, chain])
  }
  return { chains, places }
}

function responseKeysOf(messages: readonly NativeMessage[]): Map<string, string> {
  const keys = new Map<string, string>()
  for (const message of messages) {
    if (message.role !== "assistant" || message.streamId !== message.group.nativeStreamId) {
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
  const chain = activeRows(native, identityOf)
  const summaries = new Map<string, NativeRow>()
  for (const row of chain) if (row.summaryFor !== undefined) summaries.set(row.summaryFor, row)
  const byId = new Map<string, ResponseGroup>()
  const byStep = new Map<string, ResponseGroup>()
  const responses = new Map<string, ResponseGroup>()
  const tools = new Map<string, string>()
  for (const row of chain) {
    const assistant = row.assistant
    if (assistant === undefined) continue
    const { calls, displayId, id, index, model, shows, summarized } = assistant
    const identity = identityOf(row.uuid)
    const stepId = identity?.stepId
    if (identity !== undefined && stepId === undefined) continue
    const stepGroup = stepId === undefined ? undefined : byStep.get(stepId)
    let group =
      id === undefined
        ? stepGroup
        : (byId.get(id) ?? (stepGroup?.id === undefined ? stepGroup : undefined))
    if (group === undefined) {
      const nativeStreamId =
        id !== undefined
          ? claudeResponseStreamId(id)
          : displayId !== undefined
            ? `a:legion:${displayId}`
            : `a:native-row:${row.uuid}`
      group = { id, model, nativeStreamId, rows: [], shows }
      responses.set(row.uuid, group)
    }
    if (id !== undefined) {
      group.id ??= id
      byId.set(id, group)
    }
    if (stepId !== undefined && !byStep.has(stepId)) byStep.set(stepId, group)
    group.shows ||= shows
    if (group.identity === undefined && identity?.stepId !== undefined) group.identity = identity
    for (const [call, name] of calls ?? []) {
      if (name !== undefined) tools.set(call, name)
    }
    group.rows.push({ index: index ?? group.rows.length, row, summarized })
  }

  const messages: NativeMessage[] = []
  const usedSteps = new Set<string>()
  for (const row of chain) {
    if (options.liveHolds?.(row.uuid) === true) break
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
      if (
        append !== undefined &&
        !options.canShowNativeAppend(row.uuid, append.door, identityOf(row.uuid)?.visible)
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
          kept?.stepId === undefined ? group.nativeStreamId : claudeStepStreamId(kept.stepId),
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
  file: FileHandle,
  group: ResponseGroup,
): Promise<ClaudeStreamMessage["content"]> {
  const content: Exclude<ClaudeStreamMessage["content"], string>[number][] = []
  let hiddenThinkingShown = false
  for (const { row, summarized } of group.rows.toSorted(
    (left, right) => left.index - right.index,
  )) {
    const data = await readRow(file, row)
    const message = data["message"]
    if (
      !isObject(message) ||
      data["uuid"] !== row.uuid ||
      responseIdOf(message) !== row.assistant?.id
    ) {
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

function indexedBodies(
  file: FileHandle,
  options: TranscriptOptions,
  tagOf: (uuid: string) => string | undefined,
) {
  let lastAppend: { readonly row: NativeRow; readonly event: AppendEvent } | undefined
  return async (message: NativeMessage): Promise<StreamInput> => {
    if (message.role === "assistant") {
      const { group, role, streamId, timestamp } = message
      return {
        content: await assistantParts(file, group),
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
          role: "event",
          id: message.id,
          origin: message.origin,
          timestamp,
          ...(content === undefined ? {} : { content }),
        }
      }
      const event = readClaudeTranscriptEvent(await readRow(file, row), message.id, timestamp)
      if (event === undefined) throw new Error("an indexed event no longer produces a message")
      return event
    }
    const { append } = row
    if (append === undefined) throw new Error("an indexed append has no body")
    if (lastAppend?.row !== row) {
      const data = await readRow(file, row)
      const input = nativeAppend(data, append.type, row.uuid, row.time)
      if (data["uuid"] !== row.uuid || input === undefined) {
        throw new Error("an indexed append could not be read")
      }
      lastAppend = { event: input.event, row }
    }
    let { event } = lastAppend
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

export async function readClaudeNativeUserRows(
  configDir: string,
  sessionId: string,
): Promise<ReadonlySet<string>> {
  const written = new Set<string>()
  for (const rows of await readNativeCopies(configDir, sessionId, nativeUserRow)) {
    for (const [uuid, merged] of rows) {
      written.add(uuid)
      for (const each of merged) written.add(each)
    }
  }
  return written
}

export interface NativeSendText {
  readonly text: string
  readonly at: number | undefined
}

export async function readClaudeNativeSendTexts(
  configDir: string,
  sessionId: string,
): Promise<readonly NativeSendText[]> {
  const texts: NativeSendText[] = []
  for (const rows of await readNativeCopies(configDir, sessionId, nativeSendTexts)) {
    for (const row of rows.values()) texts.push(...row)
  }
  return texts
}

async function readNativeCopies<Row>(
  configDir: string,
  sessionId: string,
  describe: (data: JsonObject) => readonly [string, Row] | undefined,
): Promise<readonly ReadonlyMap<string, Row>[]> {
  if (!isNativeClaudeSessionId(sessionId))
    throw new Error("the native transcript needs a session id")
  const projects = join(configDir, "projects")
  const entries = await readdir(projects, { withFileTypes: true })
  const copies: ReadonlyMap<string, Row>[] = []
  for (const entry of entries) {
    const reading = readClaudeProject(projects, entry, async (project) => {
      const path = join(project, `${sessionId}.jsonl`)
      try {
        return (await refreshIndex(path, "the transcript", undefined, describe, true)).rows
      } catch (error) {
        if (!(error instanceof TranscriptChanged)) throw error
      }
      return (await refreshIndex(path, "the transcript", undefined, describe, true)).rows
    })
    if (reading === undefined) continue
    try {
      const rows = await reading
      if (rows !== undefined) copies.push(rows)
    } catch (error) {
      if (!hasErrnoCode(error, "ENOENT")) throw error
    }
  }
  if (copies.length === 0) throw new Error("this session's native transcript could not be found")
  return copies
}

function nativeSendTexts(
  data: JsonObject,
): readonly [string, readonly NativeSendText[]] | undefined {
  const uuid = data["uuid"]
  if (typeof uuid !== "string" || uuid === "") return undefined
  const message = data["message"]
  const texts: string[] = []
  if (data["type"] === "user" && isObject(message) && message["role"] === "user") {
    texts.push(blocksText(contentOf(message["content"])))
  } else if (data["type"] === "attachment") {
    const attachment = data["attachment"]
    if (!isObject(attachment) || attachment["type"] !== "queued_command") return undefined
    texts.push(blocksText(contentOf(attachment["prompt"])))
    const rendered = data["rendered"]
    const first: unknown = Array.isArray(rendered) ? rendered[0] : undefined
    const words = claudeMidTurnMessage(
      blocksText(isObject(first) ? contentOf(first["content"]) : []),
    )
    if (words !== undefined) texts.push(words)
  } else {
    return undefined
  }
  const timestamp = data["timestamp"]
  const parsed = typeof timestamp === "string" ? Date.parse(timestamp) : Number.NaN
  const at = Number.isFinite(parsed) ? parsed : undefined
  return [uuid, texts.filter((text) => text !== "").map((text) => ({ text, at }))]
}

function blocksText(content: readonly ModContentBlock[]): string {
  const pieces: string[] = []
  for (const block of content) {
    const text = block["text"]
    if (block.type === "text" && typeof text === "string") pieces.push(text)
  }
  return pieces.join("\n")
}

function nativeUserRow(data: JsonObject): readonly [string, readonly string[]] | undefined {
  const message = data["message"]
  const uuid = data["uuid"]
  if (
    data["type"] !== "user" ||
    !isObject(message) ||
    message["role"] !== "user" ||
    typeof uuid !== "string" ||
    uuid === ""
  ) {
    return undefined
  }
  return [uuid, mergedSendUuids(data)]
}

export interface RowSyncFile {
  stat(): Promise<{ readonly dev: number; readonly ino: number; readonly size: number }>
  read(
    buffer: Uint8Array,
    offset: number,
    length: number,
    position: number,
  ): Promise<{ readonly bytesRead: number }>
  sync(): Promise<void>
  close(): Promise<void>
}

export interface RowSyncFiles {
  open(path: string): Promise<RowSyncFile>
  stat(path: string): Promise<{ readonly dev: number; readonly ino: number }>
}

const NODE_ROW_SYNC_FILES: RowSyncFiles = { open: (path) => open(path, "r"), stat }

export const ROW_SYNC_WAIT_MS = 10_000
const ROW_SYNC_POLL_MS = 20
const ROW_SYNC_CHUNK_BYTES = 256 * 1024

function writtenInputs(data: JsonObject): readonly string[] {
  const row = nativeUserRow(data)
  if (row !== undefined) return [row[0], ...row[1]]
  const attachment = data["attachment"]
  if (
    data["type"] !== "attachment" ||
    !isObject(attachment) ||
    attachment["type"] !== "queued_command"
  ) {
    return []
  }
  const source = attachment["source_uuid"]
  return typeof source === "string" && source !== "" ? [source] : []
}

export interface RowSyncFailure {
  readonly file: string
  readonly size: number
  readonly directory: boolean
}

export interface RowSyncFailures {
  of(file: string): RowSyncFailure | undefined
  record(failure: RowSyncFailure): Promise<void>
}

export class TranscriptRowMissingError extends Error {
  constructor() {
    super("the Send's row has not reached Claude Code's transcript")
    this.name = "TranscriptRowMissingError"
  }
}

export type SyncedRows = ReadonlySet<string> | (() => ReadonlySet<string>)

export interface NativeRowSync {
  sync(rows: SyncedRows, failures: RowSyncFailures): Promise<"synced" | "failed">
  held(rows: SyncedRows, failures: RowSyncFailures): Promise<boolean>
  holds(rows: SyncedRows): Promise<boolean>
  close(): Promise<void>
}

function joinChunks(chunks: readonly Uint8Array[], length: number): Uint8Array {
  const joined = new Uint8Array(length)
  let at = 0
  for (const chunk of chunks) {
    joined.set(chunk, at)
    at += chunk.length
  }
  return joined
}

export function claudeTranscriptRowSync(
  locate: () => Promise<string | undefined>,
  files: RowSyncFiles = NODE_ROW_SYNC_FILES,
  clock: TranscriptClock = REAL_TIME,
): NativeRowSync {
  interface Reader {
    readonly path: string
    readonly inode: string
    readonly handle: RowSyncFile
    offset: number
    readonly written: Map<string, number>
  }
  let reader: Reader | undefined
  let closed = false
  const directoriesSynced = new Set<string>()
  const decoder = new TextDecoder()
  let running: Promise<unknown> = Promise.resolve()

  const exclusive = <T>(step: () => Promise<T>): Promise<T> => {
    const next = running.then(step)
    running = next.catch(() => undefined)
    return next
  }

  const readerOf = async (path: string): Promise<Reader> => {
    const named = await files.stat(path)
    if (reader?.path === path && reader.inode === `${named.dev}:${named.ino}`) return reader
    const replaced = reader
    reader = undefined
    await replaced?.handle.close().catch(() => undefined)
    const handle = await files.open(path)
    const opened = await handle.stat().catch(async (error: unknown) => {
      await handle.close().catch(() => undefined)
      throw error
    })
    reader = {
      path,
      inode: `${opened.dev}:${opened.ino}`,
      handle,
      offset: 0,
      written: new Map(),
    }
    return reader
  }

  const readOn = async (current: Reader, size: number): Promise<void> => {
    let carried: Uint8Array[] = []
    let carriedLength = 0
    let position = current.offset
    while (position < size) {
      const chunk = new Uint8Array(Math.min(ROW_SYNC_CHUNK_BYTES, size - position))
      const { bytesRead } = await current.handle.read(chunk, 0, chunk.length, position)
      if (bytesRead === 0) return
      position += bytesRead
      const read = chunk.subarray(0, bytesRead)
      let start = 0
      for (let end = read.indexOf(10); end >= 0; end = read.indexOf(10, start)) {
        const tail = read.subarray(start, end)
        const line =
          carriedLength === 0 ? tail : joinChunks([...carried, tail], carriedLength + tail.length)
        const data = parseRow(decoder.decode(line))
        for (const input of data === undefined ? [] : writtenInputs(data)) {
          current.written.set(input, current.offset)
        }
        current.offset += line.length + 1
        carried = []
        carriedLength = 0
        start = end + 1
      }
      if (start < read.length) {
        carried.push(read.subarray(start))
        carriedLength += read.length - start
      }
    }
  }

  const rowOf = async (
    wanted: SyncedRows,
  ): Promise<{ current: Reader; path: string; start: number } | undefined> => {
    if (closed) throw new Error("the session ended, and its transcript's row sync with it")
    const path = await locate()
    if (path === undefined) return undefined
    const current = await readerOf(path)
    const { size } = await current.handle.stat()
    if (size < current.offset) {
      current.offset = 0
      current.written.clear()
    }
    const rows = typeof wanted === "function" ? wanted() : wanted
    const rowStart = (): number | undefined => {
      const starts = [...rows].flatMap((row) => current.written.get(row) ?? [])
      return starts.length === 0 ? undefined : Math.max(...starts)
    }
    if (rowStart() === undefined) await readOn(current, size)
    const start = rowStart()
    return start === undefined ? undefined : { current, path, start }
  }

  const heldBy = (failures: RowSyncFailures, inode: string, start: number): boolean => {
    const failed = failures.of(inode)
    return failed !== undefined && (failed.directory || start < failed.size)
  }

  const syncOnce = async (
    wanted: SyncedRows,
    failures: RowSyncFailures,
  ): Promise<"synced" | "failed" | undefined> => {
    const row = await rowOf(wanted)
    if (row === undefined) return undefined
    const { current, path, start } = row
    const { inode } = current
    if (heldBy(failures, inode, start)) return "failed"
    try {
      await current.handle.sync()
    } catch {
      const after = await current.handle.stat().then(
        (stats) => stats.size,
        () => Number.MAX_SAFE_INTEGER,
      )
      await failures.record({ file: inode, size: after, directory: false }).catch(() => undefined)
      return "failed"
    }
    if (directoriesSynced.has(inode)) return "synced"
    const directory = await files.open(dirname(path))
    try {
      await directory.sync()
    } catch {
      await failures.record({ file: inode, size: 0, directory: true }).catch(() => undefined)
      return "failed"
    } finally {
      await directory.close().catch(() => undefined)
    }
    directoriesSynced.add(inode)
    return "synced"
  }

  const untilRow = async <T>(step: () => Promise<T | undefined>): Promise<T> => {
    const deadline = clock.now() + ROW_SYNC_WAIT_MS
    for (;;) {
      const outcome = await exclusive(step)
      if (outcome !== undefined) return outcome
      if (clock.now() >= deadline) {
        throw new TranscriptRowMissingError()
      }
      await clock.sleep(ROW_SYNC_POLL_MS)
    }
  }

  return {
    sync: (wanted, failures) => untilRow(() => syncOnce(wanted, failures)),
    held: (wanted, failures) =>
      untilRow(async () => {
        const row = await rowOf(wanted)
        return row === undefined ? undefined : heldBy(failures, row.current.inode, row.start)
      }),
    holds: (wanted) => exclusive(async () => (await rowOf(wanted)) !== undefined),
    close: () =>
      exclusive(async () => {
        closed = true
        const open = reader
        reader = undefined
        await open?.handle.close()
      }),
  }
}

function mergedSendUuids(data: JsonObject): readonly string[] {
  const merged = data["mergedSendUuids"]
  return Array.isArray(merged)
    ? merged.filter((each): each is string => typeof each === "string" && each !== "")
    : []
}

export function createClaudeTranscript(options: TranscriptOptions): ClaudeTranscript {
  const { clock = REAL_TIME, configDir, sessionId } = options
  const projects = join(configDir, "projects")
  const index = join(projects, `.${sessionId}${ANNOTATION_SUFFIX}`)
  void pruneClaudeTranscriptAnnotations(configDir).catch(() => {})
  let pending = new Map<string, ClaudeRowIdentity>()
  let writing: ReadonlyMap<string, ClaudeRowIdentity> | undefined
  let reading: Promise<ClaudeTranscriptRead | undefined> | undefined
  let seenTranscript = false
  let path: string | undefined
  let native: JsonlIndex<NativeRow> | undefined
  let identities: JsonlIndex<ClaudeRowIdentity> | undefined
  let identitiesInFlight: ReadonlyMap<string, ClaudeRowIdentity> | undefined

  const identityIn = (
    uuid: string,
    inFlight: ReadonlyMap<string, ClaudeRowIdentity> | undefined,
    annotations: JsonlIndex<ClaudeRowIdentity> | undefined,
  ): ClaudeRowIdentity | undefined =>
    pending.get(uuid) ?? writing?.get(uuid) ?? inFlight?.get(uuid) ?? annotations?.rows.get(uuid)

  async function locateTranscript(): Promise<string | undefined> {
    if (path !== undefined) return path
    const found = await findClaudeTranscript(configDir, sessionId, true)
    path ??= found
    return path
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

  const warnRead = (error: unknown): undefined => {
    options.warn(`${TRANSCRIPT_READ_FAILED} — ${messageFor(error)}`)
    return undefined
  }

  async function refreshIdentities(wait: ChangeWait): Promise<void> {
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
      "the transcript",
      native,
      (data, range, body) => describeNativeRow(data, range, body, options, tagOf),
      wait,
      readCheckpoint,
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
      if (state !== "unsettled") return undefined
      return warnRead(new TranscriptChanged(unsettledReason("the transcript")))
    }
    const { chains, places } = timelinePlaces(snapshot, identityOf)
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
      liveFrom: (through) => {
        let before: TimelineChain | undefined
        for (const [start, chain] of chains) if (start < through) before = chain
        return before === undefined
          ? Number.NEGATIVE_INFINITY
          : timelineStep(before, undefined, false, undefined).place
      },
      messages,
      responseKeys: () => {
        responseKeys ??= responseKeysOf(messages)
        return responseKeys
      },
      async withMessageBodies(use) {
        try {
          const file = await open(source, READ_FLAGS)
          try {
            if (!sameFile(await file.stat(), snapshot.stamp)) return rejectSnapshot()
            const before = await stateAcrossAppends(source, snapshot, wait, file)
            if (before !== "current") return refuseSnapshot(before)
            const result = await use(indexedBodies(file, options, tagOf))
            if (annotations !== undefined) {
              const state = await stateAcrossAppends(index, annotations, wait)
              if (state === "unsettled") {
                return warnRead(new TranscriptChanged(unsettledReason("the row-identity index")))
              }
              if (state !== "current") return undefined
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
      if (!isNativeClaudeSessionId(sessionId)) return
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
