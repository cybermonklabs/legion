// Job: Give row-limits.ts a polling row that already uses the required short bound.
import { expect, test } from "bun:test";
import { fileURLToPath } from "node:url";

import { limitsOfFiles, refusedLimits } from "../row-limits";
import { eventually } from "./bounded-subprocess";

const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));
const thisFile = "__tests__/row-limits-polling.test.ts";

test("a STAYS polling row uses the harnessChild bound and states no guard", async () => {
  await eventually("a state that already holds", () => true, "harnessChild");
  const limits = limitsOfFiles(e2eDirectory, [thisFile]);
  expect(limits.map(({ waitsFor, bound, stated }) => [waitsFor, bound, stated])).toEqual([
    [["`eventually`"], "harnessChild", undefined],
  ]);
  expect(refusedLimits(limits, e2eDirectory)).toEqual([]);
});
