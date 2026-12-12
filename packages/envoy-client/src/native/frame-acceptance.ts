import {
  CATCHUP_REPLAY_HEADER,
  type CatchupFramesResult,
  type CatchupTailResult,
  decodeFrame,
  FRAME_REFUSAL_REASONS,
  FRAME_REQUEST_HEADER,
  type FrameCopy,
  type FrameGap,
  headerBlockBytes,
  isStreamId,
  NATS_STREAM_HEADER,
  NATS_SUBJECT_HEADER,
  type NativeFrame,
  type NativeHeaders,
  parseSessionMailboxSubject,
  roleMailboxSubject,
  SEQUENCE_MAX,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts";

/**
 * The live-message decision of one context's live subscription: a state machine with no I/O and no
 * clock. The session hands it each message of the live subject and each event of its own requests
 * (the subscription confirmed, a tail request sent and answered, a catch-up attempt sent and
 * answered, a role held or let go), and acts on the decisions it returns, in their order.
 *
 * A message is a frame only when it arrives on the context's live subject with no reply subject
 * and `decodeFrame` takes its headers: `Nats-Stream` exactly ENVOY_MAILBOXES, every header its kind
 * requires and none its kind forbids (`Nats-TTL` on a republished frame alone). Its `Nats-Subject`
 * must be a mailbox the context may read: one of its own session's, a predecessor's mailbox the
 * session listed, or the mailbox of a role it holds. Anything else is dropped and counted.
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
 * Frames of the held identity are released in each mailbox's stored order. A catch-up frame is
 * taken only for the pending attempt and only in its `Nats-Last-Sequence` chain; a break, or an
 * answer naming another last frame than the chain reached, ends the attempt. A live frame, a
 * republished one or a role frame, is taken when its predecessor p is at or below its mailbox's
 * release position and its sequence s above it, and dropped as a repeat when s is at or below it;
 * when p is above it, it waits while the session reads the gap. A role gap (a gap frame or a stored
 * gap marker) is never dropped by position: it is reported once its predecessor is passed, and a
 * retention descriptor (`from`, `through`] once `from` is, after which its whole interval counts as
 * passed. A replay frame is given as a replay and moves no position. A full buffer discards every
 * frame it holds, each counted, and ends the attempt, so the session asks again from its durable
 * position, which loses no stored copy.
 *
 * A release position starts at the durable position the session hands in (the context's own
 * mailbox position, a held role's committed position) and moves as frames are released, so a frame
 * is delivered after each earlier one of its mailbox has been delivered, and the session hands them
 * to the host in delivery order.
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
  /** Hand the frame to the host, after every frame delivered before it. */
  | { readonly type: "deliver"; readonly frame: AcceptedFrame }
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
  | { readonly type: "buffer_overflow" };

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
  /** The chain's last sequence: the start cursor, then each frame taken. */
  last: bigint;
  /** The last frame's sequence its answer names, once it has come. */
  answeredLast?: bigint;
}

function checkSequence(seq: bigint, what: string): void {
  if (seq < 0n || seq > SEQUENCE_MAX) throw new RangeError(`${what} ${seq} is no sequence`);
}

