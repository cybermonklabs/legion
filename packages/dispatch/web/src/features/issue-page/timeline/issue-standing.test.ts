import { expect, test } from "bun:test";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { wallClock } from "../plan-filter/gantt-time";
import { issueStanding } from "./issue-standing";
import { hoursFromNow, TIMELINE_NOW as NOW, timelineRead, timelineTask } from "./timeline-fixture";

const UTC = wallClock("UTC");
const READER = "lead@example.test";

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
    name: `Part ${id}`,
    omitted_issues: 0,
    order: 0,
    status: null,
    status_note: null,
    status_set_at: null,
    status_set_by: null,
    tasks: [],
    updated_at: hoursFromNow(-48),
    updated_by: { id: "architect", kind: "session" },
    waits_for: {
      asks: [],
      issues: [],
      milestone_details: [],
      milestones: [],
      omitted_asks: 0,
      omitted_issues: 0,
      omitted_milestones: 0,
    },
    waits_until: null,
    ...extra,
  };
}

function standing(
  read: IssueTimeline,
  milestones: readonly MilestoneRead[] = [],
  inbox: ReadonlyMap<string, string> = new Map()
) {
  return issueStanding(read, milestones, NOW, UTC, READER, inbox);
}

// The fixture's now is 2026-11-24 19:00 UTC: a due day of 2026-11-23 has passed, and one of
// 2026-11-24 or later has not.
const TASKS = [timelineTask("a"), timelineTask("b")];

test("the Finish line of an issue without milestones says Late once its due day has passed while it is open; before that a forecast after the due day is red, without the word; a closed one is neither", () => {
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-30" }))).toMatchObject({
    dueLate: false,
    lateness: undefined,
    waitingOnYou: undefined,
  });
  const long = [timelineTask("a", { estimate_minutes: 10 * 24 * 60 })];
  expect(standing(timelineRead(long, { due_date: "2026-11-26" }))).toMatchObject({
    dueLate: false,
    finish: { kind: "at", late: true },
  });
  expect(standing(timelineRead(long, { due_date: "2026-11-23" })).dueLate).toBe(true);
  const undated = [timelineTask("a", { estimate_minutes: null })];
  expect(standing(timelineRead(undated, { due_date: "2026-11-23" })).dueLate).toBe(true);
  expect(standing(timelineRead(undated, { due_date: "2026-11-24" })).dueLate).toBe(false);
  expect(
    standing(timelineRead(long, { closed_at: hoursFromNow(-1), due_date: "2026-11-23" }))
  ).toEqual({
    blocked: false,
    done: undefined,
    due: undefined,
    dueLate: false,
    finish: undefined,
    lateness: undefined,
    waitingOnYou: undefined,
    next: undefined,
  });
});

test("the Finish line of an issue with milestones says Late once the due day has passed while one is still to deliver, dated or not; before that the latest owner's date after the due day is red, without the word", () => {
  const dated = [
    milestone("m1", { expected_at: hoursFromNow(30), tasks: ["a"] }),
    milestone("m2", { expected_at: hoursFromNow(72), order: 1, tasks: ["b"] }),
  ];
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-26" }), dated)).toMatchObject({
    dueLate: false,
    finish: { kind: "at", late: true },
  });
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-30" }), dated)).toMatchObject({
    dueLate: false,
    finish: { kind: "at", late: false },
  });
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-23" }), dated).dueLate).toBe(true);

  const oneUndated = [
    milestone("m1", { expected_at: hoursFromNow(30), tasks: ["a"] }),
    milestone("m2", { order: 1, tasks: ["b"] }),
  ];
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-30" }), oneUndated).dueLate).toBe(false);
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-23" }), oneUndated).dueLate).toBe(true);

  const done = [
    milestone("m1", { done_at: hoursFromNow(-30), tasks: ["a"] }),
    milestone("m2", { done_at: hoursFromNow(-3), order: 1, tasks: ["b"] }),
  ];
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-23" }), done).dueLate).toBe(false);

  // A milestone's Late chip stands by its own due day while the issue's Finish line is not late.
  const chip = [
    milestone("m1", { due_date: "2026-11-23", expected_at: hoursFromNow(30), tasks: ["a"] }),
  ];
  expect(standing(timelineRead(TASKS, { due_date: "2026-11-30" }), chip)).toMatchObject({
    dueLate: false,
    lateness: "late",
  });
});

test("the chip comes from the milestones alone: Late once a milestone not done is past its due day, or with no due day past its owner's date; Likely late before the due day is over while its owner's date is on or after that day; neither for a date by the due day, a date still to come, or a done one", () => {
  const read = timelineRead(TASKS);
  const lateness = (...extras: Partial<MilestoneRead>[]) =>
    standing(
      read,
      extras.map((extra, at) => milestone(`m${at}`, { order: at, tasks: ["a"], ...extra }))
    ).lateness;
  expect(lateness({ due_date: "2026-11-23" })).toBe("late");
  expect(lateness({ due_date: "2026-11-25", expected_at: hoursFromNow(30) })).toBe("likely_late");
  expect(lateness({ due_date: "2026-11-25", expected_at: hoursFromNow(29) })).toBe("likely_late");
  expect(lateness({ due_date: "2026-11-25", expected_at: hoursFromNow(20) })).toBeUndefined();
  expect(lateness({ due_date: "2026-11-25", expected_at: hoursFromNow(-5) })).toBeUndefined();
  expect(lateness({ due_date: "2026-11-25" })).toBeUndefined();
  expect(lateness({ expected_at: hoursFromNow(-5) })).toBe("late");
  expect(lateness({ expected_at: hoursFromNow(300) })).toBeUndefined();
  expect(lateness({ done_at: hoursFromNow(-1), due_date: "2026-11-23" })).toBeUndefined();
  expect(
    lateness(
      { done_at: hoursFromNow(-1), due_date: "2026-11-23" },
      { due_date: "2026-11-25", expected_at: hoursFromNow(30) }
    )
  ).toBe("likely_late");
  expect(
    lateness({ due_date: "2026-11-25", expected_at: hoursFromNow(30) }, { due_date: "2026-11-23" })
  ).toBe("late");
});

