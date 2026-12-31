import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { A, B, bench, C, HOUR, SESSION } from "../../test/native/session-mail/bench";
import { Calls } from "../../test/native/session-mail/calls";
import { Ledger } from "../../test/native/session-mail/ledger";
import { Lists } from "../../test/native/session-mail/lists";
import type { Store } from "../../test/native/session-mail/service-order-events";
import {
  type CleanOrder,
  findsFault,
  findsNothing,
  type PlantedFault,
} from "../../test/native/session-mail/service-order-judged";
import { ConfirmedLists } from "../../test/native/session-mail/service-order-lists";
import { gapsIn, readOn } from "../../test/native/session-mail/service-order-reader";
import {
  add,
  beat,
  checkpoint,
  deny,
  grow,
  list,
  mail,
  recoveries,
  restore,
  second,
  time,
} from "../../test/native/session-mail/service-order-words";
import { noList } from "../../test/native/session-mail/view";

afterEach(() => mock.restore());

const { serve } = Calls.prototype;
const { noteFound, view } = Ledger.prototype;
const { change } = Lists.prototype;
const signIn = [list(), list()];
const both: Store[] = ["log", "records"];

const full = [beat(), ...recoveries("log", 1, 2), ...recoveries("mailboxes", 1, 31)];

const lacking = [
  {
    how: "the log's new identity",
    events: [...signIn, restore(0, ["log"], ["log"]), grow(1), restore(0, ["log"])],
  },
  {
    how: "a newer entry below the copy's number",
    events: [
      ...signIn,
      checkpoint(1),
      grow(8),
      add(B),
      checkpoint(2),
      restore(1, ["log", "records", "fanout"]),
      second,
      list(1),
      list(1),
      add(C, 1),
      add(B, 1),
      restore(2, ["records"]),
    ],
  },
];

function givesPages() {
  spyOn(Calls.prototype, "serve").mockImplementation(function (this: Calls, call, ...rest) {
    const looks = spyOn(Ledger.prototype, "view").mockImplementation(function (
      this: Ledger,
      ...args
    ) {
      const seen = view.apply(this, args);
      return call.verb === "mail" ? { ...seen, isLacking: false } : seen;
    });
    const answer = serve.call(this, call, ...rest);
    looks.mockRestore();
    return answer;
  });
}

const ORDERS: CleanOrder[] = [
  { name: "the 33rd gap makes one of two older ones", mode: "public", events: full },
  {
    name: "a gap of a record that has ended by its age is none of the next record",
    events: [
      ...signIn,
      checkpoint(1),
      restore(1, ["log"], ["log"]),
      beat(),
      checkpoint(2),
      time(66),
      beat(),
      checkpoint(3),
      add(C),
      add(C),
      beat(),
      time(6),
      restore(3, ["log"]),
      restore(2, ["records"]),
      beat(),
    ],
  },
  {
    name: "a whole list goes in though the log brings back a last entry that has ended by its age",
    events: [...signIn, checkpoint(1), time(72), list(), restore(1, ["log"]), list()],
  },
  {
    name: "a heartbeat waits to take a closed topic off, and the list stands all the while",
    events: [...signIn, checkpoint(1), deny(A), grow(8), restore(1, ["log"]), beat(), mail()],
  },
  {
    name: "a heartbeat waits to take a closed topic off a list that only the copy in the records has",
    events: [...signIn, checkpoint(1), add(C), deny(A), restore(1, ["log"]), beat(), mail()],
  },
];

test.each(ORDERS)("the judge finds nothing where $name", findsNothing);

