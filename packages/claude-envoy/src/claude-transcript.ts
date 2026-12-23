import { createHash } from "node:crypto"
import { constants, type Stats } from "node:fs"
import { type FileHandle, lstat, open, readdir, stat, unlink } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_REPLAY_WAIT_MS,
  type AgentStreamToolResultView,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type { AgentStreamHistoryRead } from "@legion/pi-shared/agent-stream"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import {
  CLAUDE_PROVIDER,
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStream,
  type ClaudeRowIdentity,
  type ClaudeRowSender,
  type ClaudeStreamMessage,
  claudeCallPart,
  claudeResponseStreamId,
  claudeRowStreamId,
  claudeStepStreamId,
  type StreamInput,
  writtenCardText,
} from "./agent-stream-claude"
import { claudeEchoedCommandLine, claudeMidTurnMessage } from "./claude-rows"
import { findClaudeTranscript, isNativeClaudeSessionId, readClaudeProject } from "./claude-session"
import type { ClaudeNoticeChildren } from "./claude-task-notifications"
import { claudeResultView } from "./claude-tool-kinds"
import {
  claudeResponseRow,
  claudeTimelineRow,
  type KeptPlace,
  readClaudeTranscriptEvent,
  responseBlockShows,
  SLOTS_PER_MS,
  type TimelineChain,
  timelineStep,
} from "./claude-transcript-events"
import { paneCardText } from "./legion-inbox"

/** The transcript-read warning before the error detail. */
export const TRANSCRIPT_READ_FAILED =
  "the live view could not read this Claude session's transcript"

/** The clock a read's wait reads: `now` in milliseconds, monotonic, and `sleep`, which resolves
 * once `ms` of it have passed. */
export interface TranscriptClock {
  now(): number
  sleep(ms: number): Promise<void>
}

/** Real time, the clock a read's wait reads unless its options name another. */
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
  /** The children a task notification names (`ClaudeSessionRecords.noticeChildren`), read as a
   *  page draws the notice. */
  readonly children?: ClaudeNoticeChildren
  readonly warn: (text: string) => void
  /** The clock each read's wait reads; `REAL_TIME` when absent. */
  readonly clock?: TranscriptClock
}

type TranscriptRead = AgentStreamHistoryRead<NativeMessage, StreamInput>

/** A read of the transcript, with where a byte of it stands on the conversation's timeline. */
export interface ClaudeTranscriptRead extends TranscriptRead {
  /** The place above every row this read holds that starts before byte `through` of the
   *  transcript: a row that starts there or later stands at it or above. */
  readonly liveFrom: (through: number) => number
  /** The transcript key (`claudeResponseStreamId`) this read draws each response row under, by row
   *  uuid, for every response no step identity named when the read was made. The map holds no
   *  reference to the read, so a caller can keep it after the read is gone. */
  readonly responseKeys: () => ReadonlyMap<string, string>
}

export interface ClaudeTranscript {
  read(): Promise<ClaudeTranscriptRead | undefined>
  noteRow(identity: ClaudeRowIdentity): void
  /** The place the row's identity keeps (`ClaudeRowIdentity`'s `place` and `slot`): one this
   *  process noted, or one on disk as the last read of the identities found it. */
  placeOf(uuid: string): KeptPlace | undefined
  /** Reads the identities on disk, so `placeOf` answers for earlier processes' rows. It settles
   *  once the read ends, and a failed read is warned of. */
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

/** Appends are the steady path. Sample the head, middle and old end to detect common
 * rewrites without re-reading the prefix. These samples cannot prove the whole prefix matched. */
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

/** Where a file stands against a version indexed earlier.
 * `current`: unchanged, or grown by appends that kept the anchored bytes.
 * `stale`: proven rewritten, replaced or truncated, which no later look can clear.
 * `changing`: the same size as at the last look, with moved times and anchors that still match,
 * as an append leaves it between its time update and its size update, and as a same-size rewrite
 * in place that kept the anchored bytes does; only growth tells the two apart. */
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
    // The anchors are within the captured cutoff, so growth during the check is fine.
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
  } catch {
    // A malformed complete line cannot identify a turn.
  }
  return undefined
}

