import { describe, expect, test } from "bun:test";
import { controlSet, defaultListAddress } from "./list-declaration";
import {
  compareListBytes,
  compareListIssues,
  type ListMembership,
  type ListPosition,
  listIssuePredicate,
  listLogin,
} from "./list-order";
import { readListCapture } from "./list-test-capture";

// These rows require the real server capture. A missing capture fails; it is not a skipped
// proof or a synthetic substitute. The capture driver is e2e/capture-list-model.ts.
describe("the server's captured issue lists", () => {
  for (const { value: sort } of controlSet.sort.options) {
    for (const { value: group } of controlSet.group.options) {
      test(`${sort}/${group}: the comparator gives the server's exact order`, async () => {
        const capture = await readListCapture();
        const fixture = capture.orders.find(
          (row) => row.address.sort === sort && row.address.group === group
        );
        expect(fixture, `missing captured order ${sort}/${group}`).toBeDefined();
        if (fixture === undefined) throw new Error("missing captured order");
        const rows = fixture.answer.items ?? [];
        expect(rows.length).toBeGreaterThan(1);
        expect(
          [...rows].reverse().sort((a, b) => compareListIssues(a, b, fixture.address))
        ).toEqual(rows);
      });
    }
  }

  test("each captured filter keeps exactly the server's rows, including Unicode label and login cases", async () => {
    const capture = await readListCapture();
    expect(capture.filters.length).toBeGreaterThan(0);
    for (const fixture of capture.filters) {
      const matches = listIssuePredicate(fixture.address, {
        pinnedKeys: new Set(capture.pins),
        signedInLogin: capture.login,
        visibleProjects: fixture.answer.visible_projects,
      });
      const expected = [...capture.reference]
        .filter(matches)
        .sort((a, b) => compareListIssues(a, b, fixture.address))
        .slice(fixture.answer.offset, fixture.answer.offset + fixture.answer.limit);
      expect(
        expected.map((row) => row.key),
        fixture.name
      ).toEqual((fixture.answer.items ?? []).map((row) => row.key));
    }
  });
});

// Synthetic unit inputs below exercise comparison boundaries that a public create API cannot
// set (equal creation timestamps, for example). They are not the real-server fixture proof.
test("rank and project use bytes; priority ties use rank, creation time and ascending key", () => {
  const left: ListPosition = {
    key: "ALPHA-10",
    status: "todo",
    rank: "Z",
    resolved_priority: 1,
    created_at: "2026-01-01T00:00:00.12Z",
    updated_at: "2026-01-01T00:00:00Z",
  };
  const right: ListPosition = { ...left, key: "ALPHA-2" };
  expect(compareListBytes("Z", "a")).toBeLessThan(0);
  expect(compareListBytes("\u{10000}", "\ue000")).toBeGreaterThan(0);
  expect(compareListIssues(left, right, { group: "none", sort: "priority" })).toBeLessThan(0);
  expect(
    compareListIssues(
      left,
      { ...right, resolved_priority: null },
      { group: "none", sort: "priority" }
    )
  ).toBeLessThan(0);
  expect(
    compareListIssues(
      left,
      { ...right, created_at: "2026-01-01T00:00:00.123456Z" },
      { group: "none", sort: "rank" }
    )
  ).toBeLessThan(0);
  expect(
    compareListIssues({ ...left, key: "BRAVO-1", rank: "0" }, right, {
      group: "project",
      sort: "rank",
    })
  ).toBeGreaterThan(0);
});

test("newest timestamp sorts retain submilliseconds and break ties by descending key", () => {
  const left: ListPosition = {
    key: "ALPHA-2",
    status: "triage",
    rank: "Z",
    resolved_priority: null,
    created_at: "2026-01-01T00:00:00.123456Z",
    updated_at: "2026-01-01T00:00:00.123456Z",
  };
  const right: ListPosition = { ...left, key: "ALPHA-10" };
  for (const sort of ["-created", "-updated"] as const) {
    expect(compareListIssues(left, right, { group: "none", sort })).toBeLessThan(0);
    expect(
      compareListIssues(
        left,
        { ...right, created_at: "2026-01-01T00:00:00.12Z", updated_at: "2026-01-01T00:00:00.12Z" },
        { group: "none", sort }
      )
    ).toBeLessThan(0);
    expect(
      compareListIssues(
        left,
        { ...right, status: "done", resolved_priority: 0 },
        { group: "status", sort }
      )
    ).toBeLessThan(0);
    expect(
      compareListIssues(left, { ...right, resolved_priority: 0 }, { group: "priority", sort })
    ).toBeGreaterThan(0);
  }
});

test("membership uses Unicode simple label folding, ASCII-only logins, AND filters and reader pins", () => {
  const issue: ListMembership = {
    key: "ALPHA-1",
    status: "triage",
    labels: ["K", "Σ", "ß", "İ", "a.b[1]"],
    assignee: "bob",
    resolved_priority: null,
  };
  const reader = {
    visibleProjects: ["ALPHA"],
    signedInLogin: "bob",
    pinnedKeys: new Set(["ALPHA-1"]),
  };
  const matches = (fields: Partial<typeof defaultListAddress>, row = issue) =>
    listIssuePredicate({ ...defaultListAddress, ...fields }, reader)(row);
  expect(matches({ label: ["K", "ς", "ß", "İ", "a.b[1]"] })).toBe(true);
  for (const label of ["ss", "i", "ı", "aXb1"]) expect(matches({ label: [label] })).toBe(false);
  expect(matches({ label: ["k"] }, { ...issue, labels: ["K\n"] })).toBe(false);
  expect(matches({ label: ["\u0085k\u0085"] })).toBe(true);
  expect(matches({ label: ["\ufeffk"] })).toBe(false);
  expect(matches({ label: ["k"], nolabel: ["σ"] })).toBe(false);
  expect(matches({ view: "mine", assignee: "carol" })).toBe(true);
  expect(matches({ view: "triage", status: ["done"] })).toBe(true);
  expect(matches({ view: "pinned", priority: ["none"], assignee: "me" })).toBe(true);
  expect(matches({ assignee: "ME" })).toBe(false);
  expect(matches({ assignee: "BOB" })).toBe(true);
  expect(matches({ assignee: "NONE" }, { ...issue, assignee: "none" })).toBe(true);
  expect(matches({ assignee: "NONE" }, { ...issue, assignee: null })).toBe(false);
  expect(matches({ assignee: "none" }, { ...issue, assignee: null })).toBe(true);
  expect(matches({ view: "pinned" }, { ...issue, key: "ALPHA-2" })).toBe(false);
  expect(matches({}, { ...issue, key: "CHARLIE-1" })).toBe(false);
  expect(listLogin(" \u0085BOB\u0085 ")).toBe("bob");
  expect(listLogin("\ufeffBOB")).toBe("\ufeffbob");
  expect(listLogin("Kate")).not.toBe(listLogin("kate"));
});