const FAULTS: PlantedFault[] = [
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
        const joined = record.gaps.find((gap) => !old.includes(gap));
        if (old.length === 32 && record.gaps.length === 32)
          record.gaps = record.gaps.map((gap) =>
            gap === joined ? { ...gap, since: gap.since + 3 } : gap
          );
      }),
  },
  {
    name: "a 33rd gap that makes one of two older ones, which goes to the end",
    check: "repeated-gap",
    mode: "public",
    events: full,
    plant: () =>
      spyOn(Ledger.prototype, "noteFound").mockImplementation(function (this: Ledger, ...args) {
        const old = this.record(args[0]).gaps;
        noteFound.apply(this, args);
        const record = this.record(args[0]);
        const joined = record.gaps.filter((gap) => !old.includes(gap)).slice(0, 1);
        if (old.length === 32 && record.gaps.length === 32)
          record.gaps = [...record.gaps.filter((gap) => !joined.includes(gap)), ...joined];
      }),
  },
  {
    name: "a whole list that answers an older `no_list`, and another list went in since",
    check: "last-write",
    events: [
      ...signIn,
      checkpoint(1),
      restore(1, both, both),
      beat(),
      list(),
      second,
      deny(A),
      beat(1),
      list(),
    ],
    plant: () =>
      spyOn(Lists.prototype, "change").mockImplementation(function (this: Lists, ...args) {
        const [session, asked, ...rest] = args;
        const { last_write } = noList(this.ledger.state, session, this.ledger.clock.now());
        return change.call(this, session, asked.whole ? { ...asked, last_write } : asked, ...rest);
      }),
  },
  ...lacking.map(({ how, events }) => ({
    name: `a page while a list with a closed topic has to go back into the log, known by ${how}`,
    check: "pending-floor" as const,
    events: [...events, deny(A), beat(), mail()],
    plant: givesPages,
  })),
  {
    name: "a heartbeat that says nothing of a closed topic",
    check: "closed-topic",
    events: [...signIn, deny(A), beat()],
    plant: () => spyOn(Lists.prototype, "takeOff").mockReturnValue(true),
  },
  {
    name: "a closed topic that a change adds",
    check: "closed-topic",
    events: [...signIn, deny(B), add(B)],
    plant: () =>
      spyOn(Lists.prototype, "change").mockImplementation(function (this: Lists, ...args) {
        const { state } = this.ledger;
        const rules = state.topicRules;
        state.topicRules = new Map();
        const answer = change.apply(this, args);
        state.topicRules = rules;
        return answer;
      }),
  },
];

test.each(FAULTS)("the judge reports $name", findsFault);

test("a record that has ended by its age has no gaps any more", async () => {
  const { service, program, clock } = bench();
  await program.signIn();
  service.restore({ log: service.moment().log }, { log: "log-2" });
  await program.known();
  const now = clock.now();
  expect(gapsIn(service.moment(), now + 72 * HOUR - 1).size).toBe(1);
  expect(gapsIn(service.moment(), now + 72 * HOUR).size).toBe(0);
});

test.each([
  { what: "young", records: "records-1", age: 0, first: 0n, isDue: true },
  { what: "of other records", records: "records-0", age: 0, first: 0n, isDue: false },
  { what: "of 71 hours, and let go", records: "records-1", age: 71, first: 2n, isDue: false },
  { what: "of 70 hours, and let go", records: "records-1", age: 70, first: 2n, isDue: true },
  { what: "of 72 hours, and not let go", records: "records-1", age: 72, first: 1n, isDue: true },
])(
  "a new list that rests on another one than fan-out's row, which is $what, has a gap to come: $isDue",
  async ({ records, age, first, isDue }) => {
    const { service, program, store, clock } = bench();
    const base = await program.signIn();
    const before = service.moment();
    const second = await program.stored({ start: false, base, add: [B] });
    const row = service.moment().fanout.rows.get(SESSION);
    if (row === undefined) throw new Error("fan-out has no row");
    service.restore({ log: before.log, records: before.records, fanout: before.fanout });
    service.growLog(2n);
    await program.stored({ start: false, base, add: [C] });
    store(1);
    const now = clock.now();
    const moment = service.moment();
    moment.log.writes = [{ through: first, at: now - 72 * HOUR }];
    const read = { log_id: "log-1", log_seq: 2n };
    const reader = { read, row: { ...row, writtenAt: now - age * HOUR, takenUnder: records } };
    const lists = new ConfirmedLists();
    lists.confirm(second.list);
    lists.read(moment, reader, 0n, now);
    expect(lists.shown(moment, readOn(reader, moment), now).untold.size).toBe(isDue ? 1 : 0);
  }
);