function maxOf(a: bigint, b: bigint): bigint {
  return a > b ? a : b;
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
  private readonly roles = new Set<string>();
  private predecessors = new Set<string>();
  /** The release position at which a gap read of each mailbox was last asked for. */
  private readonly gapAsked = new Map<string, bigint>();
  private buffer: Buffered[] = [];
  private bufferBytes = 0;
  private events = 0;
  private readonly drops: Record<FrameDropReason, number>;

  constructor(input: FrameAcceptanceInput) {
    this.ownMailbox = sessionMailboxSubject(input.session, input.context);
    this.liveSubject = sessionLiveSubject(input.session, input.context);
    this.session = input.session;
    const { frames, bytes } = input.bound;
    for (const [what, value] of [
      ["frames", frames],
      ["bytes", bytes],
    ] as const) {
      if (!Number.isSafeInteger(value) || value < 1) {
        throw new RangeError(`the live buffer's ${what} bound ${value} is no positive count`);
      }
    }
    this.bound = { frames, bytes };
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
    this.drops = Object.fromEntries(FRAME_DROP_REASONS.map((reason) => [reason, 0])) as Record<
      FrameDropReason,
      number
    >;
  }

  /** How many of each drop reason it has counted. */
  counters(): Readonly<Record<FrameDropReason, number>> {
    return { ...this.drops };
  }

  /** The identity the context holds, if any. */
  heldIdentity(): string | undefined {
    return this.held;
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

  /** The session sent tail request `requestId`. A request sent before the subscription was
   *  confirmed decides nothing, so its answer is stale. */
  tailSent(requestId: string): void {
    if (!this.confirmed) return;
    this.tails.push({ id: requestId, sentAt: ++this.events });
    this.tailOwed = false;
  }

  /** Tail request `requestId` was answered. Its answer supersedes every request sent before it. */
  tailAnswered(requestId: string, result: CatchupTailResult): FrameDecision[] {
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

  /** The session sent catch-up attempt `requestId` from `startCursor`; it replaces any earlier
   *  attempt, whose frames are stale from now on. */
  catchupSent(requestId: string, startCursor: bigint): void {
    checkSequence(startCursor, "the start cursor");
    this.attempt = { id: requestId, last: startCursor };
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

  /** The context holds the role mailbox of `project` and `role`, at its committed position. */
  holdRole(project: string, role: string, committedPosition: bigint): FrameDecision[] {
    const mailbox = roleMailboxSubject(project, role);
    checkSequence(committedPosition, "the committed position");
    this.roles.add(mailbox);
    this.released.set(mailbox, committedPosition);
    this.gapAsked.delete(mailbox);
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
  }

  /** The context no longer holds the role: its waiting frames are dropped. */
  releaseRole(project: string, role: string): FrameDecision[] {
    const mailbox = roleMailboxSubject(project, role);
    this.roles.delete(mailbox);
    this.released.delete(mailbox);
    this.gapAsked.delete(mailbox);
    const out: FrameDecision[] = [];
    this.drain(out);
    return out;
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
    if (!decoded.ok) {
      const { reason, header } = decoded.refusal;
      const wrongStream = reason === "invalid_header" && header === NATS_STREAM_HEADER;
      return [this.drop(wrongStream ? "wrong_stream" : reason, header)];
    }
    const frame = decoded.value;
    if (!this.readable(frame.subject)) {
      return [this.drop("unreadable_mailbox", NATS_SUBJECT_HEADER)];
    }
    const replay =
      frame.kind === "catchup" && headers.some(([name]) => name === CATCHUP_REPLAY_HEADER);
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

  private readable(mailbox: string): boolean {
    return (
      parseSessionMailboxSubject(mailbox)?.sid === this.session ||
      this.predecessors.has(mailbox) ||
      this.roles.has(mailbox)
    );
  }

  private deliver(buffered: Buffered): FrameDecision {
    const accepted = {
      session: this.session,
      frame: buffered.frame,
      payload: buffered.payload,
      replay: buffered.replay,
    } as AcceptedFrame;
    return { type: "deliver", frame: accepted };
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
    if (!this.readable(frame.subject)) {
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
    return this.stepLive(buffered, out);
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
    const position = this.released.get(frame.subject);
    const { item } = frame;
    if (frame.mailbox === "role" && item.type === "gap") {
      const through = item.gap.form === "range" ? (item.gap.through as bigint) : 0n;
      this.released.set(frame.subject, maxOf(maxOf(position ?? 0n, frame.sequence), through));
    } else if (position !== undefined && frame.sequence <= position) {
      out.push(this.drop("repeat", undefined, frame.subject));
      return true;
    } else {
      this.released.set(frame.subject, frame.sequence);
    }
    out.push(this.deliver(buffered));
    return true;
  }

  /** A republished or role frame, by its mailbox's release position. */
  private stepLive(buffered: Buffered, out: FrameDecision[]): boolean {
    const { frame } = buffered;
    const position = this.released.get(frame.subject);
    if (position === undefined) return false;
    const { item } = frame;
    const predecessorPassed = frame.last_sequence <= position;
    if (frame.mailbox === "role" && item.type === "gap") {
      const range = item.gap.form === "range";
      if (!predecessorPassed && !(range && (item.gap.from as bigint) <= position)) return false;
      // A recorded descriptor passes its whole interval, and with it a predecessor inside it.
      let next = range ? maxOf(position, item.gap.through as bigint) : position;
      if (frame.last_sequence <= next) next = maxOf(next, frame.sequence);
      this.released.set(frame.subject, next);
      out.push(this.deliver(buffered));
      return true;
    }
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
