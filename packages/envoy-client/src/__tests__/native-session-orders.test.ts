import { expect, test } from "bun:test";
import { searchOrders } from "../../test/native/session-orders/search";
import { STARTS, type StartName } from "../../test/native/session-orders/starts";
import { compareTwins } from "../../test/native/session-orders/twins";
import { REACHES } from "../../test/native/session-orders/world";

const DEPTH = Number(process.env.LEGION_TEST_SESSION_DEPTH ?? 2);
/** @internal Some of these situations need three events, so fewer do not promise them. */
const PROMISED = DEPTH < 3 ? [] : REACHES;
const SHARES: Readonly<Record<StartName, number>> = {
  idle: 1,
  "a full row": 3,
  "a page half given": 3,
  "just connected": 3,
  "a read for a gap": 3,
};

for (const start of STARTS) {
  for (let part = 1; part <= SHARES[start]; part += 1) {
    const of = SHARES[start];
    test(`from ${start}, share ${part} of ${of}: no order of ${DEPTH} events breaks a promise`, () => {
      const { found, reached } = searchOrders(start, DEPTH, { part, of });
      expect(Object.fromEntries(found)).toEqual({});
      expect(PROMISED.filter((what) => !reached.has(what))).toEqual([]);
    });
  }
  test(`from ${start}: two states that the search takes for one go on alike`, () => {
    const { pairs, different } = compareTwins(start, 2, 40);
    expect(different).toEqual([]);
    expect(pairs).toBeGreaterThan(0);
  });
}