/** The file was `changing` during a read: an append in progress, or a rewrite in place that kept
 * the anchored bytes. */
class TranscriptChanged extends Error {
  constructor(message = "the transcript changed during indexing") {
    super(message)
  }
}

/** What an index pass throws for a file it did not find `current`. Only a `changing` file may
 * settle on a later pass; a stale one is proven rewritten, replaced or truncated. */
function indexingFailure(state: Exclude<VersionState, "current">): Error {
  return state === "changing"
    ? new TranscriptChanged()
    : new Error("the transcript changed during indexing")
}

async function refreshIndex<Row>(
  path: string,
  cached: JsonlIndex<Row> | undefined,
  describe: (data: JsonObject, range: RowRange, body: Buffer) => readonly [string, Row] | undefined,
): Promise<JsonlIndex<Row>> {
  // The mod writes regular files. Do not wait for a writer if a path now names a pipe.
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
          // A split line is fetched once when its newline arrives. No raw tail is retained or
          // scanned again as another chunk (or a later append) extends it.
          const body = range.start < offset ? await bytesAt(file, range) : chunk.subarray(from, end)
          from = end + 1
          const data = parseRow(body.toString("utf8"))
          if (data === undefined) continue
          const row = describe(data, range, body)
          if (row === undefined) continue
          updates.set(row[0], row[1])
          leaf = row[0]
        }
        offset += bytesRead
      }
    }
    const version = { anchors, stamp }
    // A read that ends short of the size the pass began with found the file truncated.
    const state =
      offset === stamp.size ? await versionState(path, version, file, previous) : "stale"
    if (state !== "current") throw indexingFailure(state)
    // Readers take their own message metadata before an await; no reader keeps this map.
    const rows = previous?.rows
    if (rows === undefined) return { ...version, complete, leaf, rows: updates }
    for (const [uuid, row] of updates) rows.set(uuid, row)
    return { ...version, complete, leaf, rows }
  } finally {
    await file.close()
  }
}

/** A stat can land inside another process's append: Linux moves a file's modification and change
 * times when a write starts and grows its size only as the write copies its bytes, so for that
 * moment an append looks like a rewrite in place. On Linux 6.18.55 under runc, with one process
 * appending 4096-byte rows 1 ms apart and another stat'ing the file at most 5 ms apart, six runs of
 * about 10,000 such windows each had longest windows of 65, 130, 236, 390, 1,002 and 1,231 ms; in
 * the worst run the median window was 0.019 ms, the 99th percentile 45.2 ms and the 99.9th 210 ms.
 * So a read that finds its file changed in place looks again every REREAD_PAUSE_MS until the file
 * grows or proves rewritten, for at most CHANGE_WAIT_MS, measured on the reader's clock
 * (`TranscriptOptions.clock`): the longest a session works on a replay before it answers
 * (AGENT_STREAM_REPLAY_WAIT_MS), three quarters of the 2 s the first replay waits on, which covers
 * the longest window measured and leaves a quarter for the read itself. A longer wait gains
 * nothing: the replay's deadline has passed by then, and a later replay reads again. A change
 * still unsettled past the wait fails the read with its warning. */
const REREAD_PAUSE_MS = 10
export const CHANGE_WAIT_MS = AGENT_STREAM_REPLAY_WAIT_MS

/** One read's wait on the reader's clock: `expired` once CHANGE_WAIT_MS have passed since the read
 * began, and `pause` for REREAD_PAUSE_MS between two looks at a changing file. */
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

/** `refreshIndex`, read again while it finds the file `changing`, until the read's wait expires,
 * where the error names the file by `label`. A failed pass leaves `cached` as it was, so each pass
 * starts from the same index. A proven rewrite, replacement, truncation or short read fails the
 * read at once: no later look clears it, and a pass from that `cached` could join rows of two
 * versions. */
