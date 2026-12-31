import { expect, test } from "bun:test";
import { B, C } from "../../test/native/session-mail/bench";
import type { ServiceOrderEvent, Store } from "../../test/native/session-mail/service-order-events";
import { replayServiceOrder } from "../../test/native/session-mail/service-order-search";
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

const renewed: Store[] = ["records", "mailboxes", "fanout"];
const hold: ServiceOrderEvent = { kind: "fanout-held" };
const read: ServiceOrderEvent = { kind: "fanout-reads" };
const signIn = [list(), list()];
const saved = [...signIn, checkpoint(1)];

const ORDERS: { name: string; events: ServiceOrderEvent[] }[] = [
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
    name: "a copy ends by its age before the session has read it",
    events: [...signIn, message(20), time(66), beat(), time(6), beat()],
  },
];

test.each(ORDERS)("the judge finds nothing where $name", async ({ events }) => {
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
});
