import {
  acceptFrameMailbox,
  CATCHUP_REPLAY_HEADER,
  type CatchupFramesResult,
  type CatchupTailResult,
  decodeFrame,
  FRAME_REFUSAL_REASONS,
  FRAME_REQUEST_HEADER,
  type FrameCopy,
  type FrameGap,
  type FrameRefusal,
  headerBlockBytes,
  type InheritedReadAnswer,
  isStreamId,
  JSON_SEQUENCE_MAX,
  MAILBOX_PREDECESSOR_HEADER,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  type NativeFrame,
  type NativeHeaders,
  type PendingCatchupRequest,
  parseMailboxPredecessor,
  parseSessionMailboxSubject,
  ROLE_SERVICE_FRAME_MAX_BYTES,
  STORED_READ_PAGE_MAX_ITEMS,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { isActivationPoint, markerStreamIsRegistrations, type StreamRestore } from "./activation";
import { zeroCounts } from "./counts";
import { type RegistrationPair, sameRegistration } from "./positions";
import { checkSequence } from "./sequence";

/**
 * The live-message decision of one context's live subscription: a state machine with no I/O and no
 * clock. The session hands it each message of the live subject and each event of its own requests
 * (the subscription confirmed, a tail request sent and answered, a catch-up attempt sent and
 * answered), and acts on the decisions it returns, in their order.
 *
 * A message is a frame only when it arrives on the context's live subject with no reply subject
 * and `decodeFrame` takes its headers: `Nats-Stream` exactly ENVOY_MAILBOXES, every header its kind
 * requires and none its kind forbids (`Nats-TTL` on a republished frame alone). Its `Nats-Subject`
 * must be a mailbox the context may read: one of its own session's, the mailbox of a role it holds
 * (`heldRole`), or a predecessor's mailbox, and that one only in a catch-up frame of the pending
 * inherited read, since no live frame carries predecessor mail. Anything else is dropped and
 * counted.
 *
 * A frame then waits in a bounded buffer until the context holds the mailbox stream's identity
 * from a tail answer to a request sent after the subscription was confirmed. Until then no frame is
 * dropped by its sequence, taken by its predecessor or delivered. A frame naming an identity other
 * than the held one starts at most one tail read, and a frame that arrived before a tail request
 * was sent is decided by that request's answer: after an answer naming I, each such frame of
 * another identity is dropped and counted without its sequence being read. An answer naming an
 * identity other than the one the positions count in is a replaced stream: `stream_replaced` comes
 * first, and every release position starts again from 0, before any sequence is used.
 *
 * A role mailbox's frame of the held identity goes to the role adapter (`role`) in arrival order.
 * Its ordered-read requests have chains of their own, independent of the context's merged read,
 * so the role adapter checks their request ids and predecessors. A session mailbox's frames of
 * the held identity are released in each mailbox's stored order. Its catch-up frame is taken only
 * for the pending attempt and only in its `Nats-Last-Sequence` chain; a break, or an answer naming
 * another last frame than the chain reached, ends the attempt. A republished frame is taken when
 * its predecessor p is at or below its mailbox's release position and its sequence s above it,
 * and dropped as a repeat when s is at or below it; when p is above it, it waits while the
 * session reads the gap. Its predecessor is its `Nats-Last-Sequence`, and where it carries
 * `Envoy-Mailbox-Predecessor`, read only through the contracts' `parseMailboxPredecessor`, the
 * message that header names must be at or below the release position too; a value the parser
 * refuses drops and counts the frame as soon as it arrives, so it moves no position and starts no
 * read. A replay frame is given as a replay and moves no position. A full buffer discards every
 * frame it holds, each counted, and ends the attempt, so the session asks again from its durable
 * position, which loses no stored copy. A role mailbox's frame it discards stays stored too: once
 * a tail answer decides that frame's identity as it would have decided the frame, the role
 * adapter is told of the last such frame of the held identity in each mailbox (`role_discarded`)
 * and reads that mailbox on past it.
 *
 * A release position starts at 0 with each start of the context's merged view, so a copy of its
 * own mailbox that the context handled before goes to the host again, whose record answers for it,
 * and moves `read_seq`; a start the durable record activates takes its own mailbox's from that
 * record's `mailbox_seq`. It moves as frames are released, so a frame is delivered after each
 * earlier one of its mailbox has been delivered, and the session hands them to the host in
 * delivery order.
 *
 * A context handles no live copy before its activation point (`./activation`), the marker of its
 * registration in force stored above `floor`, the `mailbox_seq` the write that started its read
 * kept; a marker of that pair at or below `floor` changes nothing. From each new registration in
 * force, and from a `stream_replaced` path, whose floor is 0, it reads its merged view. Until then
 * a republished frame of the held identity is dropped and only starts the next merged read
 * (`merged_read`), whose catch-up frames come from every mailbox of the session the view holds.
 * The item of its own mailbox that is its activation point activates it as the chain releases it,
 * and is delivered as the first item past it; from there it takes republished frames by their
 * predecessor, and a frame of another mailbox of the session later in that merged read's chain is
 * dropped, since every view copy a mailbox gets after the activation point has a twin in the
 * context's own mailbox. A start activates the context with no merged read where the durable
 * record says it was activated, and the start's tail answer names the record's identity and the
 * pair of the registration in force.
 *
 * A registration marker of the context's own mailbox above `floor` that names another pair than
 * the registration in force is delivered with `pairCheck`, since only catch-up names the
 * registration in force; one at or below `floor`, which the context passed before, asks nothing
 * again. Until the session tells which pair catch-up holds, no later frame of that mailbox, of
 * the catch-up chain that brought the marker, or of a gap read is released. A new registration in
 * force (`registered`) reads the merged view again, and the registration's own pair
 * (`pairChecked`) lets the frames go on. Another marker of the registration in force's own pair
 * that an activated context reads above its activation point is held the same way, with
 * `viewAgain`, while the session asks catch-up the pair in force and starts the context's view
 * again under the pair the answer names (`viewAgainStarted`): the context then reads its merged
 * view from 0, and where the answer named its own pair it activates at that marker, which the
 * read brings again, so a copy of another mailbox of the session stored while the pair moved away
 * and back reaches it.
 *
 * An inherited read's frames are catch-up frames of its request that name a predecessor's mailbox.
 * Only its answer names the predecessors it covered, so they wait in the live buffer, their
 * identity decided as every frame's is, until the answer comes; a page past the buffer's bound
 * keeps the prefix the buffer holds and drops the rest. Then each must pass the contracts'
 * `acceptFrameMailbox` for that pending request and the request's `Nats-Last-Sequence` chain,
 * which starts at 0 since the request names no cursor, and none may pass the last sequence the
 * answer says it sent from its predecessor. A break ends the read; so does the drained chain,
 * which a covered predecessor whose last frame never came makes incomplete (`inherited_end`). Its
 * frames move no release position: predecessor progress is the session's own.
 */

/** Why a message, or an answer, was dropped. Each has a counter. */
export const FRAME_DROP_REASONS = [
  // Not on the context's live subject.
  "wrong_subject",
  // A reply subject: no frame carries one, so it is an injected request.
  "reply_subject",
  // No header block: a PubAck or an API response aimed at the live subject.
  "not_a_frame",
  // `Nats-Stream` names another stream than ENVOY_MAILBOXES, ENVOY_NOTIFICATIONS among them.
  "wrong_stream",
  // `decodeFrame`'s refusals.
  ...FRAME_REFUSAL_REASONS,
  // `Nats-Subject` names a mailbox the context may not read.
  "unreadable_mailbox",
  // A frame of another identity than the tail answer that decided it named.
  "other_identity",
  // A catch-up frame of no pending attempt.
  "stale_catchup",
  // The catch-up frame whose predecessor broke its attempt's chain.
  "broken_chain",
  // A data copy at or below its mailbox's release position.
  "repeat",
  // A volatile copy the full live buffer discarded.
  "buffer_full",
  // A tail or catch-up answer to no pending request.
  "stale_answer",
  // A republished frame of the held identity before the context's activation point: it starts the
  // next merged read instead.
  "before_activation",
  // A frame of another mailbox of the session that a merged read's chain carries after the
  // activation point.
  "after_activation",
] as const;
export type FrameDropReason = (typeof FRAME_DROP_REASONS)[number];

declare const acceptedBrand: unique symbol;

/** A frame the host may now receive, with the session it was received for. Only a
 *  `FrameAcceptance` makes one. */
export interface AcceptedFrame {
  /** The receiving session. */
  readonly session: string;
  readonly frame: NativeFrame;
  /** The envelope bytes. */
  readonly payload: Uint8Array;
  /** A replay frame, which moves no position. */
  readonly replay: boolean;
  readonly [acceptedBrand]: true;
}

/** An accepted data copy. */
export type AcceptedCopy = AcceptedFrame & {
  readonly frame: { readonly item: { readonly type: "copy"; readonly copy: FrameCopy } };
};

/** An accepted gap: a role gap, or a session mailbox's gap marker. */
export type AcceptedGap = AcceptedFrame & {
  readonly frame: { readonly item: { readonly type: "gap"; readonly gap: FrameGap } };
};

export function isAcceptedCopy(accepted: AcceptedFrame): accepted is AcceptedCopy {
  return accepted.frame.item.type === "copy";
}

export function isAcceptedGap(accepted: AcceptedFrame): accepted is AcceptedGap {
  return accepted.frame.item.type === "gap";
}

/** What the session does next, in the order the decisions come. */
export type FrameDecision =
  /** The message waits in the live buffer. */
  | { readonly type: "buffer" }
  /** Send a tail request, then call `tailSent` with its id. */
  | { readonly type: "start_tail_read" }
  /** A drop; a repeat names the mailbox its frame was stored on, so the session counts the
   *  repeats of its own mailboxes in its position. */
  | {
      readonly type: "drop";
      readonly reason: FrameDropReason;
      readonly header?: string;
      readonly subject?: string;
    }
  /** Hand the frame to the host, after every frame delivered before it. `activated` when the
   *  context had passed its activation point by the frame: true for the activation point's own
   *  item, and false for every item of the merged view before it. `pairCheck` for a registration
   *  marker of the context's own mailbox that names another pair than the registration in force,
   *  which waits for the session's tail check (`pairChecked`). `viewAgain` for another marker of
   *  the registration in force's own pair that an activated context reads above its activation
   *  point: the session starts the context's view again before the marker is handled
   *  (`viewAgainStarted`), and a read brings the marker again as the new activation point. */
  | {
      readonly type: "deliver";
      readonly frame: AcceptedFrame;
      readonly activated: boolean;
      readonly pairCheck?: true;
      readonly viewAgain?: true;
    }
  /** A dropped copy's retention gap, whether repeated or excluded after activation: the gap
   *  reaches the host before the read goes on, and the copy does not. */
  | { readonly type: "gap_again"; readonly frame: AcceptedFrame }
  /** A role mailbox's frame of the held identity, for the role adapter, with the header and
   *  payload bytes it holds while it waits there. */
  | { readonly type: "role"; readonly frame: AcceptedFrame; readonly bytes: number }
  /** The mailbox stream was replaced: read every mailbox again from its oldest retained copy. */
  | { readonly type: "stream_replaced"; readonly previous: string; readonly current: string }
  /** A frame of `mailbox` waits on copies above `after` that no frame brought: read them. */
  | { readonly type: "read_gap"; readonly mailbox: string; readonly after: bigint }
  /** The catch-up attempt ended short of its answer: ask again from the durable cursor. */
  | {
      readonly type: "catchup_chain_break";
      readonly requestId: string;
      readonly cause: "break" | "missing_last_frame";
    }
  /** The live buffer was full and discarded its copies: ask catch-up again from the durable
   *  position, which loses no stored copy. */
  | { readonly type: "buffer_overflow" }
  /** The full live buffer discarded frames of role mailbox `mailbox` of the held identity, the
   *  last at `sequence`: the role adapter reads the mailbox on past it. */
  | { readonly type: "role_discarded"; readonly mailbox: string; readonly sequence: bigint }
  /** A live frame came before the context's activation point: read its merged view. */
  | { readonly type: "merged_read" }
  /** The inherited read `requestId` ended: its chain drained with each covered predecessor's last
   *  frame (`complete`) or with the prefix of a page the live buffer could hold (`truncated`), or
   *  short of its answer's frames (`break`, `missing_last_frame`). */
  | {
      readonly type: "inherited_end";
      readonly requestId: string;
      readonly cause: "complete" | "truncated" | "break" | "missing_last_frame";
    };

/** A live message as the subscription delivered it. */
export interface LiveMessage {
  readonly subject: string;
  /** The header block's entries in order, or undefined for a message with none. */
  readonly headers?: NativeHeaders;
  readonly reply?: string;
  readonly payload: Uint8Array;
}

/** The live buffer's bound: the most frames, and the most header and payload bytes, it holds. */
export interface LiveBufferBound {
  readonly frames: number;
  readonly bytes: number;
}

/**
 * An ordered role read's bounds: the page each role catch-up request asks for, at most `frames`
 * frames (its `max_frames`) and `bytes` bytes (its `max_bytes`), and the reserve of the live buffer
 * that live role frames keep while a page is in flight. The live buffer holds a page and the
 * reserve together, so a role backlog larger than the buffer is read in pages and never fills it.
 */
export interface RolePageBound {
  readonly frames: number;
  readonly bytes: number;
  readonly reserve: LiveBufferBound;
}

export interface FrameAcceptanceInput {
  readonly session: string;
  readonly context: string;
  /** The context's durable position in its own mailbox and the identity it counts in, with the
   *  pair under which the record says the context was activated (its `activated`), without which
   *  its merged view reads that mailbox from 0; none for a context that has handled nothing. */
  readonly position?: {
    readonly mailboxStreamId: string;
    readonly seq: bigint;
    readonly activated?: RegistrationPair;
  };
  readonly bound: LiveBufferBound;
  /** Whether the context holds the role whose mailbox is `mailbox` (the role adapter's holds). */
  readonly heldRole: (mailbox: string) => boolean;
}

/** An inherited read whose frames the machine takes. */
interface InheritedAttempt {
  readonly id: string;
  /** The pending request its frames are accepted for, once its answer named what it covered. */
  pending?: PendingCatchupRequest;
  /** The last sequence the answer says it sent from each predecessor it covered. */
  sent?: ReadonlyMap<string, bigint>;
  /** The chain's last sequence: 0, then each frame taken. */
  head: bigint;
  /** The last sequence taken from each predecessor. */
  readonly taken: Map<string, bigint>;
  /** The live buffer could hold no more of its frames, so it keeps a prefix of the page. */
  truncated: boolean;
}

interface Buffered {
  /** When it arrived, on the machine's own count of events. */
  readonly arrival: number;
  readonly frame: NativeFrame;
  readonly payload: Uint8Array;
  readonly replay: boolean;
  readonly bytes: number;
  /** The sequence a republished frame's `Envoy-Mailbox-Predecessor` names, where it carries one. */
  readonly predecessor?: bigint;
}

/** The role mailbox frames of one identity the full live buffer discarded in one mailbox: the
 *  last one's sequence and the last arrival among them. */
interface DiscardedRoleFrames {
  readonly mailbox: string;
  readonly identity: string;
  sequence: bigint;
  arrival: number;
}

interface Attempt {
  readonly id: string;
  /** It reads the merged view: sent before the context's activation point. */
  readonly merged: boolean;
  /** The chain's last sequence: the start cursor, then each frame taken. */
  last: bigint;
  /** The last frame's sequence its answer names, once it has come. */
  answeredLast?: bigint;
  /** Its answer ended on the read's budget, short of the tail it captured. */
  boundEnded?: boolean;
}

/** `bound` once each count is checked: a whole number of frames and of bytes, at least 1. */
export function liveBufferBound(bound: LiveBufferBound): LiveBufferBound {
  const { frames, bytes } = bound;
  for (const [what, value] of [
    ["frames", frames],
    ["bytes", bytes],
  ] as const) {
    if (!Number.isSafeInteger(value) || value < 1) {
      throw new RangeError(`the live buffer's ${what} bound ${value} is no positive count`);
    }
  }
  return { frames, bytes };
}

/**
 * `page` once it is checked against the live buffer `live`, itself checked: a frame bound from 1 to
 * STORED_READ_PAGE_MAX_ITEMS; a byte bound from ROLE_SERVICE_FRAME_MAX_BYTES, so every page holds
 * at least one frame, to JSON_SEQUENCE_MAX; a reserve of whole numbers of frames and bytes; and a
 * live buffer that holds the page and the reserve together.
 */
export function rolePageBound(live: LiveBufferBound, page: RolePageBound): RolePageBound {
  const { frames, bytes, reserve } = page;
  if (!Number.isSafeInteger(frames) || frames < 1 || frames > STORED_READ_PAGE_MAX_ITEMS) {
    throw new RangeError(
      `the role page's frame bound ${frames} is not from 1 to ${STORED_READ_PAGE_MAX_ITEMS}`
    );
  }
  if (
    !Number.isSafeInteger(bytes) ||
    bytes < ROLE_SERVICE_FRAME_MAX_BYTES ||
    bytes > JSON_SEQUENCE_MAX
  ) {
    throw new RangeError(
      `the role page's byte bound ${bytes} is not from the largest role service frame, ${ROLE_SERVICE_FRAME_MAX_BYTES}, to ${JSON_SEQUENCE_MAX}`
    );
  }
  for (const [what, value] of [
    ["frames", reserve.frames],
    ["bytes", reserve.bytes],
  ] as const) {
    if (!Number.isSafeInteger(value) || value < 0) {
      throw new RangeError(`the role page's reserve of ${value} ${what} is no count`);
    }
  }
  for (const [what, held, bound, kept] of [
    ["frames", live.frames, frames, reserve.frames],
    ["bytes", live.bytes, bytes, reserve.bytes],
  ] as const) {
    if (held < bound + kept) {
      throw new RangeError(
        `the live buffer holds ${held} ${what}, fewer than the ${bound + kept} that a role page of ${bound} and its reserve of ${kept} need`
      );
    }
  }
  return { frames, bytes, reserve: { frames: reserve.frames, bytes: reserve.bytes } };
}

export class FrameAcceptance {
  private readonly session: string;
  private readonly liveSubject: string;
  private readonly ownMailbox: string;
  private readonly bound: LiveBufferBound;
  /** The subscription is confirmed: a tail request sent from now on can decide frames. */
  private confirmed = false;
  /** The identity the last tail answer named since the subscription was confirmed. */
  private held: string | undefined;
  /** The identity the release positions count in. */
  private positionIdentity: string | undefined;
  /** A frame that arrived before this event was decided by the answer that set `held`. */
  private decidedBefore = 0;
  /** A `start_tail_read` was decided whose request is not sent yet. */
  private tailOwed = false;
  private tails: { readonly id: string; readonly sentAt: number }[] = [];
  private attempt: Attempt | undefined;
  private readonly released = new Map<string, bigint>();
  private readonly heldRole: (mailbox: string) => boolean;
  /** The inherited read whose frames the machine takes, from `inheritedSent` until it ends. */
  private inherited: InheritedAttempt | undefined;
  /** The release position at which a gap read of each mailbox was last asked for. */
  private readonly gapAsked = new Map<string, bigint>();
  private buffer: Buffered[] = [];
  private bufferBytes = 0;
  /** The role frames the full buffer discarded whose identity no tail answer decided yet, by
   *  identity and mailbox. */
  private readonly discardedRoles = new Map<string, DiscardedRoleFrames>();
  private events = 0;
  private readonly drops: Record<FrameDropReason, number>;
  /** The context reads its merged view: it has not reached its activation point. A context
   *  starts so, before its first registration is answered. */
  private merged = true;
  /** The registration in force, once its answer came. */
  private registration: RegistrationPair | undefined;
  /** The `mailbox_seq` the last write that set `read_seq` to 0 kept, at or below which no marker
   *  is the activation point. */
  private floor = 0n;
  /** The `stream_replaced` path the context took while it reads its merged view. */
  private restore: StreamRestore | undefined;
  /** The sequence of the own mailbox's registration marker the session decides on: one naming
   *  another pair whose tail check is out, or one of the context's own pair that starts its view
   *  again. No later frame of the context's own mailbox or of a catch-up chain is released until
   *  the session has decided. */
  private pairCheck: bigint | undefined;
  /** The pair under which the durable record says the context was activated, and its `mailbox_seq`,
   *  until a start takes them: a tail answer that names the record's identity, under a
   *  registration in force of that pair, activates the context with no merged read. Another pair
   *  or identity drops them. */
  private resumable: { readonly registration: RegistrationPair; readonly seq: bigint } | undefined;

  constructor(input: FrameAcceptanceInput) {
    this.ownMailbox = sessionMailboxSubject(input.session, input.context);
    this.liveSubject = sessionLiveSubject(input.session, input.context);
    this.session = input.session;
    this.heldRole = input.heldRole;
    this.bound = liveBufferBound(input.bound);
    this.released.set(this.ownMailbox, 0n);
    if (input.position !== undefined) {
      const { mailboxStreamId, seq, activated } = input.position;
      if (!isStreamId(mailboxStreamId)) {
        throw new TypeError("the position's mailbox stream id is no stream id");
      }
      checkSequence(seq, "the position");
      this.positionIdentity = mailboxStreamId;
      if (activated !== undefined) this.resumable = { registration: activated, seq };
    }
    this.drops = zeroCounts(FRAME_DROP_REASONS);
  }

  /** How many of each drop reason it has counted. */
  counters(): Readonly<Record<FrameDropReason, number>> {
    return { ...this.drops };
  }

  /** The identity the context holds, if any. */
  heldIdentity(): string | undefined {
    return this.held;
  }

  /** Whether the context reached its activation point: its reads are of its own mailbox, from
   *  its `mailbox_seq`, and it takes live copies by their predecessor. */
  activated(): boolean {
    return !this.merged;
  }

  /**
   * The registration in force is `registration`, the pair its commit answer names, whose register
   * answer named `mailboxStreamId`, and its write kept `mailbox_seq` at `floor`. A new registration
   * in force, the first one, one again after a challenge or one a tail check named after a marker
   * of another pair, starts the context's merged view again (`readView`). The answer to a retry of
   * the same registration, the same `registration_seq` and `registration_stream`, changes nothing.
   */
  registered(registration: RegistrationPair, mailboxStreamId: string, floor = 0n): void {
    const { registration_seq, registration_stream } = registration;
    if (
      this.registration?.registration_seq === registration_seq &&
      this.registration.registration_stream === registration_stream
    ) {
      return;
    }
    this.readView(registration, mailboxStreamId, floor);
  }

  /**
   * The context reads its merged view from `read_seq` 0 under `registration`, up to a marker of
   * that pair stored above `floor`, the `mailbox_seq` the write that started the read kept: the
   * read pending for the view before ends, so none of its frames is taken under this one, the
   * copies of each of the session's mailboxes are released again from their first, and a pair check
   * out ends. A restore's boundary stays while the registration names the identity the stream was
   * replaced to, so a marker the restore kept activates no registration in force.
   */
  private readView(registration: RegistrationPair, mailboxStreamId: string, floor: bigint): void {
    this.released.clear();
    this.released.set(this.ownMailbox, 0n);
    this.gapAsked.clear();
    this.attempt = undefined;
    this.merged = true;
    if (this.restore?.mailboxStreamId !== mailboxStreamId) this.restore = undefined;
    this.pairCheck = undefined;
    this.floor = floor;
    this.registration = {
      registration_seq: registration.registration_seq,
      registration_stream: registration.registration_stream,
    };
  }

  /** The tail check a registration marker of another pair asked for named the registration in
   *  force: the marker changes nothing, and the frames behind it go on. */
  pairChecked(): FrameDecision[] {
    this.pairCheck = undefined;
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /**
   * The session wrote the start of the context's view again, for the marker of its own pair it
   * held (`viewAgain`), under `registration`, the pair the tail check it sent first named, whose
   * write kept `mailbox_seq` at `floor`: the read that brought the held marker ends, and the context
   * reads its merged view from 0 (`readView`). The held marker is above `floor`, so where the
   * answer named the context's own pair the read brings it again as the activation point.
   */
  viewAgainStarted(
    registration: RegistrationPair,
    mailboxStreamId: string,
    floor: bigint
  ): FrameDecision[] {
    this.readView(registration, mailboxStreamId, floor);
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /** The catch-up attempt whose frames the machine takes, if any: from `catchupSent` until its
   *  chain is drained after its answer, a break ends it or a replaced stream or a full buffer
   *  discards it. */
  pendingCatchup(): string | undefined {
    return this.attempt?.id;
  }

  /** The live subscription is confirmed, on the first connect and on each reconnect: the identity
   *  is held again only from a tail answer to a request sent from now on. */
  connected(): FrameDecision[] {
    this.confirmed = true;
    this.held = undefined;
    this.tails = [];
    this.tailOwed = true;
    return [{ type: "start_tail_read" }];
  }

  /** The connection was lost: until the next one's subscription is confirmed (`connected`), the
   *  context holds no identity and no tail request decides a frame, so a frame the next connection
   *  takes waits for a tail answer asked on it. */
  disconnected(): void {
    this.confirmed = false;
    this.held = undefined;
    this.tails = [];
    this.tailOwed = false;
  }

  /** The session sent tail request `requestId`. A request sent before the subscription was
   *  confirmed decides nothing, so its answer is stale. */
  tailSent(requestId: string): void {
    if (!this.confirmed) return;
    this.tails.push({ id: requestId, sentAt: ++this.events });
    this.tailOwed = false;
  }

  /**
   * Tail request `requestId` was answered. Its answer supersedes every request sent before it. An
   * answer naming a new identity is the `stream_replaced` path: the context reads its merged view
   * again up to the activation point that path gives (`./activation`), by the restore's
   * `restored_through` when the answer names one, 0 included. An answer for the identity it holds
   * that names `restored_through` bounds its activation point the same way, as at a start under an
   * identity a restore made, which an earlier run of the session crossed to. The first answer that
   * decides frames takes the record's `activated` (`resumable`) only where it names the record's
   * identity and the pair of the registration in force: the context activates with no merged read.
   */
  tailAnswered(requestId: string, result: CatchupTailResult): FrameDecision[] {
    const answered = this.tails.find((tail) => tail.id === requestId);
    if (answered === undefined) return [this.drop("stale_answer")];
    this.tails = this.tails.filter((tail) => tail.sentAt > answered.sentAt);
    const out: FrameDecision[] = [];
    const identity = result.mailbox_stream_id;
    const resumable = this.resumable;
    this.resumable = undefined;
    if (this.positionIdentity !== undefined && this.positionIdentity !== identity) {
      out.push({ type: "stream_replaced", previous: this.positionIdentity, current: identity });
      for (const mailbox of this.released.keys()) this.released.set(mailbox, 0n);
      this.attempt = undefined;
      this.inherited = undefined;
      this.gapAsked.clear();
      this.merged = true;
      this.floor = 0n;
      this.pairCheck = undefined;
      this.restore =
        result.restored_through === undefined
          ? undefined
          : { mailboxStreamId: identity, restoredThrough: BigInt(result.restored_through) };
    } else {
      if (result.restored_through !== undefined) {
        this.restore = {
          mailboxStreamId: identity,
          restoredThrough: BigInt(result.restored_through),
        };
      }
      if (
        this.merged &&
        resumable !== undefined &&
        sameRegistration(resumable.registration, this.registration) &&
        sameRegistration(resumable.registration, {
          registration_seq: result.registration.seq,
          registration_stream: result.registration.stream,
        })
      ) {
        this.merged = false;
        this.restore = undefined;
        this.released.set(this.ownMailbox, resumable.seq);
      }
    }
    this.positionIdentity = identity;
    this.held = identity;
    this.decidedBefore = answered.sentAt;
    this.drain(out);
    return out;
  }

  /** Tail request `requestId` gets no answer the machine can use: it was refused or its answer
   *  was lost. A frame of an identity not held then starts the next tail read. */
  tailLost(requestId: string): FrameDecision[] {
    const before = this.tails.length;
    this.tails = this.tails.filter((tail) => tail.id !== requestId);
    const out: FrameDecision[] = [];
    if (this.tails.length !== before) this.askTailRead(out);
    return out;
  }

  /** The session sent catch-up attempt `requestId` from `startCursor`: its `read_seq` before the
   *  activation point, its `mailbox_seq` after it. It replaces any earlier attempt, whose frames
   *  are stale from now on. */
  catchupSent(requestId: string, startCursor: bigint): void {
    checkSequence(startCursor, "the start cursor");
    this.attempt = { id: requestId, merged: this.merged, last: startCursor };
  }

  /** Catch-up attempt `requestId` was answered: the attempt ends once its chain is drained, and
   *  with `catchup_chain_break` when the chain stopped short of the answer's last frame. */
  catchupAnswered(requestId: string, result: CatchupFramesResult): FrameDecision[] {
    if (this.attempt?.id !== requestId) return [this.drop("stale_answer")];
    this.attempt.answeredLast = BigInt(result.last_frame_seq);
    this.attempt.boundEnded = result.bound_ended;
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /** The session sent inherited read `requestId`. It replaces any earlier inherited read, whose
   *  frames are no longer readable from now on. */
  inheritedSent(requestId: string): void {
    this.inherited = { id: requestId, head: 0n, taken: new Map(), truncated: false };
  }

  /** Inherited read `requestId` was answered: its frames are decided by what it covered, and the
   *  read ends with `inherited_end` once its chain is drained or breaks. */
  inheritedAnswered(requestId: string, result: InheritedReadAnswer): FrameDecision[] {
    const inherited = this.inherited;
    if (inherited?.id !== requestId || inherited.sent !== undefined) {
      return [this.drop("stale_answer")];
    }
    inherited.pending = {
      kind: "inherited_read",
      request: requestId,
      covered: result.covered.map((entry) => entry.session),
    };
    inherited.sent = new Map(result.covered.map((entry) => [entry.session, entry.last_seq]));
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /** Inherited read `requestId` ended with no answer the machine can use: it was refused or its
   *  answer was lost, and its frames are dropped. */
  inheritedLost(requestId: string): FrameDecision[] {
    if (this.inherited?.id !== requestId) return [];
    this.inherited = undefined;
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /** One message of the live subject. */
  receive(message: LiveMessage): FrameDecision[] {
    if (message.subject !== this.liveSubject) return [this.drop("wrong_subject")];
    if (message.reply !== undefined) return [this.drop("reply_subject")];
    const headers = message.headers;
    if (headers === undefined || headers.length === 0) return [this.drop("not_a_frame")];
    const decoded = decodeFrame(headers, message.payload);
    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];
    const frame = decoded.value;
    const replay =
      frame.kind === "catchup" && headers.some(([name]) => name === CATCHUP_REPLAY_HEADER);
    const named = headers.find(([name]) => name === MAILBOX_PREDECESSOR_HEADER);
    let predecessor: bigint | undefined;
    if (named !== undefined && frame.kind === "republished") {
      const parsed = parseMailboxPredecessor(named[1]);
      if (parsed === undefined) return [this.drop("invalid_header", MAILBOX_PREDECESSOR_HEADER)];
      predecessor = parsed.seq;
    }
    if (!this.readable(frame, replay)) {
      return [this.drop("unreadable_mailbox", NATS_SUBJECT_HEADER)];
    }
    const inheritedFrame = !replay && this.isInheritedFrame(frame);
    if (
      frame.mailbox !== "role" &&
      frame.kind === "catchup" &&
      !replay &&
      !inheritedFrame &&
      frame.catchup_request_id !== this.attempt?.id
    ) {
      return [this.drop("stale_catchup", FRAME_REQUEST_HEADER)];
    }
    const bytes = headerBlockBytes(headers) + message.payload.byteLength;
    const inherited = this.inherited;
    if (
      inheritedFrame &&
      inherited !== undefined &&
      inherited.sent === undefined &&
      (inherited.truncated ||
        this.buffer.length + 1 > this.bound.frames ||
        this.bufferBytes + bytes > this.bound.bytes)
    ) {
      inherited.truncated = true;
      return [this.drop("buffer_full")];
    }
    const buffered: Buffered = {
      arrival: ++this.events,
      frame,
      payload: message.payload,
      replay,
      bytes,
      ...(predecessor === undefined ? {} : { predecessor }),
    };
    this.buffer.push(buffered);
    this.bufferBytes += buffered.bytes;
    const out: FrameDecision[] = [];
    this.drain(out);
    if (this.buffer.length > this.bound.frames || this.bufferBytes > this.bound.bytes) {
      for (const { arrival, frame } of this.buffer) {
        if (frame.mailbox === "role") this.discardRole(frame, arrival);
      }
      out.push(...this.buffer.map(() => this.drop("buffer_full")));
      this.buffer = [];
      this.bufferBytes = 0;
      this.attempt = undefined;
      this.gapAsked.clear();
      out.push({ type: "buffer_overflow" });
      if (this.inherited !== undefined) this.endInherited(out, "break");
      this.decideDiscardedRoles(out);
    } else if (this.buffer.includes(buffered)) {
      out.unshift({ type: "buffer" });
    }
    return out;
  }

  private drop(reason: FrameDropReason, header?: string, subject?: string): FrameDecision {
    this.drops[reason] += 1;
    return {
      type: "drop",
      reason,
      ...(header === undefined ? {} : { header }),
      ...(subject === undefined ? {} : { subject }),
    };
  }

  private discardRole(frame: NativeFrame, arrival: number): void {
    const key = `${frame.mailbox_stream_id} ${frame.subject}`;
    const discarded = this.discardedRoles.get(key);
    if (discarded === undefined) {
      this.discardedRoles.set(key, {
        mailbox: frame.subject,
        identity: frame.mailbox_stream_id,
        sequence: frame.sequence,
        arrival,
      });
      return;
    }
    if (frame.sequence > discarded.sequence) discarded.sequence = frame.sequence;
    discarded.arrival = arrival;
  }

  /** Decides the discarded role frames as their frames would have been decided: the held
   *  identity's go to the role adapter, another identity's are forgotten once an answer decided
   *  them, and the rest wait for the next tail answer. */
  private decideDiscardedRoles(out: FrameDecision[]): void {
    if (this.held === undefined) return;
    for (const [key, discarded] of this.discardedRoles) {
      if (discarded.identity === this.held) {
        out.push({
          type: "role_discarded",
          mailbox: discarded.mailbox,
          sequence: discarded.sequence,
        });
        this.discardedRoles.delete(key);
      } else if (discarded.arrival < this.decidedBefore) {
        this.discardedRoles.delete(key);
      }
    }
  }

  /** Drops a frame `decodeFrame` refused: a refused `Nats-Stream` as `wrong_stream`, any other
   *  refusal by its own reason. */
  private dropRefused({ reason, header }: FrameRefusal): FrameDecision {
    const wrongStream = reason === "invalid_header" && header === NATS_STREAM_HEADER;
    return this.drop(wrongStream ? "wrong_stream" : reason, header);
  }

  /** Whether the context may read `frame`'s mailbox: one of its own session's or a held role's in
   *  any frame; another session's only in a catch-up frame of the pending inherited read, by the
   *  contracts' rule once its answer named the predecessors it covered. */
  private readable(frame: NativeFrame, replay: boolean): boolean {
    const mailbox = frame.subject;
    if (parseSessionMailboxSubject(mailbox)?.sid === this.session || this.heldRole(mailbox)) {
      return true;
    }
    const inherited = this.inherited;
    if (replay || inherited === undefined) return false;
    if (inherited.pending === undefined) return this.isInheritedFrame(frame);
    return acceptFrameMailbox(frame, {
      session: this.session,
      roleMailboxes: [],
      pending: inherited.pending,
    });
  }

  /** Whether `frame` is a catch-up frame of the pending inherited read naming another session's
   *  mailbox. */
  private isInheritedFrame(frame: NativeFrame): boolean {
    return (
      this.inherited !== undefined &&
      frame.mailbox === "session" &&
      frame.kind === "catchup" &&
      frame.catchup_request_id === this.inherited.id &&
      frame.mailbox_session !== this.session
    );
  }

  private accepted(taken: Pick<Buffered, "frame" | "payload" | "replay">): AcceptedFrame {
    return {
      session: this.session,
      frame: taken.frame,
      payload: taken.payload,
      replay: taken.replay,
    } as AcceptedFrame;
  }

  /** The delivery of `buffered`: a pair check for a registration marker of the context's own
   *  mailbox above `floor` that names another pair than the registration in force, which holds
   *  back every frame behind it until the session's tail check is answered. */
  private deliver(buffered: Buffered): FrameDecision {
    const decision = {
      type: "deliver",
      frame: this.accepted(buffered),
      activated: !this.merged,
    } as const;
    if (
      buffered.replay ||
      buffered.frame.sequence <= this.floor ||
      this.markerPair(buffered.frame) !== "other"
    ) {
      return decision;
    }
    this.pairCheck = buffered.frame.sequence;
    return { ...decision, pairCheck: true };
  }

  /** The delivery of another marker of the registration in force's own pair, which an activated
   *  context read above its activation point: unreleased, it holds back every frame behind it
   *  until the session started the view again (`viewAgainStarted`). */
  private viewAgain(buffered: Buffered): FrameDecision {
    this.pairCheck = buffered.frame.sequence;
    return { type: "deliver", frame: this.accepted(buffered), activated: true, viewAgain: true };
  }

  /** Of a registration marker of the context's own mailbox, whether it names the registration in
   *  force's own pair or another; undefined for any other frame. */
  private markerPair(frame: NativeFrame): "own" | "other" | undefined {
    const { item } = frame;
    const registration = this.registration;
    if (
      registration === undefined ||
      frame.subject !== this.ownMailbox ||
      item.type !== "marker" ||
      item.marker !== "registration"
    ) {
      return undefined;
    }
    return item.marker_source.seq === BigInt(registration.registration_seq) &&
      markerStreamIsRegistrations(item.marker_source.stream_id, registration.registration_stream)
      ? "own"
      : "other";
  }

  private isAttemptFrame(buffered: Buffered): boolean {
    return (
      buffered.frame.mailbox !== "role" && buffered.frame.kind === "catchup" && !buffered.replay
    );
  }

  /** Decides every buffered frame it can, again while a decision lets another go, then asks for
   *  the tail read and the gap reads the frames still waiting need. */
  private drain(out: FrameDecision[]): void {
    for (let progressed = true; progressed; ) {
      progressed = false;
      // A catch-up frame waits behind any earlier frame of its chain that waits.
      const waiting = new Set<string | undefined>();
      const kept: Buffered[] = [];
      for (const buffered of this.buffer) {
        const chain = buffered.frame.catchup_request_id;
        if (this.step(buffered, waiting.has(chain), out)) {
          this.bufferBytes -= buffered.bytes;
          progressed = true;
        } else {
          kept.push(buffered);
          if (this.isAttemptFrame(buffered)) waiting.add(chain);
        }
      }
      this.buffer = kept;
      progressed = this.endAnsweredAttempt(out) || progressed;
      progressed = this.endAnsweredInherited(out) || progressed;
    }
    this.decideDiscardedRoles(out);
    this.askTailRead(out);
    this.askGapReads(out);
  }

  /** Decides one buffered frame: true when it was delivered or dropped, false when it waits. */
  private step(buffered: Buffered, chainWaits: boolean, out: FrameDecision[]): boolean {
    const { frame } = buffered;
    if (!this.readable(frame, buffered.replay)) {
      out.push(this.drop("unreadable_mailbox", NATS_SUBJECT_HEADER));
      return true;
    }
    const attemptFrame = this.isAttemptFrame(buffered);
    const inherited = attemptFrame && this.isInheritedFrame(frame) ? this.inherited : undefined;
    if (attemptFrame && inherited === undefined && frame.catchup_request_id !== this.attempt?.id) {
      out.push(this.drop("stale_catchup", FRAME_REQUEST_HEADER));
      return true;
    }
    if (this.held === undefined) return false;
    if (frame.mailbox_stream_id !== this.held) {
      if (buffered.arrival >= this.decidedBefore) return false;
      out.push(this.drop("other_identity"));
      return true;
    }
    if (buffered.replay) {
      out.push(this.deliver(buffered));
      return true;
    }
    if (inherited !== undefined) {
      if (chainWaits) return false;
      return this.stepInherited(buffered, inherited, out);
    }
    if (attemptFrame) {
      if (chainWaits) return false;
      return this.stepInChain(buffered, this.attempt as Attempt, out);
    }
    if (frame.mailbox === "role") {
      out.push(this.toRole(buffered));
      return true;
    }
    if (this.merged) {
      out.push(this.drop("before_activation", undefined, frame.subject), { type: "merged_read" });
      return true;
    }
    return this.stepLive(buffered, out);
  }

  /** A frame of the pending inherited read, once its answer came, in the order its chain arrived:
   *  a break, or a copy past the last sequence the answer says it sent from its predecessor, ends
   *  the read. */
  private stepInherited(
    buffered: Buffered,
    inherited: InheritedAttempt,
    out: FrameDecision[]
  ): boolean {
    if (inherited.sent === undefined) return false;
    const { frame } = buffered;
    // `readable` passed it for the covered predecessor its mailbox names.
    const predecessor = frame.mailbox_session as string;
    if (
      frame.last_sequence !== inherited.head ||
      frame.sequence > (inherited.sent.get(predecessor) ?? 0n)
    ) {
      out.push(this.drop("broken_chain"));
      this.endInherited(out, "break");
      return true;
    }
    inherited.head = frame.sequence;
    inherited.taken.set(predecessor, frame.sequence);
    out.push(this.deliver(buffered));
    return true;
  }

  private endInherited(
    out: FrameDecision[],
    cause: Extract<FrameDecision, { type: "inherited_end" }>["cause"]
  ): void {
    const requestId = (this.inherited as InheritedAttempt).id;
    this.inherited = undefined;
    out.push({ type: "inherited_end", requestId, cause });
  }

  /** Ends the inherited read once its answer has come and no frame of its chain waits: complete
   *  when each covered predecessor's last frame came, unless the live buffer kept only a prefix of
   *  the page. */
  private endAnsweredInherited(out: FrameDecision[]): boolean {
    const inherited = this.inherited;
    if (inherited?.sent === undefined) return false;
    const waiting = this.buffer.some(
      (buffered) => !buffered.replay && this.isInheritedFrame(buffered.frame)
    );
    if (waiting) return false;
    const reached = [...inherited.sent].every(
      ([predecessor, last]) => (inherited.taken.get(predecessor) ?? 0n) === last
    );
    this.endInherited(
      out,
      inherited.truncated ? "truncated" : reached ? "complete" : "missing_last_frame"
    );
    return true;
  }

  private toRole(buffered: Buffered): FrameDecision {
    return { type: "role", frame: this.accepted(buffered), bytes: buffered.bytes };
  }

  /** A catch-up frame of the pending attempt, in the order its chain arrived. */
  private stepInChain(buffered: Buffered, attempt: Attempt, out: FrameDecision[]): boolean {
    if (this.pairCheck !== undefined) return false;
    const { frame } = buffered;
    if (frame.last_sequence !== attempt.last) {
      out.push(this.drop("broken_chain"));
      out.push({ type: "catchup_chain_break", requestId: attempt.id, cause: "break" });
      this.attempt = undefined;
      return true;
    }
    attempt.last = frame.sequence;
    const position = this.released.get(frame.subject);
    if (frame.subject === this.ownMailbox) {
      if (
        this.merged &&
        frame.sequence > this.floor &&
        isActivationPoint(frame, this.registration, this.restore)
      ) {
        // The activation point's item is the merged view's last: it is released as the context
        // activates, so the position passes it in the own mailbox too.
        this.merged = false;
        this.restore = undefined;
        out.push(this.deliver(buffered));
        if (position === undefined || frame.sequence > position) {
          this.released.set(frame.subject, frame.sequence);
        }
        return true;
      }
    } else if (attempt.merged && !this.merged) {
      if (frame.gap_before !== undefined)
        out.push({ type: "gap_again", frame: this.accepted(buffered) });
      out.push(this.drop("after_activation", undefined, frame.subject));
      return true;
    }
    if (position !== undefined && frame.sequence <= position) {
      if (frame.gap_before !== undefined)
        out.push({ type: "gap_again", frame: this.accepted(buffered) });
      out.push(this.drop("repeat", undefined, frame.subject));
      return true;
    }
    if (!this.merged && this.markerPair(frame) === "own") {
      out.push(this.viewAgain(buffered));
      return true;
    }
    this.released.set(frame.subject, frame.sequence);
    out.push(this.deliver(buffered));
    return true;
  }

  /** A republished frame, by its mailbox's release position. */
  private stepLive(buffered: Buffered, out: FrameDecision[]): boolean {
    const { frame } = buffered;
    if (this.pairCheck !== undefined && frame.subject === this.ownMailbox) return false;
    const position = this.released.get(frame.subject);
    if (position === undefined) return false;
    const predecessorPassed =
      frame.last_sequence <= position &&
      (buffered.predecessor === undefined || buffered.predecessor <= position);
    if (frame.sequence <= position) {
      out.push(this.drop("repeat", undefined, frame.subject));
      return true;
    }
    if (!predecessorPassed) return false;
    if (this.markerPair(frame) === "own") {
      out.push(this.viewAgain(buffered));
      return true;
    }
    this.released.set(frame.subject, frame.sequence);
    out.push(this.deliver(buffered));
    return true;
  }

  /** Ends the attempt once its answer has come and no frame of its chain waits. */
  private endAnsweredAttempt(out: FrameDecision[]): boolean {
    const attempt = this.attempt;
    if (attempt?.answeredLast === undefined) return false;
    const waiting = this.buffer.some(
      (buffered) =>
        this.isAttemptFrame(buffered) && buffered.frame.catchup_request_id === attempt.id
    );
    if (waiting) return false;
    this.attempt = undefined;
    if (attempt.last !== attempt.answeredLast) {
      out.push({ type: "catchup_chain_break", requestId: attempt.id, cause: "missing_last_frame" });
    }
    return true;
  }

  /** One tail read for the frames of an identity not held, and the discarded role frames of one,
   *  once no request is owed or pending: each of them arrived after every request answered so far
   *  was sent. */
  private askTailRead(out: FrameDecision[]): void {
    if (!this.confirmed || this.tailOwed || this.tails.length > 0) return;
    let undecided = this.buffer.some((buffered) => buffered.frame.mailbox_stream_id !== this.held);
    for (const discarded of this.discardedRoles.values()) {
      if (discarded.identity !== this.held) undecided = true;
    }
    if (!undecided) return;
    this.tailOwed = true;
    out.push({ type: "start_tail_read" });
  }

  /** A gap read for each mailbox whose live frame of the held identity waits on its predecessor,
   *  once for each release position, and none while a catch-up attempt is reading, nor for the
   *  context's own mailbox while a pair check holds it. */
  private askGapReads(out: FrameDecision[]): void {
    if (this.held === undefined || this.attempt !== undefined) return;
    for (const { frame } of this.buffer) {
      if (frame.kind === "catchup" || frame.mailbox_stream_id !== this.held) continue;
      if (this.pairCheck !== undefined && frame.subject === this.ownMailbox) continue;
      const position = this.released.get(frame.subject);
      if (position === undefined || this.gapAsked.get(frame.subject) === position) continue;
      this.gapAsked.set(frame.subject, position);
      out.push({ type: "read_gap", mailbox: frame.subject, after: position });
    }
  }
}
