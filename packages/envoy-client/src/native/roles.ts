import {
  gapDigest,
  gapRangeDigest,
  type NativeHeaders,
  type RoleLeasePair,
  roleMailboxSubject,
  SEQUENCE_MAX,
} from "@legion/contracts";
import {
  type AcceptedCopy,
  type AcceptedFrame,
  isAcceptedCopy,
  isAcceptedGap,
  type LiveBufferBound,
  liveBufferBound,
} from "./frame-acceptance";
import { frameGapReport, type NativeGapReport, type RoleGapKind } from "./host";

/**
 * The role adapter of one context: the role mailboxes it holds, each decided in stored order by
 * the committed role position. A state machine with no I/O and no clock: the session hands it each
 * role frame that passed frame acceptance, each answer to a read it asked for and each hold, and
 * acts on the decisions it returns, in their order.
 *
 * A hold names the role's project, the role and the lease's epoch pair. The adapter decides no
 * frame of the mailbox until the session has read that pair's committed position
 * (`read_position`); a hold at a newer pair and a replaced stream read it again, and the mailbox's
 * release position starts there, so a later pair inherits nothing of an earlier one.
 *
 * A role data copy with sequence s and stored predecessor p (`Envoy-Role-Predecessor`) is handed to
 * the host when p is at or below the release position and s above it, and the position moves to s;
 * it is dropped as a repeat when s is at or below the position; when p is above it, it waits, and
 * the adapter asks one ordered role catch-up read of the mailbox from its position (`read`), so no
 * copy reaches the host before an earlier stored copy of its mailbox. The position filter decides
 * data copies only.
 *
 * Gap evidence (a role gap frame, a stored gap marker, or a gap a read's answer names) is never
 * dropped by position, since an expiry decision can move a position the host never saw a gap for:
 * it is reported (`gap`) under the contracts' gap identity once its predecessor is passed, a
 * retention descriptor (`from`, `through`] once `from` is, and it then counts as passed: the
 * position moves past it, and past a descriptor's whole interval. The session hands each report to
 * the host before anything decided after it, so the next item whose predecessor names the gap
 * reaches the host only once the host has recorded the gap. A gap makes no handled-message record
 * and no receipt.
 *
 * A read's answer is ordered: its frames and gaps are decided in the order it gives them, each of
 * its gaps after the item before it (the read's start for the first). An answer that leaves an
 * item waiting at the position it read from is read again after the retry interval
 * (`delayed`). Waiting live frames are held within the live buffer's bound; a full buffer
 * discards them, each counted, and reads each mailbox that held one again from its position. A
 * replaced stream voids every position, and with it every interval a recorded descriptor passed,
 * and discards the frames of the old identity.
 */

/** A role lease's epoch pair, as the contracts' lease read and role receipt request name it. */
export type RoleEpochPair = Pick<RoleLeasePair, "holder_generation" | "holder_epoch">;

/** A role the context holds: `project`'s mailbox of `role`, under the lease's epoch pair. */
export interface RoleHold {
  readonly project: string;
  readonly role: string;
  readonly pair: RoleEpochPair;
}

/** Whether two epoch pairs are one. */
export function samePair(a: RoleEpochPair, b: RoleEpochPair): boolean {
  return a.holder_generation === b.holder_generation && a.holder_epoch === b.holder_epoch;
}

/** One ordered role catch-up read: the stored history of `project`'s mailbox of `role` above
 *  `after`. */
export interface RoleCatchupRequest {
  readonly project: string;
  readonly role: string;
  readonly after: bigint;
}

/** A gap a role catch-up answer names in its stored order: one message's (its current-history
 *  sequence and the gap's kind), or a retention descriptor's interval (`from`, `through`]. */
export type RoleCatchupGap =
  | { readonly form: "scalar"; readonly kind: RoleGapKind; readonly coveredSeq: bigint }
  | {
      readonly form: "range";
      readonly kind: "retention";
      readonly from: bigint;
      readonly through: bigint;
    };

/** One item of a role catch-up answer: a role frame as the role service builds one, which the
 *  library decodes through the contracts' frame decoder, or a gap. */
export type RoleCatchupItem =
  | { readonly type: "frame"; readonly headers: NativeHeaders; readonly payload: Uint8Array }
  | { readonly type: "gap"; readonly gap: RoleCatchupGap };