async function refreshIndexAcrossAppends<Row>(
  path: string,
  label: string,
  cached: JsonlIndex<Row> | undefined,
  describe: (data: JsonObject, range: RowRange, body: Buffer) => readonly [string, Row] | undefined,
  wait: ChangeWait,
): Promise<JsonlIndex<Row>> {
  for (;;) {
    try {
      return await refreshIndex(path, cached, describe)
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

/** `versionState` after the read's wait: a file still `changing` when the wait expires is
 * `unsettled`. */
type SettledState = Exclude<VersionState, "changing"> | "unsettled"

/** `versionState`, asked again from a fresh stat while the file is changing, until the read's wait
 * expires. A current or stale file answers at once. */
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

/** Why a body read refused a file that stayed `changing` past the read's wait. */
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
  /** The row has a card's shape (`claimedCardText`) and shows something as a claimed card: only
   *  the card claim its identity keeps makes it one (`ClaudeRowIdentity`, `card`). */
  readonly claimable?: true
  /** The origin the row is drawn under as a card this session claimed, where its claimed
   *  projection is an Envoy card rather than the person's row a Dispatch message names. */
  readonly cardOrigin?: string
  /** The row shows nothing unless this session claimed it as a card: a row the mod wrote into a
   *  turn is `isMeta`, which shows nothing of its own. */
  readonly onlyClaimed?: true
  /** The row shows nothing as the index projects it, claimed as a card or not: only the sender
   *  its identity records (`ClaudeRowIdentity`, `sender`) draws it. */
  readonly onlyRecorded?: true
  readonly results?: readonly { readonly index: number; readonly toolCallId: string }[]
  readonly sourceToolAssistantUuid?: string
}

interface NativeRow extends RowRange {
  readonly uuid: string
  readonly digest: string
  /** The row's own time, absent where it has none (`claudeTimelineRow`). */
  readonly time: number | undefined
  /** The row takes a place by itself (`ClaudeTimelineRow`'s `takesPlace`). */
  readonly takesPlace: boolean
  readonly parent: string | undefined
  readonly assistant?: IndexedAssistant
  readonly append?: IndexedAppend
  readonly eventOrigin?: string
  readonly compact?: true
  readonly summaryFor?: string
}

interface ResponseGroup {
  readonly id: string
  readonly model: string | undefined
  readonly rows: { readonly row: NativeRow; readonly index: number; readonly summarized: boolean }[]
  shows: boolean
  identity?: ClaudeRowIdentity
}

type NativeMessage = {
  /** The row's own time, absent where it has none. Its place on the conversation's timeline
   *  (`timelinePlaces`) reaches the publisher apart from it (`positionOf`). */
  readonly timestamp: number | undefined
} & (
  | { readonly role: "assistant"; readonly streamId: string; readonly group: ResponseGroup }
  | {
      readonly role: "user"
      readonly streamId: string
      readonly tag: string
      readonly row: NativeRow
      /** The row is read with the card text this session claimed it as (`ClaudeRowIdentity`,
       *  `card`): the person's row, in the words the card delivered. */
      readonly card?: true
      /** The sender the row's identity records, which the row is drawn from. */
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
      /** The row is the card this session claimed, read with its card text. */
      readonly card?: true
      /** The sender the row's identity records, which the row is drawn from. */
      readonly sender?: ClaudeRowSender
    }
)

/** The text of the card a row is, where it has a card's shape: the two blocks the pane's inbox
 *  splits a card into (`paneCardText`), or the one the mod writes (`writtenCardText`). The row is
 *  a card only where this session claimed it (`ClaudeRowIdentity`, `card`). Read alike where a
 *  row is indexed and where its body is read, so the two draw one row. */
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
    // The native rendered entry wraps a queued user message in Claude Code's reminder.
    const rendered = data["rendered"]
    const first: unknown = Array.isArray(rendered) ? rendered[0] : undefined
    content = isObject(first) ? contentOf(first["content"]) : []
    const text = content[0]?.["text"]
    if (typeof text !== "string" || claudeMidTurnMessage(text) === undefined) return undefined
    door = "delivery"
  } else {
    return undefined
  }
  // Claude Code records the source of each prompt a row became, and none on a row of its own such
  // as a `!` command's output, whose words a prompt can hold too (`ModEvent`'s `submitted`, which
  // the mod stamps on the live row).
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

/** The first message a row's projection yields that the conversation keys by the row itself: a
 *  user row or an event. */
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
  // The rows the transcript follower reads on the conversation's timeline, which
  // `timelinePlaces` places again by the same rule.
  const timeline = claudeTimelineRow(data, options.sessionId)
  if (timeline === undefined) return undefined
  const { compaction, event: projected, takesPlace, time, type, uuid } = timeline
  const { parentUuid, logicalParentUuid } = data
  // A compaction starts a new physical chain but still links to its older conversation.
  const parent =
    typeof parentUuid === "string"
      ? parentUuid
      : typeof logicalParentUuid === "string"
        ? logicalParentUuid
        : undefined
  const row = { ...range, digest: rowDigest(body), parent, takesPlace, time, uuid }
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
    // The row is projected under the Dispatch message it is, which the row's identity keeps once
    // the router's record of the row is gone (`ClaudeRowIdentity`, `dispatchMessageId`), so the
    // index keeps what the live view drew whichever of the two answers.
    const tag = tagOf(uuid)
    const message = rowMessage(options.appendMessages(event, time, "metadata", undefined, tag))
    // A row of a card's shape is a card only where this session claimed it, which the row's
    // identity says (`ClaudeRowIdentity`, `card`). Identities reach this reader apart from the
    // transcript, and can arrive after the row is indexed, so what the card would show is kept
    // beside what the row shows, and a row that shows nothing either way - the `isMeta` row the
    // mod wrote into a turn - is kept for the claim or the sender its identity records.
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

function activeRows(native: JsonlIndex<NativeRow>): NativeRow[] {
  const chain: NativeRow[] = []
  const visited = new Set<string>()
  const seenResults = new Set<string>()
  let leaf = native.leaf
  while (leaf !== undefined && !visited.has(leaf)) {
    const row = native.rows.get(leaf)
    if (row === undefined) break
    visited.add(leaf)
    chain.push(row)
    for (const result of row.append?.results ?? []) seenResults.add(result.toolCallId)
    leaf = row.parent
  }
  // Only results the active chain continued from can close a parallel batch.
  const lastBatchResult = new Map<string, number>()
  for (const row of chain) {
    const source = row.append?.sourceToolAssistantUuid
    if (source === undefined || !visited.has(source)) continue
    const call = native.rows.get(source)?.assistant
    if (call === undefined) continue
    lastBatchResult.set(call.id, Math.max(lastBatchResult.get(call.id) ?? 0, row.start))
  }
  if (lastBatchResult.size === 0) return chain.reverse()

  // A result can branch off its own call. Add it only before the active batch's last result.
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

/** Where a read of the transcript places its rows: each row's place, and by the byte each row
 *  starts at, in file order, the follower's chain after it (`TimelineChain`) and the highest place
 *  a row up to it took. */
interface TimelinePlaces {
  readonly places: ReadonlyMap<string, number>
  readonly chains: readonly (readonly [start: number, chain: TimelineChain, top: number])[]
}

/** The place `identity` keeps, and whether the follower gave it as a slot. */
function keptPlace(identity: ClaudeRowIdentity | undefined): KeptPlace | undefined {
  return identity?.place === undefined
    ? undefined
    : { at: identity.place, slot: identity.slot === true }
}

/**
 * Each row's place on the conversation's timeline, in file order, as the transcript follower gives
 * it live (`timelineStep`), for the rows that take one: a row that takes a place by itself
 * (`ClaudeTimelineRow`'s `takesPlace`), and a row whose identity keeps the place the follower gave
 * it (`ClaudeRowIdentity`'s `place`). So a row a page or a restore draws stands where the live view
 * drew it, a streamed step among them, whose first row the follower places at the step's own place
 * rather than its time. Every other row has no entry and moves later rows only as `timelineStep`
 * says, and one drawn with no place kept - before identities kept one, or from a mod with no time
 * of its own - is placed by the publisher's walk.
 */
function timelinePlaces(
  native: JsonlIndex<NativeRow>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): TimelinePlaces {
  const places = new Map<string, number>()
  const chains: (readonly [start: number, chain: TimelineChain, top: number])[] = []
  let chain: TimelineChain = { lastSlot: undefined, placed: undefined }
  let top = Number.NEGATIVE_INFINITY
  for (const row of native.rows.values()) {
    const kept = keptPlace(identityOf(row.uuid))
    const step = timelineStep(chain, kept, row.takesPlace, row.time)
    chain = step.chain
    if (kept !== undefined || row.takesPlace) {
      places.set(row.uuid, step.place)
      top = Math.max(top, step.place)
    }
    chains.push([row.start, chain, top])
  }
  return { chains, places }
}

/** The transcript key (`claudeResponseStreamId`) each response row of `messages` is drawn under,
 *  by row uuid, for every response no step identity named. */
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
  const chain = activeRows(native)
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
    // A row the live view drew keeps the sender it drew the row from (`ClaudeRowIdentity`,
    // `sender`), which its delivery decided: this read draws the row from that sender.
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
    // A row that shows only under the sender its identity keeps, which this row's identity does
    // not keep, is not drawn.
    if (append?.onlyRecorded === true) continue
    // A row this session claimed as a card (`ClaudeRowIdentity`, `card`), where it has a card's
    // shape. One a Dispatch message names is a person's Send the session took as a card: the tag
    // outranks the card claim, so it is the person's row, as the live view drew it. The tag is the
    // router's, or the one the row's identity keeps once the router's record of the row is gone
    // (`ClaudeRowIdentity`, `dispatchMessageId`). Every other claimed card is drawn as a card, and
    // the claim outranks what the row reads as unclaimed: a pane's card no live record names any
    // more reads as the stated unknown without it (`./agent-stream-claude`, `paneSender`).
    const claimed = append?.claimable === true && identityOf(row.uuid)?.card === true
    const delivered = claimed && tagOf(row.uuid) !== undefined
    const cardOrigin = claimed && !delivered ? append?.cardOrigin : undefined
    if (row.eventOrigin !== undefined && !delivered && cardOrigin === undefined) {
      // A row drawn as an event is still a row a claim holds or the live view noted hidden.
      if (
        append !== undefined &&
        !options.canShowNativeAppend(row.uuid, append.door, identityOf(row.uuid)?.visible)
      ) {
        continue
      }
      // The follower publishes a compaction at the row Claude Code writes after its boundary, its
      // summary, and with the summary's words: a boundary with no row after it yet is not drawn.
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
    // A row that shows only as a card shows nothing where this session holds no such claim.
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
        // The live view drew the row as the card this session claimed: an event under the
        // row's own id, never the person's row.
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
  // An edit outside the sampled ranges must not send a changed body under old metadata.
  if (rowDigest(body) !== row.digest) throw new IndexedRowChanged()
  const data = parseRow(body.toString("utf8"))
  if (data === undefined) throw new Error("an indexed row could not be read")
  return data
}

/** The API response, not a JSONL row, is the assistant's message. */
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
        content.push(claudeCallPart(block, row.time))
      }
    }
  }
  return content
}

