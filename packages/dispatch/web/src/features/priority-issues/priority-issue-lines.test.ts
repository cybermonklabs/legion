import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";

import { wallClock } from "../issue-page/plan-filter/gantt-time";
import { timelineRead } from "../issue-page/timeline/timeline-fixture";
import {
  dayWords,
  forecastPiece,
  lineDay,
  milestoneLines,
  namesTasks,
  sameForecasts,
  stateFacets,
  statePieces,
  stateRisk,
  summaryOf,
} from "./priority-issue-lines";
import { movedOrder } from "./priority-issues-model";

const ACTOR = { id: "ann", kind: "user" } as MilestoneRead["updated_by"];
const TOKYO = wallClock("Asia/Tokyo");
const PACIFIC = wallClock("America/Los_Angeles");

function milestone(id: string, extra: Partial<MilestoneRead> = {}): MilestoneRead {
  return {
    ask_details: [],
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id,
    issue_details: [],
    issues: [],
    missing_tasks: [],
    name: `Milestone ${id}`,
    omitted_issues: 0,
    order: Number(id.replace(/\D/gu, "")) || 0,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [],
    updated_at: "2027-01-01T00:00:00Z",
    updated_by: ACTOR,
    waits_for: { asks: [], issues: [], milestones: [], omitted_asks: 0, omitted_issues: 0 },
    ...extra,
  };
}

const at = (iso: string) => Date.parse(iso);
const WAITS_ONE: MilestoneRead["waits_for"] = {
  asks: [],
  issues: ["CORE-1"],
  milestones: [],
  omitted_asks: 0,
  omitted_issues: 0,
};

test("a day with no time is late only once that day has ended where the reader is, and Tokyo ends it before the Pacific", () => {
  const due = [milestone("m1", { due_date: "2027-01-05" })];
  const lastHourInTokyo = at("2027-01-05T14:30:00Z");
  const nextDayInTokyo = at("2027-01-05T15:30:00Z");
  expect(milestoneLines(due, undefined, lastHourInTokyo, TOKYO, "ann")[0]?.late).toBe(false);
  const late = milestoneLines(due, undefined, nextDayInTokyo, TOKYO, "ann")[0];
  expect(late).toMatchObject({ daysLate: 1, late: true });
  expect(milestoneLines(due, undefined, nextDayInTokyo, PACIFIC, "ann")[0]?.late).toBe(false);
  const words = dayWords("Asia/Tokyo", nextDayInTokyo);
  expect(late === undefined ? undefined : lineDay(late, words)).toEqual({
    text: "Late 1 day, due Tue 5 Jan",
    tone: "late",
  });
});

test("a done milestone is never late, and says how many days after its day it was done", () => {
  const lines = milestoneLines(
    [milestone("m1", { done_at: "2027-01-07T03:00:00Z", due_date: "2027-01-05" })],
    undefined,
    at("2027-01-20T00:00:00Z"),
    TOKYO,
    "ann"
  );
  const line = lines[0];
  expect(line).toMatchObject({ daysLate: 2, done: true, late: false });
  expect(summaryOf(lines)).toMatchObject({ done: 1, late: 0, total: 1 });
  expect(statePieces({ kind: "read", lines })).toEqual([{ text: "1 of 1 done" }]);
  const words = dayWords("Asia/Tokyo", at("2027-01-20T00:00:00Z"));
  expect(line === undefined ? undefined : lineDay(line, words).text).toBe(
    "Done Thu 7 Jan, 2 days late"
  );
});

