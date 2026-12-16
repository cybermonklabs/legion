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
import type { ModEvent } from "../hooks/mod-protocol"
import type { ClaudeRowIdentity, StreamInput } from "./agent-stream-claude"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import type { ClaudeTranscriptRead } from "./claude-transcript"

/**
 * The most row ids the live view remembers of each kind: the rows it has read, so a row that
 * arrives twice is read once, and the rows it has placed or waits to place.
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
 * How long a row the mod appended waits for the transcript follower to place it before it is
 * published at the publisher's own place. The mod reports a row just before Claude Code writes it,
 * and the follower reads the file at each change notice and at least every half second
 * (`followTranscript`), and finds a new file within a tenth of one (`waitForTranscript`): two
 * seconds is four of its polls, past a missed notice and a slow write, and still short beside the
 * time a person takes to read a row, so a row the transcript never holds shows soon all the same.
 */
const PLACEMENT_WAIT_MS = 2_000

/**
 * The places a millisecond holds for the rows the follower reads before the mod reports them
 * (`ClaudePlacement`'s `place`). A power of two, so each is exact, and few enough that a double
 * still tells each from the next at this century's times (it resolves 2^-11 ms below 2^42 ms).
 */
const SLOTS_PER_MS = 1_024

/** A streamed step's frame: where it goes out, and whether the transcript follower has placed its
 *  first row, after which it stands at that row's place. */
export interface StepAnchor {
  readonly key: string
  position: AgentStreamPosition
  placed: boolean
}

/** One row the stream projected, and what it goes out by: the uuid of the row the mod appended,
 *  whose place the follower gives, the step it belongs to, or nothing, for the publisher's own
 *  place. */
export type ProjectedRow = [
  subject: string,
  message: StreamInput,
  streaming: boolean,
  dispatchId: string | undefined,
  anchor: string | StepAnchor | undefined,
]

export interface ClaudePlacementOptions {
  readonly publisher: Pick<AgentStreamPublisher, "backfill" | "record" | "reposition">
  readonly framesSubject: () => string
  /** Keeps a row's identity beside the transcript (`ClaudeTranscript`'s `noteRow`). */
  readonly noteRow: (identity: ClaudeRowIdentity) => void
  /** The place a row's identity keeps (`ClaudeTranscript`'s `placeOf`): an earlier process's row
   *  stands there, as the transcript reader places it. */
  readonly recordedPlace: (uuid: string) => number | undefined
}

/**
 * The places of the live conversation's rows, as the transcript reader gives them again
 * (`timelinePlaces` in `./claude-transcript`).
 *
 * A row that takes a place by itself (`ClaudeTimelineRow`'s `takesPlace`), or that the live view
 * drew before the follower read it, takes a whole place on the follower's chain
 * (`conversationPlace`). A row that takes none, read before the mod reports it, gets a slot within
 * the millisecond after the chain's last place, the next of `SLOTS_PER_MS` there: if the mod then
 * reports it, it goes out at that slot at once and its identity keeps it; if nobody does, the slot
 * is never used and moves nothing. A row read before the chain holds any place, or past the last
 * slot of its millisecond, gets none, and its report waits `PLACEMENT_WAIT_MS` and goes out at the
 * publisher's own place.
 */
export class ClaudePlacement {
  readonly #options: ClaudePlacementOptions
  readonly #positions = new Map<string, AgentStreamPosition>()
  readonly #awaitingPosition = new Map<string, (string | StepAnchor)[]>()
  /** The rows whose frame stands at the place the follower gives them: a row the mod appended
   *  with a time of its own, and a streamed step's response rows. Their identities keep that place
   *  (`ClaudeRowIdentity`'s `place`), so a read of the transcript draws them there too; a row a
   *  mod with no time of its own appended stands at the receiver's clock, which no read gives. */
  readonly #anchoredRows = new Set<string>()
  /** The identities noted for anchored rows the follower has not placed yet, noted again with the
   *  place once it does. */
  readonly #unplacedNotes = new Map<string, ClaudeRowIdentity>()
  /** The rows the mod appended that wait for the follower to place them, by the row's uuid, each
   *  with the timer that publishes them unplaced (`PLACEMENT_WAIT_MS`). */
  readonly #held = new Map<
    string,
    { readonly rows: ProjectedRow[]; readonly timer: ReturnType<typeof setTimeout> }
  >()
  /** The slot of each row the follower read that took no place, by its uuid. */
  readonly #slots = new Map<string, number>()
  /** The streamed steps whose first row the follower has not placed, by their frame's key, in the
   *  order they went out, which is the order of their places. */
  readonly #unplacedSteps = new Map<string, StepAnchor>()
  /** The events the follower published, which a mod row of the same id does not repeat. */
  readonly #transcriptRows = new Set<string>()
  /** The place of the last row the follower placed on its chain, the last slot given or read back
   *  since it, and the newest place this stream has given any frame: a row or a step that went out
   *  before the follower placed its first row. */
  #placed: number | undefined
  #lastSlot: number | undefined
  #newest: number | undefined
  #stepAnchor: StepAnchor | undefined
  /** The byte after the last line the follower read before it went live, once it has. */
  #caughtUpThrough: number | undefined

  constructor(options: ClaudePlacementOptions) {
    this.#options = options
  }

  /** What the row `message`, projected from the mod's event `source`, goes out by: the row's own
   *  uuid for a row appended with a time of its own, which takes the slot the follower kept for it
   *  if it read the row first, the current step for a step's snapshot, or nothing for a row with
   *  no time of its own, which stands at the receiver's clock. */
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

