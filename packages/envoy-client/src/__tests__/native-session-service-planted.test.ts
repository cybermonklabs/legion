import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { B, C } from "../../test/native/session-mail/bench";
import { Calls } from "../../test/native/session-mail/calls";
import { Fanout } from "../../test/native/session-mail/fanout";
import { Ledger } from "../../test/native/session-mail/ledger";
import { Lists } from "../../test/native/session-mail/lists";
import {
  opening,
  type ServiceOrderEvent,
  type ServiceOrderFinding,
} from "../../test/native/session-mail/service-order-events";
import { replayServiceOrder } from "../../test/native/session-mail/service-order-search";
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

const { copy } = Fanout.prototype;
const { discover, noteFound, noteLostList, view } = Ledger.prototype;
const { change, takeOff } = Lists.prototype;
const { refusal } = Calls.prototype;
const signIn = [list(), list()];

function losesOpenStart(when: (before: number, after: number) => boolean): void {
  spyOn(Ledger.prototype, "noteLostList").mockImplementation(function (this: Ledger, ...args) {
    const record = this.record(args[0]);
    const before = record.gaps.length;
    const noted = noteLostList.apply(this, args);
    if (when(before, record.gaps.length))
      record.gaps = record.gaps.map(({ open_start: _, ...gap }) => gap);
    return noted;
  });
}

const forgetsWanted = () =>
  spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
    const seen = view.apply(this, args);
    return seen.wanted === undefined ? seen : { ...seen, isLogClosed: false };
  });

const forgetsNumber = () =>
  spyOn(Ledger.prototype, "discover").mockImplementation(function (this: Ledger, ...args) {
    const isSettled = discover.apply(this, args);
    const record = this.record(args[0]);
    if (record.whole_wanted !== undefined)
      record.whole_wanted = { ...record.whole_wanted, above: undefined };
    return isSettled;
  });

const later = [...signIn, second, list(1), checkpoint(1), add(B)];
const belowLost = [...later, restore(1, ["log", "records", "fanout"]), list(), add(C, 1)];

