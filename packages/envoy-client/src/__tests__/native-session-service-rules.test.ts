import { afterEach, mock, spyOn, test } from "bun:test";
import { A, B, C } from "../../test/native/session-mail/bench";
import { Ledger } from "../../test/native/session-mail/ledger";
import { Lists } from "../../test/native/session-mail/lists";
import type { Store } from "../../test/native/session-mail/service-order-events";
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
  deny,
  list,
  recoveries,
  restore,
  second,
  time,
} from "../../test/native/session-mail/service-order-words";
import { noList } from "../../test/native/session-mail/view";

afterEach(() => mock.restore());

const { noteFound } = Ledger.prototype;
const { change } = Lists.prototype;
const signIn = [list(), list()];
const both: Store[] = ["log", "records"];

const full = [beat(), ...recoveries("log", 1, 2), ...recoveries("mailboxes", 1, 31)];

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
