import { expect, test } from "bun:test";

import type { RowKind } from "./assemble";
import { stateWord } from "./tree-words";

test("a requirement or a check that is gone reads rejected; a post, a question or a constraint that is gone reads deleted", () => {
  const kinds: readonly RowKind[] = ["requirement", "check", "post", "question", "constraint"];
  expect(kinds.map((kind) => stateWord(kind, "gone"))).toEqual([
    "rejected",
    "rejected",
    "deleted",
    "deleted",
    "deleted",
  ]);
});

test("each other state reads its own word, whatever the kind", () => {
  expect(
    (["settled", "proposed", "overtaken", "rejected", "withdrawn", "deleted", "live"] as const).map(
      (state) => stateWord("requirement", state)
    )
  ).toEqual(["accepted", "proposed", "overtaken", "rejected", "withdrawn", "deleted", ""]);
});