/** Materialize only the selected records. A row with several tool results is read just once. Each
 *  row is projected under the Dispatch message this read takes it as (`tagOf`), as the index and
 *  the selection take it (`describeNativeRow`, `transcriptMessages`). */
function indexedBodies(
  file: FileHandle,
  options: TranscriptOptions,
  tagOf: (uuid: string) => string | undefined,
) {
  let lastAppend:
    | {
        readonly row: NativeRow
        readonly event: AppendEvent
        /** The row's `toolUseResult`, where the row holds one result, which it records. */
        readonly record: unknown
      }
    | undefined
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
          eventKind: "compaction",
          origin: message.origin,
          timestamp,
          ...(content === undefined ? {} : { content }),
        }
      }
      const event = readClaudeTranscriptEvent(
        await readRow(file, row),
        message.id,
        timestamp,
        options.children,
      )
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
      const results = input.event.message.content.filter((block) => block.type === "tool_result")
      lastAppend = {
        event: input.event,
        record: results.length === 1 ? data["toolUseResult"] : undefined,
        row,
      }
    }
    let { event } = lastAppend
    let resultView: AgentStreamToolResultView | undefined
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
      resultView = claudeResultView(tool, lastAppend.record)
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
      return resultView === undefined || body.role !== "toolResult" ? body : { ...body, resultView }
    }
    throw new Error("an indexed append no longer produces a message")
  }
}

