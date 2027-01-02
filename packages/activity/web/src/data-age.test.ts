import { expect, test } from "bun:test";
import type { Receipt } from "../../shared/contract";
import { ageAgainstLimit, dataAge, span } from "./data-age";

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

test("an age and its limit are whole minutes rounded up, and old only past the limit as shown", () => {
  const before = (ms: number) => new Date(now - ms).toISOString();
  expect(ageAgainstLimit(before(420_000), 400, now)).toEqual({
    ageMinutes: 7,
    limitMinutes: 7,
    old: false,
  });
  expect(ageAgainstLimit(before(421_000), 400, now)).toEqual({
    ageMinutes: 8,
    limitMinutes: 7,
    old: true,
  });
  expect(ageAgainstLimit(before(-60_000), 30, now)).toEqual({
    ageMinutes: 0,
    limitMinutes: 1,
    old: false,
  });
});

test("fresh data states its age", () => {
  expect(dataAge(receipt(now - 2 * 60_000, 400), now)).toEqual({ old: false, text: "2 min old" });
});

test("data past its age limit is marked old, with its age rounded up as the limit is", () => {
  expect(dataAge(receipt(now - 12 * 60_000 - 5_000, 400), now)).toEqual({
    old: true,
    text: "Old data: 13 min old, normally under 7 min",
  });
});

test("the page states the limit in whole minutes, rounded up, and marks old only past them", () => {
  // A limit of 400 s reads as 7 min, so data is old only past 7 min, never "6 min old" against
  // "at most 7 min".
  for (const seconds of [400, 401, 420])
    expect(dataAge(receipt(now - seconds * 1_000, 400), now)).toEqual({
      old: false,
      text: "7 min old",
    });
  expect(dataAge(receipt(now - 421_000, 400), now)).toEqual({
    old: true,
    text: "Old data: 8 min old, normally under 7 min",
  });
  // A limit of 141 s is not understated as 2 min.
  expect(dataAge(receipt(now - 142_000, 141), now)).toEqual({
    old: false,
    text: "3 min old",
  });
  expect(dataAge(receipt(now - 181_000, 141), now)?.text).toBe(
    "Old data: 4 min old, normally under 3 min"
  );
});

// Fails if the age counts from the publication: the data ends at its refresh's cut, minutes earlier.
test("the age counts from the data's end, not from its publication", () => {
  const late = {
    ...receipt(now - 60_000, 400),
    dataThrough: new Date(now - 12 * 60_000).toISOString(),
  };
  expect(dataAge(late, now)).toEqual({
    old: true,
    text: "Old data: 12 min old, normally under 7 min",
  });
  // A receipt from a server that states no data end counts from the publication.
  expect(dataAge(receipt(now - 60_000, 400), now)).toEqual({
    old: false,
    text: "1 min old",
  });
});

// Fails if a long age is written in minutes ("35804 min old") instead of hours or days.
test("a long age reads in hours, then days", () => {
  expect(span(59)).toBe("59 min");
  expect(span(60)).toBe("1 h");
  expect(span(30 * 60 + 59)).toBe("30 h");
  expect(span(48 * 60)).toBe("2 days");
  expect(span(35_804)).toBe("24 days");
});

test("a receipt without an age limit states none", () => {
  expect(dataAge(receipt(now - 12 * 60_000), now)).toBeNull();
});

// Fails if the age line measures from the generation while the page shows older surface data:
// the page would say "1 min old" beside "This page's data is from ..." hours earlier.
test("a surface page with older data counts its age from that data", () => {
  const older = {
    ...receipt(now - 60_000, 400),
    surfaceData: {
      dataFrom: new Date(now - 2 * 3_600_000).toISOString(),
      reason: "its refresh step failed",
      completeFrom: null,
    },
  };
  expect(dataAge(older, now)).toEqual({
    old: true,
    text: "Old data: 2 h old, normally under 7 min",
  });
  // A page with no data yet states no age; one that only loads earlier days counts from the
  // generation.
  expect(
    dataAge(
      { ...older, surfaceData: { dataFrom: null, reason: "not prepared", completeFrom: null } },
      now
    )
  ).toBeNull();
  expect(
    dataAge(
      {
        ...older,
        surfaceData: { dataFrom: null, reason: null, completeFrom: "2025-01-01T00:00:00.000Z" },
      },
      now
    )
  ).toEqual({ old: false, text: "1 min old" });
});
