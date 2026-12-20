// Where the live Claude Code conversation's rows stand on its timeline. The transcript follower
// hands each row it reads here (`followClaudeTranscriptEvents`), a row the mod reports goes out
// at the place its transcript row takes, and the events only the transcript holds go out at theirs.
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

/**
 * The most row ids the live view remembers of each kind: the rows it has read, so a row that
 * arrives twice is read once, and the rows it has placed.
 *
 * The mod reports every row it appends itself, because Claude Code does not re-enter a mod's
 * own `session.append` hook for one (`../hooks/mod.ts`); a host that does fire that hook as
 * well would send the row twice, and the view would draw it twice and the session would read
 * the same `command` row twice (`./mod-session`). The two copies are a moment apart, so a few
 * hundred ids is past any window one could cross, and the record is bounded (`rememberBounded`)
 * rather than kept for the session's life.
 */
export const AGENT_STREAM_SEEN_ROWS_MAX = 512

/**
 * How long a row the mod reports waits for the place the transcript follower gives its line
 * before it goes out where it arrived, the place it took when the mod reported it, so that it
 * shows within a second of its report, the live view's target for the agent's output. Claude Code
 * 2.1.310 writes a row reported outside a request as the mod reports it, and the follower reads
 * that line on the file's change notice, or within its 500 ms poll where none comes: so 750 ms
 * holds such a row for its place and leaves the relay the rest of the second. A row a plugin
 * appends during a request is written only with that request's response, seconds later: it goes
 * out at the bound, below the response's steps, and moves once to its line's place when the
 * follower reads that line.
 */
export const AGENT_STREAM_HELD_ROW_MS = 750

/**
 * The most rows that wait for their place at once (`ClaudePlacement`'s `#held`). Each goes out
 * within `AGENT_STREAM_HELD_ROW_MS`, so only a burst of more rows than this inside one bound
 * reaches it, and the oldest then goes out early, as the bound would send it: the map holds no
 * more than a burst's worth of rows however fast the mod reports them.
 */
export const AGENT_STREAM_HELD_ROWS_MAX = 512

/** A row's place, and whether the follower gave it as a slot (`timelineStep`), which the row's
 *  identity then keeps (`ClaudeRowIdentity`'s `slot`). */
type Place = AgentStreamPosition & { readonly slot?: true }

/** A streamed step's frame: where it goes out, and whether the transcript follower has placed its
 *  first row, after which it stands at that row's place. */
export interface StepAnchor {
  readonly key: string
  position: AgentStreamPosition
  placed: boolean
}

/** One row the stream projected, and what it goes out by: the uuid of the row the mod appended,
 *  whose place the follower gives, the step it belongs to, or nothing, for the publisher's own
 *  place; and whether it waits for its own line rather than going out early when a row reported
 *  after it is read (`isEngineAttachment`). */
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
  /** How long a row the mod reports waits for its place (`AGENT_STREAM_HELD_ROW_MS`). */
  readonly heldRowMs: number
  /** Keeps a row's identity beside the transcript (`ClaudeTranscript`'s `noteRow`). */
  readonly noteRow: (identity: ClaudeRowIdentity) => void
  /** The place a row's identity keeps (`ClaudeTranscript`'s `placeOf`): an earlier process's row
   *  stands there, as the transcript reader places it. */
  readonly recordedPlace: (uuid: string) => KeptPlace | undefined
}

