import { expect, test } from "bun:test";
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

const DEPTH = Number(process.env.LEGION_TEST_SESSION_DEPTH ?? 2);
const SHARES: Readonly<Record<StartName, number>> = {
  idle: 1,
  "a full row": 3,
  "a page half given": 3,
  "just connected": 3,
  "a read for a gap": 3,
  "a read beside a lost list": 3,
  "a sign-in beside all else": 5,
  "an ask for the list beside all else": 5,
  "a whole list beside all else": 5,
  "an ask for the list beside a whole one": 5,
  "a remembered list on its way": 3,
  "a remembered list beside two unsaved ones": 3,
  "a marked wish without a saved list": 3,
  "a marked whole-list retry": 3,
  "a restored-topic save already finished": 3,
  "the first page on its way": 3,
  "a handled copy beside two open ones": 3,
  "a read service behind open mail": 3,
  "a lower list with its fan-out row": 3,
  "a late first page beside a newer try": 3,
  "a copy of a mailbox that stands again beside its first read": 3,
  "a second word on a mailbox that stands again behind an older page": 3,
  "a mailbox that stands again behind mail from before the connection": 3,
  "a removal on its way to the host": 3,
  "a whole list beside an unsaved removal": 3,
  "a long wait beside a later try": 3,
  "reads without an answer beside a place that is answered lower": 3,
  "a place whose tries before the last are answered lower": 3,
  "a put-off message behind a mailbox that came and went": 3,
  "a refusal beside a mailbox that came and went": 3,
  "a refusal that has to wait": 3,
  "a handled message before the first page of a new connection": 3,
  "a change that was overtaken twice beside a sign-in": 3,
  "a change beside the sign-in that takes its place": 3,
  "a change that has found no list twice": 3,
  "a read that has found no list twice": 3,
  "a refused read whose mail has all come": 3,
  "an end beside a follow that waited for two minutes": 3,
  "two pages that each name a wait": 3,
  "a message whose mode the host takes no more": 3,
  "a gap behind new rights and an open copy": 3,
  "a connection after another one": 3,
  "a read that waits since it named a mailbox": 3,
  "a message that was hidden from the page that went over it": 3,
};
const RESTORED: ReadonlySet<StartName> = new Set<StartName>([
  "a remembered list on its way",
  "a remembered list beside two unsaved ones",
]);

for (const start of STARTS) {
  for (let part = 1; part <= SHARES[start]; part += 1) {
    const of = SHARES[start];
    test(`from ${start}, share ${part} of ${of}: no order of ${DEPTH} events breaks a promise`, () => {
      const { found, reached } = searchOrders(start, DEPTH, { part, of });
      expect(Object.fromEntries(found)).toEqual({});
      if (DEPTH < 3 || PAIR_STARTS.has(start) || RESTORED.has(start)) return;
      expect(REACHES.filter((what) => !reached.has(what))).toEqual([]);
    });
  }
  test(`from ${start}: two states that the search takes for one go on alike`, () => {
    const { pairs, different } = compareTwins(start, 2, 40);
    expect(different).toEqual([]);
    expect(pairs).toBeGreaterThan(0);
  });
}

test("each two things that can be open at once are open in one of the starts", () => {
  const held = new Set(STARTS.flatMap((start) => pairsOf(openIn(startAt(start)))));
  expect(pairsOf(new Set(KINDS)).filter((pair) => !held.has(pair))).toEqual([]);
});