/** What became of one role catch-up read: its answer, naming the stream identity it read and its
 *  items in stored order, or none. */
export type RoleCatchupOutcome =
  | {
      readonly type: "answer";
      readonly mailboxStreamId: string;
      readonly items: readonly RoleCatchupItem[];
    }
  | { readonly type: "lost" };

/** What became of one read of a hold's committed position: the project's committed position on
 *  the role mailbox under the hold's epoch pair, or none. */
export type RolePositionOutcome =
  | { readonly type: "position"; readonly position: bigint }
  | { readonly type: "lost" };

/**
 * The two reads of the role service the library takes from its caller, because neither has a
 * declared wire: the ordered role catch-up read, and the read of an epoch pair's committed role
 * position (a claim answer's, since a lease read names none). The library calls each and puts no
 * byte of either on NATS itself; each waits on its own bound and answers `lost` when it gets no
 * answer.
 */
export interface NativeRoleReads {
  catchup(request: RoleCatchupRequest): Promise<RoleCatchupOutcome>;
  committedPosition(hold: RoleHold): Promise<RolePositionOutcome>;
}

declare const tokenBrand: unique symbol;

/** Names one read the adapter asked for; an answer under any other token is stale. */
export type RoleReadToken = number & { readonly [tokenBrand]: true };

/** A role gap's report for the host. */
export type RoleGapReport = Extract<NativeGapReport, { readonly mailbox: "role" }>;

/** Why a role frame was dropped. Each has a counter. */
export const ROLE_DROP_REASONS = [
  // A data copy at or below its mailbox's release position.
  "repeat",
  // A waiting frame the full buffer discarded.
  "buffer_full",
  // A waiting frame of the identity a replaced stream left.
  "stream_replaced",
  // A waiting frame of a role the context let go.
  "released",
  // A frame of a mailbox the context does not hold.
  "not_held",
] as const;
export type RoleDropReason = (typeof ROLE_DROP_REASONS)[number];

/** What the session does next, in the order the decisions come. */
export type RoleDecision =
  /** Hand the copy to the host after everything decided before it, and send its receipt under
   *  `hold` once the host has answered. */
  | { readonly type: "deliver"; readonly copy: AcceptedCopy; readonly hold: RoleHold }
  /** Report the gap to the host after everything decided before it. */
  | { readonly type: "gap"; readonly report: RoleGapReport }
  | { readonly type: "drop"; readonly reason: RoleDropReason }
  /** Read the mailbox through role catch-up, now or after the retry interval, and hand the
   *  outcome back under `token`. */
  | {
      readonly type: "read";
      readonly token: RoleReadToken;
      readonly request: RoleCatchupRequest;
      readonly delayed: boolean;
    }
  /** Read the hold's committed position, now or after the retry interval, and hand the outcome
   *  back under `token`. */
  | {
      readonly type: "read_position";
      readonly token: RoleReadToken;
      readonly hold: RoleHold;
      readonly delayed: boolean;
    };

/** A role catch-up answer as the session took it: each of its frames accepted by
 *  `FrameAcceptance.acceptReadFrame`, in the answer's order. */
export interface RoleReadAnswer {
  readonly mailboxStreamId: string;
  readonly items: readonly (
    | { readonly type: "frame"; readonly frame: AcceptedFrame }
    | { readonly type: "gap"; readonly gap: RoleCatchupGap }
  )[];
}

export interface RoleMailboxesInput {
  /** The receiving session, whom each gap report names. */
  readonly session: string;
  /** The most waiting frames, and header and payload bytes, the adapter holds. */
  readonly bound: LiveBufferBound;
}

interface Waiting {
  readonly frame: AcceptedFrame;
  readonly bytes: number;
}

/** A gap of a read's answer, with the item before it in the answer and the sequence its traversal
 *  passes once it is reported: the covered message's, or the descriptor's `through`. */
interface AnswerGap {
  readonly type: "gap";
  readonly report: RoleGapReport;
  readonly predecessor: bigint;
  readonly passes: bigint;
  readonly from?: bigint;
}

type AnswerItem = { readonly type: "frame"; readonly frame: AcceptedFrame } | AnswerGap;

