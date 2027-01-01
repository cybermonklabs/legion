import type {
  SessionGapId,
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailPage,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  cut,
  endWait,
  giveUpRead,
  handled,
  hasPassed,
  hearReach,
  isComplete,
  isNext,
  isPlaceNew,
  isReadHeard,
  isSafe,
  newMailbox,
  otherMailbox,
  outdateReads,
  pageShown,
  place,
  type ReadCall,
  type ReceiptCall,
  readSent,
  reread,
  saveGap,
  sendPlace,
  shownAt,
  standingPlace,
  takePage,
} from "../../src/native/mailbox";
import { NO_OTHERS, readOfAll } from "../../src/native/other-mailboxes";
import type { Held, Refusals } from "./mailbox-order-host";
import type { Threshold } from "./mailbox-order-list";
import { isNewer, type Receipt, SESSION } from "./mailbox-order-service";
import type { Gate, ReadGate } from "./mailbox-order-statements";

export type Demand = ReadCall;

export interface Page {
  readonly isTaken: boolean;
  readonly copies: readonly SessionMailCopy[];
  readonly gaps: readonly SessionMailPageGap[];
}

export interface Offer {
  readonly receipt: Receipt;
  readonly isOwed: boolean;
  readonly isSafe: boolean;
}

export class MailboxLibrary {
  #state = newMailbox(SESSION);
  readonly #receipts = new Map<Receipt, ReceiptCall>();
  readonly #pagesAt: number[] = [];

  get store(): string | undefined {
    return this.#state.store;
  }

  get savedGaps(): readonly SessionGapId[] {
    return this.#state.savedGaps;
  }

  shown(id: string): SessionPlace | undefined {
    return shownAt(this.#state, id);
  }

  hasPassed(id: string): boolean {
    return hasPassed(this.#state, id);
  }

  isComplete(id: string): boolean {
    return isComplete(this.#state, id);
  }

  live(
    live: SessionLiveCopy,
    gate: Gate & { readonly firstList: Threshold | undefined; readonly isKnown: boolean }
  ): string {
    const next = isNext(this.#state, live, gate);
    this.#state = next.state;
    return next.kind;
  }

  asks(gate: ReadGate): Demand | undefined {
    const demand = readOfAll({ mailbox: this.#state, others: NO_OTHERS }, gate);
    if (demand !== undefined) this.#state = readSent(this.#state, demand, gate.now);
    return demand;
  }

  givesUp(demand: Demand): void {
    this.#state = giveUpRead(this.#state, demand);
  }

  page(demand: Demand, answer: SessionMailPage, keep: ReadonlySet<string>, now: number): Page {
    if (isReadHeard(this.#state, demand, now))
      for (const [receipt, call] of this.#receipts)
        this.#receipts.set(receipt, pageShown(this.#state, call, demand, answer));
    const { pages } = this.#state;
    const next = takePage(this.#state, demand, answer, keep, now, () => 0.5);
    this.#state = next.state;
    if (next.state.pages > pages) this.#pagesAt.push(now);
    const gaps = next.gaps.filter((gap) => !keep.has(gap.gap_id));
    return { isTaken: next.kind === "page", copies: next.copies, gaps };
  }

  finishes(id: string, isByHost: boolean): void {
    this.#state = complete(this.#state, id, isByHost);
  }

  saves(gap: SessionMailPageGap): void {
    this.#state = saveGap(this.#state, gap);
  }

  offers(
    told: Receipt["handled"],
    log: string,
    held: readonly Held[],
    refusals: Refusals
  ): Offer | undefined {
    const { store, reading, savedGaps: gaps } = this.#state;
    if (store === undefined || reading === "none") return undefined;
    const last = handled(this.#state, log);
    const fresh = last !== null && isNewer(last, told, log) ? last : null;
    const spot = standingPlace(this.#state);
    const row = held.map(({ store: at, copy }) => ({ id: copy.message_id, store: at, spot: copy }));
    const isPlaceOwed = place(this.#state) !== undefined || isPlaceNew(this.#state);
    return {
      receipt: { store, handled: fresh, gaps, ...(spot === undefined ? {} : { spot }) },
      isOwed: isPlaceOwed || fresh !== null || gaps.length > 0,
      isSafe: isSafe(this.#state, row, refusals, spot),
    };
  }

  sends(receipt: Receipt): void {
    this.#receipts.set(receipt, { mailbox_id: receipt.store, gaps: receipt.gaps });
    this.#state = sendPlace(this.#state, receipt.spot);
  }

  answers(receipt: Receipt, answer: SessionPlace, now: number): void {
    const call = this.#receipts.get(receipt);
    if (call === undefined) throw new Error("an answer to a receipt that is not out");
    this.#receipts.delete(receipt);
    this.#state = acknowledge(this.#state, call, answer, now);
  }

  heard(store: string, reach: bigint): void {
    this.#state = hearReach(this.#state, store, reach);
  }

  cuts(): void {
    this.#state = cut(this.#state);
    this.#receipts.clear();
  }

  readsAnew(): void {
    this.#state = reread(this.#state);
  }

  recovers(): void {
    this.#state = outdateReads(this.#state);
  }

  moves(store: string, sentAt: number): void {
    const pages = this.#pagesAt.filter((at) => at < sentAt).length;
    this.#state = otherMailbox(endWait(this.#state, store, pages), store);
  }
}
