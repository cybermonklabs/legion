import type {
  SessionLiveCopy,
  SessionMailCopy,
  SessionMailGap,
  SessionMailPage,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import {
  acknowledge,
  complete,
  cut,
  giveUpRead,
  handled,
  hearReach,
  isComplete,
  isNext,
  isPlaceNew,
  isSafe,
  newMailbox,
  otherMailbox,
  outdateReads,
  pageShown,
  place,
  type ReadCall,
  type ReceiptCall,
  readSent,
  readWanted,
  reread,
  saveGap,
  sendPlace,
  standingPlace,
  takePage,
} from "../../src/native/mailbox";
import type { Held, Refusals } from "./mailbox-order-host";
import type { Threshold } from "./mailbox-order-list";
import { gapName, isNewer, type Receipt, SESSION } from "./mailbox-order-service";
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

  get store(): string | undefined {
    return this.#state.store;
  }

  get savedGaps(): readonly SessionMailGap[] {
    return this.#state.savedGaps;
  }

  shown(id: string): SessionPlace | undefined {
    return this.#state.passed.filter((one) => one.message_id === id).at(-1);
  }

  isComplete(id: string): boolean {
    return isComplete(this.#state, id);
  }

  live(
    live: SessionLiveCopy,
    gate: Gate & { readonly firstList: Threshold | undefined; readonly isKnown: boolean }
  ): string {
    const next = isNext(this.#state, live, { ...gate, isOwn: true });
    this.#state = next.state;
    return next.kind;
  }

  asks(gate: ReadGate): Demand | undefined {
    const until = this.#state.otherStores === undefined ? gate.until : 0;
    const demand = readWanted(this.#state, { ...gate, until });
    if (demand !== undefined) this.#state = readSent(this.#state, demand, gate.now);
    return demand;
  }

  givesUp(demand: Demand): void {
    this.#state = giveUpRead(this.#state, demand);
  }

  page(demand: Demand, answer: SessionMailPage, keep: ReadonlySet<string>, now: number): Page {
    for (const [receipt, call] of this.#receipts)
      this.#receipts.set(receipt, pageShown(call, demand, answer, SESSION));
    const next = takePage(this.#state, demand, answer, keep, now, () => 0.5);
    this.#state = next.state;
    const gaps = next.gaps.filter((gap) => !keep.has(gapName(gap)));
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
    const row = held.map(({ store: at, copy }) => ({ store: at, spot: copy }));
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

  moves(store: string): void {
    this.#state = otherMailbox(this.#state, store);
  }
}