interface Mailbox {
  hold: RoleHold;
  readonly subject: string;
  /** The release position, once the hold's committed position is read. */
  position: bigint | undefined;
  positionToken: RoleReadToken | undefined;
  /** Live frames that wait on their predecessor, in arrival order. */
  waiting: Waiting[];
  /** The last answer's items not decided yet, in its order. */
  answer: AnswerItem[];
  read: { readonly token: RoleReadToken; readonly after: bigint } | undefined;
  /** Where the last read that came back started: a read from there again waits its interval. */
  answeredFrom: bigint | undefined;
  /** The buffer discarded frames of this mailbox, which a read must bring again. */
  owed: boolean;
}

function checkSequence(seq: bigint, what: string): void {
  if (seq < 0n || seq > SEQUENCE_MAX) throw new RangeError(`${what} ${seq} is no sequence`);
}

function maxOf(a: bigint, b: bigint): bigint {
  return a > b ? a : b;
}

export class RoleMailboxes {
  private readonly session: string;
  private readonly bound: LiveBufferBound;
  private readonly mailboxes = new Map<string, Mailbox>();
  private frames = 0;
  private bytes = 0;
  private tokens = 0;
  private readonly drops: Record<RoleDropReason, number>;

  constructor(input: RoleMailboxesInput) {
    this.session = input.session;
    this.bound = liveBufferBound(input.bound);
    this.drops = Object.fromEntries(ROLE_DROP_REASONS.map((reason) => [reason, 0])) as Record<
      RoleDropReason,
      number
    >;
  }

  /** How many of each drop reason it has counted. */
  counters(): Readonly<Record<RoleDropReason, number>> {
    return { ...this.drops };
  }

  /** Whether the context holds the role whose mailbox is `mailbox`. */
  holds(mailbox: string): boolean {
    return this.mailboxes.has(mailbox);
  }

  /** The context holds `hold`'s role under its pair, from the pair's committed position, which
   *  the session reads; a hold of a role held already moves it to `hold`'s pair. */
  hold(hold: RoleHold): RoleDecision[] {
    const subject = roleMailboxSubject(hold.project, hold.role);
    checkSequence(hold.pair.holder_generation, "the holder generation");
    checkSequence(hold.pair.holder_epoch, "the holder epoch");
    let mailbox = this.mailboxes.get(subject);
    if (mailbox === undefined) {
      mailbox = {
        hold,
        subject,
        position: undefined,
        positionToken: undefined,
        waiting: [],
        answer: [],
        read: undefined,
        answeredFrom: undefined,
        owed: false,
      };
      this.mailboxes.set(subject, mailbox);
    } else {
      mailbox.hold = hold;
      this.restart(mailbox);
    }
    return [this.askPosition(mailbox, false)];
  }

  /** The context no longer holds the role: its waiting frames are dropped. */
  release(project: string, role: string): RoleDecision[] {
    const subject = roleMailboxSubject(project, role);
    const mailbox = this.mailboxes.get(subject);
    if (mailbox === undefined) return [];
    this.mailboxes.delete(subject);
    return this.discard(mailbox, "released");
  }

  /** One role frame that passed frame acceptance, with the bytes it holds while it waits. */
  receive(frame: AcceptedFrame, bytes: number): RoleDecision[] {
    const mailbox = this.mailboxes.get(frame.frame.subject);
    if (mailbox === undefined || frame.frame.mailbox !== "role") return [this.drop("not_held")];
    mailbox.waiting.push({ frame, bytes });
    this.frames += 1;
    this.bytes += bytes;
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    if (this.frames > this.bound.frames || this.bytes > this.bound.bytes) this.overflow(out);
    return out;
  }

  /** The read under `token` found the hold's committed position. */
  positionRead(token: RoleReadToken, position: bigint): RoleDecision[] {
    const mailbox = this.byPositionToken(token);
    if (mailbox === undefined) return [];
    checkSequence(position, "the committed position");
    mailbox.positionToken = undefined;
    mailbox.position = position;
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    return out;
  }

  /** The read under `token` got no position: it is read again after the retry interval. */
  positionLost(token: RoleReadToken): RoleDecision[] {
    const mailbox = this.byPositionToken(token);
    return mailbox === undefined ? [] : [this.askPosition(mailbox, true)];
  }

