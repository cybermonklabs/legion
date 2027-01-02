import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";

import { wallClock } from "../issue-page/plan-filter/gantt-time";
import type { MilestoneForecast } from "../issue-page/timeline/milestone-forecast";
import {
  dayWords,
  issueMilestonesOf,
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
const DAY = (at: number) => new Date(at).toISOString().slice(0, 10);

const NO_WAITS: MilestoneRead["waits_for"] = {
  asks: [],
  issues: [],
  milestone_details: [],
  milestones: [],
  omitted_asks: 0,
  omitted_issues: 0,
  omitted_milestones: 0,
};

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
    waits_for: NO_WAITS,
    waits_until: null,
    ...extra,
  };
}

const at = (iso: string) => Date.parse(iso);
const WAITS_ONE: MilestoneRead["waits_for"] = {
  ...NO_WAITS,
  issues: ["CORE-1"],
};

test("a day with no time is late only once that day has ended where the reader is, and Tokyo ends it before the Pacific", () => {
  const due = [milestone("m1", { due_date: "2027-01-05" })];
  const lastHourInTokyo = at("2027-01-05T14:30:00Z");
  const nextDayInTokyo = at("2027-01-05T15:30:00Z");
  expect(milestoneLines(due, undefined, lastHourInTokyo, TOKYO, "ann", DAY)[0]?.late).toBe(false);
  const late = milestoneLines(due, undefined, nextDayInTokyo, TOKYO, "ann", DAY)[0];
  expect(late?.late).toBe(true);
  expect(milestoneLines(due, undefined, nextDayInTokyo, PACIFIC, "ann", DAY)[0]?.late).toBe(false);
  expect(late?.day).toEqual([
    { text: "Late: due 2027-01-05.", tone: "late" },
    { text: " No estimate." },
  ]);
});