/**
 * The places of the live conversation's rows, by the rule the transcript reader places them by
 * again (`timelineStep`).
 *
 * A row that takes a place by itself (`ClaudeTimelineRow`'s `takesPlace`), or that the live view
 * drew before the follower read it, takes a whole place on the follower's chain. A row that takes
 * none, read before the mod reports it, gets a slot, or past the last slot of a millisecond the
 * next whole place, as `timelineStep` says: if the mod then reports it, it goes out there at once
 * and its identity keeps it; if nobody does, it is never used. A reported row whose line the
 * follower has not read yet takes a place as the mod reports it, past the newest place this stream
 * has given (`#arrivals`), so a step that starts after it stands above it. It waits for the
 * follower's place while the follower looks for the transcript or reads it, for
 * `AGENT_STREAM_HELD_ROW_MS` at most: it goes out at the follower's place if that comes first, and
 * where it arrived if not. When the follower reads that line and publishes an event of the row's
 * own, the mod's projection of the row as an event does not go out at all, whether it waits for
 * the line or is reported after it: the transcript's event holds the public words, the mod's may
 * not. A row marked to wait for its own line (`isEngineAttachment`) does not go out early when a
 * row reported after it is read.
 * The mod is expected to report rows in the order Claude Code writes them, so a held row the
 * follower has not read by the time it reads a row reported after it is taken for one Claude Code
 * never wrote - a note in a response a Stop cut short, which the row the Stop writes then follows -
 * and goes out where it arrived. The order can fail: the mod reports a composer prompt once it is
 * stored, a plugin's own row once its append answers and any other row as it enters the hook, so
 * two rows in flight can be reported in one order and written in the other. A row that went out
 * early still moves to the place the follower gives its line if the follower reads it, so live it
 * ends where a read of the transcript draws it, and an event of the transcript's own then brings
 * the words its copy went out without. A turn's end proves nothing by itself: Claude Code writes a
 * stopped turn's rows at the Stop, which can reach the file after the turn's end. A reported row
 * Claude Code never writes, such as one a `/compact` or a rewind drops, waits until the bound
 * passes, a later reported row is read, unless it waits for its own line, or the events end, and
 * then goes out where it arrived. The oldest held row goes out early the same way once more than
 * `AGENT_STREAM_HELD_ROWS_MAX` wait. Where no follower will place a row, it goes out where it
 * arrived for good (`releaseHeld`): once the follower stops, its search for the transcript fails
 * or the session's events end.
 */
export class ClaudePlacement {
  readonly #options: ClaudePlacementOptions
  readonly #positions = new Map<string, Place>()
  readonly #awaitingPosition = new Map<string, (string | StepAnchor)[]>()
  /** The rows whose frame stands at the place the follower gives them: a row the mod appended
   *  with a time of its own, and a streamed step's response rows. Their identities keep that place
   *  (`ClaudeRowIdentity`'s `place`), so a read of the transcript draws them there too; a row a
   *  mod with no time of its own appended stands at the receiver's clock, which no read gives. */
  readonly #anchoredRows = new Set<string>()
  /** The identities noted for anchored rows the follower has not placed yet, noted again with the
   *  place once it does. */
  readonly #unplacedNotes = new Map<string, ClaudeRowIdentity>()
  /** The rows the mod appended that wait for the follower to place them, by the row's uuid, the
   *  oldest first, each with the number it was reported under (`reported`) and the timer that
   *  sends them when the bound passes (`AGENT_STREAM_HELD_ROW_MS`). A queue of rows in flight, not
   *  a bounded record (`@legion/pi-shared/bounded-set`): past its cap its oldest row is sent where
   *  it is kept, never forgotten. */
  readonly #held = new Map<
    string,
    {
      readonly reportedAt: number
      readonly rows: ProjectedRow[]
      readonly bound: ReturnType<typeof setTimeout>
    }
  >()
  /** The place kept for each row the follower read that took none of its own, by its uuid: its
   *  slot, or past the last slot of the millisecond the next whole place (`timelineStep`). */
  readonly #slots = new Map<string, Place>()
  /** The streamed steps whose first row the follower has not placed, by their frame's key, in the
   *  order they went out, which is the order of their places. */
  readonly #unplacedSteps = new Map<string, StepAnchor>()
  /** The place each reported row the follower had not read took as the mod reported it, by the
   *  row's uuid, in the order of their places: past every place this stream had given then, so a
   *  step that starts later stands above it. A held row no follower places goes out there
   *  (`#releaseUnplaced`); a row the follower places drops it. */
  readonly #arrivals = new Map<string, number>()
  /** The events the follower published, which a mod row of the same id does not repeat. */
  readonly #transcriptRows = new Set<string>()
  /** The rows the follower read that carry an event of their own, which goes out through `record`
   *  or, while it catches up, `backfill`: a copy of the mod's of the same row, held or reported
   *  later, does not go out in its place. */
  readonly #followerEvents = new Set<string>()
  /** The follower's chain, and the newest place this stream has given: a row the follower placed,
   *  a step that went out before the follower placed its first row, or a reported row's arrival. */
  #timeline: TimelineChain = { lastSlot: undefined, placed: undefined }
  #newest: number | undefined
  #stepAnchor: StepAnchor | undefined
  /** The byte after the last line the follower read before it went live, once it has. */
  #caughtUpThrough: number | undefined
  /** The place the first step this stream drew went out at: its snapshot's time, or a millisecond
   *  past the newest place given before it, whichever is later. Every response of this process
   *  stands at or above it, its report here or not: a step's rows are stamped after its first
   *  snapshot, on the clock the snapshot's `at` comes from, and a read places each row after the
   *  rows before it in the file, which hold every row placed before that snapshot. */
  #firstStepPlace: number | undefined
  readonly #reportOrder = new Map<string, number>()
  #reports = 0

