import {
  type AgentStreamPosition,
  type AgentStreamPublisher,
  agentStreamKey,
  conversationPlace,
  type PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import { rememberBounded, rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import type { ModEvent } from "../hooks/mod-protocol"
import type { ClaudeRowIdentity, StreamInput } from "./agent-stream-claude"
import type { ClaudeTranscriptRead } from "./claude-transcript"
import { type KeptPlace, type TimelineChain, timelineStep } from "./claude-transcript-events"

export const AGENT_STREAM_SEEN_ROWS_MAX = 512

// Claude Code 2.1.310 writes a row reported outside a request as the mod reports it, and the
// follower reads that line on the file's change notice or within its 500 ms poll: 750 ms holds
// such a row for its place and leaves the relay the rest of the live view's one-second target.
export const AGENT_STREAM_HELD_ROW_MS = 750

export const AGENT_STREAM_HELD_ROWS_MAX = 512

type Place = AgentStreamPosition & { readonly slot?: true }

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
  readonly heldRowMs: number
  readonly noteRow: (identity: ClaudeRowIdentity) => void
  readonly recordedPlace: (uuid: string) => KeptPlace | undefined
}

export class ClaudePlacement {
  readonly #options: ClaudePlacementOptions
  readonly #positions = new Map<string, Place>()
  readonly #awaitingPosition = new Map<string, (string | StepAnchor)[]>()
  readonly #anchoredRows = new Set<string>()
  readonly #unplacedNotes = new Map<string, ClaudeRowIdentity>()
  // A queue of rows in flight, not a bounded record: past its cap the oldest row is sent where it
  // arrived, never forgotten.
  readonly #held = new Map<
    string,
    {
      readonly reportedAt: number
      readonly rows: ProjectedRow[]
      readonly bound: ReturnType<typeof setTimeout>
    }
  >()
  readonly #slots = new Map<string, Place>()
  readonly #unplacedSteps = new Map<string, StepAnchor>()
  readonly #arrivals = new Map<string, number>()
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
        rememberBoundedEntry(this.#positions, uuid, slot, AGENT_STREAM_SEEN_ROWS_MAX)
      }
      if (!this.#positions.has(uuid) && !this.#arrivals.has(uuid)) {
        this.#newest = conversationPlace(this.#newest, source.at)
        rememberBoundedEntry(this.#arrivals, uuid, this.#newest, AGENT_STREAM_SEEN_ROWS_MAX)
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

  get placedThrough(): number | undefined {
    return this.#timeline.placed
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
    this.#arrivals.delete(uuid)
    const recorded = this.#options.recordedPlace(uuid)
    const own = takesPlace || this.#anchoredRows.has(uuid)
    const step = this.#awaitingPosition
      .get(uuid)
      ?.find((target): target is StepAnchor => typeof target !== "string" && !target.placed)
    const next = timelineStep(this.#timeline, recorded, own, step?.position.at ?? time)
    this.#timeline = next.chain
    const at = next.place
    if (!next.slot) this.#took(at, step)
    const position: Place = next.slot ? { at, slot: true } : { at }
    if (recorded === undefined && !own) {
      rememberBoundedEntry(this.#slots, uuid, position, AGENT_STREAM_SEEN_ROWS_MAX)
      return undefined
    }
    rememberBoundedEntry(this.#positions, uuid, position, AGENT_STREAM_SEEN_ROWS_MAX)
    const note = this.#unplacedNotes.get(uuid)
    if (note !== undefined) {
      this.#unplacedNotes.delete(uuid)
      this.#options.noteRow(placedIdentity(note, position))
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
      this.#options.noteRow(placedIdentity(row, position))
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
    const waiting = this.#held.get(anchor)
    if (waiting !== undefined) {
      waiting.rows.push(row)
      return undefined
    }
    this.#held.set(anchor, {
      bound: setTimeout(() => this.#releaseUnplaced(anchor), this.#options.heldRowMs),
      reportedAt: this.reported(anchor),
      rows: [row],
    })
    if (this.#held.size > AGENT_STREAM_HELD_ROWS_MAX) {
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
    for (const { bound } of this.#held.values()) clearTimeout(bound)
    this.#held.clear()
    this.#reportOrder.clear()
    this.#slots.clear()
    this.#unplacedSteps.clear()
    this.#arrivals.clear()
    this.#transcriptRows.clear()
    this.#followerEvents.clear()
    this.#timeline = { lastSlot: undefined, placed: undefined }
    this.#newest = undefined
    this.#stepAnchor = undefined
    this.#caughtUpThrough = undefined
    this.#firstStepPlace = undefined
  }

  #took(at: number, step: StepAnchor | undefined): void {
    let taken = at
    let waiting = this.#waitingAt(taken, step)
    while (waiting !== undefined) {
      const next = this.#waitingAt(taken + 1, step)
      taken += 1
      if (typeof waiting === "string") {
        this.#arrivals.set(waiting, taken)
      } else {
        waiting.position = { at: taken }
        this.#options.publisher.reposition(
          this.#options.framesSubject(),
          waiting.key,
          waiting.position,
        )
      }
      waiting = next
    }
    this.#newest = Math.max(this.#newest ?? taken, taken)
  }

  #waitingAt(at: number, step: StepAnchor | undefined): StepAnchor | string | undefined {
    for (const waiting of this.#unplacedSteps.values()) {
      if (waiting === step || waiting.position.at < at) continue
      if (waiting.position.at === at) return waiting
      break
    }
    for (const [uuid, arrival] of this.#arrivals) {
      if (arrival < at) continue
      return arrival === at ? uuid : undefined
    }
    return undefined
  }

  #send(row: ProjectedRow, position?: AgentStreamPosition): boolean {
    const [subject, message, streaming, dispatchId] = row
    if (message.role === "event" && this.transcriptHolds(message.id)) return false
    return this.#options.publisher.record(subject, message, streaming, dispatchId, position)
  }

  #takeHeld(uuid: string): readonly ProjectedRow[] | undefined {
    const waiting = this.#held.get(uuid)
    if (waiting === undefined) return undefined
    clearTimeout(waiting.bound)
    this.#held.delete(uuid)
    return waiting.rows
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
    const rows = this.#takeHeld(uuid)
    if (rows === undefined) return
    const at = this.#arrivals.get(uuid)
    this.#arrivals.delete(uuid)
    const arrival = at === undefined ? undefined : { at }
    for (const row of rows) {
      if (!this.#send(row, arrival)) continue
      const key = agentStreamKey(row[1])
      if (key !== null) this.#matchPosition(uuid, key)
    }
  }
}

function placedIdentity(identity: ClaudeRowIdentity, place: Place): ClaudeRowIdentity {
  return { ...identity, place: place.at, ...(place.slot === true && { slot: true as const }) }
}
