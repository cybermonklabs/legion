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
  confirmIn,
  cut,
  handled,
  isComplete,
  isNext,
  isPlaceNew,
  isSafe,
  newMailbox,
  otherMailbox,
  outdateReads,
  place,
  readWanted,
  reread,
  saveGap,
  sendPlace,
  standingPlace,
  takePage,
} from "../../src/native/mailbox";
import type { Held, Refusals } from "./mailbox-order-host";
import type { Threshold } from "./mailbox-order-list";
import { isNewer, type Receipt, SESSION } from "./mailbox-order-service";
import type { Gate, ReadDemand, ReadGate } from "./mailbox-order-statements";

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

  asks(gate: ReadGate): ReadDemand | undefined {
    return readWanted(this.#state, gate);
  }

  page(
    demand: ReadDemand,
    answer: SessionMailPage,
    keep: ReadonlySet<string>,
    now: number,
    isReadOpen: boolean
  ): Page {
    const next = takePage(this.#state, demand, answer, keep, now, () => 0.5, isReadOpen);
    this.#state = next.state;
    return { isTaken: next.kind === "page", copies: next.copies, gaps: next.gaps };
  }

  confirms(demand: ReadDemand, gaps: readonly SessionMailGap[]): ReadDemand {
    return confirmIn(demand, gaps);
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
    const { store, savedGaps: gaps } = this.#state;
    if (store === undefined) return undefined;
    const last = handled(this.#state);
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

  sends({ spot }: Receipt): void {
    this.#state = sendPlace(this.#state, spot);
  }

  answers({ gaps, store }: Receipt, answer: SessionPlace, isReadOpen: boolean): void {
    this.#state = acknowledge(this.#state, answer, gaps, isReadOpen, store);
  }

  heard(reach: bigint): void {
    if (reach > this.#state.reach && reach > this.#state.number.seq)
      this.#state = { ...this.#state, reach };
  }

  cuts(): void {
    this.#state = cut(this.#state);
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
