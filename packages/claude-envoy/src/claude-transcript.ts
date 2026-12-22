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
  /** Whether the live view holds its draw of the row `uuid` until the router decides which
   *  Dispatch message the row is (`AgentStreamOptions.heldRow`): a read draws neither that row,
   *  untagged, nor any row after it, which the live view draws once the hold ends. */
  readonly liveHolds?: (uuid: string) => boolean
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
  /** The place the row's identity keeps (`ClaudeRowIdentity`'s `place`): one this process noted,
   *  or one on disk as the last read of the identities found it. */
  placeOf(uuid: string): number | undefined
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
  /** What the lines read so far say of where Claude Code resumes (`readCheckpoint`), for an
   *  index refreshed with a fold. */
  readonly checkpoint?: Checkpoint | undefined
}

/**
 * What Claude Code 2.1.310 and 2.1.311 keep of a transcript as their loaders read it in file order
 * (`processEntry` inside `GMt` in 2.1.310 and `RAt` in 2.1.311) to choose where a resume starts:
 * its last and newest rows, and what its `last-prompt` rows say. Claude Code writes such a row with
 * the session's metadata, and the Legion bridge's repair writes one, labelled as Legion's, where
 * Claude Code's own would resume before the rows it restored; the loader reads both alike.
 */
interface Checkpoint {
  /** A `last-prompt` row with a `leafUuid` field, a null one included, has been read. */
  readonly read: boolean
  /** The row the last `last-prompt` row that names one names, unless an explicit one naming none,
   *  or a compaction's boundary, came after it. */
  readonly leaf: string | undefined
  /** That row is explicit, or repeats an explicit row's leaf, and no row of the timeline came
   *  after it. */
  readonly explicit: boolean
  /** The last `last-prompt` row that names a row or is explicit is an explicit one naming none,
   *  and no row of the timeline came after it. */
  readonly withdrawn: boolean
  /** The last row of the timeline read, other than a `fork_briefing` attachment (`po` in
   *  2.1.311). */
  readonly last: string | undefined
  /** Of those rows, each as read, so each line a uuid was written on, the first whose `timestamp`,
   *  a string other than "", ranks highest as text (`go`); `newestStamp` is that timestamp. */
  readonly newest: string | undefined
  readonly newestStamp: string
}

/** What Claude Code's loader keeps of a transcript before it reads a line. */
const UNREAD: Checkpoint = {
  explicit: false,
  last: undefined,
  leaf: undefined,
  newest: undefined,
  newestStamp: "",
  read: false,
  withdrawn: false,
}

/** A fold of each line `describe` reads into what the index keeps beside its rows (`refreshIndex`):
 *  `row` is the row `describe` took from the line, if any. */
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
 * `replaced`, `truncated`, `rewritten` (`Stale`): proven so, which no later look can clear.
 * `changing`: the same size as at the last look, with moved times and anchors that still match,
 * as an append leaves it between its time update and its size update, and as a same-size rewrite
 * in place that kept the anchored bytes does; only growth tells the two apart. */
type VersionState = "current" | "changing" | Stale

/** A file another file took the path of, one shorter than at the last look, or one whose anchored
 * bytes changed. */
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
    // The anchors are within the captured cutoff, so growth during the check is fine.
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
  } catch {
    // A malformed complete line cannot identify a turn.
  }
  return undefined
}

/** The file was `changing` during a read: an append in progress, or a rewrite in place that kept
 * the anchored bytes. */
class TranscriptChanged extends Error {}

/** What an index pass of the file `label` names throws for a file it did not find `current`, in
 * words of what the pass saw. Only a `changing` file may settle on a later pass; a stale one is
 * proven replaced, truncated or rewritten, and a pass whose reads ended short of the size it began
 * with (`short`) found the file shorter. */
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
          // A split line is fetched once when its newline arrives. No raw tail is retained or
          // scanned again as another chunk (or a later append) extends it.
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
    // A read that ends short of the size the pass began with found the file truncated.
    const state =
      offset === stamp.size ? await versionState(path, version, file, previous) : "short"
    if (state !== "current") throw indexingFailure(label, state)
    // Readers take their own message metadata before an await; no reader keeps this map.
    const rows = previous?.rows
    if (rows === undefined) return { ...version, checkpoint, complete, leaf, rows: updates }
    for (const [uuid, row] of updates) rows.set(uuid, row)
    return { ...version, checkpoint, complete, leaf, rows }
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
 * (`TranscriptOptions.clock`): three quarters of the 2 s the first replay waits on
 * (AGENT_STREAM_REPLAY_TIMEOUT_MS), which covers the longest window measured and leaves a quarter
 * for the read itself. A longer wait gains nothing: the replay's deadline has passed by then, and a
 * later replay reads again. A change still unsettled past the wait fails the read with its
 * warning. */
