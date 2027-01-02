import { expect, test } from "bun:test";
import type { MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { HOUR } from "../plan-filter/gantt-time";
import { compactMilestoneWords, MILESTONE_DATE_WORDS, ownerFinish } from "./milestone-owner-dates";
import type { MilestoneStanding } from "./milestone-standing";
import { issueFinish } from "./timeline-arithmetic";
import { milestoneEstimate } from "./timeline-milestone-rows";

const NOW = Date.parse("2027-01-02T00:30:00Z");
const day = (at: number) => new Date(at).toISOString().slice(0, 10);

function milestone(id: string, fields: Partial<MilestoneRead> = {}): MilestoneRead {
  return {
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id,
    name: `Milestone ${id}`,
    ...fields,
  } as MilestoneRead;
}

/** A milestone as `milestoneItems` reads it: its owner's date from the milestone's own fields. */
function item(read: MilestoneRead, state: MilestoneStanding) {
  return { estimate: milestoneEstimate(read), milestone: read, standing: state };
}

function standing(
  state: MilestoneStanding["state"],
  due: number | undefined = undefined
): MilestoneStanding {
  return {
    done: 0,
    due,
    expected: 0,
    found: [],
    missing: 0,
    state,
    unestimated: 0,
    unseen: 0,
    used: 0,
  };
}

const open = { finish: undefined, kind: "open" } as const;

test("a compact milestone row ends with the owner's date, the date it moved from, done, late, or no date, and is red only after the due day or once the date has passed", () => {
  const jan3 = "2027-01-03T18:00:00Z";
  const dated = milestone("a", { expected_at: jan3, expected_first_at: jan3 });
  expect(compactMilestoneWords(item(dated, standing(open)), NOW, day)).toEqual({
    red: false,
    words: "2027-01-03",
  });

  const moved = milestone("b", {
    expected_at: "2027-01-05T18:00:00Z",
    expected_first_at: jan3,
  });
  expect(compactMilestoneWords(item(moved, standing(open)), NOW, day)).toEqual({
    red: false,
    words: MILESTONE_DATE_WORDS.moved("2027-01-05", "2027-01-03"),
  });

  const dueJan4 = Date.parse("2027-01-05T00:00:00Z");
  expect(compactMilestoneWords(item(moved, standing(open, dueJan4)), NOW, day).red).toBe(true);
  expect(compactMilestoneWords(item(dated, standing(open, dueJan4)), NOW, day).red).toBe(false);

  const passed = milestone("c", { expected_at: "2027-01-01T18:00:00Z" });
  expect(compactMilestoneWords(item(passed, standing(open)), NOW, day)).toEqual({
    red: true,
    words: "2027-01-01",
  });

  const duePassed = standing(open, NOW - HOUR);
  expect(compactMilestoneWords(item(milestone("d"), duePassed), NOW, day)).toEqual({
    red: true,
    words: MILESTONE_DATE_WORDS.late,
  });
  expect(compactMilestoneWords(item(dated, duePassed), NOW, day).words).toBe(
    MILESTONE_DATE_WORDS.late
  );

  expect(compactMilestoneWords(item(milestone("e"), standing(open)), NOW, day)).toEqual({
    red: false,
    words: MILESTONE_DATE_WORDS.no_date,
  });

  const doneAt = Date.parse("2027-01-01T12:00:00Z");
  expect(
    compactMilestoneWords(
      item(passed, standing({ at: doneAt, daysLate: 0, kind: "done" }, NOW - HOUR)),
      NOW,
      day
    )
  ).toEqual({ red: false, words: MILESTONE_DATE_WORDS.done("2027-01-01") });
});

test("the compact finish is the issue's finish by its milestones: the latest owner's date of the ones not done, late after the due day, none while one of them has no date, and nothing once none is still to deliver or the finish comes from tasks", () => {
  const jan3 = Date.parse("2027-01-03T18:00:00Z");
  const jan5 = Date.parse("2027-01-05T18:00:00Z");
  const finish = (
    ends: readonly { done: boolean; expectedAt: number | undefined }[],
    due: number | undefined
  ) =>
    ownerFinish(
      issueFinish(
        { omitted_child_issues: 0, omitted_tasks: 0 },
        { leftOut: false, tasks: [] },
        new Map(),
        due,
        NOW,
        null,
        ends
      )
    );
  const ends = [
    { done: true, expectedAt: undefined },
    { done: false, expectedAt: jan3 },
    { done: false, expectedAt: jan5 },
  ];
  expect(finish(ends, undefined)).toEqual({ at: jan5, kind: "at", late: false });
  expect(finish(ends, Date.parse("2027-01-04T00:00:00Z"))).toEqual({
    at: jan5,
    kind: "at",
    late: true,
  });
  expect(finish([...ends, { done: false, expectedAt: undefined }], undefined)).toEqual({
    kind: "none",
    undated: 1,
  });
  expect(finish(ends.slice(0, 1), undefined)).toBeUndefined();
  expect(ownerFinish(undefined)).toBeUndefined();
  expect(ownerFinish({ children: 0, reason: "left_out", tasks: 2 })).toBeUndefined();
});
