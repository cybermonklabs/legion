import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { B, C, HOUR } from "../../test/native/session-mail/bench";
import { Ledger } from "../../test/native/session-mail/ledger";
import type { ServiceOrderEvent } from "../../test/native/session-mail/service-order-events";
import { replayServiceOrder } from "../../test/native/session-mail/service-order-search";
import {
  add,
  beat,
  checkpoint,
  grow,
  list,
  restore,
  second,
  time,
} from "../../test/native/session-mail/service-order-words";

afterEach(() => mock.restore());

const { discover, view } = Ledger.prototype;
const held: ServiceOrderEvent = { kind: "fanout-held" };
const reads: ServiceOrderEvent = { kind: "fanout-reads" };
const told = [list(), list(), time(72), list()];
const replaced = [...told, held, list()];
const toldAgain = [...replaced, time(6), restore(0, ["log"]), beat(), time(66), beat()];
const high = [list(), list(), checkpoint(1), held, grow(3), add(B)];
const ended = [time(6), beat(), time(66), second, list(1), list(1)];
const passed = [restore(1, ["log"]), grow(2), reads, beat()];
const unread = [
  list(),
  list(),
  checkpoint(1),
  grow(4),
  checkpoint(3),
  restore(1, ["log", "records", "fanout"]),
  add(B),
  checkpoint(2),
  restore(3, ["fanout"]),
  beat(),
];
const stands = [...unread, restore(2, ["fanout"]), grow(4), beat()];
const unreadAgain = [...stands, restore(2, ["log"]), restore(3, ["fanout"]), beat()];

const ORDERS: { name: string; events: ServiceOrderEvent[] }[] = [
  {
    name: "the number in fan-out's row is lost once more after a newer list was lost and has ended",
    events: toldAgain,
  },
  {
    name: "a list goes back in below a base above which a later list had gone in",
    events: [...high, add(C), restore(1, ["log"]), ...ended, ...passed],
  },
  {
    name: "a list goes back in below a base above which the service had put its list back",
    events: [
      ...high,
      restore(1, ["log"]),
      add(C),
      grow(4),
      add(C),
      restore(1, ["log"]),
      ...ended,
      ...passed,
    ],
  },
  {
    name: "a list goes back in below a base whose list had ended by its age",
    events: [...high, restore(1, ["log"]), add(C), ...ended, ...passed],
  },
  {
    name: "fan-out's store has brought its list back and loses it once more",
    events: [...stands, restore(3, ["fanout"]), beat()],
  },
  {
    name: "fan-out's store has gone back to before its list and loses it once more",
    events: [
      ...unread,
      held,
      restore(1, ["fanout"]),
      grow(4),
      beat(),
      restore(3, ["fanout"]),
      beat(),
    ],
  },
];

test.each(ORDERS)("the judge finds nothing where $name", async ({ events }) => {
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
});

const forgets = (isDue: (ledger: Ledger, session: string) => boolean) => () =>
  spyOn(Ledger.prototype, "discover").mockImplementation(function (this: Ledger, ...args) {
    const found = discover.apply(this, args);
    if (isDue(this, args[0])) delete this.record(args[0]).whole_wanted;
    return found;
  });
const forgetsAtRenewal = forgets((ledger, session) => {
  const current = ledger.current(session);
  return current !== undefined && current.log_seq > current.list.list_seq;
});

const forgetsNote = () =>
  spyOn(Ledger.prototype, "discover").mockImplementation(function (this: Ledger, ...args) {
    const found = discover.apply(this, args);
    delete this.record(args[0]).write_back;
    return found;
  });

const FAULTS: {
  name: string;
  check: "pending-floor" | "repeated-gap";
  events: ServiceOrderEvent[];
  plant: () => unknown;
}[] = [
  {
    name: "the number in fan-out's row that is told again before a program's list has gone in",
    check: "repeated-gap",
    events: [...told, beat()],
    plant: forgets(() => true),
  },
  {
    name: "the number in fan-out's row that is told again after the service itself has renewed an older list",
    check: "repeated-gap",
    events: [
      list(),
      list(),
      checkpoint(1),
      add(B),
      held,
      restore(0, ["log", "records"]),
      beat(),
      restore(1, ["log"]),
      grow(1),
      time(6),
      beat(),
      restore(0, ["log"]),
      time(6),
      beat(),
      time(66),
      beat(),
    ],
    plant: forgetsAtRenewal,
  },
  {
    name: "the number in fan-out's row that is told again while a newer list stands",
    check: "repeated-gap",
    events: [...replaced, beat()],
    plant: () =>
      spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
        const seen = view.apply(this, args);
        const row = this.state.fanout.rows.get(args[0])?.log_seq ?? 0n;
        const isOld = row > 0n && row < (seen.current?.log_seq ?? 0n);
        return { ...seen, isListLost: seen.isListLost || isOld };
      }),
  },
  {
    name: "the number in fan-out's row that is told again after its second gap",
    check: "repeated-gap",
    events: [...toldAgain, beat()],
    plant: forgets(({ state }) => state.log.last === 0n),
  },
  {
    name: "a list that goes in below a lost base after the service itself has renewed an older list",
    check: "pending-floor",
    events: [
      ...high,
      restore(1, ["log", "records"]),
      add(C),
      grow(4),
      time(6),
      beat(),
      restore(1, ["log"]),
      ...ended,
    ],
    plant: forgetsAtRenewal,
  },
  {
    name: "a lost list that is told again before it stands",
    check: "repeated-gap",
    events: [...unread, beat()],
    plant: forgetsNote,
  },
  {
    name: "a lost list that is told again although no call came while it stood",
    check: "repeated-gap",
    events: [...unread, restore(2, ["fanout"]), restore(3, ["fanout"]), beat()],
    plant: forgetsNote,
  },
  {
    name: "a lost list that is told again while it stands",
    check: "repeated-gap",
    events: [...stands, time(1), beat()],
    plant: () =>
      spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
        const seen = view.apply(this, args);
        const isOld = seen.record.gaps.some(({ since }) => since < this.clock.now() - 72 * HOUR);
        return { ...seen, isListLost: seen.isListLost || (seen.isRead && isOld) };
      }),
  },
  {
    name: "a lost list that is told again after its second gap",
    check: "repeated-gap",
    events: [...unreadAgain, beat()],
    plant: forgetsNote,
  },
];

test.each(FAULTS)("the judge reports $name", async ({ check, events, plant }) => {
  const play = async (order: ServiceOrderEvent[]) =>
    (await replayServiceOrder(order, "fanout-events")).findings.map((found) => found.check);
  expect(await play(events)).toEqual([]);
  plant();
  expect(await play(events.slice(0, -1))).toEqual([]);
  expect(await play(events)).toEqual([check]);
});
