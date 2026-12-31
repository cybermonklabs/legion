import type { SessionPlace } from "@legion/contracts/envoy-native";
import type { NamedControl } from "./mailbox-order-broken";
import { type Event, READ, RECEIPT, type Run } from "./mailbox-order-events";
import { MailboxLibrary, type Page } from "./mailbox-order-library";
import type { Receipt } from "./mailbox-order-service";

/** @internal Forgets a handled message wholly once one mailbox has confirmed it, though another one can still show it. */
class Forgetter extends MailboxLibrary {
  readonly #handled = new Set<string>();
  readonly #forgotten = new Set<string>();

  override finishes(id: string, isByHost: boolean): void {
    super.finishes(id, isByHost);
    if (isByHost) this.#handled.add(id);
  }

  override answers(receipt: Receipt, answer: SessionPlace, now: number): void {
    for (const id of this.#handled) {
      const shown = receipt.store === this.store ? this.shown(id) : undefined;
      if (shown !== undefined && shown.seq <= answer.seq) this.#forgotten.add(id);
    }
    super.answers(receipt, answer, now);
  }

  override page(...args: Parameters<MailboxLibrary["page"]>): Page {
    const page = super.page(...args);
    if (!page.isTaken) return page;
    const isAgain = (id: string): boolean => this.#forgotten.delete(id);
    const copies = args[1].copies.filter(
      (copy) => page.copies.includes(copy) || isAgain(copy.message_id)
    );
    return { ...page, copies };
  }
}

const AWAY: readonly Event[] = [
  "a message is stored",
  ...READ,
  "the mailboxes are restored",
  "a heartbeat is answered",
  ...READ,
];
const WORD: readonly Event[] = ["a copy of the mailbox before comes late", "a live copy arrives"];
const PAGE: readonly Event[] = ["the read is judged", "the read is answered"];

export const LEFT_RUNS: readonly Run[] = [
  {
    name: "rule 2: a second word on a left mailbox while the read is out brings one more read",
    order: [...AWAY, "a live copy arrives", "the read is asked", ...WORD, ...PAGE],
  },
  {
    name: "rule 2: the read after such a word names no number, though one is unread",
    order: [
      ...AWAY,
      "a live copy arrives",
      "the read is asked",
      "the read is judged",
      "a message is stored",
      "a message is stored",
      "a live copy is lost",
      "a live copy arrives",
      ...WORD,
      "the read is answered",
    ],
  },
  {
    name: "rule 2: the second word may name another mailbox that was left",
    order: [
      ...AWAY,
      "a message is stored",
      "the mailboxes are restored",
      "a heartbeat is answered",
      ...READ,
      "a live copy arrives",
      "the read is asked",
      "a live copy arrives",
      ...PAGE,
    ],
  },
  {
    name: "rule 2: mail of a left mailbox that is back waits for no heartbeat",
    order: [
      ...AWAY,
      "a live copy arrives",
      "the read is asked",
      "the read is judged",
      "the mailbox before comes back",
      "a message is stored",
      "a live copy arrives",
      "the read is answered",
    ],
  },
  {
    name: "rule 1: a number that both places have passed keeps no id, though its copy comes late",
    order: [
      "a message is stored",
      ...READ,
      "a message is stored",
      "the host handles the last",
      "the receipt is asked",
      "a message is stored",
      "a message is stored",
      "the receipt reaches the service",
      "the receipt is answered",
      "the first message is copied again",
      "a live copy arrives",
      "the read is asked",
      "a message that is too large is stored",
      "a message is stored",
      "the read is judged",
      "the mailboxes are restored",
    ],
  },
  {
    name: "rule 1: nor does one that they pass after the id could be forgotten",
    order: [
      "a message is stored",
      "a message is stored",
      ...READ,
      "the first message is copied again",
      "the host handles the first",
      "the host handles the first",
      "the receipt is asked",
      "a live copy arrives",
      "a heartbeat is answered",
      "the receipt reaches the service",
      "the read is asked",
      "the receipt is answered",
      "the answer of the read is lost",
      "a message is stored",
      "a live copy is lost",
      "a message that cannot be read is stored",
      "a message that cannot be read is stored",
      "the first message is copied again",
      "a message is stored",
      "a live copy arrives",
      "the receipt is asked",
      "a message is stored",
      "the receipt reaches the service",
      "the mailboxes are restored",
    ],
  },
];

export const LEFT_CONTROLS: readonly NamedControl[] = [
  {
    name: "a message whose higher number only a dropped live copy has shown",
    statement: "twice",
    library: () => new Forgetter(),
    order: [
      "a message is stored",
      ...READ,
      "the host handles the first",
      "a message is stored",
      "the first message is copied again",
      "a live copy is lost",
      "a live copy is lost",
      "a live copy arrives",
      ...RECEIPT,
      ...READ,
    ],
  },
  {
    name: "a message that the present mailbox has confirmed and the one before shows again",
    statement: "twice",
    library: () => new Forgetter(),
    order: [
      "a message is stored",
      ...READ,
      "the mailboxes are restored",
      "a lost message is copied again",
      "a heartbeat is answered",
      ...READ,
      "the host handles the first",
      ...RECEIPT,
      "the mailbox before comes back",
      "a heartbeat is answered",
      ...READ,
    ],
  },
];
