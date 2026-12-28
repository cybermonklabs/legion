import { expect, test } from "bun:test";
import { sourceAge } from "./source-age";

const now = Date.parse("2026-12-27T05:25:30.000Z");
const source = (observedAt: string | null, reason: string | null) => ({ observedAt, reason });
const minutes = (value: number) => new RegExp(`\\b${value} min\\b`);

test("a source read within the limit shows no age", () => {
  expect(
    sourceAge(source("2026-12-27T05:16:30.000Z", "the store did not answer"), 600, now, "Merges")
  ).toBeNull();
});

test("a source read past the limit shows its name, when it was read, its age and why", () => {
  const text = sourceAge(
    source("2026-12-27T02:16:00.000Z", "its refresh failed: the store did not answer"),
    600,
    now,
    "Merges"
  );
  expect(text).toContain("Merges");
  expect(text).toContain("27 Dec, 02:16");
  expect(text).toContain("3 h 10 min old");
  expect(text).toContain("its refresh failed: the store did not answer");
});

test("a source with no reason shows its name, when it was read and its age", () => {
  const text = sourceAge(source("2026-12-27T02:16:00.000Z", null), 600, now, "Grades");
  expect(text).toContain("Grades");
  expect(text).toContain("27 Dec, 02:16");
  expect(text).toContain("3 h 10 min old");
});

test("a source read under an hour past the limit shows its age in minutes", () => {
  const text = sourceAge(source("2026-12-27T05:00:00.000Z", null), 600, now, "Grades");
  expect(text).toMatch(minutes(26));
  expect(text).not.toContain(" h ");
});

test("a source that was never read says so with its reason, whatever the limit", () => {
  for (const limit of [600, undefined]) {
    const text = sourceAge(source(null, "its refresh took longer than 60 s"), limit, now, "Merges");
    expect(text).toContain("Merges");
    expect(text).toContain("its refresh took longer than 60 s");
  }
  expect(sourceAge(source(null, null), 600, now, "Merges")).toContain("Merges");
});

test("a reason that ends with a full stop is not given a second one", () => {
  const read = sourceAge(
    source("2026-12-27T02:16:00.000Z", "The activity data refresh failed."),
    600,
    now,
    "Sessions"
  );
  const never = sourceAge(source(null, "The activity data refresh failed."), 600, now, "Sessions");
  for (const text of [read, never]) {
    expect(text).toContain("The activity data refresh failed");
    expect(text).not.toContain("..");
  }
});

test("a receipt that states no limit shows no age for a source that was read", () => {
  expect(
    sourceAge(
      source("2026-12-27T02:16:00.000Z", "the store did not answer"),
      undefined,
      now,
      "Sessions"
    )
  ).toBeNull();
});