  /**
   * Places the row `uuid` the follower has read, of time `time`, and publishes what waits for that
   * place; `takesPlace` says whether the row takes one by itself. Answers its place, or undefined
   * for a row that takes none.
   */
  place(
    uuid: string,
    time: number | undefined,
    takesPlace: boolean,
  ): AgentStreamPosition | undefined {
    const kept = this.#positions.get(uuid)
    if (kept !== undefined) return kept
    const recorded = this.#options.recordedPlace(uuid)
    let at: number
    if (recorded !== undefined && this.#placed !== undefined && recorded < this.#placed + 1) {
      // An earlier process drew the row at the slot it read the row at, before its report.
      at = recorded
      this.#lastSlot = Math.max(this.#lastSlot ?? recorded, recorded)
    } else if (takesPlace || recorded !== undefined || this.#anchoredRows.has(uuid)) {
      at = this.#chain(uuid, recorded ?? time)
    } else {
      this.#keepSlot(uuid)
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
      this.#options.noteRow({ ...row, place: position.at })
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
    } else {
      const timer = setTimeout(() => this.#releaseUnplaced(anchor), PLACEMENT_WAIT_MS)
      timer.unref?.()
      this.#held.set(anchor, { rows: [row], timer })
    }
    return undefined
  }

  /** Publishes an event only the transcript holds, at the place the follower gave its row, once. */
  record({ event, position }: PositionedAgentStreamEvent): void {
    if (this.#transcriptRows.has(event.id)) return
    rememberBounded(this.#transcriptRows, event.id, AGENT_STREAM_SEEN_ROWS_MAX)
    this.#write(this.#options.framesSubject(), event, false, undefined, position)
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

  /** Whether the follower published the row `uuid` as an event of the transcript's own. */
  transcriptHolds(uuid: string): boolean {
    return this.#transcriptRows.has(uuid)
  }

  /** The place below which a restore of `read` draws the rows: the rows the follower read before
   *  it went live are the conversation so far, and every later row is this process's, which the
   *  mod reports live. Before the follower has caught up, every row the read holds is among those
   *  it reads first. */
  restoreCut(read: Pick<ClaudeTranscriptRead, "liveFrom">): number {
    return read.liveFrom(this.#caughtUpThrough ?? Number.POSITIVE_INFINITY)
  }

  /** Publishes every held row unplaced: no follower places a row once the session's events end. */
  releaseHeld(): void {
    for (const uuid of [...this.#held.keys()]) this.#releaseUnplaced(uuid)
  }

  /** Forgets every place, anchor, held row and published event: the follower stopped. */
  reset(): void {
    this.#positions.clear()
    this.#awaitingPosition.clear()
    this.#anchoredRows.clear()
    this.#unplacedNotes.clear()
    for (const { timer } of this.#held.values()) clearTimeout(timer)
    this.#held.clear()
    this.#slots.clear()
    this.#unplacedSteps.clear()
    this.#transcriptRows.clear()
    this.#placed = undefined
    this.#lastSlot = undefined
    this.#newest = undefined
    this.#stepAnchor = undefined
    this.#caughtUpThrough = undefined
  }

  /**
   * The whole place of the row `uuid` of time `time` on the follower's chain. The first row of a
   * streamed step stands where the step went out, unless a row placed since stands there or later;
   * every other row stands at its own time, or at the place an earlier process gave it. A step
   * that still waits for its first row and stands at the place a row takes moves a millisecond up
   * before the row goes out, and so does a step it then meets, so no two frames ever share a
   * place. A step below or above that place stays: its first row moves it once, as far as the rows
   * read before that row reach.
   */
  #chain(uuid: string, time: number | undefined): number {
    const step = this.#awaitingPosition
      .get(uuid)
      ?.find((target): target is StepAnchor => typeof target !== "string" && !target.placed)
    const at = conversationPlace(this.#placed, step?.position.at ?? time)
    this.#placed = at
    this.#lastSlot = undefined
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
    return at
  }

  #keepSlot(uuid: string): void {
    if (this.#placed === undefined) return
    const slot = (this.#lastSlot ?? this.#placed) + 1 / SLOTS_PER_MS
    if (slot >= this.#placed + 1) return
    this.#lastSlot = slot
    rememberBoundedEntry(this.#slots, uuid, slot, AGENT_STREAM_SEEN_ROWS_MAX)
  }

  #send(row: ProjectedRow, position?: AgentStreamPosition): boolean {
    const [subject, message, streaming, dispatchId] = row
    if (message.role === "event" && this.#transcriptRows.has(message.id)) return false
    return this.#write(subject, message, streaming, dispatchId, position)
  }

  /** The one path every frame of a row takes to the publisher. */
  #write(
    subject: string,
    message: StreamInput,
    streaming: boolean,
    dispatchId: string | undefined,
    position: AgentStreamPosition | undefined,
  ): boolean {
    return this.#options.publisher.record(subject, message, streaming, dispatchId, position)
  }

  #takeHeld(uuid: string): readonly ProjectedRow[] | undefined {
    const waiting = this.#held.get(uuid)
    if (waiting === undefined) return undefined
    this.#held.delete(uuid)
    clearTimeout(waiting.timer)
    return waiting.rows
  }

  /** Publishes the rows held for `uuid` unplaced: the transcript did not hold the row in time. A
   *  place the follower gives it later still moves it there. */
  #releaseUnplaced(uuid: string): void {
    for (const row of this.#takeHeld(uuid) ?? []) {
      if (!this.#send(row)) continue
      const key = agentStreamKey(row[1])
      if (key !== null) this.#matchPosition(uuid, key)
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
      // A streamed step may have several response rows. Only the first match places it.
      target.placed = true
      target.position = position
      this.#unplacedSteps.delete(target.key)
      this.#options.publisher.reposition(this.#options.framesSubject(), target.key, position)
    }
  }
}
