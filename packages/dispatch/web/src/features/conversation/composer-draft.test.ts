import { expect, test } from "bun:test";

import { submittedAskOptions } from "./composer-draft";

// An option's description is Markdown, so a trim would read the opening indented code as a
// paragraph and nest the indented list's second item under its first. A description of
// whitespace alone is none. The label is one line, which trims, and an option with no label is no
// option.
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
