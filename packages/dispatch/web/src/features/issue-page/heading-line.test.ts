import { expect, test } from "bun:test";

import { headingAt } from "./heading-line";

/**
 * Which group the heading line under the view row names (design part 5, `headingAt`): the group
 * whose own first line has scrolled under the row, so the group whose rows are at the top of the
 * column; none at a cold load, where the first group's first line stands in its own place; and
 * the next group's first line pushing the line up as it comes under it. Each case gives the tops
 * of the groups' first lines in the window, in reading order, under a row whose lower edge is at
 * 100 px, and a line 36 px tall.
 */

/** The line's choice over groups `ids` whose first lines stand at `tops`. */
function named(ids: readonly string[], tops: readonly number[]) {
  return headingAt({
    count: ids.length,
    edge: 100,
    height: 36,
    idAt: (index) => ids[index],
    topAt: (index) => tops[index] ?? Number.POSITIVE_INFINITY,
  });
}

test("at a cold load, where the first group's first line stands below the row, the line names nothing", () => {
  expect(named(["r1", "r2", "r3"], [300, 900, 1500])).toBeUndefined();
});

test("the line names the group whose first line has scrolled under the row, or stands at its edge", () => {
  expect(named(["r1", "r2", "r3"], [-500, 40, 700])).toEqual({ id: "r2", push: 0 });
  expect(named(["r1", "r2", "r3"], [-500, 100, 700])).toEqual({ id: "r2", push: 0 });
  expect(named(["r1", "r2", "r3"], [-1500, -900, -10])).toEqual({ id: "r3", push: 0 });
});

test("the next group's first line pushes the line up by as far as it has come under it", () => {
  // r2's first line is 20 px below the row, 16 px inside the 36 px line naming r1.
  expect(named(["r1", "r2", "r3"], [-500, 120, 700])).toEqual({ id: "r1", push: -16 });
  expect(named(["r1", "r2", "r3"], [-500, 136, 700])).toEqual({ id: "r1", push: 0 });
});

test("consecutive first lines of one group are that group, which the next group's pushes", () => {
  // The checks that serve no statement each start their group, the first of them its line.
  const ids = ["r1", "no-statement", "no-statement", "no-statement", "r2"];
  expect(named(ids, [-900, -300, -200, 110, 400])).toEqual({ id: "no-statement", push: 0 });
  expect(named(ids, [-900, -300, -200, -100, 110])).toEqual({ id: "no-statement", push: -26 });
});
