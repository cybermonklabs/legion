import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts"
import {
  type AgentStreamPosition,
  type AgentStreamPublisher,
  agentStreamKey,
  conversationPlace,
  copied,
  type PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import type { ModEvent } from "../hooks/mod-protocol"
import type { ClaudeRowIdentity, StreamInput } from "./agent-stream-claude"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import type { ClaudeTranscriptRead } from "./claude-transcript"
import { type TimelineChain, timelineStep } from "./claude-transcript-events"

export const AGENT_STREAM_SEEN_ROWS_MAX = 512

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

function cut(text: string, limit: number): string {
  const shown = capAgentStreamText(text, limit)
  return shown === text ? text : copied(shown)
}

function heldMessage(message: StreamInput): StreamInput {
  if (message.role === "event") {
    const words = message.content
    if (typeof words !== "string") return message
    const shown = cut(words, AGENT_STREAM_LIMITS.partChars)
    return shown === words ? message : { ...message, content: shown }
  }
  const { content } = message
  if (typeof content === "string") {
    const limit =
      message.role === "toolResult" ? AGENT_STREAM_LIMITS.toolChars : AGENT_STREAM_LIMITS.partChars
    const shown = cut(content, limit)
    return shown === content ? message : { ...message, content: shown }
  }
  let changed = false
  const parts = content.map((part) => {
    const text = part.text === undefined ? undefined : cut(part.text, AGENT_STREAM_LIMITS.partChars)
    const thinking =
      part.thinking === undefined ? undefined : cut(part.thinking, AGENT_STREAM_LIMITS.partChars)
    if (text === part.text && thinking === part.thinking) return part
    changed = true
    return {
      ...part,
      ...(text !== undefined && { text }),
      ...(thinking !== undefined && { thinking }),
    }
  })
  return changed ? { ...message, content: parts } : message
}

function heldRow(row: ProjectedRow): ProjectedRow {
  const [subject, message, streaming, dispatchId, anchor, waitsForLine] = row
  const held = heldMessage(message)
  return held === message ? row : [subject, held, streaming, dispatchId, anchor, waitsForLine]
}

export class ClaudePlacement {
  readonly #options: ClaudePlacementOptions
  readonly #positions = new Map<string, AgentStreamPosition>()
  readonly #awaitingPosition = new Map<string, (string | StepAnchor)[]>()
  readonly #anchoredRows = new Set<string>()
  readonly #unplacedNotes = new Map<string, ClaudeRowIdentity>()
  readonly #held = new Map<string, { readonly reportedAt: number; readonly rows: ProjectedRow[] }>()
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
    const waiting = this.#held.get(anchor)
    if (waiting !== undefined) {
      const key = agentStreamKey(row[1])
      const same =
        key === null ? -1 : waiting.rows.findIndex((held) => agentStreamKey(held[1]) === key)
      if (same === -1) waiting.rows.push(kept)
      else waiting.rows[same] = kept
      return undefined
    }
    this.#held.set(anchor, { reportedAt: this.reported(anchor), rows: [kept] })
    if (this.#held.size > AGENT_STREAM_SEEN_ROWS_MAX) {
      const [oldest] = this.#held.keys()
      if (oldest !== undefined) this.#releaseUnplaced(oldest)
    }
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
    this.#held.delete(uuid)
    return waiting?.rows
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
      if (held.reportedAt < reportedAt && !held.rows.some((row) => row[5])) {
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
