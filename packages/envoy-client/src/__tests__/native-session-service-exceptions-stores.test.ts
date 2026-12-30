import { afterEach, mock, spyOn, test } from "bun:test";
import { A, B, C } from "../../test/native/session-mail/bench";
import { Ledger } from "../../test/native/session-mail/ledger";
import type { ServiceOrderEvent, Store } from "../../test/native/session-mail/service-order-events";
import {
  type CleanOrder,
  findsFault,
  findsNothing,
  type PlantedFault,
} from "../../test/native/session-mail/service-order-judged";
import {
  add,
  beat,
  checkpoint,
  grow,
  list,
  mail,
  message,
  remove,
  restore,
  second,
  time,
} from "../../test/native/session-mail/service-order-words";

afterEach(() => mock.restore());

const { view } = Ledger.prototype;
const tellsNoLoss = () =>
  spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
    return { ...view.apply(this, args), isListLost: false, losses: [] };
  });

const renewed: Store[] = ["records", "mailboxes", "fanout"];
const hold: ServiceOrderEvent = { kind: "fanout-held" };
const read: ServiceOrderEvent = { kind: "fanout-reads" };
const signIn = [list(), list()];
const saved = [...signIn, checkpoint(1)];

/** Thirty-two losses of the mailboxes, each with its gap. */
const full = [
  ...saved,
  ...Array.from({ length: 32 }, (_, index) => [
    restore(0, ["mailboxes"], ["mailboxes"], 1 + index),
    beat(),
  ]).flat(),
];

const ORDERS: CleanOrder[] = [
  {
    name: "a base names a lost number while fan-out has no place in the present log",
    events: [
      restore(0, ["log", "records", "mailboxes"], ["log", "mailboxes"], 1),
      add(C),
      list(),
      checkpoint(1),
      add(C),
      second,
      restore(1, ["log", "records"]),
      hold,
      restore(0, renewed, ["mailboxes"], 2),
      list(),
      read,
      add(B, 1),
      list(1),
    ],
  },
  {
    name: "the answer that no list is there tells the loss of a confirmed one, and then the log brings back an older one",
    events: [
      ...saved,
      add(B),
      beat(),
      restore(0, ["log"], ["log"], 1),
      beat(),
      restore(0, ["log", "records", "fanout"], ["records", "fanout"], 2),
      add(A),
      restore(1, ["log"]),
      list(),
    ],
  },
  {
    name: "a message comes after the lost list by which fan-out copies has ended by its age",
    mode: "public",
    events: [
      ...saved,
      add(B),
      restore(1, ["log", "records"]),
      time(66),
      beat(),
      time(6),
      grow(1),
      message(1),
      beat(),
    ],
  },
  {
    name: "a base names a lost number, and then the log comes back under a new identity",
    events: [
      ...saved,
      add(B),
      restore(1, ["log", ...renewed], renewed),
      second,
      list(),
      restore(0, ["log", "fanout"], ["log", "fanout"]),
      mail(1),
    ],
  },
  {
    name: "a call waits for a number, and then the record that named it ends by its age",
    events: [
      ...saved,
      add(B),
      restore(1, ["log", "mailboxes", "fanout"], ["mailboxes", "fanout"]),
      message(13),
      second,
      restore(1, ["log"]),
      list(1),
      time(72),
      list(1),
    ],
  },
  {
    name: "the answer that no list is there tells the loss of a confirmed one",
    events: [
      ...saved,
      add(B),
      beat(),
      restore(0, ["log", "records", "mailboxes"], ["log", "records", "mailboxes"]),
      remove(B),
      restore(1, ["log"]),
      list(),
    ],
  },
  {
    name: "a gap from the return of the mailboxes on tells the loss of a confirmed list",
    events: [
      ...saved,
      add(B),
      beat(),
      grow(999_999),
      add(B),
      restore(1, ["log", ...renewed], ["mailboxes"]),
      list(),
    ],
  },
  {
    name: "a call waits while a list goes back into the log, and then the list ends by its age",
    events: [
      ...saved,
      second,
      remove(B),
      hold,
      restore(1, ["log", "mailboxes", "fanout"], ["log", "mailboxes"]),
      beat(),
      time(66),
      time(66),
      mail(1),
    ],
  },
  {
    name: "a message comes after the list has ended by its age",
    events: [...signIn, time(72), add(C), message(51), list()],
  },
  {
    name: "the log loses a message before fan-out has read it",
    events: [...saved, hold, message(17), restore(1, ["log", "fanout"]), read, beat()],
  },
  {
    name: "a full record holds up the page while a list has to go back into the log",
    events: [
      ...full,
      restore(1, ["log"], ["log"], 33),
      restore(0, ["log", "mailboxes"], ["mailboxes"], 34),
      mail(),
    ],
  },
  {
    name: "a full record gives its gaps although the list that waited for the log has ended by its age",
    events: [...full, restore(0, ["log"]), beat(), time(66), beat(), time(18), mail(), add(B)],
  },
  {
    name: "a copy ends by its age before the session has read it",
    events: [...signIn, message(20), time(66), beat(), time(6), beat()],
  },
];

test.each(ORDERS)("the judge finds nothing where $name", findsNothing);

const FAULTS: PlantedFault[] = [
  {
    name: "a lost list that nobody tells beside an older one that the log has from before its new identity",
    check: "confirmed-loss",
    events: [
      ...saved,
      add(B),
      beat(),
      restore(0, ["log"], ["log"]),
      beat(),
      restore(1, ["log", "records"]),
      beat(),
    ],
    plant: tellsNoLoss,
  },
  {
    name: "a lost list that nobody tells although a call has answered in between that no list is there",
    check: "confirmed-loss",
    events: [
      ...saved,
      add(B),
      beat(),
      checkpoint(2),
      remove(B),
      restore(1, ["log", "records"]),
      restore(2, ["records"]),
      beat(),
      add(B),
      restore(0, ["records"]),
      mail(),
    ],
    plant: tellsNoLoss,
  },
];

test.each(FAULTS)("the judge reports $name", findsFault);