const FAULTS: {
  name: string;
  check: ServiceOrderFinding["check"];
  events: ServiceOrderEvent[];
  plant: () => void;
}[] = [
  {
    name: "a message that is copied by a list stored after it",
    check: "later-list",
    events: [...signIn, { kind: "fanout-held" }, message(10), list(), { kind: "fanout-reads" }],
    plant: () =>
      spyOn(Fanout.prototype, "copy").mockImplementation(function (this: Fanout, session, mail) {
        const { fanout, log } = this.ledger.state;
        const [row, newest] = [fanout.rows.get(session), log.lists.get(session)];
        if (row === undefined || newest === undefined) return copy.call(this, session, mail);
        fanout.rows.set(session, { ...newest, since: 0, isGapDue: row.isGapDue });
        const entry = copy.call(this, session, mail);
        fanout.rows.set(session, row);
        return entry;
      }),
  },
  {
    name: "a list request that is decided while the log is below the number of its wait",
    check: "pending-floor",
    events: [
      ...opening,
      grow(8),
      checkpoint(10),
      add(C),
      restore(1, ["log", "records", "fanout"]),
      second,
      list(1),
      list(1),
      checkpoint(11),
      restore(10, ["fanout"]),
      list(1),
      restore(11, ["fanout"]),
      list(1),
    ],
    plant: () =>
      spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
        const seen = view.apply(this, args);
        return seen.isRead ? { ...seen, isLacking: false, isLogClosed: false } : seen;
      }),
  },
  {
    name: "a heartbeat that is known although it finds a list that has to wait",
    check: "pending-floor",
    events: [...signIn, restore(0, ["log"], ["log"]), grow(1), restore(0, ["log"]), beat()],
    plant: () =>
      spyOn(Lists.prototype, "takeOff").mockImplementation(function (this: Lists, session) {
        const took = takeOff.call(this, session);
        spyOn(Ledger.prototype, "view").mockImplementationOnce(function (this: Ledger, ...args) {
          return { ...view.apply(this, args), isLacking: false };
        });
        return took;
      }),
  },
  {
    name: "a wait that is answered with another refusal than unavailable",
    check: "pending-floor",
    events: [...signIn, restore(0, ["log"], ["log"]), grow(1), restore(0, ["log"]), beat(), mail()],
    plant: () =>
      spyOn(Calls.prototype, "refusal").mockImplementation(function (this: Calls, verb, id, code) {
        return refusal.call(this, verb, id, verb === "mail" ? { code: "bad_request" } : code);
      }),
  },
  {
    name: "a list that goes in below the number of a lost one that a base has named",
    check: "pending-floor",
    events: belowLost,
    plant: forgetsWanted,
  },
  {
    name: "a list that goes in below the number of a lost one that no call has noted",
    check: "pending-floor",
    events: belowLost,
    plant: forgetsNumber,
  },
  {
    name: "a list that goes in below the number of a lost one that the record alone still names",
    check: "pending-floor",
    events: [...later, restore(1, ["log", "records"]), beat(), restore(1, ["fanout"]), add(C, 1)],
    plant: forgetsWanted,
  },
  {
    name: "a heartbeat that knows a list which had gone back into the log and is lost there again",
    check: "pending-floor",
    events: [
      ...signIn,
      checkpoint(1),
      restore(0, ["log", "fanout"], ["log", "fanout"]),
      checkpoint(2),
      grow(1),
      beat(),
      restore(1, ["records"]),
      restore(2, ["log"]),
      beat(),
    ],
    plant: () =>
      spyOn(Ledger.prototype, "view").mockImplementation(function (this: Ledger, ...args) {
        const seen = view.apply(this, args);
        const row = this.state.fanout.rows.get(args[0]);
        return row?.write_id === seen.current?.write_id ? { ...seen, isLacking: false } : seen;
      }),
  },
  {
    name: "two gaps that one call notes for one loss",
    check: "repeated-gap",
    events: [list(), restore(0, ["mailboxes"], ["mailboxes"]), mail()],
    plant: () =>
      spyOn(Ledger.prototype, "noteFound").mockImplementation(function (this: Ledger, ...args) {
        noteFound.apply(this, args);
        return noteFound.apply(this, args);
      }),
  },
  {
    name: "a gap at the first sign-in of a new session",
    check: "repeated-gap",
    events: signIn,
    plant: () =>
      spyOn(Lists.prototype, "change").mockImplementation(function (
        this: Lists,
        session,
        asked,
        ...rest
      ) {
        return change.call(this, session, { ...asked, new_session: false }, ...rest);
      }),
  },
  {
    name: "a loss that is told again after the log came back and lost nothing",
    check: "repeated-gap",
    events: [
      ...signIn,
      checkpoint(1),
      restore(0, ["log", "fanout"]),
      grow(2),
      restore(1, ["log"]),
      beat(),
      restore(1, ["log"]),
      beat(),
    ],
    plant: () =>
      spyOn(Ledger.prototype, "noteFound").mockImplementation(function (
        this: Ledger,
        session,
        losses
      ) {
        return this.record(session).gaps.length > 0
          ? this.noteLostList(session, losses)
          : noteFound.call(this, session, losses);
      }),
  },
  {
    name: "the gap of a new log identity that begins at the call",
    check: "confirmed-loss",
    events: [...opening, time(6), restore(1, ["log", "records"], ["log"]), mail()],
    plant: () =>
      spyOn(Ledger.prototype, "noteFound").mockImplementation(function (
        this: Ledger,
        session,
        losses
      ) {
        const since = this.clock.now();
        return noteFound.call(
          this,
          session,
          losses.map((loss) => ({ ...loss, since }))
        );
      }),
  },
  {
    name: "the gap of new records that hides its unknown start",
    check: "confirmed-loss",
    events: [...opening, restore(1, ["log", "records"], ["records"]), mail()],
    plant: () => losesOpenStart(() => true),
  },
  {
    name: "a joined gap that drops the unknown start of its parts",
    check: "confirmed-loss",
    events: [
      ...opening,
      checkpoint(7),
      restore(1, ["log", "records"]),
      mail(),
      checkpoint(10),
      restore(7, ["log", "records"]),
      beat(),
      add(C),
      restore(10, ["log", "records"]),
      mail(),
    ],
    plant: () => losesOpenStart((before, after) => before === after),
  },
  {
    name: "a message without a copy whose gap begins a millisecond after it",
    check: "message-loss",
    events: [
      ...signIn,
      message(10),
      { kind: "pass-time", ms: 1 },
      grow(1),
      checkpoint(2),
      restore(2, ["log"], ["log"]),
      mail(),
    ],
    plant: () => spyOn(Fanout.prototype, "copy").mockReturnValue(undefined),
  },
];

afterEach(() => mock.restore());

test.each(FAULTS)("the judge reports $name", async ({ check, events, plant }) => {
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
  plant();
  const { findings } = await replayServiceOrder(events, "fanout-events");
  expect(findings.map((finding) => finding.check)).toEqual([check]);
});
