import { expect, test } from "bun:test";
import { sourceAge } from "./source-age";

const now = Date.parse("2026-12-27T05:25:30.000Z");
const source = (observedAt: string | null, reason: string | null) => ({ observedAt, reason });
const word = (value: number) => new RegExp(`\\b${value}\\b`);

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
  expect(text).toMatch(word(190));
  expect(text).toContain("its refresh failed: the store did not answer");
});

test("a source with no reason shows its name, when it was read and its age", () => {
  const text = sourceAge(source("2026-12-27T02:16:00.000Z", null), 600, now, "Grades");
  expect(text).toContain("Grades");
  expect(text).toContain("27 Dec, 02:16");
  expect(text).toMatch(word(190));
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

test("a source that shows its time with its reason does so within the limit and with no limit, and shows nothing without a reason", () => {
  const reason = "MLflow refused the read: HTTP 503";
  for (const limit of [600, undefined]) {
    const text = sourceAge(source("2026-12-27T05:23:00.000Z", reason), limit, now, "Record", {
      timeWithReason: true,
    });
    expect(text).toContain("Record");
    expect(text).toContain("27 Dec, 05:23");
    expect(text).toContain(reason);
  }
  expect(
    sourceAge(source("2026-12-27T05:23:00.000Z", null), 600, now, "Record", {
      timeWithReason: true,
    })
  ).toBeNull();
});

const readNow = "2026-12-27T05:23:00.000Z";
const readLong = "2026-12-27T02:16:00.000Z";

test("a source ages from its publication time, also when it was read just now with no error", () => {
  const published = {
    observedAt: readNow,
    version: "publication-7",
    publishedAt: "2026-12-27T01:40:00.000Z",
    reason: null,
  };
  const text = sourceAge(published, 600, now, "Merges");
  expect({
    clock: text?.includes("27 Dec, 01:40"),
    minutes: word(226).test(text ?? ""),
    readClock: text?.includes("27 Dec, 05:23"),
  }).toEqual({ clock: true, minutes: true, readClock: false });
  expect(
    sourceAge({ ...published, publishedAt: "2026-12-27T05:20:00.000Z" }, 600, now, "Merges")
  ).toBeNull();
});

test("a source whose publication time is null shows that its age is unknown, with its reason, and no age of its read", () => {
  const cases = [
    { observedAt: readLong, reason: "saved publication batch 73 disagrees" },
    { observedAt: readNow, reason: "saved publication batch 89 disagrees" },
  ];
  for (const { observedAt, reason } of cases) {
    const text = sourceAge({ observedAt, publishedAt: null, reason }, 600, now, "Merges");
    expect({
      observedAt,
      label: text?.includes("Merges"),
      reasons: cases.filter((item) => text?.includes(item.reason)).map((item) => item.reason),
      clock: /\d{2}:\d{2}/.test(text ?? ""),
      readMinutes: word(190).test(text ?? ""),
    }).toEqual({
      observedAt,
      label: true,
      reasons: [reason],
      clock: false,
      readMinutes: false,
    });
  }
});

test("a source from a server that sends no publication time ages from its read", () => {
  const text = sourceAge({ observedAt: readLong, reason: null }, 600, now, "Merges");
  expect([text?.includes("27 Dec, 02:16"), word(190).test(text ?? "")]).toEqual([true, true]);
});

test("a source with a publication time within the limit shows its reason once and no age, and nothing when it has no reason", () => {
  const reason = "two publications in this test's scope, so the age counts from the older one";
  const published = {
    observedAt: readNow,
    version: "publication-9",
    publishedAt: "2026-12-27T05:18:00.000Z",
    reason,
  };
  const shown = (text: string | null) => ({
    label: text?.includes("Merges"),
    reason: (text ?? "").split(reason).length - 1,
    clock: /05:18|05:23/.test(text ?? ""),
    minutes: word(7).test(text ?? ""),
  });
  expect(
    [600, undefined].map((limit) => shown(sourceAge(published, limit, now, "Merges")))
  ).toEqual([
    { label: true, reason: 1, clock: false, minutes: false },
    { label: true, reason: 1, clock: false, minutes: false },
  ]);
  expect(sourceAge({ ...published, reason: null }, 600, now, "Merges")).toBeNull();
  expect(
    [readLong, null].map(
      (publishedAt) =>
        (sourceAge({ ...published, publishedAt }, 600, now, "Merges") ?? "").split(reason).length -
        1
    )
  ).toEqual([1, 1]);
});
