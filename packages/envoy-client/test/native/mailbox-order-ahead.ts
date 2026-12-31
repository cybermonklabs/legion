import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { NamedControl } from "./mailbox-order-broken";
import { type Event, READ, RECEIPT, type Run } from "./mailbox-order-events";
import { type Demand, MailboxLibrary, type Offer, type Page } from "./mailbox-order-library";
import { SESSION } from "./mailbox-order-service";
import type { ReadGate } from "./mailbox-order-statements";

class Forgetter extends MailboxLibrary {
  #hasMore = false;

  override asks(gate: ReadGate): Demand | undefined {
    const demand = super.asks(gate);
    const isOther = gate.gaps || this.#hasMore || demand?.reach !== undefined;
    return isOther || demand?.after.size === 0 ? demand : undefined;
  }

  override page(...args: Parameters<MailboxLibrary["page"]>): Page {
    this.#hasMore = args[1].more || args[1].retry_after_ms !== undefined;
    return super.page(...args);
  }
}

class Repeater extends MailboxLibrary {
  #isAway = false;

  override live(...args: Parameters<MailboxLibrary["live"]>): string {
    const before = this.store;
    this.#isAway ||= before !== undefined && args[0].mailbox_id !== before;
    return super.live(...args);
  }

  override asks(gate: ReadGate): Demand | undefined {
    return super.asks(gate) ?? (this.#isAway ? super.asks({ ...gate, gaps: true }) : undefined);
  }
}

class Passer extends MailboxLibrary {
  #end?: SessionPlace;

  override page(...args: Parameters<MailboxLibrary["page"]>): Page {
    this.#end = args[1].through.get(SESSION);
    return super.page(...args);
  }

  override offers(...args: Parameters<MailboxLibrary["offers"]>): Offer | undefined {
    const offer = super.offers(...args);
    const { store } = this;
    if (this.#end === undefined || store === undefined) return offer;
    const receipt = { store, gaps: [], handled: null, ...offer?.receipt, spot: this.#end };
    return { receipt, isOwed: true, isSafe: true };
  }
}

const BEHIND: readonly Event[] = [
  "the read is asked",
  "the read is judged by a server that is behind",
  "the read is answered",
];
const AHEAD: readonly Event[] = [
  "a message is stored",
  "the mailboxes are restored",
  "a heartbeat is answered",
  "a live copy arrives",
  "the read is asked",
  "a message is stored",
  "the read is judged by a server that is behind",
  "a live copy arrives",
  "the read is answered",
];

const OPEN_ELSEWHERE: readonly Event[] = [
  "a message is stored",
  "the mailboxes are restored",
  "the host is slow from now on",
  ...READ,
  "a lost message is copied again",
  "a heartbeat is answered",
  ...READ,
  "the mailbox before comes back",
];

export const AHEAD_CONTROLS: readonly NamedControl[] = [
  {
    name: "a word from beside another mailbox that waits for the next heartbeat",
    statement: "unseen",
    library: () => new Forgetter(),
    order: [...AHEAD, "the read is asked"],
  },
  {
    name: "a word from beside another mailbox that asks for read after read",
    statement: "early",
    library: () => new Repeater(),
    order: [...AHEAD, ...BEHIND, "the read is asked"],
  },
  {
    name: "an open message that holds the number under which it was given, and no lower one",
    statement: "over",
    library: () => new Passer(),
    order: [
      "the read is asked",
      "a message is stored",
      "another program confirms all",
      "the read is judged",
      "the last message is copied again",
      "a live copy arrives",
      "the read is answered",
      "a live copy arrives",
      "the receipt is asked",
    ],
  },
  {
    name: "a place on a message that is open in another mailbox, before a later read's page",
    statement: "over",
    library: () => new Passer(),
    order: [
      ...OPEN_ELSEWHERE,
      "another program confirms all",
      "a heartbeat is answered",
      "the read is asked",
      "the read is judged",
      "a live copy arrives",
      "the read is answered",
      "the receipt is asked",
    ],
  },
];

export const AHEAD_RUNS: readonly Run[] = [
  {
    name: "rule 2: one more read brings a copy that came while another mailbox was present",
    order: [...AHEAD, ...READ, "the host handles the first", ...RECEIPT],
  },
  {
    name: "rule 2: that read ends below the copy, and the next heartbeat brings it",
    order: [...AHEAD, ...BEHIND, ...RECEIPT, "a heartbeat is answered", ...READ],
  },
  {
    name: "rule 2: that read is owed until its page has come",
    order: [...AHEAD, "the read is asked", "the answer of the read is lost", ...READ],
  },
  {
    name: "rule 4: a message that was heard of under two numbers holds the place at both",
    order: [
      "a message is stored",
      "another program confirms all",
      "the read is asked",
      "a live copy arrives",
      "the read is judged",
      "the first message is copied again",
      "a live copy arrives",
      "the read is answered",
      ...READ,
      ...RECEIPT,
    ],
  },
  {
    name: "rule 4: a lower number of a message that the host has already holds nothing",
    order: [
      "a message is stored",
      "the mailboxes are restored",
      ...BEHIND,
      "a message that cannot be read is stored",
      "a heartbeat is answered",
      "the read is asked",
      "the read is judged",
      "another program confirms all",
      "a message is stored",
      "the first message is copied again",
      "a live copy arrives",
      "the read is answered",
      ...READ,
      "a live copy arrives",
      "the host handles the first",
      ...RECEIPT,
    ],
  },
  {
    name: "rule 4: a page that has gone over the lower number before that frees it",
    order: [
      "the read is asked",
      "a message is stored",
      "another program confirms all",
      "a live copy arrives",
      "the read is judged",
      "the read is answered",
      ...READ,
      "the last message is copied again",
      "a live copy arrives",
      "the receipt is asked",
    ],
  },
  {
    name: "rule 4: a later read's page may free a number whose message is open in another mailbox",
    order: [
      "a message is stored",
      "the mailboxes are restored",
      "a live copy arrives",
      "the host is slow from now on",
      "a heartbeat is answered",
      "the read is asked",
      "a lost message is copied again",
      "the read is judged",
      "the read is answered",
      "the mailbox before comes back",
      "another program confirms all",
      "a heartbeat is answered",
      ...READ,
      ...RECEIPT,
    ],
  },
];
