import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { NamedControl } from "./mailbox-order-broken";
import { type Event, READ, RECEIPT, type Run } from "./mailbox-order-events";
import { MailboxLibrary, type Offer, type Page } from "./mailbox-order-library";
import { SESSION } from "./mailbox-order-service";

function recalls(change: (first: SessionPlace) => SessionPlace): () => MailboxLibrary {
  const library = class extends MailboxLibrary {
    #first?: SessionPlace;

    override page(...args: Parameters<MailboxLibrary["page"]>): Page {
      this.#first ??= args[1].through.get(SESSION);
      return super.page(...args);
    }

    override offers(...args: Parameters<MailboxLibrary["offers"]>): Offer | undefined {
      const offer = super.offers(...args);
      const { store } = this;
      if (this.#first === undefined || store === undefined) return offer;
      const spot = change(this.#first);
      const receipt = { store, gaps: [], handled: null, ...offer?.receipt, spot };
      return { receipt, isOwed: true, isSafe: true };
    }
  };
  return () => new library();
}

const ENDED_AT_TWO: readonly Event[] = [
  "a message is stored",
  "a message is stored",
  ...READ,
  "a message is stored",
  "the host puts off the last",
  "a copy is hidden",
  "the connection breaks",
  "a copy is hidden",
  "the read is asked",
  "the read is judged as far as a copy",
  "the read is answered",
  "the host is slow from now on",
  "the host puts off the last",
  "five seconds pass",
  ...READ,
];

export const END_CONTROLS: readonly NamedControl[] = [
  {
    name: "a place on the end of a page of another mailbox",
    statement: "passed",
    library: recalls((first) => first),
    order: [
      "a message is stored",
      "another program confirms all",
      ...READ,
      "the mailboxes are restored",
      "a heartbeat is answered",
      "a message is stored",
      "a message is stored",
      "a copy is hidden",
      "the host is slow from now on",
      ...READ,
      "the receipt is asked",
    ],
  },
  {
    name: "a place on the end of an earlier page with another log number",
    statement: "passed",
    library: recalls((first) => ({ ...first, log_seq: first.log_seq + 1n })),
    order: [...ENDED_AT_TWO, "the receipt is asked"],
  },
  {
    name: "a place on the end of an earlier page with another log",
    statement: "passed",
    library: recalls((first) => ({ ...first, log_id: "another log" })),
    order: [...ENDED_AT_TWO, "the receipt is asked"],
  },
  {
    name: "a place on the end of an earlier page above the present reading",
    statement: "passed",
    library: recalls((first) => first),
    order: [
      "a message is stored",
      "a message is stored",
      "a copy is hidden",
      "a copy is hidden",
      ...READ,
      "the connection breaks",
      "the read is asked",
      "the read is judged by a server that is behind",
      "the read is answered",
      "the receipt is asked",
    ],
  },
];

export const END_RUNS: readonly Run[] = [
  {
    name: "rule 4: the end of an earlier page may give the place once a later page has gone past it",
    order: [...ENDED_AT_TWO, ...RECEIPT],
  },
];
