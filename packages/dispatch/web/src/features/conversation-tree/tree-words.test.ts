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

test("an accepted proposal reads accepted, a waiting one proposed, a replaced one overtaken, and a live row nothing", () => {
  expect(
    (["settled", "proposed", "overtaken", "live"] as const).map((state) =>
      stateWord("requirement", state)
    )
  ).toEqual(["accepted", "proposed", "overtaken", ""]);
});

test("a row that was rejected, withdrawn or deleted reads that word, whatever its kind", () => {
  expect(
    (["rejected", "withdrawn", "deleted"] as const).map((state) => stateWord("post", state))
  ).toEqual(["rejected", "withdrawn", "deleted"]);
});