  constructor(options: ClaudePlacementOptions) {
    this.#options = options
  }

  /** What the row `message`, projected from the mod's event `source`, goes out by: the row's own
   *  uuid for a row appended with a time of its own, which takes the place the follower kept for it
   *  if it read the row first and else its arrival (`#arrivals`), the current step for a step's
   *  snapshot, or nothing for a row with no time of its own, which stands at the receiver's clock. */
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

  /** The step whose snapshots go out under the current anchor ended: the next one takes its own. */
  endStep(): void {
    this.#stepAnchor = undefined
  }

  /** The mod reported a response row of the current step: the step's first such row the follower
   *  places is where the step stands. */
  anchorResponse(uuid: string): void {
    const step = this.#stepAnchor
    if (step === undefined || step.placed) return
    this.#matchPosition(uuid, step)
    rememberBounded(this.#anchoredRows, uuid, AGENT_STREAM_SEEN_ROWS_MAX)
  }

  /** The mod reported the row `uuid` of the conversation, which Claude Code is expected to write
   *  after every row reported before it. Answers the number the row was reported under. */
  reported(uuid: string): number {
    const known = this.#reportOrder.get(uuid)
    if (known !== undefined) return known
    const reportedAt = this.#reports
    this.#reports += 1
    rememberBoundedEntry(this.#reportOrder, uuid, reportedAt, AGENT_STREAM_SEEN_ROWS_MAX)
    return reportedAt
  }

  /** The newest whole place on the follower's chain: the place of the newest row it read that took
   *  one. Every row that holds a call takes one, so each call it read stands at or before it. */
  get placedThrough(): number | undefined {
    return this.#timeline.placed
  }

  /**
   * Places the row `uuid` the follower has read, of time `time`, and publishes what waits for that
   * place; `takesPlace` says whether the row takes one by itself, and `ownEvent` whether the
   * follower publishes an event of the row's own, in whose place no held event of the mod's goes
   * out. Answers its place, or undefined for a row that takes none, whose place is kept for a
   * report of it.
   */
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
    // The first row of a streamed step stands where the step went out, unless a row placed since
    // stands there or later.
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

  /** Notes a row's identity, with the place the follower gave it where the row is anchored. */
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

  /** Publishes one projected row, and returns whether the publisher took it as a new snapshot, or
   *  undefined for a row the mod appended that waits for the follower to place it. */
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

  /** Publishes an event only the transcript holds, at the place the follower gave its row, once. */
  record({ event, position }: PositionedAgentStreamEvent): void {
    if (this.#transcriptRows.has(event.id)) return
    rememberBounded(this.#transcriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
    this.#options.publisher.record(this.#options.framesSubject(), event, false, undefined, position)
  }

  /** Takes the events the follower read before it went live, and the byte after the last line it
   *  read then. */
  backfill(rows: readonly PositionedAgentStreamEvent[], through: number): void {
    this.#caughtUpThrough = through
    for (const { event } of rows) {
      rememberBounded(this.#transcriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
    }
    this.#options.publisher.backfill(this.#options.framesSubject(), rows)
  }

  /** Whether the follower read the row `uuid` as an event of the transcript's own. */
  transcriptHolds(uuid: string): boolean {
    return this.#transcriptRows.has(uuid) || this.#followerEvents.has(uuid)
  }

  /** The place below which a restore of `read` draws the rows: the rows the follower read before
   *  it went live are the conversation so far, and every later row is this process's, which the
   *  mod reports live. Before the follower has caught up, every row the read holds is among those
   *  it reads first. A follower that goes live late reads this process's first rows as well, and a
   *  response among them that the read holds before its report arrives here has no identity to
   *  draw it as its step (`ClaudeRowIdentity`'s `stepId`): the cut is never above the first step
   *  this stream drew, which every response of this process stands at or above. */
  restoreCut(read: Pick<ClaudeTranscriptRead, "liveFrom">): number {
    return Math.min(
      read.liveFrom(this.#caughtUpThrough ?? Number.POSITIVE_INFINITY),
      this.#firstStepPlace ?? Number.POSITIVE_INFINITY,
    )
  }

  /** Publishes every held row where it arrived (`#releaseUnplaced`): no follower will place it. */
  releaseHeld(): void {
    for (const uuid of this.#held.keys()) this.#releaseUnplaced(uuid)
  }

  /** Forgets every place, anchor, held row and published event: the follower stopped. */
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

  /**
   * Takes the whole place `at` a row on the follower's chain took. A step that still waits for its
   * first row, or a reported row's arrival (`#arrivals`), that stands at that place moves a
   * millisecond up before the row goes out, and so does each one it then meets, so no two frames
   * ever share a place. One below or above that place stays: a step's first row moves it once, as
   * far as the rows read before that row reach. `step` is the step whose first row took the place,
   * which that row then places.
   */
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

  /** What stands at the place `at` on this stream's own chain: a step but `step` that still waits
   *  for its first row, or else the uuid of the reported row whose arrival it is. */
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
      // A streamed step may have several response rows. Only the first match places it.
      target.placed = true
      target.position = position
      this.#unplacedSteps.delete(target.key)
      this.#options.publisher.reposition(this.#options.framesSubject(), target.key, position)
    }
  }

  /** Publishes where it arrived every held row reported before the one reported `reportedAt`,
   *  whose line the follower has read: Claude Code is expected never to write them. A row marked
   *  to wait for its own line waits on: if Claude Code writes it after all, the follower's event of
   *  it is what goes out. */
  #releaseReportedBefore(reportedAt: number): void {
    for (const [uuid, held] of this.#held) {
      if (held.reportedAt < reportedAt && !held.rows.some((row) => row[5])) {
        this.#releaseUnplaced(uuid)
      }
    }
  }

  /** Publishes the rows held for `uuid` at the place the row took as the mod reported it
   *  (`#arrivals`), below every step that started after that report. Should the follower read the
   *  row's line after all, the place it gives the row moves them there. */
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

/** `identity` with the place the follower gave its row, flagged where that place is a slot. */
function placedIdentity(identity: ClaudeRowIdentity, place: Place): ClaudeRowIdentity {
  return { ...identity, place: place.at, ...(place.slot === true && { slot: true as const }) }
}
