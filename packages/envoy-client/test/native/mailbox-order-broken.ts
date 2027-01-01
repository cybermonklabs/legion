import type {
  SessionMailPage,
  SessionMailPageGap,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { type Event, READ, RECEIPT } from "./mailbox-order-events";
import { MailboxHost } from "./mailbox-order-host";
import { OVER, UNSEEN } from "./mailbox-order-late";
import { type Demand, MailboxLibrary, type Offer, type Page } from "./mailbox-order-library";
import type { Trial } from "./mailbox-order-search";
import type { Receipt } from "./mailbox-order-service";
import type { ReadGate, Statement } from "./mailbox-order-statements";

export interface Control extends Trial {
  readonly order: readonly Event[];
}

export interface NamedControl extends Control {
  readonly name: string;
  readonly statement: Statement;
}

type Method<Name extends "live" | "offers" | "page"> = Parameters<MailboxLibrary[Name]>;

function offers(change: (offer: Offer) => Offer | undefined): Trial {
  const library = class extends MailboxLibrary {
    override offers(...args: Method<"offers">): Offer | undefined {
      const offer = super.offers(...args);
      return offer && change(offer);
    }
  };
  return { library: () => new library() };
}

function names(change: Partial<Receipt>): Trial {
  return offers((offer) => ({ ...offer, receipt: { ...offer.receipt, ...change } }));
}

function asks(
  change: (demand: Demand | undefined) => Demand | undefined,
  gates: Partial<ReadGate> = {}
): Trial {
  const library = class extends MailboxLibrary {
    override asks(gate: ReadGate): Demand | undefined {
      return change(super.asks({ ...gate, ...gates }));
    }
  };
  return { library: () => new library() };
}

function pages(change: (page: Page, answer: SessionMailPage) => Page): Trial {
  const library = class extends MailboxLibrary {
    override page(...args: Method<"page">): Page {
      const page = super.page(...args);
      return page.isTaken ? change(page, args[1]) : page;
    }
  };
  return { library: () => new library() };
}

function lives(kind: string): Trial {
  const library = class extends MailboxLibrary {
    override live(...args: Method<"live">): string {
      super.live(...args);
      return kind;
    }
  };
  return { library: () => new library() };
}

class Follower extends MailboxLibrary {
  #named?: string;

  override get store(): string | undefined {
    return this.#named ?? super.store;
  }

  override live(...args: Method<"live">): string {
    this.#named = args[0].mailbox_id;
    return super.live(...args);
  }
}

class Finisher extends MailboxLibrary {
  override page(...args: Method<"page">): Page {
    const page = super.page(...args);
    for (const { message_id: id } of page.copies) super.finishes(id, false);
    return page;
  }
}

class Truster extends MailboxLibrary {
  override answers(receipt: Receipt, answer: SessionPlace, now: number): void {
    super.answers(receipt, receipt.spot ?? answer, now);
  }
}

class Eager extends MailboxLibrary {
  #last?: Offer;

  override offers(...args: Method<"offers">): Offer | undefined {
    this.#last = super.offers(...args) ?? this.#last;
    return this.#last;
  }
}

class Believer extends MailboxLibrary {
  override page(...args: Method<"page">): Page {
    const [demand, { more, copies }] = args;
    if (demand.after.size > 0 && more && copies.length === 0)
      return { isTaken: true, copies: [], gaps: [] };
    return super.page(...args);
  }
}

class Forgetter extends MailboxLibrary {
  override recovers(): void {}
}

const looksOf = ({ gap_id: _id, last_lost: _last, ...gap }: SessionMailPageGap): string =>
  JSON.stringify(gap);

class Looker extends MailboxLibrary {
  readonly #seen = new Map<string, string>();

  override page(...args: Method<"page">): Page {
    const page = super.page(...args);
    const gaps = page.gaps.filter((gap) => {
      const first = this.#seen.get(looksOf(gap)) ?? gap.gap_id;
      this.#seen.set(looksOf(gap), first);
      return first === gap.gap_id;
    });
    return { ...page, gaps };
  }
}

class Describer extends MailboxLibrary {
  readonly #saved = new Map<string, SessionMailPageGap>();

  override saves(gap: SessionMailPageGap): void {
    this.#saved.set(gap.gap_id, gap);
    super.saves(gap);
  }

  override offers(...args: Method<"offers">): Offer | undefined {
    const offer = super.offers(...args);
    if (offer === undefined) return undefined;
    const gaps = offer.receipt.gaps.map((gap) => this.#saved.get(gap.gap_id) ?? gap);
    return { ...offer, receipt: { ...offer.receipt, gaps } };
  }
}

class Hasty extends MailboxHost {
  override gives(): boolean {
    return super.gives(Number.MAX_SAFE_INTEGER);
  }
}

const ONE: readonly Event[] = ["a message is stored", ...READ];
const ONE_HANDLED: readonly Event[] = [...ONE, "the host handles the first"];
const TWO: readonly Event[] = ["a message is stored", ...ONE];
const GAP: readonly Event[] = ["fan-out stores a gap", ...READ];
const GAP_SAVED: readonly Event[] = [...GAP, "the host handles the first"];
const NEXT: readonly Event[] = [
  ...ONE,
  "a message is stored",
  "a heartbeat is answered",
  "the read is asked",
];
const IN_VAIN: readonly Event[] = [
  "the read is asked",
  "the read is judged with more and no higher number",
  "the read is answered",
];

export const CONTROLS: Readonly<Record<Statement, Control>> = {
  twice: {
    ...pages((page, { copies }) => ({ ...page, copies })),
    order: [...ONE, "the connection breaks", ...READ],
  },
  given: { ...pages((page) => ({ ...page, copies: [] })), order: ONE },
  gated: {
    ...lives("give"),
    order: [
      ...TWO,
      "a message is stored",
      "a live copy is lost",
      "a live copy is lost",
      "a live copy arrives",
    ],
  },
  live: { ...lives("read"), order: [...READ, "a message is stored", "a live copy arrives"] },
  back: {
    library: () => new Follower(),
    order: [
      ...ONE,
      "the mailboxes are restored",
      "a heartbeat is answered",
      ...READ,
      "a live copy arrives",
    ],
  },
  early: {
    ...asks((demand) => demand, { isFree: true, hasWaiting: false }),
    order: [...TWO, "a message is stored", "a heartbeat is answered", "the read is asked"],
  },
  read: { ...asks(() => undefined), order: ["the read is asked"] },
  owed: {
    library: () => new Forgetter(),
    order: [...READ, "a lost list is stored again", "the read is asked"],
  },
  held: { host: () => new Hasty(), order: [...ONE, "the host puts off the first"] },
  unseen: UNSEEN,
  number: { ...asks((demand) => demand && { ...demand, after: new Map() }), order: NEXT },
  reach: { ...asks((demand) => demand && { ...demand, reach: 0n }), order: NEXT },
  passed: { library: () => new Finisher(), order: [...ONE, "the receipt is asked"] },
  over: OVER,
  told: { ...names({ spot: undefined }), order: [...ONE_HANDLED, "the receipt is asked"] },
  handled: { ...names({ handled: null }), order: [...ONE_HANDLED, "the receipt is asked"] },
  first: {
    library: () => new Eager(),
    order: [
      ...ONE_HANDLED,
      "the receipt is asked",
      "the connection breaks",
      "the receipt is asked",
    ],
  },
  fresh: { ...offers(() => undefined), order: [...ONE_HANDLED, "the receipt is asked"] },
  again: {
    library: () => new Truster(),
    order: [
      ...ONE_HANDLED,
      "the receipt is asked",
      "the receipt reaches a service that holds the place back",
      "the receipt is answered",
      "the receipt is asked",
    ],
  },
  idle: {
    ...offers((offer) => ({ ...offer, isOwed: true })),
    order: [...ONE_HANDLED, ...RECEIPT, "the receipt is asked"],
  },
  gap: { ...names({ gaps: [] }), order: [...GAP_SAVED, "the receipt is asked"] },
  gapAgain: {
    ...names({ gaps: [] }),
    order: [...GAP_SAVED, "the connection breaks", ...READ, "the receipt is asked"],
  },
  gapOpen: {
    ...pages((page, { gaps }) => ({ ...page, gaps })),
    order: [...GAP, "the connection breaks", ...READ],
  },
  gapNew: {
    library: () => new Looker(),
    order: [...GAP_SAVED, ...RECEIPT, "fan-out stores a gap", "a heartbeat is answered", ...READ],
  },
  gapName: { library: () => new Describer(), order: [...GAP_SAVED, "the receipt is asked"] },
  wait: {
    ...asks((demand) => demand, { now: Number.MAX_SAFE_INTEGER }),
    order: [
      "a message is stored",
      "the read is asked",
      "the read is judged as far as a copy",
      "the read is answered",
      "the read is asked",
    ],
  },
  unread: {
    library: () => new Believer(),
    order: [...ONE, "a message is stored", "a heartbeat is answered", ...IN_VAIN],
  },
  rest: {
    ...pages((page) => ({ ...page, gaps: [] })),
    skips: new Set(["gapNew"]),
    order: ["fan-out stores a gap"],
  },
};
