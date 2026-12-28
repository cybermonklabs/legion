import { expect, test } from "bun:test";
import type { Selection } from "../../shared/contract";
import { previousWindow } from "./window-change";

test("a placeholder only ignores the window of the selection", () => {
  const before = {
    scope: { kind: "project", project: "DEMO" },
    window: { hours: 24 },
  } satisfies Selection;
  const after = { ...before, window: { hours: 168 } } satisfies Selection;
  const usePrevious = previousWindow(["x", after, { window: "keep" }]);
  expect(usePrevious("old answer", { queryKey: ["x", before, { window: "keep" }] })).toBe(
    "old answer"
  );
  expect(
    usePrevious("old answer", { queryKey: ["x", before, { window: "another" }] })
  ).toBeUndefined();
});
