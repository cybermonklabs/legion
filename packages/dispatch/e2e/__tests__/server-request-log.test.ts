import { expect, test } from "bun:test";

import {
  backgroundBound,
  largestRollingMinute,
  parseRequestLines,
  serverTimestamp,
  totalsByPurpose,
} from "../server-request-log";

const epoch = Date.UTC(2026, 11, 5);
function line(at: number, extra = "web_browser=browser_1 web_tab=tab_1 web_read=background") {
  return `time=${new Date(epoch + at + 9_000).toISOString()} level=INFO msg="dispatch: request" method=GET path=/api/v1/issues/CORE-1/summary ${extra} started_at=${new Date(epoch + at).toISOString()}`;
}

function sample(count: number, extra?: string) {
  return Array.from({ length: count }, (_, at) => line(at * 100, extra)).join("\n");
}

test("121 starts of one browser fail, 120 pass, and two browsers keep separate windows", () => {
  expect(backgroundBound(parseRequestLines(sample(121)))).toMatchObject({
    complete: 121,
    maximum: 121,
    verdict: "FAIL",
  });
  expect(backgroundBound(parseRequestLines(sample(120)))).toMatchObject({
    maximum: 120,
    verdict: "PASS",
  });
  expect(
    backgroundBound(
      parseRequestLines(`${sample(60)}\n${sample(61, "web_browser=browser_2 web_read=background")}`)
    )
  ).toMatchObject({ maximum: 61, verdict: "PASS" });
});

test("the server start, not the line's completion or input order, supplies the rolling half-open window", () => {
  // By hand: [0, 60000) has 3 starts; [1, 60001) has 3; 60000 is outside the first window.
  expect(largestRollingMinute([60_000, 1, 0, 59_999])).toBe(3);
  expect(largestRollingMinute([0, 60_000])).toBe(1);
  const records = parseRequestLines([line(60_000), line(1), line(0), line(59_999)].join("\n"));
  expect(backgroundBound(records).maximum).toBe(3);
  expect(records[0].loggedAt).not.toBe(records[0].startedAt);
});

test("no line, no complete start, and any incomplete background line beside a complete one are UNKNOWN", () => {
  expect(backgroundBound([]).verdict).toBe("UNKNOWN");
  expect(
    backgroundBound(parseRequestLines(sample(121, "web_read=initial web_browser=browser"))).verdict
  ).toBe("UNKNOWN");
  for (const broken of [
    "web_read=background",
    'web_read=background web_browser=""',
    'web_read=background web_browser="not a token"',
    `web_read=background web_browser=${"x".repeat(257)}`,
  ]) {
    expect(backgroundBound(parseRequestLines(`${line(0)}\n${line(1, broken)}`))).toMatchObject({
      complete: 1,
      incomplete: 1,
      verdict: "UNKNOWN",
    });
  }
  for (const stamp of [
    "",
    "2026-02-30T00:00:00Z",
    "2026-12-05T24:00:00Z",
    "2026-12-05T00:00:00+24:00",
    "not-a-time",
  ]) {
    const broken = line(1).replace(/started_at=\S+/, `started_at="${stamp}"`);
    expect(backgroundBound(parseRequestLines(`${line(0)}\n${broken}`)).verdict).toBe("UNKNOWN");
  }
  const missing = line(1).replace(/ started_at=\S+/, "");
  expect(backgroundBound(parseRequestLines(`${line(0)}\n${missing}`)).verdict).toBe("UNKNOWN");
});

test("quoted tokens, dates, fractions and valid offsets agree with the production parser", () => {
  expect(
    backgroundBound(parseRequestLines(line(0, 'web_browser="browser_\\u0031" web_read=background')))
      .verdict
  ).toBe("UNKNOWN");
  expect(
    backgroundBound(parseRequestLines(line(0, 'web_browser="browser_1" web_read="background"')))
      .verdict
  ).toBe("PASS");
  expect(serverTimestamp("2026-12-05T01:00:00.123456789+01:00")).toBeCloseTo(epoch + 123.456789, 3);
  expect(serverTimestamp("2026-12-04T23:00:00-01:00")).toBe(epoch);
  expect(serverTimestamp("2024-02-29T00:00:00Z")).toBeDefined();
  expect(serverTimestamp("2025-02-29T00:00:00Z")).toBeUndefined();
  expect(serverTimestamp("2026-12-05T00:00:00+00:60")).toBeUndefined();
  expect(serverTimestamp("2026-12-05T00:00:00Zjunk")).toBeUndefined();
});

test("initial, interactive, write and legacy lines are counted separately, never as background", () => {
  const lines = parseRequestLines(
    [
      line(0),
      sample(121, "web_browser=browser_1 web_read=initial"),
      sample(121, "web_browser=browser_1 web_read=interactive"),
      line(1, "web_browser=browser_1 web_read=write"),
      line(2, ""),
      'time=2026-12-05T00:00:00Z msg="dispatch: request used the previous shared token"',
    ].join("\n")
  );
  expect(backgroundBound(lines)).toMatchObject({ complete: 1, maximum: 1, verdict: "PASS" });
  expect(totalsByPurpose(lines)).toEqual({
    background: 1,
    initial: 121,
    interactive: 121,
    none: 1,
    write: 1,
  });
});
