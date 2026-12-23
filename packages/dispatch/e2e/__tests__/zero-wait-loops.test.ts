import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { probesOfFiles, refusedProbes } from "../zero-wait-probes";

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
