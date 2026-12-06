import { expect, test } from "bun:test";

import { readUnclipped } from "../unclipped";

// A row selected by the caller must not pass the batched box reading when the locator no
// longer matches it: the finding names the missing index rather than reading no row in silence.
test("the batched box reading reports an index with no matching element", () => {
  const findings = readUnclipped([], {
    checkHolder: true,
    indices: [0],
    named: 10,
    readsDown: true,
    readsEveryWord: false,
  });
  expect(findings).toEqual([
    {
      clips: ["index 0 names no element of the 0 the locator matched"],
      label: "index 0",
      over: null,
    },
  ]);
});
