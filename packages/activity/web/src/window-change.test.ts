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

test("a paged list keeps the previous answer for a change of window from a later page, never for a move between its pages", () => {
  const firstPage = {
    scope: { kind: "project", project: "DEMO" },
    window: { hours: 24 },
    offset: 0,
  };
  const laterPage = { ...firstPage, offset: 50 };
  const sameWindow = previousWindow(["list", firstPage], ["offset"]);
  expect(sameWindow("page 2", { queryKey: ["list", laterPage] })).toBeUndefined();
  const newWindow = previousWindow(["list", { ...firstPage, window: { hours: 168 } }], ["offset"]);
  expect(newWindow("page 2", { queryKey: ["list", laterPage] })).toBe("page 2");
});
