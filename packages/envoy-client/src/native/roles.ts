import { decodeRoleClaimAnswer, NO_PROJECT, type RoleClaimGrant } from "@legion/contracts";
import {
  type FrameGap,
  gapDigest,
  gapRangeDigest,
  type RoleCatchupAnswer,
  type RoleCatchupRequest,
  type RoleLeasePair,
  roleMailboxSubject,
} from "@legion/contracts/envoy-native";
import { zeroCounts } from "./counts";
import {
  type AcceptedCopy,
  type AcceptedFrame,
  isAcceptedCopy,
  isAcceptedGap,
  type LiveBufferBound,
  liveBufferBound,
  type RolePageBound,
  rolePageBound,
} from "./frame-acceptance";
import { type NativeGapReport, type RoleGapKind, roleFrameGapReport } from "./host";
import { checkSequence } from "./sequence";

/**
 * The role adapter of one context: the role mailboxes its granted claims name, each decided in
 * stored order. A state machine with no I/O and no clock: the session hands it each granted claim,
 * each role frame that passed frame acceptance, each answer of an ordered role read it asked for and
 * each successful receipt, and acts on the decisions it returns, in their order.
 *
 * A granted claim (`RoleClaimGrantSchema`) names the holder, the epoch pair and, for each project
 * of the claimant's scope, the handled position and the expiry floor; each project is one role
 * mailbox. The adapter keeps three positions for each mailbox:
 * - committed: the role service's handled position, from the claim, raised only by a later claim at
 *   the same pair and by a successful receipt's position, and void under a new stream identity;
 * - head: how far the mailbox's stored order is passed, at or above committed, moved by each copy
 *   handed to the host and each gap reported, and through a retention descriptor's interval;
 * - floor: the claim's expiry floor. A data copy above head and at or below the floor has expired,
 *   so it is never handed over: it waits for the gap evidence an ordered read brings for it.
 * A claim at a newer pair (generation, then epoch) starts each mailbox again from its handled
 * position and inherits no frame or read; one at the same pair raises the positions and changes
 * which projects are held; one at an older pair changes nothing.
 *
 * Each mailbox a claim gives that the context does not already hold at that pair, a project newly
 * named at the same pair and a mailbox let go and named again among them, owes one ordered read
 * from its handled position, which a pause or a full live buffer leaves owed: a role message stored
 * just before the claim moved the live push here reaches no subject the session listens on, and no
 * later frame need show its gap. A mailbox that a change of scope's new context holds while the
 * context it replaces still works it waits (`holdBack`): it is neither read nor decided until that
 * context has handed it over (`handedOver`), so two contexts never work one mailbox at once.
 *
 * A data copy at s with stored predecessor p goes to the host when p is at or below head and s
 * above it, and head moves to s; it is a repeat at or below head; otherwise it waits, and the
 * adapter asks one ordered role read of the mailbox from head (`read`). Gap evidence (a role gap
 * frame, a stored gap marker, a gap a read's answer names) is never dropped by position: a scalar
 * gap is reported once its predecessor or the message it covers is passed, a retention descriptor
 * once its predecessor or its `from` is, and head then passes it. A gap makes no handled record and
 * no receipt. A live role frame naming another holder or pair than the held claim is dropped.
 *
 * An ordered read is read in pages, one page of one mailbox in flight at a time, the mailboxes that
 * wait taking turns. A page is the contracts' role catch-up request from the mailbox's head, under
 * a fresh request id, bounded by the page bound (`RolePageBound`), which the live buffer holds
 * beside its reserve. The page's frames are catch-up frames of that request on the context's live
 * subject, taken only in the chain their `Nats-Last-Sequence` keeps from the request's position,
 * and held apart from live frames until its answer, since its gaps, at or below the requested
 * position too, can come before any of them. The answer counts the frames the page sent
 * (`frames`), a stored marker's among them, and names the end of the range it read (`last_seq`),
 * which can be above its last frame. The page is whole when frames of that many sequences of its
 * own request arrived; its gaps then go among its frames, the page is released in stored order, and
 * the head moves to its `last_seq` once all of it is. A broken chain, a page that is not whole and
 * no answer each end the page with nothing of it released, no gap either. The mailbox is then read
 * on from its head, under a new request id, while its read is owed, a live frame waits or the head
 * is below the last frame the adapter, or frame acceptance's full live buffer (`discarded`),
 * discarded. An owed read, the hold's from its handled position and one after each reconnect and
 * each new mailbox identity, ends at a whole page with `frames` 0 whose `last_seq` is not above
 * the head it was asked from, once that head has reached the last frame discarded. A read from
 * where the last one started waits the retry interval first (`delayed`), unless the mailbox had
 * nothing to read in between. While a page is in flight the live frames are held within the
 * reserve: a live frame that finds it full is discarded and counted, never a frame of the page, and
 * the read goes on, since the copy stays stored and a later page reads it. Outside a page in flight
 * the waiting frames are held within the live buffer's bound; a full buffer discards them, each
 * counted, and reads each mailbox that held one again. While the context holds no stream identity
 * no read is asked, and each read under way ends. A replaced stream discards the old identity's
 * frames and starts each mailbox again from the new identity's first copy: the committed position,
 * head and floor are sequences of the old identity, which a restore reuses for other messages, and
 * the receiver's durable record answers for each copy it handled already.
 */

