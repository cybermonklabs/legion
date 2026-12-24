import { expect, test } from "bun:test";

import { submittedAskOptions } from "./composer-draft";

test("an ask option keeps its description as written, has none for whitespace alone, and trims its label", () => {
  expect(
    submittedAskOptions([
      { description: "\n    code\n1) b  \n", id: 1, label: "  Ship  " },
      { description: "   - a\n   - b", id: 2, label: "Hold" },
      { description: " \n\t\n ", id: 3, label: "Drop" },
      { description: "Unlabelled", id: 4, label: " \n " },
    ])
  ).toEqual([
    { description: "\n    code\n1) b  \n", label: "Ship" },
    { description: "   - a\n   - b", label: "Hold" },
    { label: "Drop" },
  ]);
});
