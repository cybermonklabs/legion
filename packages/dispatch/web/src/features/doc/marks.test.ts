import { expect, test } from "bun:test";
import { composerKindFor } from "./marks";

test("composerKindFor maps every selection-bar composer action", () => {
  expect(composerKindFor("comment")).toBe("comment");
  expect(composerKindFor("suggest")).toBe("suggestion");
  expect(composerKindFor("ask")).toBe("ask");
});