/** A role the host claimed: the role its claim request named, since the answer names none, and the
 *  body of the answer as it came, whichever answer the role service gave. */
export interface ClaimedRole {
  readonly role: string;
  readonly claimAnswer: string | Uint8Array;
}

/** A held role: the role its claim request named and what the claim granted. */
export interface HeldRole {
  readonly role: string;
  readonly claim: RoleClaimGrant;
}

/** A role lease's epoch pair, as the contracts' lease read and role receipt request name it. */
export type RoleEpochPair = Pick<RoleLeasePair, "holder_generation" | "holder_epoch">;

/** One role mailbox the context holds: `project`'s mailbox of `role`, under the claim's pair. */
export interface RoleHold {
  readonly project: string;
  readonly role: string;
  readonly pair: RoleEpochPair;
}

/** Whether two epoch pairs are one. */
export function samePair(a: RoleEpochPair, b: RoleEpochPair): boolean {
  return a.holder_generation === b.holder_generation && a.holder_epoch === b.holder_epoch;
}

/** Whether pair `a` is older than pair `b`: by generation, then by epoch. */
export function olderPair(a: RoleEpochPair, b: RoleEpochPair): boolean {
  return (
    a.holder_generation < b.holder_generation ||
    (a.holder_generation === b.holder_generation && a.holder_epoch < b.holder_epoch)
  );
}

/** The epoch pair `claim` grants. */
export function claimPair(claim: RoleClaimGrant): RoleEpochPair {
  return {
    holder_generation: BigInt(claim.holder_generation),
    holder_epoch: BigInt(claim.holder_epoch),
  };
}

/** A role gap's report for the host. */
export type RoleGapReport = Extract<NativeGapReport, { readonly mailbox: "role" }>;

