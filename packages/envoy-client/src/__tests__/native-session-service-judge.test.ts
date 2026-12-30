import { afterEach, expect, mock, spyOn, test } from "bun:test";
import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import {
  A,
  B,
  bench,
  HOUR,
  lost,
  openLost,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";
import { Ledger } from "../../test/native/session-mail/ledger";
import { coversList } from "../../test/native/session-mail/service-order-gaps";
import { counted, isBaseLost } from "../../test/native/session-mail/service-order-reader";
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
import type { Moment } from "../../test/native/session-mail/types";

const OTHER = "f".repeat(32);

const BASES: {
  name: string;
  isLost: boolean;
  play: (
    all: ReturnType<typeof bench>,
    first: SessionListBase,
    empty: Moment
  ) => Promise<SessionListBase>;
}[] = [
  { name: "names the list in force", isLost: false, play: async (_, first) => first },
  {
    name: "names the number in force with another write",
    isLost: true,
    play: async (_, first) => ({ ...first, write: OTHER }),
  },
  {
    name: "lies above the list in force",
    isLost: true,
    play: async (_, first) => ({ ...first, list_seq: 2n }),
  },
  {
    name: "lies below the list in force and stands in the log",
    isLost: false,
    play: async ({ program }, base) => {
      await program.stored({ start: false, base, add: [B] });
      return base;
    },
  },
  {
    name: "lies below the list in force, where the log has another write",
    isLost: true,
    play: async ({ program }, base) => {
      await program.stored({ start: false, base, add: [B] });
      return { ...base, write: OTHER };
    },
  },
  {
    name: "lies below the list in force, at a number that the log has let go by its age",
    isLost: false,
    play: async ({ program, pass }, base) => {
      await pass(HOUR);
      await program.stored({ start: false, base, add: [B] });
      await pass(71 * HOUR);
      return { ...base, write: OTHER };
    },
  },
  {
    name: "names the older number of a list that went back in",
    isLost: true,
    play: async ({ service, program }, first, empty) => {
      service.restore({ log: empty.log });
      service.growLog(2n);
      await program.list({ start: false, base: first, add: [B] });
      expect(service.list(SESSION)).toMatchObject({ write: first.write, list_seq: 3n });
      return first;
    },
  },
  {
    name: "was kept by the log's new identity and is the records' list in force",
    isLost: false,
    play: async ({ service }, first, empty) => {
      service.restore({ log: empty.log });
      service.growLog(2n);
      service.restore({ log: service.moment().log }, { log: "log-2" });
      return first;
    },
  },
  {
    name: "lies above what the log's new identity has kept",
    isLost: true,
    play: async ({ service }, first, empty) => {
      service.restore({ log: empty.log }, { log: "log-2" });
      return first;
    },
  },
  {
    name: "is known only to a copy of the records that does not count",
    isLost: true,
    play: async ({ service, program }, first) => {
      const { log } = service.moment();
      const { list } = await program.stored({ start: false, base: first, add: [B] });
      service.restore({ log, records: service.moment().records }, { records: "records-2" });
      return list;
    },
  },
];

test.each(BASES)("the judge says whether a base is lost that $name", async ({ isLost, play }) => {
  const all = bench();
  const empty = all.service.moment();
  const base = await play(all, await all.program.signIn(), empty);
  const moment = all.service.moment();
  expect(isBaseLost(moment, base, all.clock.now(), counted(moment))).toBe(isLost);
});

const GAPS: {
  name: string;
  covers: boolean;
  gap: SessionMailPageGap;
  known?: number[];
  fanoutAt?: number;
}[] = [
  { name: "an unknown start 72 hours before", covers: true, gap: openLost(0) },
  { name: "an unknown start later than that", covers: false, gap: openLost(1) },
  { name: "a known start without a recovery", covers: false, gap: lost(0) },
  { name: "a known start after a recovery", covers: true, gap: lost(0), known: [START] },
  { name: "a start after the recovery's", covers: false, gap: lost(1), known: [START] },
  {
    name: "an unknown start by the time of a recovery",
    covers: true,
    gap: openLost(72 * HOUR),
    known: [START],
  },
  {
    name: "an unknown start after the time of a recovery",
    covers: false,
    gap: openLost(72 * HOUR + 1),
    known: [START],
  },
  { name: "the time of fan-out's gap", covers: true, gap: lost(-5), fanoutAt: START - 5 },
  { name: "a time after fan-out's gap", covers: false, gap: lost(-4), fanoutAt: START - 5 },
  {
    name: "another kind of gap",
    covers: false,
    gap: { ...openLost(0), kind: "went_back" },
  },
];

test.each(GAPS)("the judge says whether a gap tells a lost list with $name", (row) => {
  const { covers, gap, known = [], fanoutAt } = row;
  expect(coversList(gap, START, { known, fanoutAt })).toBe(covers);
});

const confirmed = [list(), list(), checkpoint(1), add(B), beat(), checkpoint(2)];
const wentBack = [
  ...confirmed,
  list(),
  { kind: "fanout-held" } as const,
  list(),
  restore(2, ["log"]),
  grow(8),
  { kind: "fanout-reads" } as const,
  remove(B),
];

test.each([
  {
    name: "a topic was taken off it",
    events: [
      ...confirmed,
      { kind: "deny-topic", topic: A } as const,
      list(),
      restore(2, ["log", "records"]),
      grow(8),
      beat(),
      message(36),
      restore(1, ["log", "records", "fanout"], ["log"]),
      mail(),
    ],
  },
  {
    name: "it went back into the log",
    events: [...wentBack, message(39), restore(1, ["log", "records"], ["log"]), remove(A)],
  },
])(
  "one gap tells a gap of fan-out and the end of the log with the list, after $name",
  async ({ events }) => {
    expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
      findings: [],
      invalid: false,
    });
  }
);

test("a confirmed list is told as lost whose number another list has had for 72 hours", async () => {
  const events = [
    ...confirmed.slice(0, 5),
    second,
    restore(0, ["log"], ["log"]),
    add(B),
    restore(1, ["log", "records", "fanout"]),
    time(6),
    mail(1),
    time(66),
    list(),
  ];
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
});

afterEach(() => mock.restore());

test("the judge reports one gap for two losses that begins with the later one", async () => {
  const { noteFound } = Ledger.prototype;
  const events = [
    ...wentBack,
    restore(1, ["log", "records"], ["log"]),
    time(1),
    message(39),
    mail(),
  ];
  expect(await replayServiceOrder(events, "fanout-events")).toMatchObject({
    findings: [],
    invalid: false,
  });
  spyOn(Ledger.prototype, "noteFound").mockImplementation(function (this: Ledger, session, losses) {
    const since = Math.max(...losses.map((loss) => loss.since));
    return noteFound.call(
      this,
      session,
      losses.map((loss) => ({ ...loss, since }))
    );
  });
  const { findings } = await replayServiceOrder(events, "fanout-events");
  expect(findings.map((finding) => finding.check)).toEqual(["confirmed-loss"]);
});
