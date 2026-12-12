import {
  decodeEnvoyNativePosition,
  ENVOY_POSITION_PROTOCOL,
  ENVOY_POSITIONS_BUCKET,
  type EnvoyNativePosition,
  type EnvoyPositionOutcome,
  encodeEnvoyNativePosition,
  envoyNativePositionKey,
  sessionMailboxSubject,
} from "@legion/contracts";
import type { NativeClock, NativePeriods } from "./clock";
import type { ContextInbox } from "./inbox";
import { readKvKey, writeKvKey } from "./kv-record";

/**
 * A native context's position record in `envoy_session_positions`, under
 * `envoyNativePositionKey(sid, ctx)`, read and written through the session account's import and
 * the contracts' codec. `applyPositionEvent` is the record's rule, with no I/O; a
 * `PositionKeeper` holds the context's position, applies each event as handling completes and
 * writes the result durably, one write at a time.
 *
 * The rule, as the parent design's "Context admission and eligibility" and "Presence, positions
 * and the legacy bridge" give it:
 * - a copy handled (`handled`), answered `already-applied` (`repeat`) or refused after its dead
 *   letter is durable (`refused`) advances `read_seq` to its sequence, and `mailbox_seq` too when
 *   it came from the context's own mailbox; `handled` and `repeat` raise the source to the copy's;
 * - a frame the position filter dropped as a duplicate raises `repeats` alone, and `repeat` raises
 *   it too;
 * - a gap the host recorded is the write's outcome `gap` and moves no sequence;
 * - a new registration in force sets `registration_seq` and starts `read_seq` at 0, a retry of the
 *   same one keeps it, and either takes the first watermark its answer returns;
 * - a new `mailbox_stream_id` voids `mailbox_seq`, `read_seq` and the watermark, so the context
 *   reads the new stream from its first copy and never skips by an old sequence;
 * - the watermark (`accounted_seq`, `accounted_at`) moves only by a read the session accounted
 *   for, never back, at most once in `watermarkMinIntervalMs` of the injected clock.
 *
 * Every write is a compare-and-set on the revision last read or written (the first write of the
 * key on last sequence 0), so a write that rests on an older copy of the record is refused at the
 * stream's leader; the keeper then reads the record again and applies the events not yet written
 * to what that read returns, under the same rule, and writes again.
 *
 * A context that has handled no session copy has no source yet: its record names the source as
 * `source_stream_id` "" with `source_seq` 0, the two together. The record is written from the
 * context's registration on, so an absent key means a context that never registered.
 */

