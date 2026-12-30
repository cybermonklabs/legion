import { expect, test } from "bun:test";
import type { SessionListBase, SessionMailPageGap } from "@legion/contracts/envoy-native";
import {
  B,
  bench,
  HOUR,
  lost,
  openLost,
  SESSION,
  START,
} from "../../test/native/session-mail/bench";
import { coversList } from "../../test/native/session-mail/service-order-gaps";
import { counted, isBaseLost } from "../../test/native/session-mail/service-order-reader";
import type { Moment } from "../../test/native/session-mail/types";

const OTHER = "f".repeat(32);

/** @internal Each row says what happens after the sign-in, and which list the call names. `empty` is the moment before it. */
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
  recovered?: boolean;
  fanoutAt?: number;
}[] = [
  { name: "an unknown start 72 hours before", covers: true, gap: openLost(0) },
  { name: "an unknown start later than that", covers: false, gap: openLost(1) },
  { name: "a known start without a recovery", covers: false, gap: lost(0) },
  { name: "a known start after a recovery", covers: true, gap: lost(0), recovered: true },
  { name: "a start after this call", covers: false, gap: lost(1), recovered: true },
  { name: "the time of fan-out's gap", covers: true, gap: lost(-5), fanoutAt: START - 5 },
  { name: "a time after fan-out's gap", covers: false, gap: lost(-4), fanoutAt: START - 5 },
  {
    name: "another kind of gap",
    covers: false,
    gap: { ...openLost(0), kind: "went_back" },
  },
];

test.each(GAPS)("the judge says whether a gap tells a lost list with $name", (row) => {
  const { covers, gap, recovered = false, fanoutAt } = row;
  expect(coversList(gap, START, recovered, fanoutAt)).toBe(covers);
});
