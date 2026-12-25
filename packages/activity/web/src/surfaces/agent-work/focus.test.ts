import { expect, test } from "bun:test";
import { timelineHref } from "./focus";

test("returning to Timeline roots an explicit issue and keeps the time window", () => {
  const href = timelineHref(
    {
      scope: { kind: "roots", roots: ["DEMO-1", "DEMO-2"] },
      window: { from: "2026-01-02T00:00:00Z", to: "2026-01-02T03:00:00Z" },
    },
    "DEMO-7"
  );
  const url = new URL(href, "http://localhost");
  expect(url.pathname).toBe("/timeline");
  expect([...url.searchParams]).toEqual([
    ["from", "2026-01-02T00:00:00Z"],
    ["to", "2026-01-02T03:00:00Z"],
    ["root", "DEMO-7"],
  ]);
});

test("returning to Timeline keeps a multi-experiment scope and rolling window without an issue", () => {
  const href = timelineHref(
    { scope: { kind: "experiments", ids: ["example-a", "example-b"] }, window: { hours: 168 } },
    null
  );
  expect(href).toBe("/timeline?hours=168&experiment=example-a&experiment=example-b");
});
