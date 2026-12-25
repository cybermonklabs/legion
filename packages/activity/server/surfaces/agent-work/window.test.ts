import { expect, test } from "bun:test";
import { iso, type SelectionRead } from "../../selection";
import { snapAgentWorkRead } from "./window";

const minute = 60_000;
const day = Date.UTC(2026, 0, 2);

function selection(from: number, to: number): SelectionRead {
  return {
    from,
    to,
    observedAt: day + 62 * minute,
    scoped: "scoped AS (SELECT 1)",
    bindings: { from, to, project: "DEMO" },
    receipt: {
      scope: { kind: "project", project: "DEMO" },
      label: "DEMO",
      generation: "fixture",
      window: { from: iso(from), to: iso(to) },
      publishedAt: iso(day + 62 * minute),
      refreshError: null,
      coverage: [],
    },
  };
}

test("rounds outward to complete UTC quarter hours and reports the actual bounds", () => {
  const read = selection(day + 19 * minute, day + 51 * minute);
  const snapped = snapAgentWorkRead(read, { from: day + 1, to: day + 62 * minute });
  expect(snapped.receipt.window).toEqual({
    from: iso(day + 15 * minute),
    to: iso(day + 60 * minute),
  });
  expect([snapped.bindings.from, snapped.bindings.to]).toEqual([
    day + 15 * minute,
    day + 60 * minute,
  ]);
  expect(snapped.bindings.project).toBe("DEMO");
  expect(read.from).toBe(day + 19 * minute);
});

test("labels a request in the open quarter without including earlier completed data", () => {
  const read = selection(day + 60 * minute + 1, day + 62 * minute);
  const snapped = snapAgentWorkRead(read, { from: day, to: read.to });
  expect(snapped.from).toBe(snapped.to);
  expect(snapped.receipt.window).toEqual(read.receipt.window);
  expect(snapped.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "agent work window", state: "unknown" })
  );
});