  /** The role catch-up read under `token` was answered. Its gaps are checked before anything
   *  changes, so an answer the contracts' digests refuse leaves the read outstanding. */
  catchupAnswered(token: RoleReadToken, answer: RoleReadAnswer): RoleDecision[] {
    const mailbox = this.byReadToken(token);
    const read = mailbox?.read;
    if (mailbox === undefined || read === undefined) return [];
    let previous = read.after;
    const items: AnswerItem[] = answer.items.map((item) => {
      if (item.type === "frame") {
        previous = maxOf(previous, item.frame.frame.sequence);
        return item;
      }
      const gap = this.answerGap(mailbox.subject, answer.mailboxStreamId, item.gap, previous);
      previous = maxOf(previous, gap.passes);
      return gap;
    });
    mailbox.read = undefined;
    mailbox.answeredFrom = read.after;
    mailbox.answer = items;
    mailbox.owed = false;
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    return out;
  }

  /** The role catch-up read under `token` got no answer. */
  catchupLost(token: RoleReadToken): RoleDecision[] {
    const mailbox = this.byReadToken(token);
    const read = mailbox?.read;
    if (mailbox === undefined || read === undefined) return [];
    mailbox.read = undefined;
    mailbox.answeredFrom = read.after;
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    return out;
  }

  /** The mailbox stream was replaced: every position, and every interval a recorded descriptor
   *  passed, is void; each hold's committed position is read again under the new identity. */
  streamReplaced(): RoleDecision[] {
    const out: RoleDecision[] = [];
    for (const mailbox of this.mailboxes.values()) {
      out.push(...this.discard(mailbox, "stream_replaced"));
      this.restart(mailbox);
      out.push(this.askPosition(mailbox, false));
    }
    return out;
  }

  /** Forgets the mailbox's position and every read of it; its waiting frames stay. */
  private restart(mailbox: Mailbox): void {
    mailbox.position = undefined;
    mailbox.answer = [];
    mailbox.read = undefined;
    mailbox.answeredFrom = undefined;
    mailbox.owed = false;
  }

  private token(): RoleReadToken {
    this.tokens += 1;
    return this.tokens as RoleReadToken;
  }

  private byPositionToken(token: RoleReadToken): Mailbox | undefined {
    for (const mailbox of this.mailboxes.values()) {
      if (mailbox.positionToken === token) return mailbox;
    }
    return undefined;
  }

  private byReadToken(token: RoleReadToken): Mailbox | undefined {
    for (const mailbox of this.mailboxes.values()) {
      if (mailbox.read?.token === token) return mailbox;
    }
    return undefined;
  }

  private askPosition(mailbox: Mailbox, delayed: boolean): RoleDecision {
    const token = this.token();
    mailbox.positionToken = token;
    return { type: "read_position", token, hold: mailbox.hold, delayed };
  }

  private askRead(mailbox: Mailbox, after: bigint, delayed: boolean): RoleDecision {
    const token = this.token();
    mailbox.read = { token, after };
    const { project, role } = mailbox.hold;
    return { type: "read", token, request: { project, role, after }, delayed };
  }

  private drop(reason: RoleDropReason): RoleDecision {
    this.drops[reason] += 1;
    return { type: "drop", reason };
  }

  /** Drops every waiting frame of `mailbox` for `reason`. */
  private discard(mailbox: Mailbox, reason: RoleDropReason): RoleDecision[] {
    const out = mailbox.waiting.map((waiting) => {
      this.frames -= 1;
      this.bytes -= waiting.bytes;
      return this.drop(reason);
    });
    mailbox.waiting = [];
    return out;
  }

  /** The buffer is full: every waiting frame is discarded, and each mailbox that held one is read
   *  again from its position, in place of any read outstanding. */
  private overflow(out: RoleDecision[]): void {
    for (const mailbox of this.mailboxes.values()) {
      if (mailbox.waiting.length === 0) continue;
      out.push(...this.discard(mailbox, "buffer_full"));
      mailbox.owed = true;
      mailbox.read = undefined;
      mailbox.answeredFrom = undefined;
      if (mailbox.position !== undefined) out.push(this.askRead(mailbox, mailbox.position, false));
    }
  }

