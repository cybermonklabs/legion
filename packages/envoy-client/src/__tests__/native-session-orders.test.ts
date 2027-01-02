import { expect, test } from "bun:test";
import { EVENTS } from "../../test/native/session-orders/events";
import { KINDS, openIn, pairsOf } from "../../test/native/session-orders/open";
import { searchOrders } from "../../test/native/session-orders/search";
import {
  PAIR_STARTS,
  STARTS,
  type StartName,
  startAt,
} from "../../test/native/session-orders/starts";
import { compareTwins } from "../../test/native/session-orders/twins";
import { REACHES } from "../../test/native/session-orders/world";

const DEPTH = Number(process.env["LEGION_TEST_SESSION_DEPTH"] ?? 1);
const SECOND_PARTS = 10;
const PARTS = DEPTH === 1 ? 1 : EVENTS.length * (DEPTH === 2 ? 1 : SECOND_PARTS);
const TWIN_PARTS = 15;
const [share = 0, shares = 0] = (process.env["LEGION_TEST_SESSION_SHARE"] ?? "1/1")
  .split("/")
  .map(Number);
const DEEP_STARTS: readonly StartName[] = [
  "idle",
  "a full row",
  "a page half given",
  "just connected",
  "a read for a gap",
];
const REACHED_FROM: readonly StartName[] = [
  "a handled copy beside two open ones",
  "a refusal beside a mailbox that came and went",
];
if (![DEPTH, share, shares].every((one) => Number.isInteger(one) && one > 0) || share > shares)
  throw new Error("LEGION_TEST_SESSION_DEPTH is a number, _SHARE a pair such as 3/100");

interface Row {
  readonly name: string;
  readonly plays: () => void;
}

const ORDERS: readonly Row[] = Array.from({ length: PARTS }).flatMap((_, at) =>
  (DEPTH > 2 ? DEEP_STARTS : STARTS).map((start) => ({
    name: `from ${start}, part ${at + 1} of ${PARTS}: no order of ${DEPTH} events breaks a promise`,
    plays: () => {
      const { found } = searchOrders(start, DEPTH, { part: at + 1, of: PARTS });
      expect(Object.fromEntries(found)).toEqual({});
    },
  }))
);

const TWINS: readonly Row[] = Array.from({ length: TWIN_PARTS }).flatMap((_, at) =>
  STARTS.map((start) => ({
    name: `from ${start}, part ${at + 1} of ${TWIN_PARTS}: two states that the search takes for one go on alike`,
    plays: () => {
      const { pairs, different } = compareTwins(start, 2, PAIR_STARTS.has(start) ? 80 : 40, {
        part: at + 1,
        of: TWIN_PARTS,
      });
      expect(different).toEqual([]);
      expect(pairs).toBeGreaterThan(0);
    },
  }))
);

const REACHED: readonly Row[] = [
  {
    name: "each two things that can be open at once are open in one of the starts",
    plays: () => {
      const held = new Set(STARTS.flatMap((start) => pairsOf(openIn(startAt(start)))));
      expect(pairsOf(new Set(KINDS)).filter((pair) => !held.has(pair))).toEqual([]);
    },
  },
  {
    name: "the orders of one event reach each situation that the search is for",
    plays: () => {
      const reached = new Set(
        REACHED_FROM.flatMap((start) => [...searchOrders(start, 1).reached.keys()])
      );
      expect(REACHES.filter((what) => !reached.has(what))).toEqual([]);
    },
  },
];

for (const { name, plays } of [...ORDERS, ...(DEPTH === 2 ? TWINS : []), ...REACHED].filter(
  (_row, at) => at % shares === share - 1
))
  test(name, plays);
