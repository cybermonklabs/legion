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

test("data past its age limit is marked old, with its age rounded up as the limit is", () => {
  expect(dataAge(receipt(now - 12 * 60_000 - 5_000, 400), now)).toEqual({
    old: true,
    text: "Old data: 13 min old. In normal running, at most 7 min old.",
  });
});

test("the page states the limit in whole minutes, rounded up, and marks old only past them", () => {
  // A limit of 400 s reads as 7 min, so data is old only past 7 min, never "6 min old" against
  // "at most 7 min".
  for (const seconds of [400, 401, 420])
    expect(dataAge(receipt(now - seconds * 1_000, 400), now)).toEqual({
      old: false,
      text: "In normal running, at most 7 min old.",
    });
  expect(dataAge(receipt(now - 421_000, 400), now)).toEqual({
    old: true,
    text: "Old data: 8 min old. In normal running, at most 7 min old.",
  });
  // A limit of 141 s is not understated as 2 min.
  expect(dataAge(receipt(now - 142_000, 141), now)).toEqual({
    old: false,
    text: "In normal running, at most 3 min old.",
  });
  expect(dataAge(receipt(now - 181_000, 141), now)?.text).toBe(
    "Old data: 4 min old. In normal running, at most 3 min old."
  );
});

test("a receipt without an age limit states none", () => {
  expect(dataAge(receipt(now - 12 * 60_000), now)).toBeNull();
});
