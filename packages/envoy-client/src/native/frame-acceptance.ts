import {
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
  isStreamId,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  type NativeFrame,
  type NativeHeaders,
  parseSessionMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts";
import { isActivationPoint, type RegistrationInForce, type StreamRestore } from "./activation";
import { zeroCounts } from "./counts";
import type { RegistrationPair } from "./positions";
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
 * (`heldRole`), or a predecessor's mailbox the session listed, and that one only in a catch-up
 * frame of the pending attempt, since no live frame carries predecessor mail. Anything else is
 * dropped and counted.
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
 * A role mailbox's frame of the held identity goes to the role adapter (`role`) in the order it
 * arrived, which decides it by the role's committed position (roles.ts); nothing here reads its
 * sequence. A session mailbox's frames of the held identity are released in each mailbox's stored
 * order. A catch-up frame is taken only for the pending attempt and only in its
 * `Nats-Last-Sequence` chain; a break, or an answer naming another last frame than the chain
 * reached, ends the attempt. A republished frame is taken when its predecessor p is at or below
 * its mailbox's release position and its sequence s above it, and dropped as a repeat when s is at
 * or below it; when p is above it, it waits while the session reads the gap. A replay frame is
 * given as a replay and moves no position. A full buffer discards every frame it holds, each
 * counted, and ends the attempt, so the session asks again from its durable position, which loses
 * no stored copy.
 *
 * A release position starts at the durable position the session hands in (the context's own
 * mailbox position) and moves as frames are released, so a frame is delivered after each earlier
 * one of its mailbox has been delivered, and the session hands them to the host in delivery order.
 *
 * A context handles no live copy before its activation point (`./activation`), the marker of its
 * registration in force: from each new registration in force, and from a `stream_replaced`
 * path, it reads its merged view. Until then a republished frame of the held identity is dropped
 * and only starts the next merged read (`merged_read`), whose catch-up frames come from every
 * mailbox of the session the view holds. The item of its own mailbox that is its activation point
 * activates it as the chain releases it; from there it takes republished frames by their
 * predecessor, and a frame of another mailbox of the session later in that merged read's chain is
 * dropped, since every view copy a mailbox gets after the activation point has a twin in the
 * context's own mailbox.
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
   *  context had passed its activation point before the frame: false for the activation point's
   *  own item, the merged view's last, and for every item before it. */
  | { readonly type: "deliver"; readonly frame: AcceptedFrame; readonly activated: boolean }
  /** A repeat of a copy a later read brought again with its gap: the gap reaches the host again
   *  before the read goes on, and the copy does not. */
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
  /** A live frame came before the context's activation point: read its merged view. */
  | { readonly type: "merged_read" };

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

export interface FrameAcceptanceInput {
  readonly session: string;
  readonly context: string;
  /** The context's durable position in its own mailbox and the identity it counts in; none for a
   *  context that has handled nothing, which starts at 0. */
  readonly position?: { readonly mailboxStreamId: string; readonly seq: bigint };
  readonly bound: LiveBufferBound;
  /** Whether the context holds the role whose mailbox is `mailbox` (the role adapter's holds). */
  readonly heldRole: (mailbox: string) => boolean;
}

/** A mailbox a predecessor context of the succession chain read. */
export interface PredecessorMailbox {
  readonly session: string;
  readonly context: string;
}

interface Buffered {
  /** When it arrived, on the machine's own count of events. */
  readonly arrival: number;
  readonly frame: NativeFrame;
  readonly payload: Uint8Array;
  readonly replay: boolean;
  readonly bytes: number;
}

interface Attempt {
  readonly id: string;
  /** It reads the merged view: sent before the context's activation point. */
  readonly merged: boolean;
  /** The chain's last sequence: the start cursor, then each frame taken. */
  last: bigint;
  /** The last frame's sequence its answer names, once it has come. */
  answeredLast?: bigint;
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
  private predecessors = new Set<string>();
  /** The release position at which a gap read of each mailbox was last asked for. */
  private readonly gapAsked = new Map<string, bigint>();
  private buffer: Buffered[] = [];
  private bufferBytes = 0;
  private events = 0;
  private readonly drops: Record<FrameDropReason, number>;
  /** The context reads its merged view: it has not reached its activation point. A context
   *  starts so, before its first registration is answered. */
  private merged = true;
  /** The registration in force, once its answer came. */
  private registration: RegistrationInForce | undefined;
  /** The `stream_replaced` path the context took while it reads its merged view. */
  private restore: StreamRestore | undefined;

  constructor(input: FrameAcceptanceInput) {
    this.ownMailbox = sessionMailboxSubject(input.session, input.context);
    this.liveSubject = sessionLiveSubject(input.session, input.context);
    this.session = input.session;
    this.heldRole = input.heldRole;
    this.bound = liveBufferBound(input.bound);
    if (input.position === undefined) {
      this.released.set(this.ownMailbox, 0n);
    } else {
      if (!isStreamId(input.position.mailboxStreamId)) {
        throw new TypeError("the position's mailbox stream id is no stream id");
      }
      checkSequence(input.position.seq, "the position");
      this.positionIdentity = input.position.mailboxStreamId;
      this.released.set(this.ownMailbox, input.position.seq);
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
   * answer named `mailboxStreamId`. A new registration in force, the first one or one again after
   * `retired` or `unknown`, starts the context's merged view again from `read_seq` 0 up to its own
   * marker: the copies of the session's other mailboxes are released again from their first. The
   * answer to a retry of the same registration, the same `registration_seq` and
   * `registration_stream`, changes nothing.
   */
  registered(registration: RegistrationPair, mailboxStreamId: string): void {
    const { registration_seq, registration_stream } = registration;
    if (
      this.registration?.registration_seq === registration_seq &&
      this.registration.registration_stream === registration_stream
    ) {
      return;
    }
    if (this.registration !== undefined) {
      for (const mailbox of [...this.released.keys()]) {
        if (mailbox !== this.ownMailbox) this.released.delete(mailbox);
      }
      this.gapAsked.clear();
    }
    this.merged = true;
    this.restore = undefined;
    this.registration = { registration_seq, registration_stream, mailboxStreamId };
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
   * `restoredThrough` when the answer names one.
   */
  tailAnswered(
    requestId: string,
    result: CatchupTailResult,
    restoredThrough?: bigint
  ): FrameDecision[] {
    const answered = this.tails.find((tail) => tail.id === requestId);
    if (answered === undefined) return [this.drop("stale_answer")];
    this.tails = this.tails.filter((tail) => tail.sentAt > answered.sentAt);
    const out: FrameDecision[] = [];
    const identity = result.mailbox_stream_id;
    if (this.positionIdentity !== undefined && this.positionIdentity !== identity) {
      out.push({ type: "stream_replaced", previous: this.positionIdentity, current: identity });
      for (const mailbox of this.released.keys()) this.released.set(mailbox, 0n);
      this.attempt = undefined;
      this.gapAsked.clear();
      this.merged = true;
      this.restore =
        restoredThrough === undefined ? undefined : { mailboxStreamId: identity, restoredThrough };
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
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /**
   * A frame of an ordered role catch-up read of `mailbox`, which the read's answer carries rather
   * than the live subject: taken when `decodeFrame` takes it, it is an item of `mailbox` while the
   * role is held, and it names the held identity. Otherwise it is dropped and counted, and the
   * result is undefined.
   */
  acceptReadFrame(
    mailbox: string,
    headers: NativeHeaders,
    payload: Uint8Array
  ): AcceptedFrame | undefined {
    const decoded = decodeFrame(headers);
    if (!decoded.ok) {
      this.dropRefused(decoded.refusal);
      return undefined;
    }
    const frame = decoded.value;
    if (frame.mailbox !== "role" || frame.subject !== mailbox || !this.heldRole(mailbox)) {
      this.drop("unreadable_mailbox", NATS_SUBJECT_HEADER);
      return undefined;
    }
    if (this.held === undefined || frame.mailbox_stream_id !== this.held) {
      this.drop("other_identity");
      return undefined;
    }
    return this.accepted({ frame, payload, replay: false });
  }

  /** The predecessor mailboxes the catch-up answer listed, in place of any listed before. */
  setPredecessorMailboxes(mailboxes: readonly PredecessorMailbox[]): FrameDecision[] {
    this.predecessors = new Set(mailboxes.map((m) => sessionMailboxSubject(m.session, m.context)));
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
    const decoded = decodeFrame(headers);
    if (!decoded.ok) return [this.dropRefused(decoded.refusal)];
    const frame = decoded.value;
    const replay =
      frame.kind === "catchup" && headers.some(([name]) => name === CATCHUP_REPLAY_HEADER);
    if (!this.readable(frame, replay)) {
      return [this.drop("unreadable_mailbox", NATS_SUBJECT_HEADER)];
    }
    if (frame.kind === "catchup" && !replay && frame.catchup_request_id !== this.attempt?.id) {
      return [this.drop("stale_catchup", FRAME_REQUEST_HEADER)];
    }
    const buffered: Buffered = {
      arrival: ++this.events,
      frame,
      payload: message.payload,
      replay,
      bytes: headerBlockBytes(headers) + message.payload.byteLength,
    };
    this.buffer.push(buffered);
    this.bufferBytes += buffered.bytes;
    const out: FrameDecision[] = [];
    this.drain(out);
    if (this.buffer.length > this.bound.frames || this.bufferBytes > this.bound.bytes) {
      out.push(...this.buffer.map(() => this.drop("buffer_full")));
      this.buffer = [];
      this.bufferBytes = 0;
      this.attempt = undefined;
      this.gapAsked.clear();
      out.push({ type: "buffer_overflow" });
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

  /** Drops a frame `decodeFrame` refused: a refused `Nats-Stream` as `wrong_stream`, any other
   *  refusal by its own reason. */
  private dropRefused({ reason, header }: FrameRefusal): FrameDecision {
    const wrongStream = reason === "invalid_header" && header === NATS_STREAM_HEADER;
    return this.drop(wrongStream ? "wrong_stream" : reason, header);
  }

  /** Whether the context may read `frame`'s mailbox: one of its own session's or a held role's in
   *  any frame, a listed predecessor's only in a catch-up frame of the pending attempt. */
  private readable(frame: NativeFrame, replay: boolean): boolean {
    const mailbox = frame.subject;
    if (parseSessionMailboxSubject(mailbox)?.sid === this.session || this.heldRole(mailbox)) {
      return true;
    }
    return (
      this.predecessors.has(mailbox) &&
      frame.kind === "catchup" &&
      !replay &&
      frame.catchup_request_id === this.attempt?.id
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

  private deliver(buffered: Buffered): FrameDecision {
    return { type: "deliver", frame: this.accepted(buffered), activated: !this.merged };
  }

  private isAttemptFrame(buffered: Buffered): boolean {
    return buffered.frame.kind === "catchup" && !buffered.replay;
  }

  /** Decides every buffered frame it can, again while a decision lets another go, then asks for
   *  the tail read and the gap reads the frames still waiting need. */
  private drain(out: FrameDecision[]): void {
    for (let progressed = true; progressed; ) {
      progressed = false;
      // A catch-up frame waits behind any earlier frame of its chain that waits.
      let chainWaits = false;
      const kept: Buffered[] = [];
      for (const buffered of this.buffer) {
        if (this.step(buffered, chainWaits, out)) {
          this.bufferBytes -= buffered.bytes;
          progressed = true;
        } else {
          kept.push(buffered);
          if (this.isAttemptFrame(buffered)) chainWaits = true;
        }
      }
      this.buffer = kept;
      progressed = this.endAnsweredAttempt(out) || progressed;
    }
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
    if (attemptFrame && frame.catchup_request_id !== this.attempt?.id) {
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

  private toRole(buffered: Buffered): FrameDecision {
    return { type: "role", frame: this.accepted(buffered), bytes: buffered.bytes };
  }

  /** A catch-up frame of the pending attempt, in the order its chain arrived. */
  private stepInChain(buffered: Buffered, attempt: Attempt, out: FrameDecision[]): boolean {
    const { frame } = buffered;
    if (frame.last_sequence !== attempt.last) {
      out.push(this.drop("broken_chain"));
      out.push({ type: "catchup_chain_break", requestId: attempt.id, cause: "break" });
      this.attempt = undefined;
      return true;
    }
    attempt.last = frame.sequence;
    // A role mailbox's item keeps the chain and goes to the role adapter, which reads its stored
    // predecessor, not its place in the chain.
    if (frame.mailbox === "role") {
      out.push(this.toRole(buffered));
      return true;
    }
    const position = this.released.get(frame.subject);
    if (frame.subject === this.ownMailbox) {
      if (this.merged && isActivationPoint(frame, this.registration, this.restore)) {
        // The activation point's item is the merged view's last: it is released before the
        // context activates.
        out.push(this.deliver(buffered));
        this.merged = false;
        this.restore = undefined;
        if (position === undefined || frame.sequence > position) {
          this.released.set(frame.subject, frame.sequence);
        }
        return true;
      }
    } else if (attempt.merged && !this.merged) {
      out.push(this.drop("after_activation", undefined, frame.subject));
      return true;
    }
    if (position !== undefined && frame.sequence <= position) {
      if (frame.gap_before !== undefined)
        out.push({ type: "gap_again", frame: this.accepted(buffered) });
      out.push(this.drop("repeat", undefined, frame.subject));
      return true;
    }
    this.released.set(frame.subject, frame.sequence);
    out.push(this.deliver(buffered));
    return true;
  }

  /** A republished frame, by its mailbox's release position. */
  private stepLive(buffered: Buffered, out: FrameDecision[]): boolean {
    const { frame } = buffered;
    const position = this.released.get(frame.subject);
    if (position === undefined) return false;
    const predecessorPassed = frame.last_sequence <= position;
    if (frame.sequence <= position) {
      out.push(this.drop("repeat", undefined, frame.subject));
      return true;
    }
    if (!predecessorPassed) return false;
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

  /** One tail read for the frames of an identity not held, once no request is owed or pending:
   *  each of them arrived after every request answered so far was sent. */
  private askTailRead(out: FrameDecision[]): void {
    if (!this.confirmed || this.tailOwed || this.tails.length > 0) return;
    if (!this.buffer.some((buffered) => buffered.frame.mailbox_stream_id !== this.held)) return;
    this.tailOwed = true;
    out.push({ type: "start_tail_read" });
  }

  /** A gap read for each mailbox whose live frame of the held identity waits on its predecessor,
   *  once for each release position, and none while a catch-up attempt is reading. */
  private askGapReads(out: FrameDecision[]): void {
    if (this.held === undefined || this.attempt !== undefined) return;
    for (const { frame } of this.buffer) {
      if (frame.kind === "catchup" || frame.mailbox_stream_id !== this.held) continue;
      const position = this.released.get(frame.subject);
      if (position === undefined || this.gapAsked.get(frame.subject) === position) continue;
      this.gapAsked.set(frame.subject, position);
      out.push({ type: "read_gap", mailbox: frame.subject, after: position });
    }
  }
}