test("Blocked comes from a milestone its owner marked blocked while it is not done; one marked under way, one with no status, or a done one marked blocked is not", () => {
  const read = timelineRead(TASKS);
  const blocked = (...extras: Partial<MilestoneRead>[]) =>
    standing(
      read,
      extras.map((extra, at) => milestone(`m${at}`, { order: at, tasks: ["a"], ...extra }))
    ).blocked;
  expect(blocked({ status: "blocked", status_note: "waits for the key" })).toBe(true);
  expect(blocked({}, { status: "blocked" })).toBe(true);
  expect(blocked({ status: "under_way" })).toBe(false);
  expect(blocked({})).toBe(false);
  expect(blocked({ done_at: hoursFromNow(-1), status: "blocked" })).toBe(false);
});

test("an issue waits on the reader while a milestone still to deliver waits for an open ask asked of them, and not for one asked of another person, an answered one, or a done milestone", () => {
  const ask = (state: "answered" | "open" | "resolved", recipient: string | null) => ({
    ask_details: [{ id: "q1", issue_key: "CORE-1", recipient, state, title: "Which tool?" }],
    waits_for: {
      asks: ["q1"],
      issues: [],
      milestone_details: [],
      milestones: [],
      omitted_asks: 0,
      omitted_issues: 0,
      omitted_milestones: 0,
    },
  });
  const read = timelineRead(TASKS);
  expect(
    standing(read, [milestone("m1", { ...ask("open", READER), tasks: ["a"] })]).waitingOnYou?.id
  ).toBe("q1");
  expect(
    standing(read, [milestone("m1", { ...ask("open", "other@example.test"), tasks: ["a"] })])
      .waitingOnYou
  ).toBeUndefined();
  expect(
    standing(read, [milestone("m1", { ...ask("answered", READER), tasks: ["a"] })]).waitingOnYou
  ).toBeUndefined();
  expect(
    standing(read, [
      milestone("m1", { ...ask("open", READER), done_at: hoursFromNow(-1), tasks: ["a"] }),
    ]).waitingOnYou
  ).toBeUndefined();
  expect(
    issueStanding(
      read,
      [milestone("m1", { ...ask("open", READER), tasks: ["a"] })],
      NOW,
      UTC,
      undefined,
      new Map()
    ).waitingOnYou
  ).toBeUndefined();
});

test("Waiting on you follows the Inbox's own data where it holds the ask, over the milestone's read of it", () => {
  const read = timelineRead(TASKS);
  const waiting = (state: "answered" | "open") => [
    milestone("m1", {
      ask_details: [{ id: "q1", issue_key: "CORE-1", recipient: READER, state, title: "Which?" }],
      tasks: ["a"],
      waits_for: {
        asks: ["q1"],
        issues: [],
        milestone_details: [],
        milestones: [],
        omitted_asks: 0,
        omitted_issues: 0,
        omitted_milestones: 0,
      },
    }),
  ];
  expect(
    standing(read, waiting("open"), new Map([["q1", "answered"]])).waitingOnYou
  ).toBeUndefined();
  expect(standing(read, waiting("answered"), new Map([["q1", "open"]])).waitingOnYou?.id).toBe(
    "q1"
  );
  expect(standing(read, waiting("open"), new Map([["q2", "open"]])).waitingOnYou?.id).toBe("q1");
});

test("a pane's facts: the milestones done of all, the next one still to deliver with its owner's date, and the latest owner's date as the finish; with no milestones, the issue's own tasks and their forecast", () => {
  const read = timelineRead(TASKS, { due_date: "2026-11-30" });
  const facts = standing(read, [
    milestone("m1", { done_at: hoursFromNow(-3), tasks: ["a"] }),
    milestone("m2", { expected_at: hoursFromNow(30), order: 1, tasks: ["b"] }),
    milestone("m3", { expected_at: hoursFromNow(72), name: "Last part", order: 2 }),
  ]);
  expect(facts.done).toEqual({ done: 1, of: 3 });
  expect(facts.next).toEqual({ at: Date.parse(hoursFromNow(30)), name: "Part m2" });
  expect(
    standing(read, [
      milestone("m1", { expected_at: hoursFromNow(72), tasks: ["a"] }),
      milestone("m2", { order: 1, tasks: ["b"] }),
      milestone("m3", { expected_at: hoursFromNow(30), order: 2 }),
    ]).next,
    "the next is the first by its owner's date, one with no date last"
  ).toEqual({ at: Date.parse(hoursFromNow(30)), name: "Part m3" });
  expect(facts.finish).toEqual({ at: Date.parse(hoursFromNow(72)), kind: "at", late: false });

  const plain = standing(
    timelineRead([timelineTask("a", { done: true, done_at: hoursFromNow(-1) }), timelineTask("b")])
  );
  expect(plain.done).toEqual({ done: 1, of: 2 });
  expect(plain.next).toBeUndefined();
  expect(plain.finish?.kind).toBe("at");
});
