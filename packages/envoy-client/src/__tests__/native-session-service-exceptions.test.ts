import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { B, C } from "../../test/native/session-mail/bench";
import { Ledger } from "../../test/native/session-mail/ledger";
import { Lists } from "../../test/native/session-mail/lists";
import type { ServiceOrderEvent, Store } from "../../test/native/session-mail/service-order-events";
import {
  type CleanOrder,
  findsFault,
  findsNothing,
  type PlantedFault,
} from "../../test/native/session-mail/service-order-judged";
import { Order } from "../../test/native/session-mail/service-order-play";
import { gapsIn, lostNumber } from "../../test/native/session-mail/service-order-reader";
import {
  add,
  beat,
  checkpoint,
  grow,
  list,
  mail,
  message,
  restore,
  second,
  time,
} from "../../test/native/session-mail/service-order-words";

afterEach(() => mock.restore());

const { discover, noteFound, view } = Ledger.prototype;
const { change } = Lists.prototype;
const all: Store[] = ["log", "records", "fanout"];
const signIn = [list(), list()];

const far = [grow(1_000_000), ...signIn];

const recoveries = (store: Store, from: number, to: number): ServiceOrderEvent[] =>
  Array.from({ length: to - from + 1 }, (_, index) => [
    restore(0, [store], [store], from + index),
    beat(),
  ]).flat();
const full = [beat(), ...recoveries("log", 1, 2), ...recoveries("mailboxes", 1, 31)];

const confirmed = [...signIn, checkpoint(1), add(B), beat(), checkpoint(2)];
const newer = [
  restore(2, ["log", "fanout"]),
  checkpoint(3),
  restore(2, ["records", "mailboxes", "fanout"], ["records", "mailboxes"]),
  restore(3, ["log", "records"]),
];
const older = [restore(1, ["log"]), grow(11)];
const named = [...confirmed, second, list(), list(1), ...newer, add(B, 1), ...older, mail()];
const first = [...signIn, checkpoint(1), add(B), restore(1, all), list(), checkpoint(2)];
const again = [...first, restore(1, ["log", "records"]), second, list(1)];
const below = [...confirmed, list(), ...newer, list(), ...older, second, list(1)];
const back = [beat(1), restore(2, ["log", "records"]), grow(8), mail()];

const ORDERS: CleanOrder[] = [
  {
    name: "a call goes on below the number of a copy that has ended by its age",
    events: [
      ...signIn,
      checkpoint(1),
      grow(2),
      checkpoint(2),
      add(B),
      checkpoint(3),
      restore(1, all),
      second,
      time(66),
      list(1),
      add(C, 1),
      restore(2, ["fanout"]),
      restore(3, ["records"]),
      time(6),
      grow(1),
      beat(1),
    ],
  },
  {
    name: "a page is given below the number of a copy that has ended by its age",
    events: [
      grow(1),
      checkpoint(1),
      ...signIn,
      checkpoint(2),
      restore(0, all),
      time(72),
      second,
      list(1),
      list(1),
      restore(2, ["records"]),
      restore(1, ["fanout"]),
      mail(1),
    ],
  },
  {
    name: "a lost list has been told, and a copy that has ended by its age hides it no more",
    events: [
      ...signIn,
      checkpoint(1),
      grow(2),
      add(B),
      checkpoint(3),
      restore(1, all),
      second,
      time(66),
      add(C, 1),
      checkpoint(4),
      add(B, 1),
      beat(1),
      restore(4, ["log"]),
      restore(3, ["records"]),
      time(6),
      beat(1),
      beat(1),
    ],
  },
  {
    name: "a base names a lost list above a copy that has ended by its age",
    events: [
      ...signIn,
      checkpoint(1),
      grow(2),
      checkpoint(2),
      grow(1),
      add(B),
      checkpoint(3),
      restore(1, all),
      second,
      time(66),
      list(1),
      add(C, 1),
      checkpoint(4),
      grow(2),
      add(B, 1),
      beat(1),
      checkpoint(5),
      restore(4, ["log"]),
      restore(3, ["records"]),
      restore(2, ["fanout"]),
      time(6),
      list(1),
      restore(5, ["fanout"]),
      beat(1),
      grow(3),
      beat(1),
    ],
  },
  {
    name: "a base more than 1,000,000 above the log counts as null",
    events: [...far, restore(0, all), ...signIn],
  },
  {
    name: "a start with such a base has a gap",
    events: [...far, second, list(1), restore(0, all), list(1)],
  },
  { name: "the 33rd gap makes one of two older ones", mode: "public", events: full },
  {
    name: "a record with 32 gaps of different mailboxes holds up every call",
    mode: "public",
    events: [...signIn, beat(), ...recoveries("mailboxes", 1, 33), mail(), list()],
  },
  {
    name: "the log holds a newer list than the copy, below fan-out's place",
    events: [
      ...signIn,
      checkpoint(1),
      add(B),
      checkpoint(2),
      grow(2),
      restore(2, ["log"]),
      restore(1, ["records"]),
      beat(),
      mail(),
    ],
  },
  {
    name: "a second lost list lies below the number that is told as lost",
    events: [...named, list(1)],
  },
  {
    name: "a second lost list has the number that is told as lost",
    events: [...again, add(C, 1), ...back, list()],
  },
  {
    name: "a list that is told as lost has ended by its age in fan-out's row before the next one goes in",
    events: [
      ...again,
      add(C, 1),
      beat(1),
      restore(2, ["log", "records"]),
      time(66),
      beat(),
      time(6),
      grow(8),
      beat(),
      message(20),
      mail(),
    ],
  },
  {
    name: "a list goes in above a number that is told as lost, on the list that stands",
    events: [...below, add(C, 1)],
  },
];

