import {
  type CatchupRegisterResult,
  decodeEnvoyNativePosition,
  ENVOY_POSITION_PROTOCOL,
  type EnvoyContextCommitAnswer,
  type EnvoyNativePosition,
  type EnvoyPositionOutcome,
  encodeEnvoyNativePosition,
  nativePositionDirectGetSubject,
  nativePositionKeySubject,
  parseNatsTimeStamp,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import type { NativeClock, NativePeriods } from "./clock";
import type { ContextInbox } from "./inbox";
import { readKvKey, writeKvKey } from "./kv-record";
import { wireText } from "./wire-text";

/**
 * A native context's position record in `envoy_session_positions`, under
 * `envoyNativePositionKey(sid, ctx)` (`n.<pkey>`), written on `nativePositionKeySubject` and read by
 * `nativePositionDirectGetSubject` through the session account's import and the contracts' codec.
 * `applyPositionEvent` is the record's rule, with no I/O; a
 * `PositionKeeper` holds the context's position, applies each event as handling completes and
 * writes the result durably, one write at a time.
 *
 * The rule, as the parent design's "Context admission and eligibility" and "Presence, positions
 * and the legacy bridge" give it:
 * - a copy handled (`handled`), answered `already-applied` (`repeat`) or refused after its dead
 *   letter is durable (`refused`) advances `read_seq` to its sequence, and `mailbox_seq` too when
 *   it came from the context's own mailbox; `handled` and `repeat` raise the source to the copy's;
 * - a frame the position filter dropped as a duplicate raises `repeats` alone, keeping the
 *   position and its outcome, and `repeat` raises it too;
 * - a gap the host recorded is the write's outcome `gap` and moves no sequence; an item passed as
 *   a gap (`gap_item`), a `withheld` one, which stands in the place of a copy catch-up withheld, a
 *   stored gap marker the host was told of or a copy the host ended `unopened` once its dead letter
 *   is durable, is the write's outcome `gap` too and advances the sequences past itself as a refused
 *   copy does;
 * - a registration in force, a first one and one again after `retired` or `unknown` alike, is the
 *   write's outcome `registered`: it sets `registration_seq` and `registration_stream`, the pair its
 *   commit answer names, and the first watermark its register answer returns (`accounted_seq`,
 *   `accounted_at`; the commit answer's own watermark is the pair the service computed that one
 *   from), and starts `read_seq` at 0. `read_seq` and the watermark are bound to the mailbox
 *   identity and that pair: a retry of the same registration, the same `registration_seq` and
 *   `registration_stream`, keeps `read_seq` and takes no watermark behind the one the position
 *   holds, and a registration of another pair, the same `registration_seq` under another
 *   `registration_stream` among them, takes its own and never the earlier one's. The start of the
 *   context's view again (`reset`) is written as a registration of another pair, whichever pair it
 *   names: `read_seq` 0 and the first watermark of the tail answer it follows. It keeps
 *   `mailbox_seq` and the source, so a context registered again keeps its floor; a change of scope
 *   is a new context, a key of its own from 0;
 * - a new `mailbox_stream_id` voids `mailbox_seq`, `read_seq` and the watermark, so the context
 *   reads the new stream from its first copy and never skips by an old sequence;
 * - a write that handles nothing is the write's outcome `accounted`, and keeps the source and
 *   `repeats`. It is one of two kinds. One advances `read_seq`, and `mailbox_seq` with it after
 *   the activation point: a merged read that ended before the activation point and accounted for
 *   every copy of the view through its tail moves `read_seq` to that tail, past the copies the
 *   view excludes, under the registration it read; an item passed with nothing handled, a marker of
 *   the context's own mailbox, which carries nothing for the host, an item of it finished before
 *   the view started again or a copy whose dead letter got a final answer, moves `read_seq` to its
 *   sequence, and `mailbox_seq` too for one of that mailbox once the context passed its activation
 *   point, whose own marker is the view's last item. The other moves
 *   only the watermark (`accounted_seq`, `accounted_at`), by a read the session accounted for or an
 *   empty tail check, never lowering `accounted_seq` and keeping it when an offered tail is below
 *   it while still moving `accounted_at`, at most once in `watermarkMinIntervalMs` of the injected
 *   clock;
 * - `activated` is set by the marker write that passes the activation point, which moves
 *   `mailbox_seq` to that marker, and kept after it; a write that names another pair or another
 *   `mailbox_stream_id`, or that starts `read_seq` again at 0 (a registration of another pair, the
 *   start of the view again, a new identity), leaves it out. No write under one
 *   `mailbox_stream_id` lowers `mailbox_seq`;
 * - a write carries the outcome of an event it holds, or a duplicate's kept one, never one an
 *   event did not have: an event that names no outcome (`eventOutcome`), a new identity or an
 *   event that moves nothing, is held and goes with the next write that has one.
 *
 * The keeper acts on no position until the stream's leader confirms it, since a direct get may be
 * answered by a replica behind the leader: after the read at the start it writes the record it
 * read again, the same value, by a compare-and-set on the revision it read, and on a refusal it
 * reads again. A key that holds no position needs no such write: the context's first write is a
 * compare-and-set on the revision read (0 for a key that holds nothing), which the leader refuses
 * as well while a newer revision stands.
 *
 * After that every write is a compare-and-set on the revision last read or written, so a write
 * that rests on an older copy of the record is refused at the leader; the keeper then reads the
 * record again and applies the events not yet written to what that read returns, under the same
 * rule, and writes again. A write whose answer never came may have landed: the keeper reads the
 * key by its direct get and sends the same record again on the same revision; a refusal confirms
 * the write when that read held the record, and otherwise reads again, where a record that is the
 * one it sent is that write, which landed, and no further write is made for it.
 *
 * A context that has handled no session copy has no source yet: its record names the source as
 * `source_stream_id` "" with `source_seq` 0, the two together. The record is written from the
 * context's registration on, so an absent key means a context that never registered, and a draft
 * that names no `registration_stream` writes no record: the contracts' codec refuses a position
 * without one.
 */

/** A position as the keeper holds it: the record's fields, those it cannot know yet absent. */
export interface PositionDraft {
  readonly mailbox_stream_id?: string;
  readonly mailbox_seq: number;
  readonly registration_seq: number;
  /** The registration in force's `registration_stream`; none before the context's first
   *  registration. */
  readonly registration_stream?: string;
  readonly read_seq: number;
  /** The highest source the context handled; none before its first handled copy. */
  readonly source?: PositionSource;
  readonly accounted_seq: number;
  readonly accounted_at?: string;
  readonly outcome?: EnvoyPositionOutcome;
  readonly repeats: number;
  /** The context takes live copies under the draft's pair and identity: the record's `activated`,
   *  set by the write that reaches the activation point and left out of any write that names
   *  another pair or identity, or that starts `read_seq` again at 0. */
  readonly activated?: true;
}

/** A registration as its commit answer names it: the sequence its record landed at in
 *  ENVOY_NOTIFICATIONS and the SHA-256 of the identity of ENVOY_NOTIFICATIONS it landed under. */
export type RegistrationPair = Pick<
  EnvoyContextCommitAnswer,
  "registration_seq" | "registration_stream"
>;

/** The registration pair `position` holds, or undefined before its first registration. */
export function positionRegistration(position: PositionDraft): RegistrationPair | undefined {
  const { registration_seq, registration_stream } = position;
  return registration_stream === undefined ? undefined : { registration_seq, registration_stream };
}

/** Whether `a` and `b` are the same registration pair; false where either is absent. */
export function sameRegistration(
  a: RegistrationPair | undefined,
  b: RegistrationPair | undefined
): boolean {
  return (
    a !== undefined &&
    b !== undefined &&
    a.registration_seq === b.registration_seq &&
    a.registration_stream === b.registration_stream
  );
}

/** Whether `position` holds the registration `pair`. */
function holdsRegistration(position: PositionDraft, pair: RegistrationPair): boolean {
  return sameRegistration(positionRegistration(position), pair);
}

/** A context's position before anything is known of it: a new context, all at 0. */
export const EMPTY_POSITION: PositionDraft = {
  mailbox_seq: 0,
  registration_seq: 0,
  read_seq: 0,
  accounted_seq: 0,
  repeats: 0,
};

/** The record's source fields of a context that has handled no session copy. */
const NO_SOURCE = { source_stream_id: "", source_seq: 0 } as const;

/** Where a copy was stored, under the mailbox stream identity it was read in. */
export interface CopyPlace {
  readonly mailboxStreamId: string;
  readonly seq: number;
  /** It came from the context's own mailbox, not another mailbox of its session. */
  readonly own: boolean;
}

/** A session copy's source: its source stream identity and its sequence there. */
export interface PositionSource {
  readonly streamId: string;
  readonly seq: number;
}

/** What moves a position, each once handling of it completed. */
export type PositionEvent =
  /** The mailbox stream identity the context holds now. */
  | { readonly type: "identity"; readonly mailboxStreamId: string }
  /** A registration in force: its register answer, whose commit answer names the registration's
   *  pair, with the mailbox identity and the first watermark it returns. `reset` for the start of
   *  the context's view again, which takes `read_seq` 0 and the answer's first watermark even for
   *  the pair the position holds. */
  | {
      readonly type: "registration";
      readonly answer: Pick<
        CatchupRegisterResult,
        "commit" | "mailbox_stream_id" | "accounted_seq" | "accounted_at"
      >;
      readonly reset?: true;
    }
  | {
      readonly type: "copy";
      readonly outcome: "handled" | "repeat";
      readonly place: CopyPlace;
      readonly source: PositionSource;
    }
  | { readonly type: "copy"; readonly outcome: "refused"; readonly place: CopyPlace }
  /** A frame the position filter dropped: a copy already behind the position. */
  | { readonly type: "duplicate" }
  /** A gap the host recorded that no stored item stands for. */
  | { readonly type: "gap"; readonly mailboxStreamId: string }
  /** The item at `place`, passed as a gap: a `withheld` one, which hands the host nothing, a stored
   *  gap marker the host was told of, or a copy the host ended `unopened`. */
  | { readonly type: "gap_item"; readonly place: CopyPlace }
  /** A read, or a tail check that found nothing new, accounted for every eligible copy through
   *  `accountedSeq`, its tail captured at `accountedAt` by the catch-up service's clock. */
  | {
      readonly type: "watermark";
      readonly mailboxStreamId: string;
      readonly accountedSeq: number;
      readonly accountedAt: string;
    }
  /** A merged read, sent under the registration `registration`, that ended before the activation
   *  point and accounted for every copy of the view through its tail `readSeq`: each was handed to
   *  the host and handled, or the view excludes it. */
  | {
      readonly type: "read";
      readonly mailboxStreamId: string;
      readonly registration: RegistrationPair;
      readonly readSeq: number;
    }
  /** The item at `seq`, passed with nothing handled once every item before it was: a marker of the
   *  context's own mailbox, which carries nothing for the host, an item of that mailbox finished
   *  before the view started again, or a copy whose dead letter got a final answer. `activated`
   *  for an item of the context's own mailbox where the context had passed its activation point by
   *  it, its activation point among them, so that `mailbox_seq` moves with `read_seq` and the
   *  position records that it is activated. */
  | {
      readonly type: "accounted_item";
      readonly mailboxStreamId: string;
      readonly seq: number;
      readonly activated: boolean;
    };

/** `position` with no `activated`. */
function deactivated(position: PositionDraft): PositionDraft {
  if (position.activated === undefined) return position;
  const { activated: _activated, ...rest } = position;
  return rest;
}

function voided(position: PositionDraft, mailboxStreamId: string): PositionDraft {
  return {
    ...deactivated(position),
    mailbox_stream_id: mailboxStreamId,
    mailbox_seq: 0,
    read_seq: 0,
    accounted_seq: 0,
    accounted_at: undefined,
  };
}

/** `position` under the identity `mailboxStreamId`: voided when it counts in another. */
function under(position: PositionDraft, mailboxStreamId: string): PositionDraft {
  return position.mailbox_stream_id === mailboxStreamId
    ? position
    : voided(position, mailboxStreamId);
}

/** `position` past the item at `place`: `read_seq`, and `mailbox_seq` for the context's own
 *  mailbox, at least its sequence. */
function passed(position: PositionDraft, place: CopyPlace): PositionDraft {
  return {
    ...position,
    mailbox_seq: place.own ? Math.max(position.mailbox_seq, place.seq) : position.mailbox_seq,
    read_seq: Math.max(position.read_seq, place.seq),
  };
}

/**
 * The outcome a write holding `event`, applied to `position`, carries: the event's own; `kept`
 * for a duplicate, written for the `repeats` it raises under the outcome the position holds;
 * `accounted` for a read, a marker or a watermark that moves a field of the position; or
 * undefined for an event that names no outcome, which the keeper does not write alone but holds
 * until the next write that has one: a new identity, a copy, a gap item or a gap of an
 * identity the position no longer counts in, and a read, a marker or a watermark that moves
 * nothing.
 */
export function eventOutcome(
  position: PositionDraft,
  event: PositionEvent
): EnvoyPositionOutcome | "kept" | undefined {
  return outcomeOf(position, event, movedBy(position, event));
}

/** `eventOutcome`, given `moved`, the position `movedBy` gives for `event`. */
function outcomeOf(
  position: PositionDraft,
  event: PositionEvent,
  moved: PositionDraft
): EnvoyPositionOutcome | "kept" | undefined {
  switch (event.type) {
    case "registration":
      return "registered";
    case "copy":
      return event.place.mailboxStreamId === position.mailbox_stream_id ? event.outcome : undefined;
    case "duplicate":
      return "kept";
    case "gap":
      return event.mailboxStreamId === position.mailbox_stream_id ? "gap" : undefined;
    case "gap_item":
      return event.place.mailboxStreamId === position.mailbox_stream_id ? "gap" : undefined;
    case "identity":
      return undefined;
    case "watermark":
    case "read":
    case "accounted_item":
      // `movedBy` gives `position` itself back for such an event when it moves no field.
      return moved === position ? undefined : "accounted";
  }
}

/** `event` applied to `position`: the position after it, by the rule above, and whether a write
 *  that holds it carries an outcome. */
function step(
  position: PositionDraft,
  event: PositionEvent
): { readonly next: PositionDraft; readonly carries: boolean } {
  const moved = movedBy(position, event);
  const outcome = outcomeOf(position, event, moved);
  return {
    next: outcome === undefined || outcome === "kept" ? moved : { ...moved, outcome },
    carries: outcome !== undefined,
  };
}

/** The position after `event`, by the rule above. */
export function applyPositionEvent(position: PositionDraft, event: PositionEvent): PositionDraft {
  return step(position, event).next;
}

/** The nanoseconds of a watermark's time, whose texts do not sort by it; -1 for none. */
function storedTime(at: string | undefined): bigint {
  return (at === undefined ? undefined : parseNatsTimeStamp(at)) ?? -1n;
}

/** The fields other than the outcome that `event` moves. */
function movedBy(position: PositionDraft, event: PositionEvent): PositionDraft {
  switch (event.type) {
    case "identity":
      return under(position, event.mailboxStreamId);
    case "registration": {
      const { commit, mailbox_stream_id, accounted_seq, accounted_at } = event.answer;
      const current = under(position, mailbox_stream_id);
      const retry = event.reset !== true && holdsRegistration(current, commit);
      // The watermark the position holds for this same pair may have moved past the first one
      // since, its time alone too, and a watermark never moves back.
      const keepsWatermark =
        retry &&
        (current.accounted_seq > accounted_seq ||
          (current.accounted_seq === accounted_seq &&
            storedTime(current.accounted_at) > storedTime(accounted_at)));
      const moved: PositionDraft = {
        ...current,
        registration_seq: commit.registration_seq,
        registration_stream: commit.registration_stream,
        read_seq: retry ? current.read_seq : 0,
        ...(keepsWatermark ? {} : { accounted_seq, accounted_at }),
      };
      return retry ? moved : deactivated(moved);
    }
    case "copy": {
      const { place } = event;
      // A copy read under another identity than the one the position counts in moves nothing:
      // its sequence belongs to a stream the context no longer reads.
      if (place.mailboxStreamId !== position.mailbox_stream_id) return position;
      const moved: PositionDraft = {
        ...passed(position, place),
        repeats: position.repeats + (event.outcome === "repeat" ? 1 : 0),
      };
      if (event.outcome === "refused") return moved;
      const { source } = event;
      const held = moved.source;
      const higher =
        held === undefined || held.streamId !== source.streamId || source.seq > held.seq;
      return higher ? { ...moved, source } : moved;
    }
    case "duplicate":
      return { ...position, repeats: position.repeats + 1 };
    case "gap":
      return position;
    case "gap_item":
      return event.place.mailboxStreamId === position.mailbox_stream_id
        ? passed(position, event.place)
        : position;
    case "watermark":
      if (event.mailboxStreamId !== position.mailbox_stream_id) return position;
      if (event.accountedSeq < position.accounted_seq) return position;
      if (
        event.accountedSeq === position.accounted_seq &&
        event.accountedAt === position.accounted_at
      ) {
        return position;
      }
      return { ...position, accounted_seq: event.accountedSeq, accounted_at: event.accountedAt };
    case "read":
      // `read_seq` is the cursor of the view of the registration in force alone: a read of
      // another identity's stream, or of another registration's view, moves nothing.
      if (
        event.mailboxStreamId !== position.mailbox_stream_id ||
        !holdsRegistration(position, event.registration) ||
        event.readSeq <= position.read_seq
      ) {
        return position;
      }
      return { ...position, read_seq: event.readSeq };
    case "accounted_item": {
      if (event.mailboxStreamId !== position.mailbox_stream_id) return position;
      const mailboxSeq = event.activated
        ? Math.max(position.mailbox_seq, event.seq)
        : position.mailbox_seq;
      const activated = event.activated || position.activated === true;
      if (
        event.seq <= position.read_seq &&
        mailboxSeq === position.mailbox_seq &&
        activated === (position.activated === true)
      ) {
        return position;
      }
      return {
        ...position,
        read_seq: Math.max(position.read_seq, event.seq),
        mailbox_seq: mailboxSeq,
        ...(activated ? { activated: true } : {}),
      };
    }
  }
}

/** The record a draft writes, or undefined while it names no identity, registration or outcome. */
export function positionRecord(
  position: PositionDraft,
  mailboxSubject: string
): EnvoyNativePosition | undefined {
  const { mailbox_stream_id, registration_stream, source, outcome } = position;
  if (
    mailbox_stream_id === undefined ||
    registration_stream === undefined ||
    outcome === undefined
  ) {
    return undefined;
  }
  return {
    protocol: ENVOY_POSITION_PROTOCOL,
    mailbox_stream_id,
    mailbox_subject: mailboxSubject,
    mailbox_seq: position.mailbox_seq,
    registration_seq: position.registration_seq,
    registration_stream,
    read_seq: position.read_seq,
    ...(source === undefined
      ? NO_SOURCE
      : { source_stream_id: source.streamId, source_seq: source.seq }),
    accounted_seq: position.accounted_seq,
    ...(position.accounted_at === undefined ? {} : { accounted_at: position.accounted_at }),
    outcome,
    repeats: position.repeats,
    ...(position.activated === true ? { activated: true } : {}),
  };
}

/** A stored record as a draft. */
export function positionDraft(record: EnvoyNativePosition): PositionDraft {
  return {
    mailbox_stream_id: record.mailbox_stream_id,
    mailbox_seq: record.mailbox_seq,
    registration_seq: record.registration_seq,
    registration_stream: record.registration_stream,
    read_seq: record.read_seq,
    ...(record.source_stream_id === NO_SOURCE.source_stream_id
      ? {}
      : { source: { streamId: record.source_stream_id, seq: record.source_seq } }),
    accounted_seq: record.accounted_seq,
    accounted_at: record.accounted_at,
    outcome: record.outcome,
    repeats: record.repeats,
    ...(record.activated === true ? { activated: true } : {}),
  };
}

/** A stored record as one read gives it: its revision, and the record when it decodes as this
 *  context's. */
export interface StoredPosition {
  readonly revision: number;
  readonly position?: EnvoyNativePosition;
}

/** Whether `stored` holds `record`: the same bytes as the contracts' codec writes them. */
function holds(
  stored: StoredPosition | undefined,
  record: EnvoyNativePosition
): stored is StoredPosition {
  return (
    stored?.position !== undefined &&
    encodeEnvoyNativePosition(stored.position) === encodeEnvoyNativePosition(record)
  );
}

/** A write refused because the record's revision moved since it was read. */
export class PositionConflict extends Error {
  constructor() {
    super("the position's revision moved since it was read");
    this.name = "PositionConflict";
  }
}

/** A read the store did not answer with a record or an absent key: no stream answered it, no
 *  answer came within its wait, or the read was answered with another status. */
export class PositionReadFailed extends Error {
  constructor(reason: string) {
    super(`the position read failed: ${reason}`);
    this.name = "PositionReadFailed";
  }
}

/** The write that confirms a position read at the start failed other than by a refusal: the store
 *  did not answer it, or refused it for another cause. The read is made again. */
export class PositionUnconfirmed extends Error {
  constructor(cause: unknown) {
    super(
      `the position read could not be confirmed: ${cause instanceof Error ? cause.message : String(cause)}`,
      { cause }
    );
    this.name = "PositionUnconfirmed";
  }
}

/** The position record's I/O. */
export interface NativePositionStore {
  /** The stored record, or undefined for a key that holds none; throws PositionReadFailed when
   *  the store did not answer. */
  read(): Promise<StoredPosition | undefined>;
  /** Writes `position` over revision `revision` (0 for a key that holds nothing); throws
   *  PositionConflict when the key's last revision is another. */
  write(position: EnvoyNativePosition, revision: number): Promise<number>;
}

/**
 * The position record of session `sid`'s context `ctx` on `inbox`, the context inbox of a
 * session-account connection whose grant reaches that one key: each write a request on the key's
 * subject (`nativePositionKeySubject`) conditioned on the revision it rests on, each read the
 * key's direct get (`nativePositionDirectGetSubject`), the key in the subject, so the session's
 * grant names its own keys alone. Each waits `requestTimeoutMs` of the inbox's clock for its
 * answer. A follower may answer a direct get with an older record than the leader holds, and an
 * older record is not always a lower position (a registration again sets `read_seq` to 0, a
 * replaced stream lowers `mailbox_seq`), so the keeper acts on what a read returns only once the
 * leader confirmed it (`PositionKeeper.load`), and a write that rests on it is refused there.
 */
export function natsPositionStore(
  inbox: ContextInbox,
  sid: string,
  ctx: string,
  periods: NativePeriods
): NativePositionStore {
  const subject = nativePositionKeySubject(sid, ctx);
  const readSubject = nativePositionDirectGetSubject(sid, ctx);
  const mailboxSubject = sessionMailboxSubject(sid, ctx);
  return {
    async read() {
      const read = await readKvKey(inbox, readSubject, periods.requestTimeoutMs);
      if (read.type === "absent") return undefined;
      if (read.type === "failed") throw new PositionReadFailed(read.reason);
      try {
        const position = decodeEnvoyNativePosition(wireText(read.data));
        return position.mailbox_subject === mailboxSubject
          ? { revision: read.revision, position }
          : { revision: read.revision };
      } catch {
        // A record no decoder reads (a deleted entry's empty value, bytes that are no UTF-8, a
        // source pair the decoder refuses) is no position: the context starts from 0, with no
        // confirming write, and its first write replaces the record at its revision.
        return { revision: read.revision };
      }
    },
    async write(position, revision) {
      const written = await writeKvKey(
        inbox,
        subject,
        encodeEnvoyNativePosition(position),
        periods.requestTimeoutMs,
        revision
      );
      if (written.type === "conflict") throw new PositionConflict();
      if (written.type === "failed")
        throw new Error(`the position write failed: ${written.reason}`);
      return written.revision;
    },
  };
}

export interface PositionKeeperOptions {
  readonly store: NativePositionStore;
  /** The context's own mailbox subject, which the record names. */
  readonly mailboxSubject: string;
  readonly clock: NativeClock;
  readonly periods: NativePeriods;
  /** A write that failed other than by a conflict, before the keeper tries it again. */
  readonly onWriteError?: (error: unknown) => void;
}

/** One write the keeper sends: the record, the revision it rests on, the position it holds once
 *  durable, and how many pending events it holds of how many were ever applied. */
interface PositionWrite {
  readonly record: EnvoyNativePosition;
  readonly revision: number;
  readonly next: PositionDraft;
  readonly count: number;
  readonly upTo: number;
}

/**
 * Holds one context's position and writes it. `load` reads the position and has the stream's
 * leader confirm it; `apply` takes an event and schedules the write; `commit` takes one and
 * resolves once the record that holds it is durable (at once while no record can be written yet,
 * or while no pending event carries an outcome). Writes go one at a time, each a compare-and-set;
 * a write that fails other than by a conflict is read by the direct get and sent again as itself,
 * on the same revision, after `unavailableRetryMs` of the injected clock, or at once when another
 * event is applied.
 */
export class PositionKeeper {
  private readonly store: NativePositionStore;
  private readonly mailboxSubject: string;
  private readonly clock: NativeClock;
  private readonly periods: NativePeriods;
  private readonly onWriteError: (error: unknown) => void;
  /** The record as last read or written. */
  private durable: PositionDraft = EMPTY_POSITION;
  /** The revision of the key as last read or written; undefined while the key holds nothing. */
  private revision: number | undefined;
  /** Events applied since the durable record, less each identity event the position already
   *  ended on (`apply`). */
  private pending: PositionEvent[] = [];
  /** How many events were ever applied, and how many of them a durable record holds. */
  private applied = 0;
  private written = 0;
  private waiters: { readonly upTo: number; readonly resolve: () => void }[] = [];
  private writing = false;
  private closed = false;
  private cancelRetry: (() => void) | undefined;
  /** The write whose answer never came, which may have landed: it is sent again as itself until
   *  an answer, the read before it goes again or a read after a refusal settles it. */
  private unsettled: PositionWrite | undefined;
  /** When the keeper last moved the watermark, on the injected clock. */
  private watermarkMovedAt: number | undefined;

  constructor(options: PositionKeeperOptions) {
    this.store = options.store;
    this.mailboxSubject = options.mailboxSubject;
    this.clock = options.clock;
    this.periods = options.periods;
    this.onWriteError = options.onWriteError ?? (() => {});
  }

  /**
   * Reads the authoritative position, the context's start, and returns it once the stream's
   * leader confirmed it: a record the read found is written again, the same value, by a
   * compare-and-set on the revision read, and a refusal there reads again. A key that holds no
   * position takes no such write. Throws PositionReadFailed when a read is not answered, and
   * PositionUnconfirmed when the confirming write fails other than by a refusal or the keeper
   * closed first.
   */
  async load(): Promise<PositionDraft> {
    while (!this.closed) {
      const stored = await this.store.read();
      if (this.closed) break;
      if (stored?.position === undefined) {
        this.take(stored);
        return this.durable;
      }
      const { position } = stored;
      let revision: number;
      try {
        revision = await this.store.write(position, stored.revision);
      } catch (error) {
        if (error instanceof PositionConflict) continue;
        throw new PositionUnconfirmed(error);
      }
      this.take({ revision, position });
      return this.durable;
    }
    throw new PositionUnconfirmed(new Error("the position keeper closed"));
  }

  /** The position with every event applied, written or not. */
  current(): PositionDraft {
    return this.pending.reduce(applyPositionEvent, this.durable);
  }

  /** Applies `event` and schedules its write. An identity event of the identity the position
   *  already ends on moves nothing and carries no outcome, so it is not kept: each tail answer, one
   *  each heartbeat, brings one, and `pending` would hold each until the next write. */
  apply(event: PositionEvent): void {
    if (this.closed) return;
    if (event.type === "identity" && event.mailboxStreamId === this.endsOn()) return;
    this.pending.push(event);
    this.applied += 1;
    this.write();
  }

  /** Applies `event` and resolves once a durable record holds it, or at once while the position
   *  owes no write: it can write no record, or no pending event carries an outcome. */
  commit(event: PositionEvent): Promise<void> {
    this.apply(event);
    return this.durableUpTo(this.applied);
  }

  /** Resolves once a durable record holds every event applied so far, or at once while the
   *  position owes no write or the keeper is closed. */
  whenDurable(): Promise<void> {
    return this.durableUpTo(this.applied);
  }

  /**
   * Moves the watermark's time to `accountedAt` and its sequence to at least `accountedSeq`, a
   * write of its own whose outcome is `accounted`, unless it moved less than
   * `watermarkMinIntervalMs` ago, the position counts in another identity, or neither field
   * changes. True when it moved.
   */
  offerWatermark(mailboxStreamId: string, accountedSeq: number, accountedAt: string): boolean {
    const now = this.clock.now();
    if (
      this.watermarkMovedAt !== undefined &&
      now - this.watermarkMovedAt < this.periods.watermarkMinIntervalMs
    ) {
      return false;
    }
    const position = this.current();
    if (position.mailbox_stream_id !== mailboxStreamId) return false;
    const seq = Math.max(position.accounted_seq, accountedSeq);
    if (seq === position.accounted_seq && accountedAt === position.accounted_at) {
      return false;
    }
    this.watermarkMovedAt = now;
    this.apply({ type: "watermark", mailboxStreamId, accountedSeq: seq, accountedAt });
    return true;
  }

  /** Stops writing: a request still out leads to no other, since the context's next run writes the
   *  same record. A pending commit resolves. */
  close(): void {
    this.closed = true;
    this.cancelRetry?.();
    for (const waiter of this.waiters) waiter.resolve();
    this.waiters = [];
  }

  private durableUpTo(upTo: number): Promise<void> {
    if (this.written >= upTo || this.closed || this.owed().record === undefined) {
      return Promise.resolve();
    }
    const { promise, resolve } = Promise.withResolvers<void>();
    this.waiters.push({ upTo, resolve });
    return promise;
  }

  /** The identity the position ends on: the last pending identity or registration event's, else
   *  the durable record's. No other event changes `mailbox_stream_id`. */
  private endsOn(): string | undefined {
    for (let at = this.pending.length - 1; at >= 0; at -= 1) {
      const event = this.pending[at];
      if (event.type === "identity") return event.mailboxStreamId;
      if (event.type === "registration") return event.answer.mailbox_stream_id;
    }
    return this.durable.mailbox_stream_id;
  }

  /**
   * The position with every pending event applied, and the record its write holds: undefined
   * while the position can write no record, or while no pending event carries an outcome
   * (`eventOutcome`), so an event that names none waits for the next write that has one.
   */
  private owed(): { readonly next: PositionDraft; readonly record?: EnvoyNativePosition } {
    let next = this.durable;
    let carried = false;
    for (const event of this.pending) {
      const stepped = step(next, event);
      carried ||= stepped.carries;
      next = stepped.next;
    }
    const record = carried ? positionRecord(next, this.mailboxSubject) : undefined;
    return record === undefined ? { next } : { next, record };
  }

  private settleWaiters(): void {
    const { record } = this.owed();
    this.waiters = this.waiters.filter((waiter) => {
      if (this.written < waiter.upTo && record !== undefined && !this.closed) return true;
      waiter.resolve();
      return false;
    });
  }

  private write(): void {
    if (this.writing || this.closed) return;
    // A new event is written now rather than at a failed write's retry.
    this.cancelRetry?.();
    this.cancelRetry = undefined;
    this.writing = true;
    void this.writeLoop();
  }

  /** Writes until no event is pending. It clears `writing` in the same turn it finds none, so an
   *  event applied after that starts the next loop rather than waiting on this one. */
  private async writeLoop(): Promise<void> {
    try {
      while (!this.closed && this.pending.length > 0) {
        const resend = this.unsettled;
        const attempt = resend ?? this.nextWrite();
        if (attempt === undefined) {
          this.settleWaiters();
          return;
        }
        // A write whose answer was lost is read by the direct get before it goes again on the
        // revision its first attempt rested on: where it landed and the replica that answers has
        // applied it, the read holds the record, and the refusal of the write confirms it.
        const held = resend === undefined ? undefined : await this.readHolding(resend);
        if (this.closed) return;
        const appliedBefore = this.applied;
        let revision: number;
        try {
          revision = await this.store.write(attempt.record, attempt.revision);
        } catch (error) {
          if (this.closed) return;
          if (error instanceof PositionConflict) {
            if (held !== undefined) {
              this.unsettled = undefined;
              this.took(attempt, held.revision);
              continue;
            }
            if (await this.reread()) continue;
            if (this.closed) return;
          } else {
            // The write may have landed with only its answer lost: it goes again as itself.
            this.unsettled = attempt;
          }
          this.onWriteError(error);
          // An event applied while the write was out has the next write sent now, not at the retry.
          if (this.applied > appliedBefore) continue;
          this.retryLater();
          return;
        }
        this.unsettled = undefined;
        this.took(attempt, revision);
      }
    } finally {
      this.writing = false;
    }
  }

  /** The write the pending events owe, on the revision last read or written; undefined while they
   *  owe none (`owed`). */
  private nextWrite(): PositionWrite | undefined {
    const { next, record } = this.owed();
    if (record === undefined) return undefined;
    return {
      record,
      revision: this.revision ?? 0,
      next,
      count: this.pending.length,
      upTo: this.applied,
    };
  }

  /** `write` is durable at `revision`. */
  private took(write: PositionWrite, revision: number): void {
    this.revision = revision;
    this.durable = write.next;
    this.pending.splice(0, write.count);
    this.written = write.upTo;
    this.settleWaiters();
  }

  /**
   * After a refusal, reads the record again. While a write is unsettled the read decides it: a
   * record that is the one it sent is that write, which landed; a read no newer than the revision
   * it rested on came from a replica behind the leader that refused it, and the write goes again;
   * a newer record of another value says it never landed, since the keeper is the key's one writer.
   * The events not yet written then rest on the record the read returns, at its revision. False
   * when the read failed, which the keeper tries again later.
   */
  private async reread(): Promise<boolean> {
    let stored: StoredPosition | undefined;
    try {
      stored = await this.store.read();
    } catch {
      return false;
    }
    const unsettled = this.unsettled;
    if (unsettled !== undefined) {
      if ((stored?.revision ?? 0) <= unsettled.revision) return true;
      this.unsettled = undefined;
      if (holds(stored, unsettled.record)) {
        this.took(unsettled, stored.revision);
        return true;
      }
    }
    this.take(stored);
    return true;
  }

  /** Reads the record by the direct get: the read when it holds `write`'s record, undefined when
   *  it holds another or the read failed. */
  private async readHolding(write: PositionWrite): Promise<StoredPosition | undefined> {
    try {
      const stored = await this.store.read();
      return holds(stored, write.record) ? stored : undefined;
    } catch {
      return undefined;
    }
  }

  /** Takes `stored`, as a read returned it, as the durable record and its revision. */
  private take(stored: StoredPosition | undefined): void {
    this.revision = stored?.revision;
    this.durable = stored?.position === undefined ? EMPTY_POSITION : positionDraft(stored.position);
  }

  private retryLater(): void {
    this.cancelRetry = this.clock.setTimer(this.periods.unavailableRetryMs, () => {
      this.cancelRetry = undefined;
      this.write();
    });
  }
}
