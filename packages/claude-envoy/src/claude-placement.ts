import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamDeliveredMessage,
  capAgentStreamText,
} from "@legion/contracts"
import {
  AGENT_STREAM_RING_BYTES,
  type AgentStreamPosition,
  type AgentStreamPublisher,
  agentStreamKey,
  conversationPlace,
  copied,
  type PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import { type AgentStreamToolFrames, describeCall } from "@legion/pi-shared/agent-stream-tools"
import type { ModEvent } from "../hooks/mod-protocol"
import type { ClaudeRowIdentity, ClaudeStreamMessage, StreamInput } from "./agent-stream-claude"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { claudeToolDescriber } from "./claude-tool-kinds"
import type { ClaudeTranscriptRead } from "./claude-transcript"
import { type TimelineChain, timelineStep } from "./claude-transcript-events"

export const AGENT_STREAM_SEEN_ROWS_MAX = 512

const HELD_BYTES = 2 * AGENT_STREAM_RING_BYTES

const HELD_ROW_BYTES = 512

const HELD_VALUE_BYTES = 128

const HELD_ARGUMENT_CHARS = AGENT_STREAM_LIMITS.toolChars + AGENT_STREAM_LIMITS.toolTitleChars

const HELD_ARGUMENT_DEPTH = 100

const HELD_CALLS: AgentStreamToolFrames = {
  describer: claudeToolDescriber(),
  ended: new Set(),
  started: new Map(),
}

type Part = Exclude<ClaudeStreamMessage["content"], string>[number]

export interface StepAnchor {
  readonly key: string
  position: AgentStreamPosition
  placed: boolean
}

export type ProjectedRow = [
  subject: string,
  message: StreamInput,
  streaming: boolean,
  dispatchId: string | undefined,
  anchor: string | StepAnchor | undefined,
  waitsForLine: boolean,
]

export interface ClaudePlacementOptions {
  readonly publisher: Pick<AgentStreamPublisher, "backfill" | "record" | "reposition">
  readonly framesSubject: () => string
  readonly noteRow: (identity: ClaudeRowIdentity) => void
  readonly recordedPlace: (uuid: string) => number | undefined
}

interface HeldRow {
  row: ProjectedRow
  bytes: number
}

function cut(text: string, limit: number): string {
  const shown = capAgentStreamText(text, limit)
  return shown === text ? text : copied(shown)
}

function withStrings(value: unknown, words: (text: string) => string): unknown {
  let changed = false
  const depths = new Map<unknown, number>()
  const json = JSON.stringify(value, function (this: unknown, _key: string, item: unknown) {
    if (typeof item === "string") {
      const shown = words(item)
      if (shown !== item) changed = true
      return shown
    }
    if (typeof item !== "object" || item === null) return item
    const depth = (depths.get(this) ?? 0) + 1
    if (depth > HELD_ARGUMENT_DEPTH) {
      changed = true
      return null
    }
    depths.set(item, depth)
    return item
  })
  return changed && json !== undefined ? JSON.parse(json) : value
}

function withDelivered(
  delivered: AgentStreamDeliveredMessage,
  words: (text: string) => string,
): AgentStreamDeliveredMessage {
  const body = words(delivered.body)
  let changed = body !== delivered.body
  const notes = delivered.notes.map((note) => {
    const shown = words(note)
    if (shown !== note) changed = true
    return shown
  })
  return changed ? { ...delivered, body, notes } : delivered
}

function withParts(
  content: readonly Part[],
  words: (text: string) => string,
  calls: (part: Part) => unknown,
): readonly Part[] {
  let changed = false
  const parts = content.map((part) => {
    const text = part.text === undefined ? undefined : words(part.text)
    const thinking = part.thinking === undefined ? undefined : words(part.thinking)
    const args = part.arguments === undefined ? undefined : calls(part)
    if (text === part.text && thinking === part.thinking && args === part.arguments) return part
    changed = true
    return {
      ...part,
      ...(text !== undefined && { text }),
      ...(thinking !== undefined && { thinking }),
      ...(args !== undefined && { arguments: args }),
    }
  })
  return changed ? parts : content
}

function withWords(
  message: StreamInput,
  words: (text: string) => string,
  calls: (part: Part) => unknown = (part) => withStrings(part.arguments, words),
): StreamInput {
  if (message.role === "event") {
    const { content } = message
    if (typeof content !== "string") return message
    const shown = words(content)
    return shown === content ? message : { ...message, content: shown }
  }
  const delivered =
    message.delivered === undefined ? undefined : withDelivered(message.delivered, words)
  const content =
    typeof message.content === "string"
      ? words(message.content)
      : withParts(message.content, words, calls)
  return content === message.content && delivered === message.delivered
    ? message
    : { ...message, content, ...(delivered !== undefined && { delivered }) }
}

function heldWords(message: StreamInput): { readonly chars: number; readonly bytes: number } {
  let chars = 0
  let keyChars = 0
  let values = 0
  const word = (text: string) => {
    chars += text.length
    values += 1
    return text
  }
  withWords(message, word, ({ arguments: args }) => {
    JSON.stringify(args, function (this: unknown, key: string, item: unknown) {
      if (!Array.isArray(this)) {
        keyChars += key.length
        values += 1
      }
      if (typeof item !== "string") {
        values += 1
        return item
      }
      word(item)
      return ""
    })
    return args
  })
  return { chars, bytes: HELD_ROW_BYTES + values * HELD_VALUE_BYTES + 2 * (chars + keyChars) }
}

function within(limit: number): (text: string) => string {
  let room = limit
  return (text) => {
    if (text.length <= Math.max(room, AGENT_STREAM_TRUNCATION_SUFFIX.length)) {
      room = Math.max(0, room - text.length)
      return text
    }
    const shown = cut(text, Math.max(0, room - AGENT_STREAM_TRUNCATION_SUFFIX.length))
    room = 0
    return shown
  }
}

function withMessage(row: ProjectedRow, message: StreamInput): ProjectedRow {
  if (message === row[1]) return row
  const [subject, , streaming, dispatchId, anchor, waitsForLine] = row
  return [subject, message, streaming, dispatchId, anchor, waitsForLine]
}

function heldArguments(part: Part): unknown {
  const args = part.arguments
  const id = typeof part.id === "string" ? part.id : ""
  const name = typeof part.name === "string" ? part.name : "tool"
  const described = (given: unknown) =>
    JSON.stringify(describeCall(HELD_CALLS, { arguments: given, id, name }))
  try {
    let whole: string | undefined
    for (const limit of [HELD_ARGUMENT_CHARS, Number.POSITIVE_INFINITY]) {
      const kept = withStrings(args, (text) => (text.length > limit ? text.slice(0, limit) : text))
      if (kept === args) return args
      whole ??= described(args)
      if (described(kept) === whole) return kept
    }
  } catch {
    return AGENT_STREAM_TRUNCATION_SUFFIX
  }
  return AGENT_STREAM_TRUNCATION_SUFFIX
}

function owned(message: StreamInput): StreamInput {
  if (message.role === "event") {
    const { content } = message
    return {
      ...message,
      origin: copied(message.origin),
      ...(typeof content === "string" && { content: copied(content) }),
    }
  }
  const { content, delivered } = message
  return {
    ...message,
    content:
      typeof content === "string"
        ? copied(content)
        : content.map((part) => ({
            ...part,
            ...(part.text !== undefined && { text: copied(part.text) }),
            ...(part.thinking !== undefined && { thinking: copied(part.thinking) }),
          })),
    ...(delivered !== undefined && {
      delivered: {
        body: copied(delivered.body),
        notes: delivered.notes.map((note) => copied(note)),
        sender: copied(delivered.sender),
      },
    }),
  }
}

function heldLimit(message: StreamInput): number {
  if (message.role === "event" || message.delivered !== undefined) {
    return AGENT_STREAM_LIMITS.historyBytes
  }
  if (message.role !== "toolResult" || message.toolCallId === undefined) {
    return AGENT_STREAM_LIMITS.partChars
  }
  return typeof message.content === "string"
    ? AGENT_STREAM_LIMITS.toolChars
    : AGENT_STREAM_LIMITS.historyBytes
}

function heldRow(row: ProjectedRow): HeldRow {
  const message = row[1]
  const limit = heldLimit(message)
  const kept = withMessage(
    row,
    owned(withWords(message, (text) => cut(text, limit), heldArguments)),
  )
  return { row: kept, bytes: heldWords(kept[1]).bytes }
}

export class ClaudePlacement {
  readonly #options: ClaudePlacementOptions
  readonly #positions = new Map<string, AgentStreamPosition>()
  readonly #awaitingPosition = new Map<string, (string | StepAnchor)[]>()
  readonly #anchoredRows = new Set<string>()
  readonly #unplacedNotes = new Map<string, ClaudeRowIdentity>()
  readonly #held = new Map<string, { readonly reportedAt: number; readonly rows: HeldRow[] }>()
  #heldBytes = 0
  readonly #slots = new Map<string, number>()
  readonly #unplacedSteps = new Map<string, StepAnchor>()
  readonly #transcriptRows = new Set<string>()
  readonly #followerEvents = new Set<string>()
  #timeline: TimelineChain = { lastSlot: undefined, placed: undefined }
  #newest: number | undefined
  #stepAnchor: StepAnchor | undefined
  #caughtUpThrough: number | undefined
  #firstStepPlace: number | undefined
  readonly #reportOrder = new Map<string, number>()
  #reports = 0

  constructor(options: ClaudePlacementOptions) {
    this.#options = options
  }

  anchor(
    message: StreamInput,
    source: Extract<ModEvent, { kind: "append" | "step" }>,
  ): string | StepAnchor | undefined {
    if (source.at === undefined || !Number.isFinite(source.at)) return undefined
    if (source.kind === "append") {
      const { uuid } = source
      rememberBounded(this.#anchoredRows, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
      const slot = this.#slots.get(uuid)
      if (slot !== undefined && !this.#positions.has(uuid)) {
        this.#slots.delete(uuid)
        rememberBoundedEntry(this.#positions, uuid, { at: slot }, AGENT_STREAM_SEEN_ROWS_MAX)
      }
      return uuid
    }
    if (this.#stepAnchor === undefined) {
      const key = agentStreamKey(message)
      if (key !== null) {
        this.#newest = conversationPlace(this.#newest, source.at)
        this.#stepAnchor = { key, placed: false, position: { at: this.#newest } }
        this.#firstStepPlace ??= this.#newest
        rememberBoundedEntry(this.#unplacedSteps, key, this.#stepAnchor, AGENT_STREAM_SEEN_ROWS_MAX)
      }
    }
    return this.#stepAnchor
  }

  endStep(): void {
    this.#stepAnchor = undefined
  }

  anchorResponse(uuid: string): void {
    const step = this.#stepAnchor
    if (step === undefined || step.placed) return
    this.#matchPosition(uuid, step)
    rememberBounded(this.#anchoredRows, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
  }

  reported(uuid: string): number {
    const known = this.#reportOrder.get(uuid)
    if (known !== undefined) return known
    const reportedAt = this.#reports
    this.#reports += 1
    rememberBoundedEntry(this.#reportOrder, uuid, reportedAt, AGENT_STREAM_SEEN_ROWS_MAX)
    return reportedAt
  }

  place(
    uuid: string,
    time: number | undefined,
    takesPlace: boolean,
    ownEvent: boolean,
  ): AgentStreamPosition | undefined {
    const reportedAt = this.#reportOrder.get(uuid)
    if (reportedAt !== undefined) this.#releaseReportedBefore(reportedAt)
    const kept = this.#positions.get(uuid)
    if (kept !== undefined) return kept
    const recorded = this.#options.recordedPlace(uuid)
    const own = takesPlace || this.#anchoredRows.has(uuid)
    const step = this.#awaitingPosition
      .get(uuid)
      ?.find((target): target is StepAnchor => typeof target !== "string" && !target.placed)
    const next = timelineStep(this.#timeline, recorded, own, step?.position.at ?? time)
    this.#timeline = next.chain
    const at = next.place
    if (!next.slot) this.#took(at, step)
    if (recorded === undefined && !own) {
      rememberBoundedEntry(this.#slots, uuid, at, AGENT_STREAM_SEEN_ROWS_MAX)
      return undefined
    }
    const position = { at }
    rememberBoundedEntry(this.#positions, uuid, position, AGENT_STREAM_SEEN_ROWS_MAX)
    const note = this.#unplacedNotes.get(uuid)
    if (note !== undefined) {
      this.#unplacedNotes.delete(uuid)
      this.#options.noteRow({ ...note, place: at })
    }
    const waiting = this.#awaitingPosition.get(uuid)
    if (waiting !== undefined) {
      this.#awaitingPosition.delete(uuid)
      for (const target of waiting) this.#placeTarget(target, position)
    }
    if (ownEvent) rememberBounded(this.#followerEvents, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
    for (const row of this.#takeHeld(uuid) ?? []) this.publish(row)
    return position
  }

  noteRow(row: ClaudeRowIdentity): void {
    if (!this.#anchoredRows.has(row.uuid)) {
      this.#options.noteRow(row)
      return
    }
    const position = this.#positions.get(row.uuid)
    if (position !== undefined) {
      this.#options.noteRow({ ...row, place: position.at })
      return
    }
    rememberBoundedEntry(this.#unplacedNotes, row.uuid, row, AGENT_STREAM_SEEN_ROWS_MAX)
    this.#options.noteRow(row)
  }

  publish(row: ProjectedRow): boolean | undefined {
    const anchor = row[4]
    if (typeof anchor !== "string") return this.#send(row, anchor?.position)
    const position = this.#positions.get(anchor)
    if (position !== undefined) return this.#send(row, position)
    const kept = heldRow(row)
    this.#heldBytes += kept.bytes
    const waiting = this.#held.get(anchor)
    if (waiting !== undefined) {
      const key = agentStreamKey(row[1])
      const same =
        key === null ? -1 : waiting.rows.findIndex((held) => agentStreamKey(held.row[1]) === key)
      if (same === -1) waiting.rows.push(kept)
      else {
        this.#heldBytes -= waiting.rows[same]?.bytes ?? 0
        waiting.rows[same] = kept
      }
    } else {
      this.#held.set(anchor, { reportedAt: this.reported(anchor), rows: [kept] })
      if (this.#held.size > AGENT_STREAM_SEEN_ROWS_MAX) {
        const [oldest] = this.#held.keys()
        if (oldest !== undefined) this.#releaseUnplaced(oldest)
      }
    }
    this.#fitHeld()
    return undefined
  }

  record({ event, position }: PositionedAgentStreamEvent): void {
    if (this.#transcriptRows.has(event.id)) return
    rememberBounded(this.#transcriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
    this.#options.publisher.record(this.#options.framesSubject(), event, false, undefined, position)
  }

  backfill(rows: readonly PositionedAgentStreamEvent[], through: number): void {
    this.#caughtUpThrough = through
    for (const { event } of rows) {
      rememberBounded(this.#transcriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
    }
    this.#options.publisher.backfill(this.#options.framesSubject(), rows)
  }

  transcriptHolds(uuid: string): boolean {
    return this.#transcriptRows.has(uuid) || this.#followerEvents.has(uuid)
  }

  restoreCut(read: Pick<ClaudeTranscriptRead, "liveFrom">): number {
    return Math.min(
      read.liveFrom(this.#caughtUpThrough ?? Number.POSITIVE_INFINITY),
      this.#firstStepPlace ?? Number.POSITIVE_INFINITY,
    )
  }

  releaseHeld(): void {
    for (const uuid of this.#held.keys()) this.#releaseUnplaced(uuid)
  }

  reset(): void {
    this.#positions.clear()
    this.#awaitingPosition.clear()
    this.#anchoredRows.clear()
    this.#unplacedNotes.clear()
    this.#held.clear()
    this.#heldBytes = 0
    this.#reportOrder.clear()
    this.#slots.clear()
    this.#unplacedSteps.clear()
    this.#transcriptRows.clear()
    this.#followerEvents.clear()
    this.#timeline = { lastSlot: undefined, placed: undefined }
    this.#newest = undefined
    this.#stepAnchor = undefined
    this.#caughtUpThrough = undefined
    this.#firstStepPlace = undefined
  }

  #took(at: number, step: StepAnchor | undefined): void {
    this.#newest = Math.max(this.#newest ?? at, at)
    let taken = at
    for (const waiting of this.#unplacedSteps.values()) {
      if (waiting === step || waiting.position.at < taken) continue
      if (waiting.position.at > taken) break
      taken += 1
      waiting.position = { at: taken }
      this.#options.publisher.reposition(
        this.#options.framesSubject(),
        waiting.key,
        waiting.position,
      )
    }
  }

  #send(row: ProjectedRow, position?: AgentStreamPosition): boolean {
    const [subject, message, streaming, dispatchId] = row
    if (message.role === "event" && this.transcriptHolds(message.id)) return false
    return this.#options.publisher.record(subject, message, streaming, dispatchId, position)
  }

  #takeHeld(uuid: string): readonly ProjectedRow[] | undefined {
    const waiting = this.#held.get(uuid)
    if (waiting === undefined) return undefined
    this.#held.delete(uuid)
    for (const { bytes } of waiting.rows) this.#heldBytes -= bytes
    return waiting.rows.map(({ row }) => row)
  }

  #fitHeld(): void {
    for (const { rows } of this.#held.values()) {
      for (const held of rows) {
        while (this.#heldBytes > HELD_BYTES) {
          const message = held.row[1]
          const over = this.#heldBytes - HELD_BYTES
          const shown = withWords(message, within(heldWords(message).chars - Math.ceil(over / 2)))
          const { bytes } = heldWords(shown)
          if (bytes >= held.bytes) break
          held.row = withMessage(held.row, shown)
          this.#heldBytes += bytes - held.bytes
          held.bytes = bytes
        }
        if (this.#heldBytes <= HELD_BYTES) return
      }
    }
  }

  #matchPosition(uuid: string, target: string | StepAnchor): void {
    const position = this.#positions.get(uuid)
    if (position !== undefined) {
      this.#placeTarget(target, position)
      return
    }
    const waiting = this.#awaitingPosition.get(uuid)
    if (waiting === undefined) {
      rememberBoundedEntry(this.#awaitingPosition, uuid, [target], AGENT_STREAM_SEEN_ROWS_MAX)
    } else waiting.push(target)
  }

  #placeTarget(target: string | StepAnchor, position: AgentStreamPosition): void {
    if (typeof target === "string") {
      this.#options.publisher.reposition(this.#options.framesSubject(), target, position)
    } else if (!target.placed) {
      target.placed = true
      target.position = position
      this.#unplacedSteps.delete(target.key)
      this.#options.publisher.reposition(this.#options.framesSubject(), target.key, position)
    }
  }

  #releaseReportedBefore(reportedAt: number): void {
    for (const [uuid, held] of this.#held) {
      if (held.reportedAt < reportedAt && !held.rows.some(({ row }) => row[5])) {
        this.#releaseUnplaced(uuid)
      }
    }
  }

  #releaseUnplaced(uuid: string): void {
    for (const row of this.#takeHeld(uuid) ?? []) {
      if (!this.#send(row)) continue
      const key = agentStreamKey(row[1])
      if (key !== null) this.#matchPosition(uuid, key)
    }
  }
}