  /** The answer's gap `gap`, after the answer's item at `predecessor`, under the contracts' gap
   *  identity of the mailbox and the identity the answer read. */
  private answerGap(
    subject: string,
    mailboxStreamId: string,
    gap: RoleCatchupGap,
    predecessor: bigint
  ): AnswerGap {
    const place = {
      session: this.session,
      mailbox: "role" as const,
      subject,
      mailboxStreamId,
      kind: gap.kind,
      reload: "role_mail" as const,
    };
    if (gap.form === "scalar") {
      const { coveredSeq } = gap;
      const digest = gapDigest(subject, mailboxStreamId, coveredSeq);
      return {
        type: "gap",
        report: { ...place, identity: { form: "scalar", digest, coveredSeq } },
        predecessor,
        passes: coveredSeq,
      };
    }
    const { from, through } = gap;
    const digest = gapRangeDigest(subject, mailboxStreamId, from, through);
    return {
      type: "gap",
      report: { ...place, identity: { form: "range", digest, from, through } },
      predecessor,
      passes: through,
      from,
    };
  }

  /** Decides every item of `mailbox` it can, the answer's in its order and the waiting frames in
   *  any, again while a decision lets another go; then asks a read when an item still waits. */
  private drain(mailbox: Mailbox, out: RoleDecision[]): void {
    if (mailbox.position === undefined) return;
    for (let progressed = true; progressed; ) {
      progressed = false;
      for (let item = mailbox.answer[0]; item !== undefined; item = mailbox.answer[0]) {
        const taken =
          item.type === "frame"
            ? this.stepFrame(mailbox, item.frame, out)
            : this.stepGap(mailbox, item, out);
        if (!taken) break;
        mailbox.answer.shift();
        progressed = true;
      }
      const kept: Waiting[] = [];
      for (const waiting of mailbox.waiting) {
        if (this.stepFrame(mailbox, waiting.frame, out)) {
          this.frames -= 1;
          this.bytes -= waiting.bytes;
          progressed = true;
        } else {
          kept.push(waiting);
        }
      }
      mailbox.waiting = kept;
    }
    const waits = mailbox.waiting.length > 0 || mailbox.answer.length > 0 || mailbox.owed;
    if (waits && mailbox.read === undefined) {
      const after = mailbox.position;
      out.push(this.askRead(mailbox, after, mailbox.answeredFrom === after));
    }
  }

  /** Decides one role frame by the release position: true when it was handed on or dropped,
   *  false when it waits. */
  private stepFrame(mailbox: Mailbox, accepted: AcceptedFrame, out: RoleDecision[]): boolean {
    const position = mailbox.position as bigint;
    const { frame } = accepted;
    // The contracts' decoder takes no role mailbox item without its stored predecessor.
    const predecessor = frame.role_predecessor as bigint;
    if (isAcceptedGap(accepted)) {
      const { gap } = accepted.frame.item;
      const range = gap.form === "range";
      if (predecessor > position && !(range && (gap.from as bigint) <= position)) return false;
      // A recorded descriptor passes its whole interval, and with it a predecessor inside it.
      let next = range ? maxOf(position, gap.through as bigint) : position;
      if (predecessor <= next) next = maxOf(next, frame.sequence);
      mailbox.position = next;
      const report = frameGapReport(accepted);
      if (report.mailbox !== "role") throw new TypeError("a role frame's gap is a role gap");
      out.push({ type: "gap", report });
      return true;
    }
    if (!isAcceptedCopy(accepted)) {
      throw new TypeError("a role mailbox item is a copy or a gap marker");
    }
    if (frame.sequence <= position) {
      out.push(this.drop("repeat"));
      return true;
    }
    if (predecessor > position) return false;
    mailbox.position = frame.sequence;
    out.push({ type: "deliver", copy: accepted, hold: mailbox.hold });
    return true;
  }

  /** Decides one gap of a read's answer, after the answer's item before it. */
  private stepGap(mailbox: Mailbox, gap: AnswerGap, out: RoleDecision[]): boolean {
    const position = mailbox.position as bigint;
    if (gap.predecessor > position && !(gap.from !== undefined && gap.from <= position)) {
      return false;
    }
    mailbox.position = maxOf(position, gap.passes);
    out.push({ type: "gap", report: gap.report });
    return true;
  }
}