/** A position as the keeper holds it: the record's fields, those it cannot know yet absent. */
export interface PositionDraft {
  readonly mailbox_stream_id?: string;
  readonly mailbox_seq: number;
  readonly registration_seq: number;
  readonly read_seq: number;
  /** The highest source the context handled; none before its first handled copy. */
  readonly source?: PositionSource;
  readonly accounted_seq: number;
  readonly accounted_at?: string;
  readonly outcome?: PositionOutcome;
  readonly repeats: number;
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

/**
 * The outcome a registration in force writes, a first one and one again after `retired` or
 * `unknown` alike: the write takes the registration's `registration_seq` and watermark, starts
 * `read_seq` at 0 (a retry of the same registration keeps it) and keeps `mailbox_seq` and the
 * source, so a context registered again keeps its floor. A change of scope is a new context, a key
 * of its own from 0. The contracts' codec does not name this outcome yet, so the store refuses the
 * write that carries it until it does.
 */
const REGISTRATION_OUTCOME = "registered";

/** An outcome a position write records: the codec's, and the registration's. */
export type PositionOutcome = EnvoyPositionOutcome | typeof REGISTRATION_OUTCOME;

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
  /** A registration's answer: its record and the first watermark it returns. */
  | {
      readonly type: "registration";
      readonly mailboxStreamId: string;
      readonly registrationSeq: number;
      readonly accountedSeq: number;
      readonly accountedAt?: string;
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
  /** A gap the host recorded. */
  | { readonly type: "gap"; readonly mailboxStreamId: string }
  /** A read accounted for every eligible copy through `accountedSeq`, its tail captured at
   *  `accountedAt` by the catch-up service's clock. */
  | {
      readonly type: "watermark";
      readonly mailboxStreamId: string;
      readonly accountedSeq: number;
      readonly accountedAt: string;
    };

function voided(position: PositionDraft, mailboxStreamId: string): PositionDraft {
  return {
    ...position,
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

/** The position after `event`, by the rule above. */
export function applyPositionEvent(position: PositionDraft, event: PositionEvent): PositionDraft {
  switch (event.type) {
    case "identity":
      return under(position, event.mailboxStreamId);
    case "registration": {
      const current = under(position, event.mailboxStreamId);
      return {
        ...current,
        registration_seq: event.registrationSeq,
        read_seq: current.registration_seq === event.registrationSeq ? current.read_seq : 0,
        accounted_seq: event.accountedSeq,
        accounted_at: event.accountedAt,
        outcome: REGISTRATION_OUTCOME,
      };
    }
    case "copy": {
      const { place } = event;
      // A copy read under another identity than the one the position counts in moves nothing:
      // its sequence belongs to a stream the context no longer reads.
      if (place.mailboxStreamId !== position.mailbox_stream_id) return position;
      const moved: PositionDraft = {
        ...position,
        mailbox_seq: place.own ? Math.max(position.mailbox_seq, place.seq) : position.mailbox_seq,
        read_seq: Math.max(position.read_seq, place.seq),
        outcome: event.outcome,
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
      return event.mailboxStreamId === position.mailbox_stream_id
        ? { ...position, outcome: "gap" }
        : position;
    case "watermark":
      if (event.mailboxStreamId !== position.mailbox_stream_id) return position;
      if (event.accountedSeq < position.accounted_seq) return position;
      return { ...position, accounted_seq: event.accountedSeq, accounted_at: event.accountedAt };
  }
}

/** The record a draft writes, or undefined while it names no identity or outcome. */
export function positionRecord(
  position: PositionDraft,
  mailboxSubject: string
): EnvoyNativePosition | undefined {
  const { mailbox_stream_id, source, outcome } = position;
  if (mailbox_stream_id === undefined || outcome === undefined) return undefined;
  return {
    protocol: ENVOY_POSITION_PROTOCOL,
    mailbox_stream_id,
    mailbox_subject: mailboxSubject,
    mailbox_seq: position.mailbox_seq,
    registration_seq: position.registration_seq,
    read_seq: position.read_seq,
    ...(source === undefined
      ? NO_SOURCE
      : { source_stream_id: source.streamId, source_seq: source.seq }),
    accounted_seq: position.accounted_seq,
    ...(position.accounted_at === undefined ? {} : { accounted_at: position.accounted_at }),
    // The codec's encoder refuses REGISTRATION_OUTCOME until it declares it.
    outcome: outcome as EnvoyPositionOutcome,
    repeats: position.repeats,
  };
}

/** A stored record as a draft. */
export function positionDraft(record: EnvoyNativePosition): PositionDraft {
  return {
    mailbox_stream_id: record.mailbox_stream_id,
    mailbox_seq: record.mailbox_seq,
    registration_seq: record.registration_seq,
    read_seq: record.read_seq,
    ...(record.source_stream_id === NO_SOURCE.source_stream_id
      ? {}
      : { source: { streamId: record.source_stream_id, seq: record.source_seq } }),
    accounted_seq: record.accounted_seq,
    accounted_at: record.accounted_at,
    outcome: record.outcome,
    repeats: record.repeats,
  };
}

/** A stored record as one read gives it: its revision, and the record when it decodes as this
 *  context's. */
export interface StoredPosition {
  readonly revision: number;
  readonly position?: EnvoyNativePosition;
}

/** A write refused because the record's revision moved since it was read. */
export class PositionConflict extends Error {
  constructor() {
    super("the position's revision moved since it was read");
    this.name = "PositionConflict";
  }
}

/** The position record's I/O. */
export interface NativePositionStore {
  /** The stored record, or undefined for a key that holds none. */
  read(): Promise<StoredPosition | undefined>;
  /** Writes `position` over revision `revision` (0 for a key that holds nothing); throws
   *  PositionConflict when the key's last revision is another. */
  write(position: EnvoyNativePosition, revision: number): Promise<number>;
}

/** The KV subject of a context's position key, `$KV.<bucket>.<sid>.<ctx>`. */
function nativePositionKeySubject(sid: string, ctx: string): string {
  return `$KV.${ENVOY_POSITIONS_BUCKET}.${envoyNativePositionKey(sid, ctx)}`;
}

/**
 * The direct get of a context's position key: the key in the subject, so the session's grant
 * names its own keys alone. A follower may answer it, and a follower is never ahead of the
 * stream's leader: an older position only hands the host copies its durable record answers
 * `already-applied`, and a write that rests on it is refused at the leader.
 */
function positionReadSubject(sid: string, ctx: string): string {
  return `$JS.API.DIRECT.GET.KV_${ENVOY_POSITIONS_BUCKET}.${nativePositionKeySubject(sid, ctx)}`;
}

/**
 * The position record of session `sid`'s context `ctx` on `inbox`, the context inbox of a
 * session-account connection whose grant reaches that one key: each write a request on the key's
 * subject conditioned on the revision it rests on, each read the key's direct get. Each waits
 * `requestTimeoutMs` of the inbox's clock for its answer.
 */
export function natsPositionStore(
  inbox: ContextInbox,
  sid: string,
  ctx: string,
  periods: NativePeriods
): NativePositionStore {
  const subject = nativePositionKeySubject(sid, ctx);
  const readSubject = positionReadSubject(sid, ctx);
  const mailboxSubject = sessionMailboxSubject(sid, ctx);
  return {
    async read() {
      const read = await readKvKey(inbox, readSubject, periods.requestTimeoutMs);
      if (read.type === "absent") return undefined;
      if (read.type === "failed") throw new Error(`the position read failed: ${read.reason}`);
      try {
        const position = decodeEnvoyNativePosition(read.text);
        return position.mailbox_subject === mailboxSubject
          ? { revision: read.revision, position }
          : { revision: read.revision };
      } catch {
        // A record no decoder reads (a deleted entry's empty value among them) is no position:
        // the context starts from 0, and the next write replaces it at its revision.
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

/**
 * Holds one context's position and writes it. `apply` takes an event and schedules the write;
 * `commit` takes one and resolves once the record that holds it is durable (at once while no
 * record can be written yet). Writes go one at a time, each a compare-and-set; a write that
 * fails other than by a conflict is tried again after `unavailableRetryMs` of the injected clock.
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
  /** Events applied since the durable record. */
  private pending: PositionEvent[] = [];
  /** How many events were ever applied, and how many of them a durable record holds. */
  private applied = 0;
  private written = 0;
  private waiters: { readonly upTo: number; readonly resolve: () => void }[] = [];
  private writing = false;
  private closed = false;
  private cancelRetry: (() => void) | undefined;
  /** When the keeper last moved the watermark, on the injected clock. */
  private watermarkMovedAt: number | undefined;

  constructor(options: PositionKeeperOptions) {
    this.store = options.store;
    this.mailboxSubject = options.mailboxSubject;
    this.clock = options.clock;
    this.periods = options.periods;
    this.onWriteError = options.onWriteError ?? (() => {});
  }

  /** Reads the authoritative position, the context's start. */
  async load(): Promise<PositionDraft> {
    const stored = await this.store.read();
    this.revision = stored?.revision;
    this.durable = stored?.position === undefined ? EMPTY_POSITION : positionDraft(stored.position);
    return this.durable;
  }

  /** The position with every event applied, written or not. */
  current(): PositionDraft {
    return this.pending.reduce(applyPositionEvent, this.durable);
  }

  /** Applies `event` and schedules its write. */
  apply(event: PositionEvent): void {
    if (this.closed) return;
    this.pending.push(event);
    this.applied += 1;
    this.write();
  }

  /** Applies `event` and resolves once a durable record holds it, or at once while the position
   *  can write no record. */
  commit(event: PositionEvent): Promise<void> {
    this.apply(event);
    return this.durableUpTo(this.applied);
  }

  /**
   * Moves the watermark to (`accountedSeq`, `accountedAt`) unless it moved less than
   * `watermarkMinIntervalMs` ago, the position counts in another identity, or the pair is the one
   * it holds. True when it moved.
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
    if (accountedSeq < position.accounted_seq) return false;
    if (accountedSeq === position.accounted_seq && accountedAt === position.accounted_at) {
      return false;
    }
    this.watermarkMovedAt = now;
    this.apply({ type: "watermark", mailboxStreamId, accountedSeq, accountedAt });
    return true;
  }

  /** Stops writing; a pending commit resolves. */
  close(): void {
    this.closed = true;
    this.cancelRetry?.();
    for (const waiter of this.waiters) waiter.resolve();
    this.waiters = [];
  }

  private durableUpTo(upTo: number): Promise<void> {
    if (this.written >= upTo || this.closed) return Promise.resolve();
    if (positionRecord(this.current(), this.mailboxSubject) === undefined) {
      return Promise.resolve();
    }
    const { promise, resolve } = Promise.withResolvers<void>();
    this.waiters.push({ upTo, resolve });
    return promise;
  }

  private settleWaiters(): void {
    const record = positionRecord(this.current(), this.mailboxSubject);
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
        const count = this.pending.length;
        const upTo = this.applied;
        const next = this.current();
        const record = positionRecord(next, this.mailboxSubject);
        if (record === undefined) {
          this.settleWaiters();
          return;
        }
        try {
          this.revision = await this.store.write(record, this.revision ?? 0);
          this.durable = next;
          this.pending.splice(0, count);
          this.written = upTo;
          this.settleWaiters();
        } catch (error) {
          if (error instanceof PositionConflict && (await this.reread())) continue;
          this.onWriteError(error);
          // Events applied while the write was out are written now, not at the retry.
          if (this.applied > upTo) continue;
          this.retryLater();
          return;
        }
      }
    } finally {
      this.writing = false;
    }
  }

  /** After a conflict: the events not yet written rest on the record the read returns, at its
   *  revision. False when the read failed, which the keeper tries again later. */
  private async reread(): Promise<boolean> {
    try {
      const stored = await this.store.read();
      this.revision = stored?.revision;
      this.durable =
        stored?.position === undefined ? EMPTY_POSITION : positionDraft(stored.position);
      return true;
    } catch {
      return false;
    }
  }

  private retryLater(): void {
    this.cancelRetry = this.clock.setTimer(this.periods.unavailableRetryMs, () => {
      this.cancelRetry = undefined;
      this.write();
    });
  }
}
