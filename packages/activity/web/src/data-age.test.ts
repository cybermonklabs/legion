import { expect, test } from "bun:test";
import type { Receipt } from "../../shared/contract";
import { dataAge } from "./data-age";

const now = Date.parse("2025-01-02T12:00:00.000Z");

function receipt(publishedAt: number, ageLimitSeconds?: number): Receipt {
  return {
    scope: { kind: "project", project: "DEMO" },
    window: { from: "2025-01-01T00:00:00.000Z", to: "2025-01-02T00:00:00.000Z" },
    label: "DEMO",
    generation: "g",
    publishedAt: new Date(publishedAt).toISOString(),
    coverage: [{ source: "intervals", host: null, through: null, state: "complete", detail: null }],
    refreshError: null,
    ...(ageLimitSeconds === undefined ? {} : { ageLimitSeconds }),
  };
}

test("fresh data states how old it may get in normal running", () => {
  expect(dataAge(receipt(now - 2 * 60_000, 400), now)).toEqual({
    old: false,
    text: "In normal running, at most 7 min old.",
  });
});

test("data past its age limit is marked old", () => {
  expect(dataAge(receipt(now - 12 * 60_000 - 5_000, 400), now)).toEqual({
    old: true,
    text: "Old data: 12 min old. In normal running, at most 7 min old.",
  });
});

test("the limit itself is not old yet", () => {
  expect(dataAge(receipt(now - 400_000, 400), now)?.old).toBe(false);
  expect(dataAge(receipt(now - 401_000, 400), now)?.old).toBe(true);
});

test("a receipt without an age limit states none", () => {
  expect(dataAge(receipt(now - 12 * 60_000), now)).toBeNull();
});
