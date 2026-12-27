import { expect, test } from "bun:test";
import { sourceAge } from "./source-age";

const now = Date.parse("2026-12-27T05:25:30.000Z");
const source = (observedAt: string | null, reason: string | null) => ({ observedAt, reason });

test("a source read within the limit shows no age", () => {
  // Read 9 min before now, against a limit of 10 min.
  expect(
    sourceAge(source("2026-12-27T05:16:30.000Z", "the store did not answer"), 600, now, "Merges")
  ).toBeNull();
});

test("a source read past the limit shows when it was read, its age and why", () => {
  expect(
    sourceAge(
      source("2026-12-27T02:16:00.000Z", "its refresh failed: the store did not answer"),
      600,
      now,
      "Merges"
    )
  ).toBe(
    "Merges as of 27 Dec, 02:16 UTC, 190 min old: its refresh failed: the store did not answer."
  );
});

test("a source with no reason shows only when it was read and its age", () => {
  expect(sourceAge(source("2026-12-27T02:16:00.000Z", null), 600, now, "Grades")).toBe(
    "Grades as of 27 Dec, 02:16 UTC, 190 min old."
  );
});

test("the age and the limit are whole minutes rounded up, and the limit itself is not old", () => {
  const edge = Date.parse("2026-12-27T12:00:00.000Z");
  // A limit of 400 s reads as 7 min, so 420 s old is not old yet and 421 s old is 8 min old.
  expect(
    sourceAge(source(new Date(edge - 420_000).toISOString(), null), 400, edge, "Calls")
  ).toBeNull();
  expect(sourceAge(source(new Date(edge - 421_000).toISOString(), null), 400, edge, "Calls")).toBe(
    "Calls as of 27 Dec, 11:52 UTC, 8 min old."
  );
  // A limit of 141 s is not understated as 2 min.
  expect(
    sourceAge(source(new Date(edge - 180_000).toISOString(), null), 141, edge, "Calls")
  ).toBeNull();
  expect(sourceAge(source(new Date(edge - 181_000).toISOString(), null), 141, edge, "Calls")).toBe(
    "Calls as of 27 Dec, 11:56 UTC, 4 min old."
  );
});

test("a source that was never read shows no age", () => {
  expect(
    sourceAge(source(null, "the last refresh did not prepare it"), 600, now, "Sessions")
  ).toBeNull();
});

test("a receipt that states no limit shows no age", () => {
  expect(
    sourceAge(
      source("2026-12-27T02:16:00.000Z", "the store did not answer"),
      undefined,
      now,
      "Sessions"
    )
  ).toBeNull();
});
