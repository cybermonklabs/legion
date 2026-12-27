import { expect, test } from "bun:test";

import { findDrawingRead } from "./backlink-count-read-time";

const at = (seconds: number) => Date.parse("2026-01-01T00:00:00Z") + Math.round(seconds * 1_000);
const line = (endedAtMs: number, elapsedMs: number, path = "/api/v1/issues/ACME-1") =>
  `time=${new Date(endedAtMs).toISOString()} level=INFO msg="dispatch: request" method=GET path=${path} elapsed_ms=${elapsedMs}`;
const read = (endedAtMs: number, elapsedMs: number, count: number) => ({
  count,
  endedAtMs,
  startedAtMs: endedAtMs - elapsedMs,
});

test("the read that drew a count may have begun before B's notice of it", () => {
  const log = [line(at(10.528), 592), line(at(10.573), 36)].join("\n");
  const reads = [read(at(10.528), 592, 6), read(at(10.573), 36, 6)];
  expect(findDrawingRead(log, "ACME-1", at(10.47), at(10.554), 6, reads)).toEqual({
    elapsedMs: 592,
    startAfterNoticeMs: -534,
  });
});

test("the read that drew a count may have ended before B's notice of it", () => {
  const log = [line(at(14.235), 20), line(at(14.241), 22), line(at(14.262), 9)].join("\n");
  const twoPages = [read(at(14.235), 20, 7), read(at(14.241), 22, 8), read(at(14.262), 9, 8)];
  expect(findDrawingRead(log, "ACME-1", at(14.252), at(14.25), 8, twoPages)).toEqual({
    elapsedMs: 22,
    startAfterNoticeMs: -33,
  });
});

test("a read that answered another count, or ended after the drawing, drew nothing", () => {
  const log = [
    line(at(14.235), 162),
    line(at(14.29), 35),
    line(at(14.295), 12, "/api/v1/issues/ACME-1/events"),
  ].join("\n");
  const find = (reads: ReturnType<typeof read>[], drawnAtMs = at(14.3)) =>
    findDrawingRead(log, "ACME-1", at(14.252), drawnAtMs, 8, reads);
  expect(find([read(at(14.235), 162, 7), read(at(14.29), 35, 7)])).toBeUndefined();
  expect(find([read(at(14.29), 35, 8)], at(14.28))).toBeUndefined();
  expect(find([read(at(14.235), 162, 7), read(at(14.29), 35, 8)])).toEqual({
    elapsedMs: 35,
    startAfterNoticeMs: 3,
  });
});
