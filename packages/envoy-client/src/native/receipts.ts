import {
  decodeRoleLeaseRead,
  decodeRoleReceiptAnswer,
  encodeRoleLeaseReadRequest,
  encodeRoleReceiptRequest,
  type RoleLeaseRead,
  type RoleLeaseReadRequest,
  type RoleReceiptAnswer,
  type RoleReceiptRequest,
  type RoleReceiptRequestRefusal,
  roleMailboxSubject,
  roleSessionSubject,
} from "@legion/contracts/envoy-native";
import { NATIVE_TIMER_MAX_MS, type NativeClock, type NativePeriods } from "./clock";
import { zeroCounts } from "./counts";
import type { ContextInbox, InboxOutcome } from "./inbox";
import { olderPair, type RoleEpochPair, type RoleHold, samePair } from "./roles";
import { wireText } from "./wire-text";

/**
 * The role receipts of one context: for each role mailbox it holds, a queue of receipts in the
 * order the session handed the mailbox's copies on, sent one at a time under the hold's epoch pair.
 *
 * A receipt is the contracts' role receipt request (`encodeRoleReceiptRequest`): a handled receipt
 * once the host answered for the copy, or a refusal receipt for a copy the library refused (an
 * agent-input refusal from a role mailbox), which goes to the role service rather than to
 * catch-up's dead letters because only the role service moves a role mailbox's position. Either
 * kind takes its place in the queue and stays pending until a commit answer completes it.
 *
 * The answer is read by the contracts' `decodeRoleReceiptAnswer`. A success, a new commit or a
 * receipt at the current holder and pair for a message at or below the position, with any
 * position at or above the receipt, completes it and releases the next. A retry keeps it pending,
 * and the same receipt is sent again after its `Retry-After`. A timeout (`requestTimeoutMs` on the
 * injected clock) on a connection that stays up, and a reconnect, leave the result unknown: the
 * receipt neither completes nor releases the next, and the role's lease is read
 * (`decodeRoleLeaseRead`). While the lease names this session at the receipt's pair, the same
 * receipt is sent again, and again after each further timeout; a lease read that times out starts
 * the recovery again. A refusal for an old holder or pair, a lease naming another holder or pair,
 * a vacant lease or no lease ends the receipt and every receipt queued behind it at that pair:
 * nothing is marked handled and no position moves, and a receipt of that pair the session hands on
 * later ends as well. A hold at a newer pair inherits no queued receipt, and one that a later
 * context of the session takes ends the queue here too (`heldLater`). Each step of a receipt
 * carries a turn, and an outcome of an earlier turn, a late answer for an ended receipt among
 * them, changes nothing.
 *
 * A change of scope's old context stops every queue but those of the mailboxes it hands over to
 * its new context, which go on until each holds no receipt, every one durable or ended
 * (`settled`), and only then is the mailbox handed over.
 *
 * Both requests go on the context inbox to the role service's session endpoints, which the
 * contracts' `roleSessionSubject` builds: `envoy.roles.v1.receipt.session.<sid>.<ctx>` and
 * `envoy.roles.v1.read.session.<sid>.<ctx>`.
 */

/** The counts the receipts keep. */
export const ROLE_RECEIPT_COUNTERS = [
  // Receipts a success answer completed.
  "completed",
  // Retry answers, after each of which the same receipt was sent again.
  "retried",
  // Lease reads of a recovery.
  "lease_reads",
  // Receipts ended unsent or unanswered: their pair was refused or left, or the role let go.
  "ended",
] as const;
export type RoleReceiptCounter = (typeof ROLE_RECEIPT_COUNTERS)[number];

/** A role mailbox's queue as it stands: the receipt waiting on its answer, if any, then the ones
 *  queued behind it, each by the copy's sequence. */
export interface RoleReceiptQueueView {
  readonly pair: RoleEpochPair;
  readonly pending?: bigint;
  readonly queued: readonly bigint[];
  /** The pair was refused or the lease left it: every receipt of it ends. */
  readonly ended: boolean;
}

/** The role service's two session requests a receipt queue sends. */
export interface RoleServiceTransport {
  receipt(request: RoleReceiptRequest): Promise<InboxOutcome<RoleReceiptAnswer>>;
  leaseRead(request: RoleLeaseReadRequest): Promise<InboxOutcome<RoleLeaseRead>>;
}

/** The transport on `inbox`, to the context's role service endpoints (`roleSessionSubject`): each
 *  request waits `requestTimeoutMs` of the inbox's clock, and only an answer the contracts' decoder
 *  takes, a receipt's naming its sequence, is its answer. */
