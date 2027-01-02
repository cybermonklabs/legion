import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { Control, NamedControl } from "./mailbox-order-broken";
import { type Event, READ, RECEIPT, type Run } from "./mailbox-order-events";
import { stands } from "./mailbox-order-hidden";
import { type Demand, MailboxLibrary, type Offer, type Page } from "./mailbox-order-library";
import { SESSION } from "./mailbox-order-service";
import type { ReadGate } from "./mailbox-order-statements";

type Method<Name extends "live" | "offers" | "page"> = Parameters<MailboxLibrary[Name]>;

class Sitter extends MailboxLibrary {
  protected end?: SessionPlace;

  override asks(gate: ReadGate): Demand | undefined {
    const demand = super.asks(gate);
    return this.end !== undefined && demand?.after.size === 0 ? undefined : demand;
  }

  override page(...args: Method<"page">): Page {
    const page = super.page(...args);
    if (page.isTaken) this.end = args[1].through.get(SESSION);
    return page;
  }

  override cuts(): void {
    super.cuts();
    this.end = undefined;
  }
}

class Believer extends Sitter {
  override offers(...args: Method<"offers">): Offer | undefined {
    const offer = super.offers(...args);
    if (offer === undefined || this.end === undefined) return offer;
    return { receipt: { ...offer.receipt, spot: this.end }, isOwed: true, isSafe: true };
  }
}

class Nameless extends MailboxLibrary {
  override asks(gate: ReadGate): Demand | undefined {
    const demand = super.asks(gate);
    if (demand === undefined || demand.after.size > 0) return demand;
    const { reach, mailbox_id, ...rest } = demand;
    return rest;
  }
}

class Waiter extends MailboxLibrary {
  readonly #missing = new Map<string, bigint>();

  override live(...args: Method<"live">): string {
    const kind = super.live(...args);
    const { copy } = args[0];
    if (kind === "read" && copy.kind !== "gap") this.#missing.set(copy.message_id, copy.seq);
    return kind;
  }

  override page(...args: Method<"page">): Page {
    for (const { message_id: id } of args[1].copies) this.#missing.delete(id);
    return super.page(...args);
  }