/** Why a role frame or claim was dropped. Each has a counter. */
export const ROLE_DROP_REASONS = [
  // A data copy at or below its mailbox's head.
  "repeat",
  // A frame the full live buffer discarded outside a page in flight.
  "buffer_full",
  // A live frame that found the reserve full while a page was in flight: it stays stored, and a
  // later page reads it.
  "reserve_full",
  // A waiting frame of the identity a replaced stream left.
  "stream_replaced",
  // A waiting frame of a mailbox the context let go or a claim no longer names.
  "released",
  // A waiting frame of the pair a newer claim replaced.
  "new_pair",
  // A frame of a mailbox the context does not hold.
  "not_held",
  // A live role frame naming another holder or pair than the held claim.
  "other_pair",
  // A claim answer at an older pair than the role's held one.
  "older_claim",
  // A claim answer that grants nothing: a refusal, one of an outcome the contracts do not know
  // among them, or `unavailable`.
  "not_granted",
  // A grant to another session, or to another client instance of this one, than the context's.
  "other_holder",
  // A catch-up frame of no ordered role read under way.
  "stale_read",
  // The catch-up frame whose predecessor broke its ordered role read's chain.
  "broken_chain",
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
  /** Send the ordered role read `request`, now or after the retry interval, while `reading` holds
   *  of its request id. */
  | { readonly type: "read"; readonly request: RoleCatchupRequest; readonly delayed: boolean }
  /** Wait before building the next page, since live progress can move its head in the meantime. */
  | { readonly type: "retry_read"; readonly request: string; readonly afterMs: number };

export interface RoleMailboxesInput {
  /** The receiving session, whom each claim's holder and each gap report name. */
  readonly session: string;
  /** The client instance each claim's holder names: the presence's, or "" for none. */
  readonly clientInstanceId: string;
  /** The most waiting frames, and header and payload bytes, the adapter holds. */
  readonly bound: LiveBufferBound;
  /** The page each ordered read asks for and the reserve that live frames keep while it is in
   *  flight, which `bound` holds together. */
  readonly page: RolePageBound;
  /** A new request id: 128 random bits, one read attempt's. */
  readonly newRequestId: () => string;
}

interface FrameItem {
  readonly type: "frame";
  readonly accepted: AcceptedFrame;
  readonly bytes: number;
  /** When it arrived, on the adapter's own count of frames. */
  readonly arrival: number;
}

/** A gap of a read's answer, with the sequence the traversal passes once it is reported: the
 *  covered message's, or the descriptor's `through`. */
interface AnswerGap {
  readonly type: "gap";
  readonly report: RoleGapReport;
  readonly passes: bigint;
}

/** The end of a whole page: once every item before it is released, the head moves to its
 *  `last_seq`, past the stored messages the page read with no frame of their own. */
interface PageEnd {
  readonly type: "end";
  readonly passes: bigint;
}

interface Mailbox {
  hold: RoleHold;
  readonly subject: string;
  committed: bigint;
  head: bigint;
  floor: bigint;
  /** Live frames that wait on their predecessor, in arrival order. */
  waiting: FrameItem[];
  /** The released page's frames not decided yet, with its gaps among them and its end, in stored
   *  order. */
  chain: (FrameItem | AnswerGap | PageEnd)[];
  /** The page in flight, the last frame its chain took, and the frames it took, which wait for
   *  its answer. */
  read:
    | { readonly request: RoleCatchupRequest; head: bigint; readonly frames: FrameItem[] }
    | undefined;
  /** The ended attempt whose unavailable interval still holds this mailbox's next page. */
  retry: string | undefined;
  /** Where the last page that ended started: a read from there again waits its interval. */
  answeredFrom: bigint | undefined;
  /** The last sequence of a frame the adapter discarded that stays stored: the mailbox is read
   *  on, page by page, until its head passes it. */
  through: bigint;
  /** An ordered read from the head is owed: the hold's from its handled position, and one after
   *  each reconnect and each new mailbox identity, until a whole page with `frames` 0 whose
   *  `last_seq` is not above the head it was asked from ends it. */
  owed: boolean;
}

function maxOf(a: bigint, b: bigint): bigint {
  return a > b ? a : b;
}

export class RoleMailboxes {
  private readonly session: string;
  private readonly clientInstanceId: string;
  private readonly bound: LiveBufferBound;
  private readonly page: RolePageBound;
  private readonly newRequestId: () => string;
  /** The pair of each held role's claim, whether it names a project or not. */
  private readonly pairs = new Map<string, RoleEpochPair>();
  private readonly mailboxes = new Map<string, Mailbox>();
  /** Every frame held, of a page or live, and their bytes. */
  private frames = 0;
  private bytes = 0;
  /** The live frames held, and their bytes, which the reserve bounds while a page is in flight. */
  private liveFrames = 0;
  private liveBytes = 0;
  private arrivals = 0;
  /** The mailbox whose page was asked last: the next turn starts after it. */
  private lastRead: string | undefined;
  /** The context holds no stream identity: no read is asked. */
  private paused = false;
  /** The mailboxes that wait for the context a change of scope replaces to hand them over. */
  private readonly heldBack = new Set<string>();
  private readonly drops: Record<RoleDropReason, number>;

  constructor(input: RoleMailboxesInput) {
    this.session = input.session;
    this.clientInstanceId = input.clientInstanceId;
    this.bound = liveBufferBound(input.bound);
    this.page = rolePageBound(this.bound, input.page);
    this.newRequestId = input.newRequestId;
    this.drops = zeroCounts(ROLE_DROP_REASONS);
  }

  /** How many of each drop reason it has counted. */
  counters(): Readonly<Record<RoleDropReason, number>> {
    return { ...this.drops };
  }

  /** Whether the context holds the role mailbox `mailbox`. */
  holds(mailbox: string): boolean {
    return this.mailboxes.has(mailbox);
  }

  /** The mailboxes the context holds of `role`, or of every role. */
  holdsOf(role?: string): RoleHold[] {
    return [...this.mailboxes.values()]
      .filter((mailbox) => role === undefined || mailbox.hold.role === role)
      .map((mailbox) => mailbox.hold);
  }

  /** `mailbox` waits for the context a change of scope replaces to hand it over: it is neither
   *  read nor decided until `handedOver`, whether the context holds it yet or later. */
  holdBack(mailbox: string): void {
    this.heldBack.add(mailbox);
  }

  /** The context a change of scope replaces handed `mailbox` over: from here it is decided, and
   *  read as its hold owes. */
  handedOver(mailbox: string): RoleDecision[] {
    this.heldBack.delete(mailbox);
    const out: RoleDecision[] = [];
    const held = this.mailboxes.get(mailbox);
    if (held !== undefined) this.drain(held, out);
    this.settle(out);
    return out;
  }

  /** What `claimed`'s answer grants this session at its client instance, or undefined, counted, for
   *  one that grants it nothing. It throws for a body the contracts' `decodeRoleClaimAnswer`
   *  refuses. */
  granted({ role, claimAnswer }: ClaimedRole): HeldRole | undefined {
    const claim = decodeRoleClaimAnswer(claimAnswer);
    if (claim.outcome !== "granted") {
      this.drop("not_granted");
      return undefined;
    }
    const { session, client_instance_id } = claim.holder;
    if (session !== this.session || client_instance_id !== this.clientInstanceId) {
      this.drop("other_holder");
      return undefined;
    }
    return { role, claim };
  }

  /**
   * The context holds `held.role` as `granted` answered it. It throws for a role or project that names
   * no role mailbox.
   */
  hold(held: HeldRole): RoleDecision[] {
    const { role, claim } = held;
    const pair = claimPair(claim);
    checkSequence(pair.holder_generation, "the holder generation");
    checkSequence(pair.holder_epoch, "the holder epoch");
    // A claim of no project still names its role, which must be one subject token.
    roleMailboxSubject(NO_PROJECT, role);
    const named = Object.entries(claim.projects)
      .sort(([a], [b]) => (a < b ? -1 : 1))
      .map(([project, state]) => {
        const committed = BigInt(state.handled_position);
        const floor = BigInt(state.expiry_floor);
        checkSequence(committed, "the handled position");
        checkSequence(floor, "the expiry floor");
        return { project, subject: roleMailboxSubject(project, role), committed, floor };
      });
    const prior = this.pairs.get(role);
    if (prior !== undefined && olderPair(pair, prior)) return [this.drop("older_claim")];
    const same = prior !== undefined && samePair(prior, pair);
    this.pairs.set(role, pair);
    const out: RoleDecision[] = [];
    const subjects = new Set(named.map((project) => project.subject));
    for (const mailbox of [...this.mailboxes.values()]) {
      if (mailbox.hold.role === role && !subjects.has(mailbox.subject)) this.letGo(mailbox, out);
    }
    for (const { project, subject, committed, floor } of named) {
      const hold: RoleHold = { project, role, pair };
      let mailbox = this.mailboxes.get(subject);
      if (mailbox === undefined) {
        mailbox = {
          hold,
          subject,
          committed,
          head: committed,
          floor,
          waiting: [],
          chain: [],
          read: undefined,
          answeredFrom: undefined,
          retry: undefined,
          through: 0n,
          owed: true,
        };
        this.mailboxes.set(subject, mailbox);
      } else if (same) {
        mailbox.committed = maxOf(mailbox.committed, committed);
        mailbox.head = maxOf(mailbox.head, mailbox.committed);
        mailbox.floor = maxOf(mailbox.floor, floor);
      } else {
        this.discard(mailbox, "new_pair", out);
        mailbox.hold = hold;
        mailbox.committed = committed;
        mailbox.head = committed;
        mailbox.floor = floor;
        mailbox.read = undefined;
        mailbox.retry = undefined;
        mailbox.answeredFrom = undefined;
        mailbox.through = 0n;
        mailbox.owed = true;
      }
      this.drain(mailbox, out);
    }
    this.settle(out);
    return out;
  }

  /** The context no longer holds `role`: each of its mailboxes' frames is dropped. */
  release(role: string): RoleDecision[] {
    this.pairs.delete(role);
    const out: RoleDecision[] = [];
    for (const mailbox of [...this.mailboxes.values()]) {
      if (mailbox.hold.role === role) this.letGo(mailbox, out);
    }
    this.settle(out);
    return out;
  }

  /** A receipt of `hold`'s mailbox succeeded with the role service's committed `position`: the
   *  mailbox's committed position and head rise to it. A mailbox no longer held at `hold`'s pair
   *  takes nothing. */
  committed(hold: RoleHold, position: bigint): RoleDecision[] {
    const mailbox = this.mailboxes.get(roleMailboxSubject(hold.project, hold.role));
    if (mailbox === undefined || !samePair(mailbox.hold.pair, hold.pair)) return [];
    checkSequence(position, "the committed position");
    mailbox.committed = maxOf(mailbox.committed, position);
    mailbox.head = maxOf(mailbox.head, mailbox.committed);
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    this.settle(out);
    return out;
  }

  /** Whether the ordered read under `request` is still wanted, so the session sends it. */
  reading(request: string): boolean {
    return !this.paused && this.byRequest(request) !== undefined;
  }

  /** One role frame that passed frame acceptance, with the bytes it holds while it waits: a live
   *  role frame, or a catch-up frame of the page in flight. */
  receive(accepted: AcceptedFrame, bytes: number): RoleDecision[] {
    const { frame } = accepted;
    const mailbox = this.mailboxes.get(frame.subject);
    if (mailbox === undefined || frame.mailbox !== "role") return [this.drop("not_held")];
    const item: FrameItem = { type: "frame", accepted, bytes, arrival: ++this.arrivals };
    const out: RoleDecision[] = [];
    if (frame.kind === "catchup") {
      const read = mailbox.read;
      if (read === undefined || frame.catchup_request_id !== read.request.request) {
        return [this.drop("stale_read")];
      }
      if (frame.last_sequence !== read.head) {
        out.push(this.drop("broken_chain"));
        this.endRead(mailbox, undefined);
        this.drain(mailbox, out);
        this.settle(out);
        return out;
      }
      read.head = frame.sequence;
      read.frames.push(item);
    } else {
      const request = frame.role_request;
      if (
        request !== undefined &&
        (request.holder !== this.session || !samePair(request, mailbox.hold.pair))
      ) {
        return [this.drop("other_pair")];
      }
      mailbox.waiting.push(item);
      this.liveFrames += 1;
      this.liveBytes += bytes;
    }
    this.frames += 1;
    this.bytes += bytes;
    this.drain(mailbox, out);
    this.settle(out);
    return out;
  }

  /** The answer of the page in flight, decoded against its request. An answer of no page in
   *  flight changes nothing. */
  catchupAnswered(answer: RoleCatchupAnswer): RoleDecision[] {
    const mailbox = this.byRequest(answer.request);
    if (mailbox === undefined) return [];
    if (answer.outcome === "unavailable") {
      this.endRead(mailbox, undefined);
      mailbox.owed = true;
      mailbox.retry = answer.request;
      const out: RoleDecision[] = [
        { type: "retry_read", request: answer.request, afterMs: answer.retry_after_ms },
      ];
      this.settle(out);
      return out;
    }
    this.endRead(mailbox, answer);
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    this.settle(out);
    return out;
  }

  /** The page under `request` got no answer. */
  catchupLost(request: string): RoleDecision[] {
    const mailbox = this.byRequest(request);
    if (mailbox === undefined) return [];
    this.endRead(mailbox, undefined);
    const out: RoleDecision[] = [];
    this.drain(mailbox, out);
    this.settle(out);
    return out;
  }

  /** Ends the unavailable wait of the attempt `request`, asking from the head released by then. */
  retryRead(request: string): RoleDecision[] {
    let mailbox: Mailbox | undefined;
    for (const held of this.mailboxes.values()) {
      if (held.retry === request) {
        mailbox = held;
        break;
      }
    }
    if (mailbox === undefined) return [];
    mailbox.retry = undefined;
    mailbox.answeredFrom = undefined;
    const out: RoleDecision[] = [];
    this.settle(out);
    return out;
  }

  /** Frame acceptance's full live buffer discarded frames of `mailbox` of the held identity, the
   *  last at `sequence`, which stay stored: the mailbox is read on past it. A mailbox no longer
   *  held takes nothing. */
  discarded(mailbox: string, sequence: bigint): RoleDecision[] {
    const held = this.mailboxes.get(mailbox);
    if (held === undefined) return [];
    held.through = maxOf(held.through, sequence);
    const out: RoleDecision[] = [];
    this.settle(out);
    return out;
  }

  /** The context holds no stream identity: the page in flight ends, none is asked, and each
   *  mailbox owes a read once the identity is held again and an unavailable answer's interval,
   *  which runs on meanwhile, has ended. */
  pause(): void {
    this.paused = true;
    for (const mailbox of this.mailboxes.values()) {
      this.forgetPage(mailbox);
      mailbox.read = undefined;
      mailbox.answeredFrom = undefined;
      mailbox.owed = true;
    }
  }

  /** The context holds a stream identity again: the mailboxes that wait are read. */
  resume(): RoleDecision[] {
    if (!this.paused) return [];
    this.paused = false;
    const out: RoleDecision[] = [];
    for (const mailbox of this.mailboxes.values()) this.drain(mailbox, out);
    this.settle(out);
    return out;
  }

  /** The mailbox stream was replaced: each mailbox starts again from the new identity's first copy
   *  and owes a read from there, and the old identity's frames, reads and positions go, a recorded
   *  descriptor's interval with them. */
  streamReplaced(): RoleDecision[] {
    const out: RoleDecision[] = [];
    for (const mailbox of this.mailboxes.values()) {
      this.discard(mailbox, "stream_replaced", out);
      mailbox.committed = 0n;
      mailbox.head = 0n;
      mailbox.floor = 0n;
      mailbox.read = undefined;
      mailbox.retry = undefined;
      mailbox.answeredFrom = undefined;
      mailbox.through = 0n;
      mailbox.owed = true;
    }
    this.settle(out);
    return out;
  }

  private byRequest(request: string): Mailbox | undefined {
    for (const mailbox of this.mailboxes.values()) {
      if (mailbox.read?.request.request === request) return mailbox;
    }
    return undefined;
  }

  /**
   * Ends the page in flight. A page is whole when frames of as many sequences as its answer's
   * `frames` arrived in its chain: its frames go to the chain with the answer's gaps among them,
   * in stored order, and its end, at its `last_seq`, after them; and a page with `frames` 0 whose
   * `last_seq` is not above its requested position ends the owed read, unless a frame above that
   * position was discarded, which a later page brings. Otherwise nothing of the
   * page is released, and its frames are forgotten for the next page to bring again.
   */
  private endRead(mailbox: Mailbox, answer: RoleCatchupAnswer | undefined): void {
    const read = mailbox.read as NonNullable<Mailbox["read"]>;
    const arrived = new Set(read.frames.map((item) => item.accepted.frame.sequence)).size;
    if (answer !== undefined && answer.outcome !== "unavailable" && arrived === answer.frames) {
      const { position } = read.request;
      if (answer.frames === 0 && answer.last_seq <= position && position >= mailbox.through) {
        mailbox.owed = false;
      }
      mailbox.chain.push(...read.frames);
      for (const gap of answer.gaps) {
        // A scalar gap goes before the first frame at or above the message it covers, a retention
        // descriptor before the first frame above its `from`.
        const above =
          gap.form === "range" ? (gap.from as bigint) : (gap.covered_seq as bigint) - 1n;
        const at = mailbox.chain.findIndex(
          (item) => item.type === "frame" && item.accepted.frame.sequence > above
        );
        const place = at < 0 ? mailbox.chain.length : at;
        mailbox.chain.splice(place, 0, this.answerGap(mailbox, answer.mailbox_stream_id, gap));
      }
      mailbox.chain.push({ type: "end", passes: answer.last_seq });
    } else {
      for (const item of read.frames) this.owe(mailbox, item);
    }
    mailbox.answeredFrom = read.request.position;
    mailbox.read = undefined;
  }

  /** The page of `mailbox` from its head, now in flight. */
  private askRead(mailbox: Mailbox, delayed: boolean): RoleDecision {
    const { project, role } = mailbox.hold;
    const request: RoleCatchupRequest = {
      request: this.newRequestId(),
      project,
      role,
      position: mailbox.head,
      max_frames: this.page.frames,
      max_bytes: this.page.bytes,
    };
    mailbox.read = { request, head: request.position, frames: [] };
    this.lastRead = mailbox.subject;
    return { type: "read", request, delayed };
  }

  private drop(reason: RoleDropReason): RoleDecision {
    this.drops[reason] += 1;
    return { type: "drop", reason };
  }

  private forget(item: FrameItem): void {
    this.frames -= 1;
    this.bytes -= item.bytes;
    if (item.accepted.frame.kind !== "catchup") {
      this.liveFrames -= 1;
      this.liveBytes -= item.bytes;
    }
  }

  /** Forgets `item`, a frame of `mailbox` that stays stored: the mailbox is read on past it. */
  private owe(mailbox: Mailbox, item: FrameItem): void {
    this.forget(item);
    mailbox.through = maxOf(mailbox.through, item.accepted.frame.sequence);
  }

  /** Forgets the frames of the chain and of the page in flight, for a later page to bring. */
  private forgetPage(mailbox: Mailbox): void {
    for (const item of [...mailbox.chain, ...(mailbox.read?.frames ?? [])]) {
      if (item.type === "frame") this.owe(mailbox, item);
    }
    mailbox.chain = [];
    mailbox.read?.frames.splice(0);
  }

  /** Drops every frame `mailbox` holds for `reason`. */
  private discard(mailbox: Mailbox, reason: RoleDropReason, out: RoleDecision[]): void {
    for (const item of [...mailbox.waiting, ...mailbox.chain, ...(mailbox.read?.frames ?? [])]) {
      if (item.type !== "frame") continue;
      this.forget(item);
      out.push(this.drop(reason));
    }
    mailbox.waiting = [];
    mailbox.chain = [];
    mailbox.read?.frames.splice(0);
  }

  private letGo(mailbox: Mailbox, out: RoleDecision[]): void {
    this.mailboxes.delete(mailbox.subject);
    this.discard(mailbox, "released", out);
  }

  /** The live buffer is full: every frame is discarded, and each mailbox that held one is read
   *  again from its head, in place of any page in flight. */
  private overflow(out: RoleDecision[]): void {
    for (const mailbox of this.mailboxes.values()) {
      const held = [...mailbox.waiting, ...mailbox.chain, ...(mailbox.read?.frames ?? [])];
      if (held.length === 0) continue;
      for (const item of held) {
        if (item.type === "frame") {
          mailbox.through = maxOf(mailbox.through, item.accepted.frame.sequence);
        }
      }
      this.discard(mailbox, "buffer_full", out);
      mailbox.read = undefined;
      mailbox.answeredFrom = undefined;
    }
  }

  /** The mailbox whose page is in flight, if any. */
  private inFlight(): Mailbox | undefined {
    for (const mailbox of this.mailboxes.values()) {
      if (mailbox.read !== undefined) return mailbox;
    }
    return undefined;
  }

  /**
   * Keeps the bounds once the frames held changed: while a page is in flight, the latest live
   * frames past the reserve are discarded; a full live buffer is discarded; and with no page in
   * flight, the next mailbox that waits, in turn after the one read last, is read (`wants`).
   */
  private settle(out: RoleDecision[]): void {
    this.keepReserve(out);
    if (this.frames > this.bound.frames || this.bytes > this.bound.bytes) this.overflow(out);
    if (this.paused || this.inFlight() !== undefined) return;
    const mailboxes = [...this.mailboxes.values()];
    for (const mailbox of mailboxes) {
      // A mailbox with nothing to read has no page to ask again: its next read is a new one, and
      // waits no interval for the page that ended its last.
      if (!this.wants(mailbox)) mailbox.answeredFrom = undefined;
    }
    const after = mailboxes.findIndex((mailbox) => mailbox.subject === this.lastRead);
    for (let turn = 1; turn <= mailboxes.length; turn++) {
      const mailbox = mailboxes[(after + turn) % mailboxes.length] as Mailbox;
      if (!this.wants(mailbox)) continue;
      out.push(this.askRead(mailbox, mailbox.answeredFrom === mailbox.head));
      this.keepReserve(out);
      return;
    }
  }

  /** Whether `mailbox` is to be read: no handover holds it back, and its hold's read is owed, a
   *  live frame waits, or its head is below a frame it discarded. */
  private wants(mailbox: Mailbox): boolean {
    return (
      !this.heldBack.has(mailbox.subject) &&
      mailbox.retry === undefined &&
      (mailbox.owed || mailbox.waiting.length > 0 || mailbox.head < mailbox.through)
    );
  }

  /** While a page is in flight, discards the latest live frames until the live ones fit the
   *  reserve. Each stays stored, so its mailbox is read on past it, and no page restarts. */
  private keepReserve(out: RoleDecision[]): void {
    if (this.inFlight() === undefined) return;
    const { reserve } = this.page;
    while (this.liveFrames > reserve.frames || this.liveBytes > reserve.bytes) {
      let latest: Mailbox | undefined;
      for (const mailbox of this.mailboxes.values()) {
        const last = mailbox.waiting.at(-1);
        if (last === undefined) continue;
        if (latest === undefined || last.arrival > (latest.waiting.at(-1) as FrameItem).arrival) {
          latest = mailbox;
        }
      }
      if (latest === undefined) return;
      this.owe(latest, latest.waiting.pop() as FrameItem);
      out.push(this.drop("reserve_full"));
    }
  }

  /** The answer's gap `gap` under the contracts' gap identity of the mailbox and the identity the
   *  answer read. */
  private answerGap(mailbox: Mailbox, mailboxStreamId: string, gap: FrameGap): AnswerGap {
    const { subject } = mailbox;
    const place = {
      session: this.session,
      mailbox: "role" as const,
      subject,
      mailboxStreamId,
      kind: gap.kind as RoleGapKind,
      reload: [],
    };
    if (gap.form === "range") {
      const from = gap.from as bigint;
      const through = gap.through as bigint;
      const digest = gapRangeDigest(subject, mailboxStreamId, from, through);
      return {
        type: "gap",
        report: { ...place, identity: { form: "range", digest, from, through }, recordKey: digest },
        passes: through,
      };
    }
    const coveredSeq = gap.covered_seq as bigint;
    const digest = gapDigest(subject, mailboxStreamId, coveredSeq);
    return {
      type: "gap",
      report: { ...place, identity: { form: "scalar", digest, coveredSeq }, recordKey: digest },
      passes: coveredSeq,
    };
  }

  /** Decides every item of `mailbox` it can, the answered page's in stored order and the live
   *  frames in any, again while a decision lets another go. A page frame it cannot decide is
   *  forgotten with the rest of the page, for the next page to bring again. */
  private drain(mailbox: Mailbox, out: RoleDecision[]): void {
    if (this.paused || this.heldBack.has(mailbox.subject)) return;
    for (let progressed = true; progressed; ) {
      progressed = false;
      for (let item = mailbox.chain[0]; item !== undefined; item = mailbox.chain[0]) {
        if (item.type === "gap") {
          mailbox.head = maxOf(mailbox.head, item.passes);
          out.push({ type: "gap", report: item.report });
        } else if (item.type === "end") {
          mailbox.head = maxOf(mailbox.head, item.passes);
        } else if (this.step(mailbox, item.accepted, out)) {
          this.forget(item);
        } else {
          break;
        }
        mailbox.chain.shift();
        progressed = true;
      }
      const kept: FrameItem[] = [];
      for (const item of mailbox.waiting) {
        if (this.step(mailbox, item.accepted, out)) {
          this.forget(item);
          progressed = true;
        } else {
          kept.push(item);
        }
      }
      mailbox.waiting = kept;
    }
    for (const item of mailbox.chain) if (item.type === "frame") this.owe(mailbox, item);
    mailbox.chain = [];
  }

  /** Decides one role frame by the mailbox's head and floor: true when it was handed on or
   *  dropped, false when it waits. */
  private step(mailbox: Mailbox, accepted: AcceptedFrame, out: RoleDecision[]): boolean {
    const { frame } = accepted;
    const { head } = mailbox;
    // The contracts' decoder takes no role mailbox item without its stored predecessor.
    const predecessor = frame.role_predecessor as bigint;
    if (isAcceptedGap(accepted)) {
      const { gap } = accepted.frame.item;
      const range = gap.form === "range";
      const evidencePassed = range
        ? (gap.from as bigint) <= head
        : (gap.covered_seq as bigint) <= head;
      if (predecessor > head && !evidencePassed) return false;
      // A recorded descriptor passes its whole interval, and with it a predecessor inside it.
      let next = range ? maxOf(head, gap.through as bigint) : head;
      if (predecessor <= next) next = maxOf(next, frame.sequence);
      mailbox.head = next;
      out.push({ type: "gap", report: roleFrameGapReport(accepted) });
      return true;
    }
    if (!isAcceptedCopy(accepted)) {
      throw new TypeError("a role mailbox item is a copy or a gap marker");
    }
    if (frame.sequence <= head) {
      out.push(this.drop("repeat"));
      return true;
    }
    if (predecessor > head || frame.sequence <= mailbox.floor) return false;
    mailbox.head = frame.sequence;
    out.push({ type: "deliver", copy: accepted, hold: mailbox.hold });
    return true;
  }
}