test("a done milestone is never late, and says how many days after its day it was done", () => {
  const lines = milestoneLines(
    [milestone("m1", { done_at: "2027-01-07T03:00:00Z", due_date: "2027-01-05" })],
    undefined,
    at("2027-01-20T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
  );
  const line = lines[0];
  expect(line).toMatchObject({ done: true, late: false });
  expect(summaryOf(lines)).toMatchObject({ done: 1, late: 0, total: 1 });
  expect(statePieces({ kind: "read", lines })).toEqual([{ text: "1 of 1 done" }]);
  expect(line?.day).toEqual([{ text: "Done 2027-01-07, 2 days late." }]);
});

test("before its day a milestone that waits for open issues says so without red, even when those issues have no day", () => {
  const lines = milestoneLines(
    [
      milestone("m1", {
        due_date: "2027-01-09",
        waits_for: { ...NO_WAITS, issues: ["CORE-1", "CORE-2", "CORE-3"] },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
  );
  expect(lines[0]).toMatchObject({ late: false, waits: 3 });
  const pieces = statePieces({ kind: "read", lines });
  expect(pieces.some((piece) => piece.tone === "late")).toBe(false);
  const lateLines = milestoneLines(
    [milestone("m1", { due_date: "2027-01-03", waits_for: WAITS_ONE })],
    undefined,
    at("2027-01-05T00:00:00Z"),
    PACIFIC,
    "ann",
    DAY
  );
  expect(statePieces({ kind: "read", lines: lateLines })).toEqual([
    { text: "0 of 1 done" },
    { text: "1 late", tone: "late" },
  ]);
});

test("a cross-issue wait names only open visible milestones and counts hidden ones", () => {
  const review = {
    done_at: null,
    due_date: null,
    expected_at: null,
    id: "review",
    issue_closed_at: null,
    issue_key: "SHIP-9",
    issue_status: "in_progress",
    issue_title: "Ship the image",
    missing: false,
    name: "Review",
    ref: "SHIP-9/review",
    status: null,
  } satisfies MilestoneRead["waits_for"]["milestone_details"][number];
  const detail = [
    review,
    { ...review, issue_key: "SHIP-10", ref: "SHIP-10/review", done_at: "2027-01-02T00:00:00Z" },
    {
      ...review,
      issue_key: "SHIP-11",
      ref: "SHIP-11/review",
      issue_closed_at: "2027-01-02T00:00:00Z",
    },
    { ...review, issue_key: "SHIP-12", ref: "SHIP-12/review", missing: true, name: null },
  ];
  const lines = milestoneLines(
    [
      milestone("m1", {
        waits_for: {
          ...WAITS_ONE,
          issues: [],
          milestones: detail.map(({ ref }) => ref),
          milestone_details: detail,
          omitted_milestones: 1,
        },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
  );
  expect(lines[0]).toMatchObject({
    day: [{ text: "No due day." }, { text: " No estimate." }],
    waits: 2,
    waitsForOtherMilestones: [{ ref: "SHIP-9/review", issueKey: "SHIP-9", name: "Review" }],
    waitsIssues: [],
    waitsMilestones: [],
    waitsMore: 1,
    waitsMoreMilestones: 1,
  });
});

test("a hidden-only milestone wait has a count in place of the empty plan message", () => {
  const lines = milestoneLines(
    [milestone("m1", { waits_for: { ...WAITS_ONE, issues: [], omitted_milestones: 1 } })],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
  );
  expect(lines[0]).toMatchObject({
    day: [{ text: "No due day." }, { text: " No estimate." }],
    waits: 1,
    waitsForOtherMilestones: [],
    waitsIssues: [],
    waitsMilestones: [],
    waitsMore: 1,
  });
});

test("the total of hidden waits retains a separate count for hidden milestones", () => {
  const lines = milestoneLines(
    [
      milestone("m1", {
        waits_for: { ...WAITS_ONE, omitted_issues: 2, omitted_milestones: 1 },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
  );
  expect(lines[0]).toMatchObject({
    waitsIssues: ["CORE-1"],
    waitsMore: 3,
    waitsMoreMilestones: 1,
  });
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
        waits_for: { ...NO_WAITS, asks: ["a1", "a2", "a3"] },
      }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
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
    "bob",
    DAY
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
    "ann",
    DAY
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
    "ann",
    DAY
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
    "ann",
    DAY
  );
  const blocked = milestoneLines(
    [milestone("m1", { status: "blocked" })],
    undefined,
    now,
    TOKYO,
    "ann",
    DAY
  );
  const quiet = milestoneLines([milestone("m1")], undefined, now, TOKYO, "ann", DAY);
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

test("a passed expected day without a due day is not late", () => {
  const now = at("2027-01-05T12:00:00Z");
  const lines = milestoneLines(
    [
      milestone("m1", { due_date: "2027-01-05", expected_at: "2027-01-06T00:00:00Z" }),
      milestone("m2", { expected_at: "2027-01-03T03:00:00Z" }),
    ],
    undefined,
    now,
    wallClock("UTC"),
    "ann",
    DAY
  );
  expect(lines.map((line) => line.late)).toEqual([false, false]);
  expect(lines.map((line) => line.likelyLate)).toEqual([true, false]);
  expect(lines.map((line) => line.day)).toEqual([
    [{ text: "Due 2027-01-05." }, { text: " Expected 2027-01-06.", tone: "late" }],
    [{ text: "No due day." }, { text: " Expected 2027-01-03, not done.", tone: "late" }],
  ]);
  expect(statePieces({ kind: "read", lines })).toEqual([
    { text: "0 of 2 done" },
    { text: "1 likely late", tone: "late" },
  ]);
  expect(stateFacets({ kind: "read", lines })).toEqual(["Likely late"]);
  expect(stateFacets({ kind: "read", lines: lines.slice(1) })).toEqual(["Not late"]);
});

test("while the timeline read of a milestone's tasks has failed, its state is not known", () => {
  const read = { data: [milestone("m1", { tasks: ["t1"] })], error: null, isError: false };
  const now = at("2027-01-05T00:00:00Z");
  const failed = { isError: true, isPending: false };
  const reading = { clock: TOKYO, closedAt: null, day: DAY, now, reader: "ann" };
  expect(issueMilestonesOf(read, failed, reading)).toEqual({ kind: "failed" });
  expect(issueMilestonesOf(read, undefined, reading).kind).toBe("read");
});

test("a closed issue's milestones are read at its close time, as the Plan tab reads them", () => {
  const read = { data: [milestone("m1", { due_date: "2027-01-05" })], error: null, isError: false };
  const reading = {
    clock: wallClock("UTC"),
    closedAt: "2027-01-04T10:00:00Z",
    day: DAY,
    now: at("2027-01-08T12:00:00Z"),
    reader: "ann",
  };
  const closed = issueMilestonesOf(read, undefined, reading);
  const open = issueMilestonesOf(read, undefined, { ...reading, closedAt: null });
  expect(closed.kind === "read" ? closed.lines[0]?.day : undefined).toEqual([
    { text: "Due 2027-01-05." },
    { text: " No estimate." },
  ]);
  expect(open.kind === "read" ? open.lines[0]?.late : undefined).toBe(true);
});

const member = {
  closed_at: null,
  due_date: null,
  key: "CORE-121",
  started_at: null,
  status: "todo",
  title: "Own work",
} satisfies MilestoneRead["issue_details"][number];

test("a milestone names what it needs: issues outside it by key, open milestones by their place in the issue", () => {
  const lines = milestoneLines(
    [
      milestone("m1"),
      milestone("m2", {
        issue_details: [member],
        issues: [member.key],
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
    "ann",
    DAY
  );
  expect(lines[1]).toMatchObject({
    waitsIssues: ["CORE-130", "CORE-131"],
    waitsMilestones: [1],
    waitsMore: 2,
  });
  const afterDone = milestoneLines(
    [
      milestone("m1", { done_at: "2027-01-02T00:00:00Z" }),
      milestone("m2", { waits_for: { ...WAITS_ONE, issues: [], milestones: ["m1"] } }),
    ],
    undefined,
    at("2027-01-05T00:00:00Z"),
    TOKYO,
    "ann",
    DAY
  );
  expect(afterDone[1]?.waitsMilestones).toEqual([]);
});

test.each([
  { name: "a visible issue wait", issues: ["CORE-1"], milestones: [], places: [] },
  { name: "a same-issue milestone wait", issues: [], milestones: ["m1"], places: [1] },
])(
  "a milestone with a member counts a hidden issue beside $name",
  ({ issues, milestones, places }) => {
    const lines = milestoneLines(
      [
        milestone("m1"),
        milestone("m2", {
          issue_details: [member],
          issues: [member.key],
          waits_for: {
            ...NO_WAITS,
            issues: [...issues],
            milestones: [...milestones],
            omitted_issues: 1,
          },
        }),
      ],
      undefined,
      at("2027-01-05T00:00:00Z"),
      TOKYO,
      "ann",
      DAY
    );
    expect(lines[1]).toMatchObject({ waitsIssues: issues, waitsMilestones: places });
    expect(lines[1]?.waitsMore).toBe(1);
  }
);

test("priority rows show the shared forecast dates and missing reason, and count only a certain late forecast", () => {
  const now = at("2027-01-05T00:00:00Z");
  const day = dayWords("Asia/Tokyo", now).at;
  const due = "2027-01-10";
  const lines = milestoneLines(
    [
      milestone("m1", { due_date: due }),
      milestone("m2", { due_date: due }),
      milestone("m3", { due_date: due }),
      milestone("m4", { done_at: "2027-01-02T00:00:00Z", due_date: due }),
    ],
    undefined,
    now,
    TOKYO,
    "ann",
    day,
    new Map([
      ["m1", { at: at("2028-01-12T00:00:00Z"), late: true }],
      ["m2", { at: at("2027-01-08T00:00:00Z"), late: false, sooner: true }],
      ["m3", { missing: "CORE-9 has unfinished tasks without a forecast" }],
      ["m4", { at: at("2027-01-12T00:00:00Z"), late: true }],
    ])
  );
  expect(lines.map((line) => line.likelyLate)).toEqual([true, false, false, false]);
  expect(summaryOf(lines).likelyLate).toBe(1);
  expect(lines.map((line) => line.forecast)).toEqual([
    { text: " At the speed so far: Wed 12 Jan 2028.", tone: "late" },
    { text: " At the speed so far: Fri 8 Jan or sooner." },
    { text: " No forecast: CORE-9 has unfinished tasks without a forecast.", tone: "quiet" },
    undefined,
  ]);
  expect(lines[0]?.day).toEqual([{ text: "Due Sun 10 Jan." }, { text: " No estimate." }]);
});

test("an earliest-day forecast stays incomplete before the due day and is red after it", () => {
  const now = at("2027-01-05T00:00:00Z");
  const due = "2027-01-10";
  const incomplete = { undated: 1, tasks: 1, childIssues: 0 };
  const lines = milestoneLines(
    [milestone("early", { due_date: due }), milestone("late", { due_date: due })],
    undefined,
    now,
    TOKYO,
    "ann",
    dayWords("Asia/Tokyo", now).at,
    new Map([
      ["early", { at: at("2027-01-08T00:00:00Z"), incomplete, late: false }],
      ["late", { at: at("2027-01-12T00:00:00Z"), incomplete, late: true }],
    ])
  );
  expect(lines.map((line) => line.forecast)).toEqual([
    { text: " Not before Fri 8 Jan. 1 task has no forecast. 1 task left out." },
    { text: " Not before Tue 12 Jan. 1 task has no forecast. 1 task left out.", tone: "late" },
  ]);
  expect(stateFacets({ kind: "read", lines: lines.slice(0, 1) })).toEqual(["Forecast incomplete"]);
  expect(stateFacets({ kind: "read", lines })).toEqual(["Likely late"]);
});

test("forecast reads differ when a finish, its certainty or color, or a missing reason changes", () => {
  const one = new Map<string, MilestoneForecast>([
    ["m1", { at: 1, late: false }],
    ["m2", { missing: "no tasks" }],
  ]);
  expect(sameForecasts(undefined, one)).toBe(false);
  expect(sameForecasts(one, new Map(one))).toBe(true);
  expect(sameForecasts(one, new Map(one).set("m1", { at: 2, late: false }))).toBe(false);
  expect(sameForecasts(one, new Map(one).set("m1", { at: 1, late: false, sooner: true }))).toBe(
    false
  );
  expect(sameForecasts(one, new Map(one).set("m1", { at: 1, late: true }))).toBe(false);
  expect(sameForecasts(one, new Map(one).set("m2", { missing: "no plan" }))).toBe(false);
  const incomplete = { undated: 1, tasks: 0, childIssues: 0 };
  const partial = new Map(one).set("m1", { at: 1, incomplete, late: false });
  expect(sameForecasts(one, partial)).toBe(false);
  expect(sameForecasts(partial, new Map(partial))).toBe(true);
  expect(
    sameForecasts(
      partial,
      new Map(partial).set("m1", { at: 1, incomplete: { ...incomplete, tasks: 1 }, late: false })
    )
  ).toBe(false);
  expect(
    sameForecasts(
      partial,
      new Map(partial).set("m1", {
        at: 1,
        incomplete: { ...incomplete, dependencies: ["1 linked issue unavailable"] },
        late: false,
      })
    )
  ).toBe(false);
});
