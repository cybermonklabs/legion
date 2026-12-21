import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { probesOfFiles, refusedProbes } from "../zero-wait-probes";

// The check of e2e/zero-wait-probes.ts reads the discriminant of a `switch`, and a probe in a
// `case` decides the same path: `switch (true) { case await menu.isVisible(): ... }` runs the case
// on one instant's answer. Its header lists what it does not see, and a `case` is not in that
// list, so this file holds the check to it.
const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));
const fixture = "__tests__/fixtures/zero-wait-cases.fixture.ts";
const fixtureProbes = probesOfFiles(e2eDirectory, [fixture]);

test("a probe in a switch's case is refused at its line", () => {
  expect(refusedProbes(fixtureProbes).map(({ probe }) => [probe.line, probe.name])).toEqual([
    [16, "isVisible"],
  ]);
});
