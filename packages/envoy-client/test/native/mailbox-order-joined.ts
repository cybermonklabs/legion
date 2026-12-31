import type { SessionMailPageGap } from "@legion/contracts/envoy-native";
import type { NamedControl } from "./mailbox-order-broken";
import { type Event, READ, RECEIPT, type Run } from "./mailbox-order-events";
import { MailboxLibrary, type Offer } from "./mailbox-order-library";

type Given<Name extends "answers" | "offers" | "saves"> = Parameters<MailboxLibrary[Name]>;

abstract class Ender extends MailboxLibrary {
  readonly #ended = new Set<string>();

  protected ends(gaps: readonly string[]): void {
    for (const gap of gaps) this.#ended.add(gap);
  }

  override offers(...args: Given<"offers">): Offer | undefined {
    const offer = super.offers(...args);
    if (offer === undefined) return undefined;
    const gaps = offer.receipt.gaps.filter(({ gap_id }) => !this.#ended.has(gap_id));
    return { ...offer, receipt: { ...offer.receipt, gaps } };
  }
}

class AnswerEnder extends Ender {
  override answers(...args: Given<"answers">): void {
    super.answers(...args);
    if (args[0].gaps.length > 0) this.ends(this.savedGaps.map(({ gap_id }) => gap_id));
  }
}

class SaveEnder extends Ender {
  #hasSaved = false;

  override saves(gap: SessionMailPageGap): void {
    if (this.#hasSaved) this.ends([gap.gap_id]);
    this.#hasSaved = true;
    super.saves(gap);
  }
}

const SAVED: readonly Event[] = ["fan-out stores a gap", ...READ, "the host handles the first"];
const NEXT: readonly Event[] = [
  "a message is stored",
  "a heartbeat is answered",
  ...READ,
  "the host handles the first",
];
const JOINED: readonly Event[] = [
  ...SAVED,
  "the receipt is asked",
  "a further loss joins the gaps",
  ...NEXT,
  "the receipt reaches the service",
  "the receipt is answered",
];

export const JOINED_CONTROLS: readonly NamedControl[] = [
  {
    name: "the receipt of a gap that ends the joined gap after it",
    statement: "gap",
    library: () => new AnswerEnder(),
    order: [...JOINED, "the receipt is asked"],
  },
  {
    name: "a joined gap that counts as saved and told with the one before",
    statement: "gap",
    library: () => new SaveEnder(),
    order: [...SAVED, "a further loss joins the gaps", ...NEXT, "the receipt is asked"],
  },
];

export const JOINED_RUNS: readonly Run[] = [
  {
    name: "GP5: a joined gap gets its own notice and its own receipt",
    order: [...JOINED, ...RECEIPT],
  },
];