export function inboxRoleServiceTransport(
  inbox: ContextInbox,
  session: string,
  context: string,
  periods: NativePeriods
): RoleServiceTransport {
  const receiptSubject = roleSessionSubject("receipt", session, context);
  const readSubject = roleSessionSubject("read", session, context);
  return {
    receipt: (request) =>
      inbox.request<RoleReceiptAnswer>(
        receiptSubject,
        encodeRoleReceiptRequest(request),
        periods.requestTimeoutMs,
        (message) => {
          let answer: RoleReceiptAnswer | undefined;
          try {
            answer = decodeRoleReceiptAnswer(wireText(message.data));
          } catch {
            answer = undefined;
          }
          if (answer === undefined) return { drop: "undecodable_answer" };
          if (answer.receipt_seq !== request.receipt_seq) return { drop: "wrong_request_id" };
          return { value: answer };
        }
      ),
    leaseRead: (request) =>
      inbox.request<RoleLeaseRead>(
        readSubject,
        encodeRoleLeaseReadRequest(request),
        periods.requestTimeoutMs,
        (message) => {
          let read: RoleLeaseRead | undefined;
          try {
            read = decodeRoleLeaseRead(wireText(message.data));
          } catch {
            read = undefined;
          }
          return read === undefined ? { drop: "undecodable_answer" } : { value: read };
        }
      ),
  };
}

export interface RoleReceiptsOptions {
  /** The receiving session, which a lease must name for a receipt to be sent again. */
  readonly session: string;
  readonly transport: RoleServiceTransport;
  readonly clock: NativeClock;
  readonly periods: NativePeriods;
  /** A success answer's committed position for the receipt's mailbox, which the role adapter
   *  takes as committed progress. */
  readonly onCommitted: (hold: RoleHold, position: bigint) => void;
}

interface Receipt {
  readonly seq: bigint;
  readonly refusal?: RoleReceiptRequestRefusal;
}

interface Queue {
  readonly hold: RoleHold;
  /** The head is pending once sent; the rest wait behind it. */
  readonly receipts: Receipt[];
  /** What the head waits on: nothing, its answer, its retry interval, or a lease read. */
  step: "idle" | "answer" | "interval" | "lease";
  /** Names the head's current step; an outcome of an earlier one changes nothing. */
  turn: number;
  cancel: (() => void) | undefined;
  ended: boolean;
}

export class RoleReceipts {
  private readonly session: string;
  private readonly transport: RoleServiceTransport;
  private readonly clock: NativeClock;
  private readonly periods: NativePeriods;
  private readonly onCommitted: (hold: RoleHold, position: bigint) => void;
  private readonly queues = new Map<string, Queue>();
  private readonly counts: Record<RoleReceiptCounter, number>;
  private closed = false;
  /** Each wait for a mailbox's queue, or for every queue, to settle (`settled`). */
  private waits: { readonly mailbox: string | undefined; readonly resolve: () => void }[] = [];

  constructor(options: RoleReceiptsOptions) {
    this.session = options.session;
    this.transport = options.transport;
    this.clock = options.clock;
    this.periods = options.periods;
    this.onCommitted = options.onCommitted;
    this.counts = zeroCounts(ROLE_RECEIPT_COUNTERS);
  }

  counters(): Readonly<Record<RoleReceiptCounter, number>> {
    return { ...this.counts };
  }

  /** The queue of `project`'s mailbox of `role`, if the context holds the role. */
  queue(project: string, role: string): RoleReceiptQueueView | undefined {
    const queue = this.queues.get(roleMailboxSubject(project, role));
    if (queue === undefined) return undefined;
    const [head, ...rest] = queue.receipts;
    const pending = queue.step === "idle" ? undefined : head?.seq;
    return {
      pair: queue.hold.pair,
      ...(pending === undefined ? {} : { pending }),
      queued: (pending === undefined ? queue.receipts : rest).map((receipt) => receipt.seq),
      ended: queue.ended,
    };
  }

  /** The context holds `hold`'s role: a hold at another pair than the queue's ends the queue, and
   *  the new pair starts with none. */
  hold(hold: RoleHold): void {
    const mailbox = roleMailboxSubject(hold.project, hold.role);
    const queue = this.queues.get(mailbox);
    if (queue !== undefined && samePair(queue.hold.pair, hold.pair)) return;
    if (queue !== undefined) this.end(queue);
    this.queues.set(mailbox, {
      hold,
      receipts: [],
      step: "idle",
      turn: 0,
      cancel: undefined,
      ended: false,
    });
  }

  /** A later context of the session holds `role` at `pair`: each queue of the role at an older pair
   *  ends, as this context's own hold at a newer one ends it. */
  heldLater(role: string, pair: RoleEpochPair): void {
    for (const queue of this.queues.values()) {
      if (queue.hold.role === role && olderPair(queue.hold.pair, pair)) this.end(queue);
    }
  }

  /** The context let the role go: its queue ends. */
  release(project: string, role: string): void {
    const mailbox = roleMailboxSubject(project, role);
    const queue = this.queues.get(mailbox);
    if (queue === undefined) return;
    this.end(queue);
    this.queues.delete(mailbox);
  }

  /** Queues the receipt of the copy at `seq` of `hold`'s mailbox, a refusal receipt when
   *  `refusal` is given, behind every receipt queued before it. */
  enqueue(hold: RoleHold, seq: bigint, refusal?: RoleReceiptRequestRefusal): void {
    const queue = this.queues.get(roleMailboxSubject(hold.project, hold.role));
    if (queue === undefined || queue.ended || !samePair(queue.hold.pair, hold.pair)) {
      this.counts.ended += 1;
      return;
    }
    queue.receipts.push(refusal === undefined ? { seq } : { seq, refusal });
    if (queue.step === "idle") this.send(queue);
  }

