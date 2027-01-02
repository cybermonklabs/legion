import { expect, test } from "bun:test";
import { sourceAge } from "./source-age";

const now = Date.parse("2026-12-27T05:25:30.000Z");
const readNow = "2026-12-27T05:23:00.000Z";
const word = (value: number) => new RegExp(`\\b${value}\\b`);
const published = (publishedAt: string, reason: string | null = null) => ({
  observed_at: readNow,
  version: publishedAt,
  published_at: publishedAt,
  reason,
});

test("a source never read says so, with its reason when it has one", () => {
  const reason = "its refresh took longer than 60 s";
  const never = { observed_at: null, version: null, published_at: null, reason };
  expect(sourceAge(never, now, "Merges")).toBe(
    "Merges not read: its refresh took longer than 60 s."
  );
  expect(sourceAge({ ...never, reason: null }, now, "Merges")).toBe("Merges not read.");
});

test("a source ages from its publication time, never from its read", () => {
  const text = sourceAge(published("2026-12-27T01:40:00.000Z"), now, "Merges");
  expect(text).toBe("Merges as of 27 Dec, 01:40 UTC, 226 min old.");
  expect(text).not.toContain("05:23");
});

test("a recent publication still shows its age, rounded up to the whole minute, with its reason once", () => {
  const reason = "two publications serve this scope, so the age counts from the older one";
  const text = sourceAge(published("2026-12-27T05:18:00.000Z", reason), now, "Merges");
  expect(text).toBe(
    "Merges as of 27 Dec, 05:18 UTC, 8 min old: two publications serve this scope, so the age counts from the older one."
  );
  expect(text.split(reason)).toHaveLength(2);
});

test("a source whose publication time is null shows that its age is unknown, with its reason, and no time of its read", () => {
  const reason = "saved publication batch 73 disagrees";
  const text = sourceAge(
    { observed_at: readNow, version: null, published_at: null, reason },
    now,
    "Merges"
  );
  expect(text).toBe("Merges, age unknown: saved publication batch 73 disagrees.");
  expect(text).not.toMatch(/\d{2}:\d{2}/);
});

test("a reason that ends with a full stop is shown whole and not given a second one", () => {
  const reason = "The activity data refresh failed.";
  const read = sourceAge(published("2026-12-27T02:16:00.000Z", reason), now, "Sessions");
  const never = sourceAge(
    { observed_at: null, version: null, published_at: null, reason },
    now,
    "Sessions"
  );
  for (const text of [read, never]) {
    expect(text).toContain(reason);
    expect(text).not.toContain("..");
  }
  expect(read).toMatch(word(190));
});

test("a publication time later than the clock reads as 0 minutes old, never a negative age", () => {
  expect(sourceAge(published("2026-12-27T05:40:00.000Z"), now, "Calls")).toBe(
    "Calls as of 27 Dec, 05:40 UTC, 0 min old."
  );
});

test("a source that keeps its last good read after a failed one shows that read's time with the failure's reason, however recent", () => {
  const reason = "MLflow refused the read: HTTP 503";
  const text = sourceAge(published("2026-12-27T05:23:00.000Z", reason), now, "Record");
  expect(text).toBe(
    "Record as of 27 Dec, 05:23 UTC, 3 min old: MLflow refused the read: HTTP 503."
  );
});
