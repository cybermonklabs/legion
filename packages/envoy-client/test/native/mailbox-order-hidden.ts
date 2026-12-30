import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { Control } from "./mailbox-order-broken";
import { type Event, READ } from "./mailbox-order-events";
import { MailboxLibrary, type Offer, type Page } from "./mailbox-order-library";
import { SESSION } from "./mailbox-order-service";
import type { Statement } from "./mailbox-order-statements";

interface PlaceControl extends Control {
  readonly name: string;
  readonly statement: Statement;
}

interface Run {
  readonly name: string;
  readonly order: readonly Event[];
}

type Pick = (copies: readonly SessionPlace[], end: SessionPlace) => SessionPlace | undefined;

class Omitter extends MailboxLibrary {
  override offers(...args: Parameters<MailboxLibrary["offers"]>): Offer | undefined {
    const offer = super.offers(...args);
    return offer && { ...offer, isOwed: true, receipt: { ...offer.receipt, spot: undefined } };
  }
}

function stands(on: Pick): () => MailboxLibrary {
  const library = class extends MailboxLibrary {
    #copies: readonly SessionPlace[] = [];
    #end?: SessionPlace;

    override page(...args: Parameters<MailboxLibrary["page"]>): Page {
      const { copies, through } = args[1];
      if (this.#copies.length === 0) this.#copies = copies;
      this.#end = through.get(SESSION);
      return super.page(...args);
    }

    override offers(...args: Parameters<MailboxLibrary["offers"]>): Offer | undefined {
      const offer = super.offers(...args);
      const spot = this.#end && on(this.#copies, this.#end);
      if (offer === undefined || spot === undefined) return offer;
      return { receipt: { ...offer.receipt, spot }, isOwed: true, isSafe: true };
    }
  };
  return () => new library();
}

const TWO: readonly Event[] = ["a message is stored", "a message is stored", ...READ];
const HANDLED_THEN_HIDDEN: readonly Event[] = [
  ...TWO,
  "the connection breaks",
  "the host handles the first",
  "a copy is hidden",
  ...READ,
];

export const HIDDEN_PLACE_CONTROLS: readonly PlaceControl[] = [
  {
    name: "a place on a hidden copy whose refusal has no answer",
    statement: "passed",
    library: stands(([first]) => first),
    order: [
      ...TWO,
      "the host can never take the first",
      "the connection breaks",
      "a copy is hidden",
      ...READ,
      "the refusal goes out",
      "the receipt is asked",
    ],
  },
  {
    name: "a place on a hidden copy with the log number of the page",
    statement: "passed",
    library: stands(([first], { log_seq }) => first && { ...first, log_seq }),
    order: [...HANDLED_THEN_HIDDEN, "the receipt is asked"],
  },
  {
    name: "a place on a hidden copy with an unfinished one below it",
    statement: "passed",
    library: stands(([, second]) => second),
    order: [
      ...TWO,
      "the connection breaks",
      "the host handles the last",
      "a copy is hidden",
      "a copy is hidden",
      "a hidden copy comes to light",
      ...READ,
      "the receipt is asked",
    ],
  },
  {
    name: "a place that stays on a hidden copy once all behind it is finished",
    statement: "told",
    library: stands(([first]) => first),
    order: [...HANDLED_THEN_HIDDEN, "the host handles the first", "the receipt is asked"],
  },
  {
    name: "a place that is left out though the page began at a place that the library named",
    statement: "told",
    library: () => new Omitter(),
    order: [
      "a message is stored",
      ...READ,
      "the host handles the first",
      "a message is stored",
      "a heartbeat is answered",
      ...READ,
      "the receipt is asked",
    ],
  },
];

export const HIDDEN_PLACE_RUNS: readonly Run[] = [
  {
    name: "rule 4: a handled copy that the page no longer shows may give the place",
    order: [...HANDLED_THEN_HIDDEN, "the receipt is asked"],
  },
  {
    name: "rule 4: a refused copy that the page no longer shows may give the place",
    order: [
      ...TWO,
      "the host can never take the first",
      "the refusal goes out",
      "the refusal is answered",
      "the connection breaks",
      "a copy is hidden",
      ...READ,
      "the receipt is asked",
    ],
  },
  {
    name: "rule 4: a hidden copy that was handled may give the place after a way back",
    order: [
      "a message is stored",
      "the mailboxes are restored",
      "a message is stored",
      ...READ,
      "a live copy arrives",
      "the host handles the first",
      "a message is stored",
      "a copy is hidden",
      ...READ,
      "the receipt is asked",
    ],
  },
];