  /** The connection is back: each receipt whose answer or lease read was outstanding has an
   *  unknown result, and its recovery starts. */
  reconnected(): void {
    for (const queue of this.queues.values()) {
      if (queue.step === "answer" || queue.step === "lease") this.recover(queue);
    }
  }

  /** Whether the queue of role mailbox `mailbox` holds a receipt that is neither durable nor
   *  ended. */
  owes(mailbox: string): boolean {
    const queue = this.queues.get(mailbox);
    return queue !== undefined && !queue.ended && queue.receipts.length > 0;
  }

  /** Resolves once the queue of role mailbox `mailbox`, or every queue where none is given, holds
   *  no receipt, each one durable or ended. */
  settled(mailbox?: string): Promise<void> {
    const { promise, resolve } = Promise.withResolvers<void>();
    this.waits.push({ mailbox, resolve });
    this.wake();
    return promise;
  }

  /** Stops every queue; no outcome of one changes anything after this. */
  close(): void {
    this.closed = true;
    for (const queue of this.queues.values()) this.next(queue, "idle");
    this.queues.clear();
    this.wake();
  }

  /** Resolves each wait whose queues have settled. */
  private wake(): void {
    this.waits = this.waits.filter(({ mailbox, resolve }) => {
      const mailboxes = mailbox === undefined ? [...this.queues.keys()] : [mailbox];
      if (mailboxes.some((each) => this.owes(each))) return true;
      resolve();
      return false;
    });
  }

  /** Moves the head to `step` under a new turn, cancelling any interval armed for the last. */
  private next(queue: Queue, step: Queue["step"]): number {
    queue.cancel?.();
    queue.cancel = undefined;
    queue.step = step;
    queue.turn += 1;
    return queue.turn;
  }

  /** Sends the head receipt, or rests when there is none. */
  private send(queue: Queue): void {
    const head = queue.receipts[0];
    if (head === undefined || queue.ended || this.closed) {
      this.next(queue, "idle");
      return;
    }
    const turn = this.next(queue, "answer");
    const { project, role, pair } = queue.hold;
    const request: RoleReceiptRequest = {
      role,
      project,
      receipt_seq: head.seq,
      ...pair,
      ...(head.refusal === undefined ? {} : { refusal: head.refusal }),
    };
    void this.transport.receipt(request).then((outcome) => {
      if (queue.turn !== turn) return;
      switch (outcome.type) {
        case "answer":
          this.answered(queue, outcome.value);
          return;
        case "lost":
          this.recover(queue);
          return;
        case "no_responders":
          // Nothing took the receipt, so the same one goes again after the interval.
          this.after(queue, this.periods.unavailableRetryMs, () => this.send(queue));
          return;
        case "closed":
          return;
      }
    });
  }

  private answered(queue: Queue, answer: RoleReceiptAnswer): void {
    switch (answer.outcome) {
      case "success":
        this.counts.completed += 1;
        queue.receipts.shift();
        this.wake();
        this.onCommitted(queue.hold, answer.position);
        this.send(queue);
        return;
      case "retry":
        this.counts.retried += 1;
        this.after(queue, answer.retry_after_ms, () => this.send(queue));
        return;
      case "refused":
        this.end(queue);
        return;
    }
  }

  /** Reads the role's lease and sends the head again while it names this session at the queue's
   *  pair; anything else ends the queue. */
  private recover(queue: Queue): void {
    const turn = this.next(queue, "lease");
    this.counts.lease_reads += 1;
    const { project, role, pair } = queue.hold;
    void this.transport.leaseRead({ role, project }).then((outcome) => {
      if (queue.turn !== turn) return;
      switch (outcome.type) {
        case "answer": {
          const read = outcome.value;
          const ours =
            read.result === "lease" &&
            read.holder !== null &&
            read.holder.session === this.session &&
            samePair(read, pair);
          if (ours) this.send(queue);
          else this.end(queue);
          return;
        }
        case "lost":
          this.recover(queue);
          return;
        case "no_responders":
          this.after(queue, this.periods.unavailableRetryMs, () => this.recover(queue));
          return;
        case "closed":
          return;
      }
    });
  }

  /** Runs `fire` after `ms` of the injected clock, unless the head moves on first; a wait past the
   *  longest timer is cut to it. */
  private after(queue: Queue, ms: number, fire: () => void): void {
    const turn = this.next(queue, "interval");
    queue.cancel = this.clock.setTimer(Math.min(ms, NATIVE_TIMER_MAX_MS), () => {
      if (queue.turn === turn) fire();
    });
  }

  /** Ends every receipt of the queue's pair, sent or queued: nothing is marked handled. */
  private end(queue: Queue): void {
    this.next(queue, "idle");
    this.counts.ended += queue.receipts.length;
    queue.receipts.length = 0;
    queue.ended = true;
    this.wake();
  }
}