test.each(ORDERS)("the judge finds nothing where $name", findsNothing);

const FAULTS: PlantedFault[] = [
  {
    name: "a lost list above the number that is told as lost, and nobody tells it",
    check: "confirmed-loss",
    events: [...again, grow(4), add(C, 1), ...back],
    plant: () =>
      spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
        const seen = view.apply(this, args);
        const wanted = this.state.records.sessions.get(args[0])?.whole_wanted;
        return wanted?.above === undefined ? seen : { ...seen, isListLost: false, losses: [] };
      }),
  },
  {
    name: "a lost list that only a base names, and the service takes the older one for it",
    check: "confirmed-loss",
    events: [...signIn, checkpoint(1), add(B), beat(), restore(1, all), grow(5), list()],
    plant: () => {
      spyOn(Ledger.prototype, "discover").mockImplementation(function (this: Ledger, ...args) {
        return discover.call(this, args[0], {}, args[2]);
      });
      spyOn(Lists.prototype, "change").mockImplementation(function (this: Lists, ...args) {
        const [session, asked, ...rest] = args;
        const base = this.ledger.current(session)?.list ?? asked.base;
        return change.call(this, session, { ...asked, base }, ...rest);
      });
    },
  },
  {
    name: "a second list lost below the number that is told as lost, and the list that ends that number tells it not",
    check: "confirmed-loss",
    events: [...below, add(C, 1)],
    plant: () =>
      spyOn(Lists.prototype, "change").mockImplementation(function (this: Lists, ...args) {
        const { gaps } = this.ledger.record(args[0]);
        const answer = change.apply(this, args);
        if (!("status" in answer) || answer.status !== "stored") return answer;
        this.ledger.record(args[0]).gaps = gaps;
        const { gap: _, ...stored } = answer;
        return stored;
      }),
  },
  {
    name: "a second gap for a number that is not above the one that is told as lost",
    check: "repeated-gap",
    events: named,
    plant: () =>
      spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
        const seen = view.apply(this, args);
        const lost = this.state.records.sessions.get(args[0])?.whole_wanted?.above ?? 0n;
        const row = this.state.fanout.rows.get(args[0])?.log_seq ?? 0n;
        const isTold = row <= lost && row > (seen.current?.log_seq ?? 0n);
        return { ...seen, isListLost: seen.isListLost || isTold };
      }),
  },
  {
    name: "a 33rd gap that makes one of two older ones and begins after both",
    check: "repeated-gap",
    mode: "public",
    events: full,
    plant: () =>
      spyOn(Ledger.prototype, "noteFound").mockImplementation(function (this: Ledger, ...args) {
        const old = this.record(args[0]).gaps;
        noteFound.apply(this, args);
        const record = this.record(args[0]);
        const joined = record.gaps.at(-1);
        if (old.length === 32 && record.gaps.length === 32 && joined !== undefined)
          record.gaps = [...record.gaps.slice(0, -1), { ...joined, since: joined.since + 3 }];
      }),
  },
];

test.each(FAULTS)("the judge reports $name", findsFault);

test("the judge finds nothing where the host has confirmed the gap of a number before the list comes that ends it", async () => {
  const order = new Order("public");
  for (const event of below) expect((await order.step(event)).findings).toEqual([]);
  const { mailboxes, log } = order.moment;
  const gaps = [...gapsIn(order.moment).values()];
  await order.bench.program.receipt({ gaps, mailbox_id: mailboxes.id, log_id: log.id });
  order.moment = order.bench.service.moment();
  const since = lostNumber(order.moment, order.bench.clock.now())?.since;
  expect((await order.step(add(C, 1))).findings).toEqual([]);
  expect([...gapsIn(order.moment).values()]).toMatchObject([{ kind: "lost", since }]);
});
