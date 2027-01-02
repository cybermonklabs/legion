import { expect, test } from "bun:test";

import { dayText, searchFilterCount, searchRequest } from "./search-filters";

test("Filter counts each chosen project and each other narrowing once", () => {
  expect(
    searchFilterCount({
      author: "alice",
      project: ["INFRA", "OPS"],
      status: "in_progress",
      updatedSince: "2026-11-01",
    })
  ).toBe(5);
  expect(searchFilterCount({ project: [] })).toBe(0);
  expect(searchFilterCount({})).toBe(0);
});

test("a chosen day reads in words, not as the date control writes it", () => {
  const words = dayText("2026-11-01", new Date(2026, 10, 6));

  expect(words).toContain("November");
  expect(words).toContain("1");
  expect(words).not.toContain("2026-11-01");
});

test("a day of another year carries that year, and one of this year does not", () => {
  const today = new Date(2026, 10, 6);

  expect(dayText("2026-11-01", today)).not.toContain("2026");
  expect(dayText("2025-11-01", today)).toContain("2025");
});

test("a value the date control cannot have written reads as it stands", () => {
  expect(dayText("whenever")).toBe("whenever");
});

test("the request carries each chosen filter under the route's own name", () => {
  expect(
    searchRequest({ author: "alice", project: ["INFRA", "OPS"], status: "needs_review" })
  ).toMatchObject({
    author: "alice",
    project: ["INFRA", "OPS"],
    status: "needs_review",
  });
  expect(searchRequest({})).toEqual({});
  expect(searchRequest({ project: [] })).toEqual({});
});

test("the day is sent as the instant its midnight began where the reader is", () => {
  const { from: since } = searchRequest({ updatedSince: "2026-11-01" });
  const sent = new Date(since ?? "");

  expect(since).toEndWith("Z");
  expect([sent.getFullYear(), sent.getMonth() + 1, sent.getDate(), sent.getHours()]).toEqual([
    2026, 11, 1, 0,
  ]);
});

test("the page's project rides as context and narrows nothing", () => {
  expect(searchRequest({}, "INFRA")).toEqual({ number_project: "INFRA" });
  expect(searchRequest({}, undefined)).toEqual({});
  expect(searchRequest({ project: ["LINUX"] }, "INFRA")).toEqual({
    number_project: "INFRA",
    project: ["LINUX"],
  });
});