const REREAD_PAUSE_MS = 10
export const CHANGE_WAIT_MS = (AGENT_STREAM_REPLAY_TIMEOUT_MS * 3) / 4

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

/** `refreshIndex`, read again while it finds the file `changing`, until the read's wait expires;
 * its errors name the file by `label`. A failed pass leaves `cached` as it was, so each pass
 * starts from the same index. A proven rewrite, replacement, truncation or short read fails the
 * read at once: no later look clears it, and a pass from that `cached` could join rows of two
 * versions. */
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
  /** The response's `message.id`; undefined for a row that names none, or an empty one. */
  readonly id: string | undefined
  /** The stable identity the Legion bridge's repair gives an answer it wrote back that names no
   *  `message.id` (`legion.display_id`); never a `message.id`. */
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
  readonly type: ClaudeTimelineType
  readonly digest: string
  /** The row's own time, absent where it has none (`claudeTimelineRow`). */
  readonly time: number | undefined
  /** The row's `timestamp` where its line holds a string there, which Claude Code's passes for the
   *  newest row rank as text (`readCheckpoint`, `newestDescendant`). */
  readonly stamp?: string
  /** The row is a `fork_briefing` attachment, which Claude Code's loader takes for neither the last
   *  nor the newest row, nor for a row that ends an explicit `last-prompt` row's hold. */
  readonly forkBriefing?: true
  /** The row takes a place by itself (`ClaudeTimelineRow`'s `takesPlace`). */
  readonly takesPlace: boolean
  /** The row this one rests on (`ClaudeTimelineRow`'s `parent`). */
  readonly parent: string | undefined
  /** The Legion bridge's repair wrote the row back (`TimelineRepair`'s `restored`). */
  readonly restored?: true
  readonly assistant?: IndexedAssistant
  readonly append?: IndexedAppend
  readonly eventOrigin?: string
  readonly compact?: true
  readonly summaryFor?: string
}