test("before its day a milestone that waits for open issues says so without red, even when those issues have no day", () => {
  const lines = milestoneLines(
    [
      milestone("m1", {
        due_date: "2027-01-09",
        waits_for: {
          asks: [],
          issues: ["CORE-1", "CORE-2", "CORE-3"],
          milestones: [],
          omitted_asks: 0,
          omitted_issues: 0,
        },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann"
  );
  expect(lines[0]).toMatchObject({ late: false, waits: 3 });
  const pieces = statePieces({ kind: "read", lines });
  expect(pieces.some((piece) => piece.tone === "late")).toBe(false);
  const lateLines = milestoneLines(
    [milestone("m1", { due_date: "2027-01-03", waits_for: WAITS_ONE })],
    undefined,
    at("2027-01-05T00:00:00Z"),
    PACIFIC,
    "ann"
  );
  expect(statePieces({ kind: "read", lines: lateLines })).toEqual([
    { text: "0 of 1 done" },
    { text: "1 late", tone: "late" },
  ]);
});

test("a question waits for the reader only while it is open and asked of them", () => {
  const ask = (id: string, recipient: string, state: "answered" | "open" | "resolved") => ({
    id,
    issue_key: "CORE-9",
    recipient,
    state,
    title: `Question ${id}`,
  });
  const lines = milestoneLines(
    [
      milestone("m1", {
        ask_details: [
          ask("a1", "ann", "open"),
          ask("a2", "bob", "open"),
          ask("a3", "ann", "answered"),
        ],
        waits_for: {
          asks: ["a1", "a2", "a3"],
          issues: [],
          milestones: [],
          omitted_asks: 0,
          omitted_issues: 0,
        },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann"
  );
  expect(lines[0]?.forYou.map((one) => one.id)).toEqual(["a1"]);
  expect(lines[0]?.asksOthers).toBe(1);
  expect(statePieces({ kind: "read", lines })).toEqual([
    { text: "0 of 1 done" },
    { text: "1 waiting on you", tone: "you" },
  ]);
  const bob = milestoneLines(
    [
      milestone("m1", {
        ask_details: [ask("a2", "bob", "resolved")],
        waits_for: { ...WAITS_ONE, asks: ["a2"], issues: [] },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "bob"
  );
  expect(bob[0]).toMatchObject({ asksOthers: 0, forYou: [] });
});

test("an owner's blocked mark counts as blocked and is not red before the day", () => {
  const lines = milestoneLines(
    [
      milestone("m1", {
        due_date: "2027-02-01",
        status: "blocked",
        status_note: "waits for a vendor",
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann"
  );
  expect(summaryOf(lines)).toMatchObject({ blocked: 1, late: 0 });
  expect(stateFacets({ kind: "read", lines })).toEqual(["Not late", "Blocked"]);
});

test("the lines keep the milestones' own order and the next one is the first not done", () => {
  const lines = milestoneLines(
    [
      milestone("m3", { expected_at: "2027-01-09T10:00:00Z" }),
      milestone("m1", { done_at: "2027-01-02T00:00:00Z" }),
      milestone("m2", { due_date: "2027-01-08" }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann"
  );
  expect(lines.map((line) => line.id)).toEqual(["m1", "m2", "m3"]);
  expect(summaryOf(lines).next?.id).toBe("m2");
  expect(lines.every((line) => line.forecast === undefined)).toBe(true);
});

test("sorting by state puts late first, then blocked, then questions for the reader; unread rows last", () => {
  const now = at("2027-01-05T00:00:00Z");
  const late = milestoneLines(
    [milestone("m1", { due_date: "2027-01-01" })],
    undefined,
    now,
    TOKYO,
    "ann"
  );
  const blocked = milestoneLines(
    [milestone("m1", { status: "blocked" })],
    undefined,
    now,
    TOKYO,
    "ann"
  );
  const quiet = milestoneLines([milestone("m1")], undefined, now, TOKYO, "ann");
  const risks = [
    stateRisk({ kind: "read", lines: late }),
    stateRisk({ kind: "read", lines: blocked }),
    stateRisk({ kind: "read", lines: quiet }),
    stateRisk({ kind: "reading" }),
  ];
  expect([...risks].sort((one, other) => other - one)).toEqual(risks);
  expect(stateFacets({ kind: "read", lines: [] })).toEqual(["No milestones"]);
  expect(stateFacets({ kind: "unknown" })).toEqual(["Milestones not known"]);
});

test("a milestone that names tasks asks for the timeline read; one that names none does not", () => {
  expect(namesTasks([milestone("m1")])).toBe(false);
  expect(namesTasks([milestone("m1"), milestone("m2", { tasks: ["t1"] })])).toBe(true);
});

test("days read as weekday, day and month, with a year only when it is neither this year nor last December", () => {
  const words = dayWords("Asia/Tokyo", at("2027-01-05T00:00:00Z"));
  expect(words.date("2027-01-04")).toBe("Mon 4 Jan");
  expect(words.date("2028-01-04")).toBe("Tue 4 Jan 2028");
  expect(words.date("2026-12-31")).toBe("Thu 31 Dec");
  expect(words.date("2026-11-30")).toBe("Mon 30 Nov 2026");
  expect(words.at(at("2027-01-04T20:00:00Z"))).toBe("Tue 5 Jan");
});

test("a move places the issue where the one it lands on was", () => {
  expect(movedOrder(["A", "B", "C", "D"], "D", "B")).toEqual(["A", "D", "B", "C"]);
  expect(movedOrder(["A", "B", "C", "D"], "A", "C")).toEqual(["B", "C", "A", "D"]);
  expect(movedOrder(["A", "B"], "A", "Z")).toEqual(["A", "B"]);
});

test("an expected day after the due day is likely late and red before the day; without a due day a passed expected day is late", () => {
  const now = at("2027-01-05T00:00:00Z");
  const words = dayWords("Asia/Tokyo", now);
  const lines = milestoneLines(
    [
      milestone("m1", { due_date: "2027-01-08", expected_at: "2027-01-09T03:00:00Z" }),
      milestone("m2", { expected_at: "2027-01-03T03:00:00Z" }),
      milestone("m3", { due_date: "2027-01-08", expected_at: "2027-01-06T03:00:00Z" }),
    ],
    undefined,
    now,
    TOKYO,
    "ann"
  );
  expect(lines.map(({ late, likelyLate }) => [late, likelyLate])).toEqual([
    [false, true],
    [true, false],
    [false, false],
  ]);
  expect(lines.map((line) => lineDay(line, words))).toEqual([
    { text: "Due Fri 8 Jan, expected Sat 9 Jan", tone: "late" },
    { text: "Late 2 days, expected Sun 3 Jan", tone: "late" },
    { text: "Due Fri 8 Jan, expected Wed 6 Jan" },
  ]);
  expect(statePieces({ kind: "read", lines })).toEqual([
    { text: "0 of 3 done" },
    { text: "1 late", tone: "late" },
    { text: "1 likely late", tone: "late" },
  ]);
  expect(stateFacets({ kind: "read", lines })).toEqual(["Late", "Likely late"]);
});

test("a milestone names what it needs: issues outside it by key, open milestones by their place in the issue", () => {
  const lines = milestoneLines(
    [
      milestone("m1"),
      milestone("m2", {
        issue_details: [
          { closed_at: null, due_date: null, key: "CORE-121", status: "todo", title: "Own work" },
        ],
        issues: ["CORE-121"],
        waits_for: {
          ...WAITS_ONE,
          issues: ["CORE-121", "CORE-130", "CORE-131"],
          milestones: ["m1"],
          omitted_issues: 2,
        },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann"
  );
  expect(lines[1]).toMatchObject({
    waitsIssues: ["CORE-130", "CORE-131"],
    waitsMilestones: [1],
    waitsMore: 0,
  });
  const afterDone = milestoneLines(
    [
      milestone("m1", { done_at: "2027-01-02T00:00:00Z" }),
      milestone("m2", { waits_for: { ...WAITS_ONE, issues: [], milestones: ["m1"] } }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann"
  );
  expect(afterDone[1]?.waitsMilestones).toEqual([]);
});

test("a forecast that says late counts the milestone as likely late, in red; one on time, sooner or missing does not", () => {
  const due = "2027-01-10";
  const lines = milestoneLines(
    [
      milestone("m1", { due_date: due }),
      milestone("m2", { due_date: due }),
      milestone("m3", { due_date: due }),
      milestone("m4", { done_at: "2027-01-02T00:00:00Z", due_date: due }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    new Map([
      ["m1", { at: at("2028-01-12T00:00:00Z"), late: true }],
      ["m2", { at: at("2027-01-08T00:00:00Z"), late: false, sooner: true }],
      ["m3", { missing: "CORE-9 has unfinished tasks without a forecast" }],
      ["m4", { at: at("2027-01-12T00:00:00Z"), late: true }],
    ])
  );
  expect(lines.map((line) => line.likelyLate)).toEqual([true, false, false, false]);
  expect(summaryOf(lines).likelyLate).toBe(1);
  const days = dayWords("Asia/Tokyo", at("2027-01-05T00:00:00Z"));
  const pieces = lines.map((line) => forecastPiece(line, days));
  expect(pieces[0]?.tone).toBe("late");
  expect(pieces[0]?.text).toBe("At the speed so far: Wed 12 Jan 2028");
  expect(pieces[1]?.tone).toBeUndefined();
  expect(pieces[1]?.text).toEndWith(" or sooner");
  expect(lines[2]?.forecast).toEqual({ missing: "CORE-9 has unfinished tasks without a forecast" });
  expect(pieces[2]).toEqual({
    text: "No forecast: CORE-9 has unfinished tasks without a forecast",
    tone: "quiet",
  });
  expect(lines[3]?.forecast).toBeUndefined();
  expect(pieces[3]).toBeUndefined();
});

test("two reads of the forecasts are the same only when every milestone's forecast is", () => {
  const one = new Map([
    ["m1", { at: 1, late: false }],
    ["m2", { missing: "no tasks" }],
  ]);
  expect(sameForecasts(one, new Map(one))).toBe(true);
  expect(sameForecasts(undefined, one)).toBe(false);
  expect(sameForecasts(one, new Map([...one, ["m1", { at: 1, late: true }]]))).toBe(false);
  expect(sameForecasts(one, new Map([...one, ["m2", { missing: "other" }]]))).toBe(false);
  expect(sameForecasts(one, new Map([["m1", { at: 1, late: false }]]))).toBe(false);
});

test("a forecast reaches the line also when the issue's timeline is read", () => {
  const lines = milestoneLines(
    [milestone("m1", { due_date: "2027-01-10" })],
    timelineRead([]),
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    new Map([["m1", { at: at("2027-01-12T00:00:00Z"), late: true }]])
  );
  expect(lines[0]).toMatchObject({ forecast: { late: true }, likelyLate: true });
});