/** The sender an identity line records (`ClaudeRowIdentity`, `sender`), where it has that shape. */
function readSender(value: unknown): ClaudeRowSender | undefined {
  if (!isObject(value)) return undefined
  if (value["role"] === "user") return { role: "user" }
  const { origin } = value
  return value["role"] === "event" && typeof origin === "string"
    ? { origin, role: "event" }
    : undefined
}

function describeIdentity(data: JsonObject): readonly [string, ClaudeRowIdentity] | undefined {
  const { at, card, dispatchMessageId, place, slot, stepId, uuid, visible } = data
  if (typeof uuid !== "string" || typeof at !== "number" || !Number.isFinite(at)) return undefined
  const sender = readSender(data["sender"])
  const kept = typeof place === "number" && Number.isFinite(place) ? place : undefined
  return [
    uuid,
    {
      at,
      ...(card === true && { card }),
      ...(typeof dispatchMessageId === "string" && { dispatchMessageId }),
      ...(kept !== undefined && { place: kept }),
      ...(kept !== undefined && slot === true && { slot }),
      ...(sender !== undefined && { sender }),
      ...(typeof stepId === "string" && { stepId }),
      uuid,
      ...(typeof visible === "boolean" && { visible }),
    },
  ]
}

/** Best effort, and only for our regular annotation files whose native owner is absent. */
export async function pruneClaudeTranscriptAnnotations(configDir: string): Promise<void> {
  const projects = join(configDir, "projects")
  const entries = await readdir(projects, { withFileTypes: true })
  const candidates = new Map<string, { index: string; before: Stats }>()
  // Capture each candidate before scanning so a write during the scan keeps the index.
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
      // Even a non-regular entry with the exact native filename makes absence uncertain.
      for (const name of names) candidates.delete(name)
    } catch {
      // A partial scan cannot prove that any remaining candidate has no native owner.
      return
    }
    if (candidates.size === 0) return
  }

  for (const { index, before } of candidates.values()) {
    try {
      const after = await lstat(index)
      if (sameFile(before, after) && sameSizeAndTimes(before, after)) await unlink(index)
    } catch {
      // An index may have disappeared during cleanup. Continue with the others.
    }
  }
}