interface ResponseGroup {
  /** The `message.id` the group's rows name, once one of them names one. */
  id: string | undefined
  /** The message's stream id where no live step's identity names it. */
  readonly nativeStreamId: string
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
    const legion = data["legion"]
    if (isObject(legion) && legion["repair"] === "lost_row") {
      // A fold the Legion bridge wrote back after a lost write carries no rendered entry of
      // Claude Code's: the message is the fold's own content, which its label marks as Legion's.
      content = contentOf(attachment["prompt"])
      if (content.length === 0) return undefined
    } else {
      // The native rendered entry wraps a queued user message in Claude Code's reminder.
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

function responseIdOf(message: JsonObject): string | undefined {
  const { id } = message
  return typeof id === "string" && id !== "" ? id : undefined
}

/** The response a tool call's row is counted under by `activeRows`' batch rule: its `message.id`,
 *  else the live step the row-identity index ties the row to by its uuid, else the row alone. */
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

/** Reads one line into the checkpoint (`Checkpoint`) as Claude Code's loader does: a row of the
 *  timeline other than a `fork_briefing` attachment is the last row, the newest where its timestamp
 *  ranks above every one before it, and ends an explicit row's hold, and a compaction's boundary
 *  drops the checkpoint; a `last-prompt` row naming a row makes it the checkpoint, and an explicit
 *  one naming none drops it and holds until such a row comes. */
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

/** Whether parent links from `from` reach the row `to`. */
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

/** Of the rows other than `of` whose parent links reach it, the one Claude Code's loader resumes
 *  from in place of `of`, the file's last row, where the newest row is another (`Pr` inside `es`
 *  in 2.1.311): the one whose `timestamp`, a string, "" included, ranks highest as text, the later
 *  in the file of two that rank alike, a `fork_briefing` attachment among them; `of` where no such
 *  row is. */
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
      // A loop of parents meets this mark and reaches nothing.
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

/** `from`, or the nearest row above it by parent links, that is a user or assistant row. */
function nearestTurn(rows: ReadonlyMap<string, NativeRow>, from: NativeRow): NativeRow | undefined {
  const seen = new Set<string>()
  for (let row: NativeRow | undefined = from; row !== undefined && !seen.has(row.uuid); ) {
    if (row.type === "user" || row.type === "assistant") return row
    seen.add(row.uuid)
    row = row.parent === undefined ? undefined : rows.get(row.parent)
  }
  return undefined
}

/**
 * The row the active chain ends at, as Claude Code 2.1.310 and 2.1.311 choose where a resume
 * starts (`kr` inside the loader `GMt` in 2.1.310, `es` inside `RAt` in 2.1.311), for a transcript
 * no compaction relinked:
 * - none where an explicit `last-prompt` row naming no row ends the file (`Checkpoint`'s
 *   `withdrawn`): Claude Code then takes the next Send in a fresh conversation, as after a
 *   person's clear;
 * - the checkpoint (`Checkpoint`'s `leaf`), where it names a row of the timeline, but the file's
 *   last row where parent links from it reach the checkpoint and the checkpoint is not explicit;
 * - with no such row, the file's last row, or where no `last-prompt` row was read and the newest
 *   row is another, the newest row whose parent links reach the last row (`newestDescendant`);
 *   neither the last nor the newest row is a `fork_briefing` attachment, and the newest is ranked
 *   over each line read, a uuid written again among them (`Checkpoint`'s `last` and `newest`);
 * - from there, the nearest user or assistant row (`nearestTurn`), or none where that row has no
 *   time that parses: Claude Code then finds no conversation to resume, and exits.
 * So a stale checkpoint with the rows the Legion bridge's repair wrote back after it resumes the
 * last of them where they rest on it. Where Claude Code would resume the repaired file from another
 * row than the file would have resumed from had no row been lost, the repair writes a `last-prompt`
 * row naming that row, explicit where a plain one would be moved on to the file's last row, and
 * where that file resumes no conversation, the row the file resumed from before the repair or the
 * newest row whose chain holds the repaired rows (the daemon's `leafRow`). Where no user or
 * assistant row is above, Claude Code resumes none, and the chain is drawn from the row the climb
 * began at, such as the rows of a session's start before its first prompt.
 *
 * Both passes for the newest row rank `timestamp` strings as text, as Claude Code does, and not as
 * times, so "…05Z" ranks above "…05.100Z", a time that does not parse can rank newest, and ""
 * ranks below every other. That is on purpose, not a parse to restore: the daemon's coverage cases
 * "string order against time order", "only empty-time descendants", "empty descendant time" and
 * "unreadable descendant time" (packages/daemon/internal/claudebridge/capture_coverage_test.go)
 * measured it on 2.1.310 and 2.1.311, and contracts' fixtures/claude-resume-leaf.json holds them.
 */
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

/**
 * The rows Claude Code adds to the conversation it resumes after its leaf (`flo` in 2.1.311,
 * `kpo` in 2.1.310): each row that is not a user or assistant row and rests on the leaf through
 * such rows alone, such as a Send folded into the turn after its answer, by time. `walked` takes
 * each row added.
 */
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
  // Two rows with no time compare equal: -Infinity less -Infinity is NaN.
  return after.sort(
    (left, right) =>
      (left.time ?? Number.NEGATIVE_INFINITY) - (right.time ?? Number.NEGATIVE_INFINITY) || 0,
  )
}

/** How far before a row Claude Code looks for the row its chain goes on from, where the row's
 *  parent is missing from its transcript or already on the chain (`rowBeforeMissingParent`). */
const MISSING_PARENT_WINDOW_MS = 5_000

/**
 * The row the active chain goes on from where `row`'s parent is missing from the transcript or is
 * a row the chain already walked, as Claude Code 2.1.310 and 2.1.311 build the conversation they
 * resume: of the rows the chain has not walked and that have a time, the one closest before `row`
 * in time, at most `MISSING_PARENT_WINDOW_MS` before it, the earlier in the file of two of one
 * time; none where `row` has no time or no row is in that window. Claude Code passes over a row of
 * another chain than `row`'s, and a side chain's row is not in this index. A write Claude Code
 * lost can take a row it never printed, such as a turn's closing `stop_hook_summary`, which the
 * Legion bridge's repair has no copy of, so a later row names a parent no source keeps: stepping
 * past it as Claude Code does draws the rows the resumed conversation holds, the repaired ones
 * among them.
 */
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

/** The rows of the conversation Claude Code resumes, as the view draws them: the chain that ends at
 *  the resumed leaf (`resumedLeaf`, `chainTo`), then the rows Claude Code adds after it
 *  (`rowsAfterLeaf`). */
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

/** The chain that ends at `leaf`, by parent links and Claude Code's step past a missing parent
 *  (`rowBeforeMissingParent`), with the results of a parallel batch it continued from. `visited`
 *  takes each row walked. */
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
  // Only results the active chain continued from can close a parallel batch.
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

/** Where a read of the transcript places its rows: each row's place, and the follower's chain
 *  after each row (`TimelineChain`), by the byte the row starts at, in file order. */
interface TimelinePlaces {
  readonly places: ReadonlyMap<string, number>
  readonly chains: readonly (readonly [start: number, chain: TimelineChain])[]
}

/**
 * Each row's place on the conversation's timeline, in file order, as the transcript follower gives
 * it live (`timelineStep`), for the rows that take one: a row that takes a place by itself
 * (`ClaudeTimelineRow`'s `takesPlace`), a row whose identity keeps the place the follower gave it
 * (`ClaudeRowIdentity`'s `place`), and a row the Legion bridge's repair wrote back that stands
 * behind the newest row (`TimelineStep`'s `behind`). So a row a page or a restore draws stands
 * where the live view drew it, a streamed step among them, whose first row the follower places at
 * the step's own place rather than its time. Every other row has no entry and moves later rows only
 * as `timelineStep` says, and one drawn with no place kept - before identities kept one, or from a
 * mod with no time of its own - is placed by the publisher's walk.
 */
function timelinePlaces(
  native: JsonlIndex<NativeRow>,
  identityOf: (uuid: string) => ClaudeRowIdentity | undefined,
): TimelinePlaces {
  const places = new Map<string, number>()
  // Each row's whole place, or for a row that took a slot the one the row it rests on has, as the
  // follower keeps them (`RestoredRow`'s `after`).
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

/** The transcript key (`ResponseGroup.nativeStreamId`) each response row of `messages` is drawn
 *  under, by row uuid, for every response no step identity named. */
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
    // A row the live view received on the response door outside any step is part of what it drew
    // there, and draws nothing new from the file (`claudeResponseRow`).
    if (identity !== undefined && stepId === undefined) continue
    // A response's rows share its message.id, and the rows the live view streamed in one step are
    // one response, which the row-identity index ties to each row by its uuid and keeps across a
    // restart. So a row joins the group of its message.id, else the group of its step, unless that
    // group names another message.id. A row that names neither stands alone: two id-less rows of
    // separate responses never join.
    const stepGroup = stepId === undefined ? undefined : byStep.get(stepId)
    let group =
      id === undefined
        ? stepGroup
        : (byId.get(id) ?? (stepGroup?.id === undefined ? stepGroup : undefined))
    if (group === undefined) {
      // A response that names no message.id keeps a stream id of the display identity the Legion
      // bridge's repair gave it, else of its first row's, which no native message.id can take
      // (`claudeResponseStreamId`). The live view draws no response of its own for a row it never
      // received, so only this reader names it.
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
    // (`ClaudeRowIdentity`, `dispatchMessageId`). Every other claimed card is drawn as a card.
    const claimed = append?.claimable === true && identityOf(row.uuid)?.card === true
    const delivered = claimed && tagOf(row.uuid) !== undefined
    const cardOrigin = claimed && !delivered ? append?.cardOrigin : undefined
    if (row.eventOrigin !== undefined && !delivered) {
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

/** Materialize only the selected records. A row with several tool results is read just once. Each
 *  row is projected under the Dispatch message this read takes it as (`tagOf`), as the index and
 *  the selection take it (`describeNativeRow`, `transcriptMessages`). */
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

/** Native user UUIDs across every project copy of this session's transcript: each user row's own,
 *  and each one a fold merged into it (`mergedSendUuids`, the earlier input frames of a prompt
 *  submission), as the Legion bridge counts a fold's merged frames written
 *  (`addUserInputs` in `packages/daemon/internal/claudebridge/native_writes.go`). Reuse the JSONL
 *  reader's complete-row cutoff and file-change checks, without applying the display's branch
 *  or visibility filters. A missing transcript or a failed read rejects: neither can prove a
 *  reserved Send unwritten. */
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

/** A person's words that a row of Claude Code's transcript holds, and when Claude Code wrote the
 *  row, in milliseconds since the epoch, undefined where the row's time cannot be read. */
export interface NativeSendText {
  readonly text: string
  readonly at: number | undefined
}

/** The person's words across every project copy of this session's transcript: each user row's
 *  text, and each input Claude Code took into a running turn (a `queued_command` attachment),
 *  which a Send written while a turn ran becomes, read from its prompt and from its reminder
 *  wrapper (`claudeMidTurnMessage`). A missing transcript or a failed read rejects: neither can
 *  prove a Send unwritten. */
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

/** The rows `describe` reads of each project copy of this session's transcript, with the JSONL
 *  reader's complete-row cutoff and file-change checks and without the display's branch or
 *  visibility filters. A copy found changing in place is read once more. A missing transcript or
 *  a failed read rejects. */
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
      // A stat inside Claude Code's append finds the file changing (`refreshIndexAcrossAppends`).
      // A second pass stamps the file after that append began, so only another append caught the
      // same way fails it, and a file still changing then may be rewritten in place.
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

/** The person's words a row holds (`readClaudeNativeSendTexts`), keyed by the row's own uuid. */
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

/** The text blocks of `content`, joined by line: a picture crosses as a block with no text. */
function blocksText(content: readonly ModContentBlock[]): string {
  const pieces: string[] = []
  for (const block of content) {
    const text = block["text"]
    if (block.type === "text" && typeof text === "string") pieces.push(text)
  }
  return pieces.join("\n")
}

/** A user row of Claude Code's transcript, keyed by its own uuid, with the input frames a fold
 *  merged into it (`mergedSendUuids`): the row's ids a Send's write may be under. */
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

/** A file a row sync reads and fsyncs, opened read-only: `node:fs/promises`' `FileHandle`, or a
 *  test's. */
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

/** The file system a row sync goes through (`claudeTranscriptRowSync`), which a test replaces. */
export interface RowSyncFiles {
  /** Opens the file or directory `path` read-only. */
  open(path: string): Promise<RowSyncFile>
  stat(path: string): Promise<{ readonly dev: number; readonly ino: number }>
}

const NODE_ROW_SYNC_FILES: RowSyncFiles = { open: (path) => open(path, "r"), stat }

/** How long a row sync reads on for a Send's row that has not reached the transcript yet, and how
 *  long it waits between reads. Claude Code writes the row about when it reports it, and the
 *  receipt waits for the sync, so the wait is short; a row that never comes leaves the receipt to
 *  a later recovery pass. A Send that waits for a row of its words alone, lone or in a group of
 *  Sends of the same words, waits as long, and its cannot-tell comes up to one heartbeat
 *  (`SESSION_HEARTBEAT_MS`, 90 s by default) after the bound, which `ENVOY_HEARTBEAT_MS` changes
 *  (`./user-turn-router`, `waitEnds`). */
export const ROW_SYNC_WAIT_MS = 10_000
const ROW_SYNC_POLL_MS = 20
const ROW_SYNC_CHUNK_BYTES = 256 * 1024

/** The input ids a row of Claude Code's transcript holds written, as the Legion bridge counts them
 *  (`readNativeWrites` in `packages/daemon/internal/claudebridge/native_writes.go`): a user row's
 *  own and each one a fold merged into it (`nativeUserRow`), or the one a fold attachment names by
 *  `source_uuid`, an input taken into the turn that was running. */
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

/** A transcript file whose fsync failed, which the turn state keeps across restarts
 *  (`row_sync_failures`, `./user-turn-state`): the file by device and inode (`dev:ino`), its size
 *  after the failure, below which a row may be in pages the failure dropped, and whether the
 *  fsync of its directory failed, which holds every row of the file. */
export interface RowSyncFailure {
  readonly file: string
  readonly size: number
  readonly directory: boolean
}

/** The failed fsyncs a row sync holds rows by (`claudeTranscriptRowSync`). */
export interface RowSyncFailures {
  /** The failure recorded for `file` (`dev:ino`), by this process or one before it. */
  of(file: string): RowSyncFailure | undefined
  /** Records `failure`, merged with the one its file already has, and resolves once the turn file
   *  holds it. A record that cannot be saved still holds rows in this process. */
  record(failure: RowSyncFailure): Promise<void>
}

/** A row sync's answer that no row of the Send has reached Claude Code's transcript within
 *  `ROW_SYNC_WAIT_MS` (`NativeRowSync`): unlike a failed open or read, it says the transcript, as
 *  read, lacks the row. */
export class TranscriptRowMissingError extends Error {
  constructor() {
    super("the Send's row has not reached Claude Code's transcript")
    this.name = "TranscriptRowMissingError"
  }
}

/** The row ids a sync waits for: a set, or what gives them as they stand at each step of the
 *  wait, so a row that the write's record comes to rest on while the sync waits is read too
 *  (`UserTurnState`). */
export type SyncedRows = ReadonlySet<string> | (() => ReadonlySet<string>)

/** Makes Claude Code's transcript row of a Send durable before the turn state saves its write and
 *  posts its receipt (`claudeTranscriptRowSync`). A host with no such transcript, Codex's, has
 *  none. A pane whose bridge takes receipts makes no fsync of it, and only asks `held` of the rows
 *  a failure saved by an earlier process may hold (`ReceiptTurnState.leaveRowSyncToBridge`). */
export interface NativeRowSync {
  /** Reads on to a row that holds one of `rows` written and fsyncs the transcript, answering
   *  `"synced"`, or `"failed"` where a failed fsync may have dropped that row, which is never
   *  tried again for it; a row written after the failure gets a later fsync of its own.
   *  `failures` holds the failed fsyncs, which the turn state saves with its next save and
   *  restores after a restart. A step before any fsync that fails rejects, and the next sync
   *  tries it again. */
  sync(rows: SyncedRows, failures: RowSyncFailures): Promise<"synced" | "failed">
  /** Reads on to a row that holds one of `rows` written, as `sync` does, and answers whether a
   *  failure in `failures` holds it, with no fsync. */
  held(rows: SyncedRows, failures: RowSyncFailures): Promise<boolean>
  /** Reads on once, with no wait for a row and no fsync, and answers whether the transcript now
   *  holds a row that holds one of `rows` written. A read that fails rejects. */
  holds(rows: SyncedRows): Promise<boolean>
  /** Closes the transcript handle the syncs keep open, once every sync under way has ended; a
   *  sync after it rejects. The session closes it when it ends. */
  close(): Promise<void>
}

/** The bytes of `chunks`, `length` in all, in one array. */
function joinChunks(chunks: readonly Uint8Array[], length: number): Uint8Array {
  const joined = new Uint8Array(length)
  let at = 0
  for (const chunk of chunks) {
    joined.set(chunk, at)
    at += chunk.length
  }
  return joined
}

/**
 * Makes the transcript row of a Send durable before its write is recorded and its receipt posted
 * (`NativeRowSync`). fsync flushes only what a `write(2)` already put in the file, so the sync
 * first reads the transcript `locate` finds on from where its last read of that inode ended until
 * a row holding one of `rows` written turns up (`writtenInputs`), then fsyncs the read-only handle
 * that read it, and the transcript's directory the first time this process sees the file's inode,
 * since a new file's entry is not durable with its data.
 *
 * The plugin is the transcript's one syncer, and it keeps one handle to each inode open from the
 * first sync that sees it until `close`: Linux reports a writeback error once to each open file
 * that was open when it happened, and to a file opened later only while no file has seen it yet
 * (`lib/errseq.c`), so a second syncer, or a handle opened per sync, could see a success where
 * the error went to another. This rests on Claude Code never fsyncing the transcript, so an error
 * from before the first sync is still unseen when that handle opens; across a restart, the
 * failures the turn state saved stand in for an error the earlier process saw.
 *
 * A failed fsync of the file answers `"failed"`, and records in `failures` the file's size after
 * it, before the answer: every later sync of a row that starts below that size answers it with no
 * fsync, also in a later process, since the kernel may have dropped those dirty pages while still
 * serving them from its cache, and a retried fsync can succeed without writing them. The
 * transcript is append-only, so a row that starts at or past that size was written after the
 * failure, and a later fsync that covers it is made; one that fails records the new size the same
 * way. A failed fsync of the directory records that every row of the file is held: each needs the
 * one directory entry, and a retry can succeed without writing it. A new file that takes a failed
 * file's device and inode is held by its record too. A step before any fsync that fails rejects
 * (a failed open or read, the row not there within `ROW_SYNC_WAIT_MS`), and the next sync tries
 * it again.
 */
export function claudeTranscriptRowSync(
  locate: () => Promise<string | undefined>,
  files: RowSyncFiles = NODE_ROW_SYNC_FILES,
  clock: TranscriptClock = REAL_TIME,
): NativeRowSync {
  /** The transcript's inode the syncs hold open, and what their reads of it found. */
  interface Reader {
    readonly path: string
    readonly inode: string
    readonly handle: RowSyncFile
    /** Where the read of complete lines ended. */
    offset: number
    /** Where the latest row read that holds each input id written starts (`writtenInputs`). */
    readonly written: Map<string, number>
  }
  let reader: Reader | undefined
  let closed = false
  const directoriesSynced = new Set<string>()
  const decoder = new TextDecoder()
  let running: Promise<unknown> = Promise.resolve()

  /** Runs `step` once every step before it has ended: one reader, with its handle and offset,
   *  serves every sync, while a sync waiting for its row holds no step. */
  const exclusive = <T>(step: () => Promise<T>): Promise<T> => {
    const next = running.then(step)
    running = next.catch(() => undefined)
    return next
  }

  /** The reader of the file `path` names now: the one held open, or, where the path names
   *  another inode, a handle opened to it in its place. */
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

  /** Reads `current`'s handle, of `size` bytes, on from where its last read ended. A line that
   *  spans chunks is kept as those chunks and joined once, when its end comes, so no byte is
   *  copied or searched for a line's end more than once. */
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

  /** Reads on to the latest row that holds one of `wanted` written: its reader and where it
   *  starts, or undefined where the transcript does not hold one yet. */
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
    /** Where the latest row read that holds one of `rows` starts. */
    const rowStart = (): number | undefined => {
      const starts = [...rows].flatMap((row) => current.written.get(row) ?? [])
      return starts.length === 0 ? undefined : Math.max(...starts)
    }
    if (rowStart() === undefined) await readOn(current, size)
    const start = rowStart()
    return start === undefined ? undefined : { current, path, start }
  }

  /** Whether a failure in `failures` holds the row of the file `inode` that starts at `start`. */
  const heldBy = (failures: RowSyncFailures, inode: string, start: number): boolean => {
    const failed = failures.of(inode)
    return failed !== undefined && (failed.directory || start < failed.size)
  }

  /** Reads on and, where the transcript now holds one of `wanted`, fsyncs it: undefined where
   *  it does not hold one yet. */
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
      // A size that cannot be read holds every row of the file, as no row can be placed after
      // the failure.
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

  /** Runs `step` until it answers, as each sync or check of a row does, and rejects once the row
   *  has not come within `ROW_SYNC_WAIT_MS`. */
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

/** The earlier input frames a fold took into a user row (`mergedSendUuids`); the row's own `uuid`
 *  is its last frame's. */
function mergedSendUuids(data: JsonObject): readonly string[] {
  const merged = data["mergedSendUuids"]
  return Array.isArray(merged)
    ? merged.filter((each): each is string => typeof each === "string" && each !== "")
    : []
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
      readCheckpoint,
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
      if (state !== "unsettled") return undefined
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
      // starts before `through` (`timelineStep`).
      liveFrom: (through) => {
        let before: TimelineChain | undefined
        for (const [start, chain] of chains) if (start < through) before = chain
        return before === undefined
          ? Number.NEGATIVE_INFINITY
          : timelineStep(before, undefined, false, undefined).place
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
      // A concurrent transcript read must also see rows whose identity is still on its way to disk.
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
