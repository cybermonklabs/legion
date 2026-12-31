import type { NamedControl } from "./mailbox-order-broken";
import type { Event, Run } from "./mailbox-order-events";
import { type Demand, MailboxLibrary } from "./mailbox-order-library";
import type { ReadGate } from "./mailbox-order-statements";

class Hurrier extends MailboxLibrary {
  override asks(gate: ReadGate): Demand | undefined {
    return super.asks(gate) ?? super.asks({ ...gate, now: Number.MAX_SAFE_INTEGER });
  }
}

/** It takes each word on another mailbox for one from before the page. */
class Waiter extends MailboxLibrary {
  override moves(store: string): void {
    super.moves(store, Number.NEGATIVE_INFINITY);
  }
}

/** It takes each word on another mailbox for one from after the page. */
class Mover extends MailboxLibrary {
  override moves(store: string): void {
    super.moves(store, Number.POSITIVE_INFINITY);
  }
}

const DROPPED_WAIT: readonly Event[] = [
  "a heartbeat is answered",
  "the mailboxes are restored",
  "the read is asked",
  "a message is stored",
  "the read is judged with a wait of thirty days",
  "the list is lost",
  "the list is stored",
  "the read is answered",
];

export const WAIT_RUNS: readonly Run[] = [
  {
    name: "rule 11: the wait of a dropped page stands where a live copy makes its mailbox the present one",
    order: [...DROPPED_WAIT, "a live copy arrives"],
  },
];

export const WAIT_CONTROLS: readonly NamedControl[] = [
  {
    name: "a read within the wait that a dropped page of another mailbox names",
    statement: "wait",
    library: () => new Hurrier(),
    order: [...DROPPED_WAIT, "the read is asked"],
  },
  {
    name: "a wait that goes on though a later heartbeat names another mailbox",
    statement: "owed",
    library: () => new Waiter(),
    order: [
      ...DROPPED_WAIT,
      "the mailbox before comes back",
      "a heartbeat is answered",
      "the read is asked",
    ],
  },
  {
    name: "a wait that ends with a heartbeat from before its page",
    statement: "wait",
    library: () => new Mover(),
    order: [
      ...DROPPED_WAIT.slice(0, 1),
      "a heartbeat goes out",
      "the heartbeat that is out is judged",
      ...DROPPED_WAIT.slice(1),
      "the heartbeat that is out is answered",
      "the read is asked",
    ],
  },
];
