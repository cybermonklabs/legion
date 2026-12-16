// Where the live Claude Code conversation's rows stand on its timeline. The transcript follower
// places each row it reads (`followClaudeTranscriptEvents`), and a row the mod reports goes out
// at the place the follower gives its transcript row.
import {
  type AgentStreamPosition,
  type AgentStreamPublisher,
  agentStreamKey,
  conversationPlace,
} from "@legion/pi-shared/agent-stream"
import type { ModEvent } from "../hooks/mod-protocol"
import type { ClaudeRowIdentity, StreamInput } from "./agent-stream-claude"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"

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
  readonly publisher: Pick<AgentStreamPublisher, "record" | "reposition">
  readonly framesSubject: () => string
  /** Whether the follower has published the event `id`, which then goes out no second time. */
  readonly published: (id: string) => boolean
  /** Keeps a row's identity beside the transcript (`ClaudeTranscript`'s `noteRow`). */
  readonly noteRow: (identity: ClaudeRowIdentity) => void
  /** The place a row's identity keeps (`ClaudeTranscript`'s `placeOf`): an earlier process's row
   *  stands there, as the transcript reader places it. */
  readonly recordedPlace: (uuid: string) => number | undefined
}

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
  /** The place the follower gave the last row it placed, and the newest place this stream has
   *  given any frame: a row or a step that went out before the follower placed its first row. */
  #placed: number | undefined
  #newest: number | undefined
  #stepAnchor: StepAnchor | undefined
  /** The byte after the last line the follower read before it went live, once it has. */
  caughtUpThrough: number | undefined

  constructor(options: ClaudePlacementOptions) {
    this.#options = options
  }

  /** What the row `message`, projected from the mod's event `source`, goes out by: the row's own
   *  uuid for a row appended with a time of its own, the current step for a step's snapshot, or
   *  nothing for a row with no time of its own, which stands at the receiver's clock. */
  anchor(
    message: StreamInput,
    source: Extract<ModEvent, { kind: "append" | "step" }>,
  ): string | StepAnchor | undefined {
    if (source.at === undefined || !Number.isFinite(source.at)) return undefined
    if (source.kind === "append") {
      rememberBounded(this.#anchoredRows, source.uuid, AGENT_STREAM_SEEN_ROWS_MAX)
      return source.uuid
    }
    if (this.#stepAnchor === undefined) {
      const key = agentStreamKey(message)
      if (key !== null) {
        this.#newest = conversationPlace(this.#newest, source.at)
        this.#stepAnchor = { key, placed: false, position: { at: this.#newest } }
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

  /** Whether the row `uuid`, which takes no place by its own content, takes one all the same:
   *  this stream anchored it, or an earlier process did and its identity keeps the place. */
  anchored(uuid: string): boolean {
    return this.#anchoredRows.has(uuid) || this.#options.recordedPlace(uuid) !== undefined
  }

  /** Places the row `uuid` the follower has read, of time `time`, and publishes what waits for
   *  that place. */
  place(uuid: string, time: number | undefined): AgentStreamPosition {
    const kept = this.#positions.get(uuid)
    if (kept !== undefined) return kept
    const waiting = this.#awaitingPosition.get(uuid)
    // A row an earlier process placed stands where its identity keeps it, and the first row of a
    // streamed step where the step went out, unless a row placed since stands there or later;
    // every other row stands at its own time. The transcript reader places the file's rows alike
    // (`conversationPlace`), reading each kept place back from the row's identity.
    const step = waiting?.find(
      (target): target is StepAnchor => typeof target !== "string" && !target.placed,
    )
    const placed = conversationPlace(
      this.#placed,
      this.#options.recordedPlace(uuid) ?? step?.position.at ?? time,
    )
    this.#placed = placed
    this.#newest = Math.max(this.#newest ?? placed, placed)
    const position = { at: placed }
    rememberBoundedEntry(this.#positions, uuid, position, AGENT_STREAM_SEEN_ROWS_MAX)
    const note = this.#unplacedNotes.get(uuid)
    if (note !== undefined) {
      this.#unplacedNotes.delete(uuid)
      this.#options.noteRow({ ...note, place: placed })
    }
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

  /** Publishes every held row unplaced: no follower places a row once the session's events end. */
  releaseHeld(): void {
    for (const uuid of [...this.#held.keys()]) this.#releaseUnplaced(uuid)
  }

  /** Forgets every place, anchor and held row: the follower stopped. */
  reset(): void {
    this.#positions.clear()
    this.#awaitingPosition.clear()
    this.#anchoredRows.clear()
    this.#unplacedNotes.clear()
    for (const { timer } of this.#held.values()) clearTimeout(timer)
    this.#held.clear()
    this.#placed = undefined
    this.#newest = undefined
    this.#stepAnchor = undefined
    this.caughtUpThrough = undefined
  }

  #send(
    [subject, message, streaming, dispatchId]: ProjectedRow,
    position?: AgentStreamPosition,
  ): boolean {
    if (message.role === "event" && this.#options.published(message.id)) return false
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
      this.#options.publisher.reposition(this.#options.framesSubject(), target.key, position)
    }
  }
}