export function createClaudeTranscript(options: TranscriptOptions): ClaudeTranscript {
  const { clock = REAL_TIME, configDir, sessionId } = options
  const projects = join(configDir, "projects")
  // No text, provider request IDs, or model inputs are written here. One annotation per native
  // row reconciles the ID sent before Claude Code had assigned the response a transcript UUID.
  const index = join(projects, `.${sessionId}${ANNOTATION_SUFFIX}`)
  void pruneClaudeTranscriptAnnotations(configDir).catch(() => {})
  let pending = new Map<string, ClaudeRowIdentity>()
  let writing: ReadonlyMap<string, ClaudeRowIdentity> | undefined
  let reading: Promise<ClaudeTranscriptRead | undefined> | undefined
  let seenTranscript = false
  let path: string | undefined
  let native: JsonlIndex<NativeRow> | undefined
  let identities: JsonlIndex<ClaudeRowIdentity> | undefined
  /** The identities being written when the identities on disk were last read, which that read
   *  may have missed. */
  let identitiesInFlight: ReadonlyMap<string, ClaudeRowIdentity> | undefined

  /** A row's identity as a read takes it: noted, being written, being written when the
   *  identities on disk were read (`inFlight`), or on disk as that read found it (`annotations`). */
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
      // The mod reports session.append before the host writes it. Keep the latest replay's
      // identities until another row or a reader sees the native transcript; do not spin.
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
      // Old transcripts may have no annotations. A failure reading a known file is not that.
      const failure = error as NodeJS.ErrnoException
      if (failure.code !== "ENOENT" || identities !== undefined) throw error
    }
    identitiesInFlight = inFlight
  }

  async function read(): Promise<ClaudeTranscriptRead | undefined> {
    // One wait covers this read's two index refreshes and the body reads of the snapshot it
    // returns, which its callers make right after it, so a restore's waits together stay inside
    // the deadline its replay waits on.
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
    // The identities are read before the rows: the index projects each row under the Dispatch
    // message it is, which the row's identity keeps once the router's record of the row is gone
    // (`describeNativeRow`), so the first index after a restart already draws such a row as the
    // live view drew it.
    await refreshIdentities(wait)
    const inFlight = identitiesInFlight
    const annotations = identities
    const identityOf = (uuid: string): ClaudeRowIdentity | undefined =>
      identityIn(uuid, inFlight, annotations)
    // The router's answer first, for the rows it still holds, then the identity's.
    const tagOf = (uuid: string): string | undefined =>
      options.tagFor?.(uuid) ?? identityOf(uuid)?.dispatchMessageId
    const snapshot = await refreshIndexAcrossAppends(
      source,
      "the transcript",
      native,
      (data, range, body) => describeNativeRow(data, range, body, options, tagOf),
      wait,
    ).catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") path = undefined
      native = undefined
      throw error
    })
    native = snapshot
    const rejectSnapshot = (): undefined => {
      // A later read may already have rebuilt its offsets on a different file version.
      if (native?.rows === snapshot.rows) native = undefined
      return undefined
    }
    // A stale snapshot is refused in silence, as the next read indexes the file again; one whose
    // file stayed changing past the wait is refused with the reason.
    const refuseSnapshot = (state: Exclude<SettledState, "current">): undefined => {
      rejectSnapshot()
      if (state === "stale") return undefined
      return warnRead(new TranscriptChanged(unsettledReason("the transcript")))
    }
    // A later read adds to the rows map this snapshot shares, so the places are its own.
    const { chains, places } = timelinePlaces(snapshot, identityOf)
    const messages = transcriptMessages(snapshot, identityOf, tagOf, options)
    let responseKeys: Map<string, string> | undefined
    return {
      dispatchMessageIdOf: (message) =>
        message.role !== "user" || message.tag === undefined ? undefined : tagOf(message.tag),
      // A response stands at its first row's place, the row it is drawn at.
      positionOf: (message) => {
        const row = message.role === "assistant" ? message.group.rows[0]?.row : message.row
        const at = row === undefined ? undefined : places.get(row.uuid)
        return at === undefined ? undefined : { at }
      },
      // The place the next row that takes none of its own would take after the last row that
      // starts before `through` (`timelineStep`), and above every place a row before it took.
      liveFrom: (through) => {
        let before: readonly [chain: TimelineChain, top: number] | undefined
        for (const [start, chain, top] of chains) if (start < through) before = [chain, top]
        return before === undefined
          ? Number.NEGATIVE_INFINITY
          : Math.max(
              timelineStep(before[0], undefined, false, undefined).place,
              before[1] + 1 / SLOTS_PER_MS,
            )
      },
      messages,
      // Built on first use: only a restore's read asks, and every history page makes a read.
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
      if (!isNativeClaudeSessionId(sessionId)) return
      pending.set(identity.uuid, identity)
      // A concurrent transcript read must also see rows whose identity is still on its way to disk.
      if (writing === undefined) void flush()
    },
    placeOf(uuid) {
      return keptPlace(identityIn(uuid, identitiesInFlight, identities))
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