  override offers(...args: Method<"offers">): Offer | undefined {
    const offer = super.offers(...args);
    const place = offer?.receipt.spot?.seq ?? 0n;
    return [...this.#missing.values()].some((seq) => seq <= place) ? undefined : offer;
  }
}

class GapPasser extends MailboxLibrary {
  override live(...args: Method<"live">): string {
    const [{ copy, mailbox_id: store }] = args;
    if (copy.kind !== "gap") return super.live(...args);
    this.heard(store, copy.seq);
    return "read";
  }
}

class LatePasser extends MailboxLibrary {
  override page(...args: Method<"page">): Page {
    const [demand, { gaps, ...page }, ...rest] = args;
    const nameless = gaps.map(({ last_lost: _last, ...gap }) => gap);
    return super.page(demand, { ...page, gaps: nameless }, ...rest);
  }
}

const TRIES: readonly Event[] = [
  "the read is asked",
  "the read is judged",
  "the read is asked once more",
];
const NEWER: readonly Event[] = ["the newer read is judged", "the newer read is answered"];
const LATE: readonly Event[] = [
  "a message is stored",
  ...TRIES,
  "a copy is hidden",
  ...NEWER,
  ...RECEIPT,
  "the read is answered",
];
const SECOND_HIDDEN: readonly Event[] = [
  "a copy is hidden",
  "a copy is hidden",
  "a hidden copy comes to light",
];
const BOTH_HANDLED: readonly Event[] = ["the host handles the first", "the host handles the first"];
const FIRST_LOST: readonly Event[] = [
  ...READ,
  "a message is stored",
  "a live copy is lost",
  "a heartbeat is answered",
];
const LATER_READ: readonly Event[] = [
  ...FIRST_LOST,
  "a message is stored",
  "a live copy arrives",
  "a message is stored",
  ...SECOND_HIDDEN,
  ...READ,
  ...BOTH_HANDLED,
];
const EARLIER_READ: readonly Event[] = [
  ...FIRST_LOST,
  "the read is asked",
  "a message is stored",
  "a live copy arrives",
  "a message is stored",
  ...SECOND_HIDDEN,
  "the read is judged",
  "the read is answered",
  ...BOTH_HANDLED,
];
const AWAY: readonly Event[] = [
  ...READ,
  "the mailboxes are restored",
  "a heartbeat is answered",
  ...READ,
];
const BACK: readonly Event[] = [
  ...AWAY,
  "the mailbox before comes back",
  "a message is stored",
  "a live copy arrives",
];

const SHOWN_AGAIN: readonly Event[] = [
  "the read is asked",
  "a message is stored",
  "the last message is copied again",
  "a copy is hidden",
  "the read is judged by a server that is behind",
  "a live copy arrives",
  "the read is answered",
  "the read is asked",
  "a live copy arrives",
  "the read is judged",
  "the read is answered",
];
const REFUSED_AGAIN: readonly Event[] = [
  ...SHOWN_AGAIN.slice(0, -2),
  "the host can never take the first",
  "the refusal goes out",
  "the read is judged",
  "the read is answered",
];

const GAP: readonly Event[] = [
  "fan-out stores a gap",
  "the read is asked",
  "the read is judged",
  "a live copy arrives",
  "the read is answered",
  "the host handles the first",
];

const LATE_GAP: readonly Event[] = [
  ...READ,
  "a message is lost on its way",
  "a heartbeat is answered",
  "the read is asked",
  "the read is judged",
  "the list is lost",
  "the read is answered",
  "the list is stored",
  "a message is stored",
  "a live copy arrives",
];

export const OVER: Control = {
  library: stands((_copies, end) => end),
  order: [...LATE, "the receipt is asked"],
};

export const UNSEEN: Control = {
  library: () => new Sitter(),
  order: [...LATE, "the read is asked"],
};

export const LATE_CONTROLS: readonly NamedControl[] = [
  {
    name: "a message that holds the place until a page shows it",
    statement: "fresh",
    library: () => new Waiter(),
    order: [...LATER_READ, "the receipt is asked"],
  },
  {
    name: "a page of an earlier read that answers a later word",
    statement: "over",
    library: () => new Believer(),
    order: [...EARLIER_READ, "the receipt is asked"],
  },
  {
    name: "a live gap entry that holds no place",
    statement: "over",
    library: () => new GapPasser(),
    order: [...GAP, "the receipt is asked"],
  },
  {
    name: "a gap of a dropped page that holds no place",
    statement: "over",
    library: () => new LatePasser(),
    order: [...LATE_GAP, "the host handles the first", "the receipt is asked"],
  },
  {
    name: "a read for a message that a late page has shown that does not say its number",
    statement: "reach",
    library: () => new Nameless(),
    order: [...LATE, "the read is asked"],
  },
  {
    name: "an open message that a page shows under a higher number alone",
    statement: "over",
    library: stands((_copies, _end, firstEnd) => firstEnd),
    order: [...SHOWN_AGAIN, "the receipt is asked"],
  },
  {
    name: "a message with an unanswered refusal that a page shows under a higher number alone",
    statement: "over",
    library: stands((_copies, _end, firstEnd) => firstEnd),
    order: [...REFUSED_AGAIN, "the receipt is asked"],
  },
];

export const LATE_RUNS: readonly Run[] = [
  { name: "rule 4: no receipt passes a message that only a late first page shows", order: LATE },
  {
    name: "rule 4: one read from the start goes for a message that only a late first page shows",
    order: [...LATE, ...READ, "the receipt is asked"],
  },
  {
    name: "rule 4: a message that a late page shows and that comes to light again reaches the host",
    order: [
      "a message is stored",
      ...TRIES,
      "a copy is hidden",
      ...NEWER,
      "the read is answered",
      "a hidden copy comes to light",
      ...READ,
      "the host handles the first",
      ...RECEIPT,
    ],
  },
  {
    name: "rule 4: a late page shows a message that another program has finished",
    order: [
      "a message is stored",
      ...TRIES,
      "another program confirms one",
      ...NEWER,
      ...RECEIPT,
      "the read is answered",
    ],
  },
  {
    name: "rule 4: an older try shows a message that came back after the later try was judged",
    order: [
      "a message is stored",
      "the read is asked",
      "the read is asked once more",
      "a copy is hidden",
      ...NEWER,
      "a hidden copy comes to light",
      "the read is judged",
      ...RECEIPT,
      "the read is answered",
    ],
  },
  {
    name: "rule 4: a later copy that is handled does not pass a message that a late page shows",
    order: [
      "a message is stored",
      ...TRIES,
      "a message is stored",
      "a copy is hidden",
      ...NEWER,
      "the host handles the first",
      ...RECEIPT,
      "the read is answered",
    ],
  },
  {
    name: "rule 4: the late page comes before the later copy is handled",
    order: [
      "a message is stored",
      ...TRIES,
      "a message is stored",
      "a copy is hidden",
      ...NEWER,
      "the read is answered",
      "the host handles the first",
    ],
  },
  {
    name: "rule 4: a dropped live copy holds nothing once a later read's page has gone over it",
    order: [...LATER_READ, ...RECEIPT],
  },
  {
    name: "rule 4: the page of a read from before the word does not answer it",
    order: [...EARLIER_READ, ...READ, ...RECEIPT],
  },
  {
    name: "rule 4: a live gap entry holds the place until the page of a later read has gone over it",
    order: [...GAP, ...READ, ...RECEIPT],
  },
  {
    name: "rule 4: a live gap entry that came before its read holds nothing once the page has come",
    order: [
      "fan-out stores a gap",
      "a live copy arrives",
      ...READ,
      "the host handles the first",
      ...RECEIPT,
    ],
  },
  {
    name: "rule 4: a gap that a dropped page names holds the place until the page of a later read",
    order: [...LATE_GAP, ...READ, ...BOTH_HANDLED, ...RECEIPT],
  },
  {
    name: "rule 4: the lower number of an open message goes with the message once it is handled",
    order: [...SHOWN_AGAIN, "the host handles the first", ...RECEIPT],
  },
  {
    name: "rule 4: a late page after a word on a left mailbox shows a message of the present one",
    order: [
      "a message is stored",
      ...AWAY,
      "a message is stored",
      "a live copy arrives",
      ...TRIES,
      "a copy is hidden",
      ...NEWER,
      ...RECEIPT,
      "the read is answered",
    ],
  },
  {
    name: "rule 4: a late page shows a message of a left mailbox that another try brought back",
    order: [...BACK, ...TRIES, "a copy is hidden", ...NEWER, "the read is answered"],
  },
  {
    name: "rule 4: a live copy of a left mailbox outlasts the page that brings the mailbox back",
    order: [
      ...BACK,
      "the read is asked",
      "a message is stored",
      "a copy is hidden",
      "a copy is hidden",
      "the read is judged",
      "a live copy arrives",
      "the read is answered",
    ],
  },
];
