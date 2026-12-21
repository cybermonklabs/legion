import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { probesOfFiles, refusedProbes } from "../zero-wait-probes";

// A loop whose number of turns is one zero-wait read decides a path as a branch does: read before
// the page has drawn the elements, it runs no turn, and the assertions inside it never run. The
// row "phone status labels are readable and closed issues load from the Status filter" of
// e2e/issues-table.e2e.ts loops over `strip.getByRole("button").all()` right after `page.goto`,
// with only a `toHaveCount(0)` before it, which holds on a page that has drawn nothing. Run with a
// line that prints the loop's length, it read 0 buttons on 6 of 6 runs in the `iphone` project,
// and the row passed each time without reading one label. This file holds the check of
// e2e/zero-wait-probes.ts to such loops.
const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));
const fixture = "__tests__/fixtures/zero-wait-loops.fixture.ts";
const fixtureProbes = probesOfFiles(e2eDirectory, [fixture]);

test("a loop over a zero-wait read of the page's elements is refused at its line", () => {
  expect(refusedProbes(fixtureProbes).map(({ probe }) => [probe.line, probe.name])).toEqual([
    [19, "all"],
    [21, "all"],
    [25, "allTextContents"],
  ]);
});
