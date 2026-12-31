import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { NamedControl } from "./mailbox-order-broken";
import { type Event, READ, RECEIPT, type Run } from "./mailbox-order-events";
import { MailboxLibrary, type Offer, type Page } from "./mailbox-order-library";
import type { Receipt } from "./mailbox-order-service";

type Method<Name extends "answers" | "offers" | "page"> = Parameters<MailboxLibrary[Name]>;

/** It keeps the first place that a page has shown, and names it where the library has none left. */
export class LowerNamer extends MailboxLibrary {
  #first?: SessionPlace;
  #answered = 0n;

  override answers(receipt: Receipt, answer: SessionPlace, now: number): void {
    this.#answered = answer.seq;
    super.answers(receipt, answer, now);
  }

  override page(...args: Method<"page">): Page {
    this.#first ??= args[1].copies[0];
    return super.page(...args);
  }

  override offers(...args: Method<"offers">): Offer | undefined {
    const offer = super.offers(...args);
    const spot = this.#first;
    if (offer === undefined || offer.receipt.spot !== undefined) return offer;
    if (spot === undefined || spot.seq <= this.#answered) return offer;
    return { receipt: { ...offer.receipt, spot }, isOwed: true, isSafe: true };
  }
}

class Quitter extends MailboxLibrary {
  #isLower = false;

  override answers(receipt: Receipt, answer: SessionPlace, now: number): void {
    this.#isLower ||= answer.seq < (receipt.spot?.seq ?? 0n);
    super.answers(receipt, answer, now);
  }

  override offers(...args: Method<"offers">): Offer | undefined {
    return this.#isLower ? undefined : super.offers(...args);
  }
}

export const LOWER: readonly Event[] = [
  "a message is stored",
  "a message is stored",
  "a message is stored",
  "a copy is hidden",
  "a copy is hidden",
  "a hidden copy comes to light",
  ...READ,
  "the host handles the first",
  "the host handles the first",
  ...RECEIPT,
  "a live copy arrives",
  "a message is stored",
  "a heartbeat is answered",
  ...READ,
  "the host handles the first",
  "the receipt is asked",
  "the records are restored",
  "the receipt reaches a service that holds the place back",
  "the receipt is answered",
  "a live copy arrives",
];

export const LOWER_RUNS: readonly Run[] = [
  {
    name: "rule 4: a lower place that no page shows any more waits for the page of the read that is owed",
    order: LOWER,
  },
];

export const LOWER_CONTROLS: readonly NamedControl[] = [
  {
    name: "a receipt that does not go out again after that page either",
    statement: "again",
    library: () => new Quitter(),
    order: [
      ...LOWER,
      ...READ,
      "the host handles the first",
      "the host handles the first",
      "the receipt is asked",
    ],
  },
];
