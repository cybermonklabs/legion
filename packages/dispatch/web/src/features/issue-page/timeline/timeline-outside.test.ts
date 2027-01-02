import { expect, test } from "bun:test";
import { agentsAtOnce } from "./timeline-arithmetic";
import {
  childIssue,
  hoursFromNow,
  outsideWrite,
  pullRequest,
  TIMELINE_NOW,
  timelineDocument,
  timelineRead,
  timelineRun,
  timelineTask,
} from "./timeline-fixture";
import {
  OUTSIDE_WORDS,
  outputsIn,
  outsideAgents,
  outsideLeftOut,
  outsideLines,
  outsidePresence,
  outsideTimes,
} from "./timeline-outside";

const HOUR = 3_600_000;
const MINUTE = 60_000;

test("the writes of one session become one agent with its spans in time order, the agents in the order they first wrote", () => {
  const agents = outsideAgents([
    outsideWrite("b", -9, -8, 2, "Second agent"),
    outsideWrite("a", -6, -5, 3, "First agent"),
    outsideWrite("a", -12, -11, 1, null),
  ]);
  expect(
    agents.map((agent) => ({
      key: agent.key,
      session: agent.session,
      spans: agent.spans.map((span) => [
        (span.from - TIMELINE_NOW) / HOUR,
        (span.to - TIMELINE_NOW) / HOUR,
        span.writes,
      ]),
      title: agent.title,
    }))
  ).toEqual([
    {
      key: "+outside a",
      session: "a",
      spans: [
        [-12, -11, 1],
        [-6, -5, 3],
      ],
      title: "First agent",
    },
    { key: "+outside b", session: "b", spans: [[-9, -8, 2]], title: "Second agent" },
  ]);
  expect(outsideTimes(agents).map((at) => (at - TIMELINE_NOW) / HOUR)).toEqual([
    -12, -11, -6, -5, -9, -8,
  ]);
});

test("an unread or empty list gives no agent", () => {
  expect(outsideAgents(null)).toEqual([]);
  expect(outsideAgents([])).toEqual([]);
});

test("a span holds the documents and pull requests whose times fall in it, its ends counted in", () => {
  const inside = timelineDocument("notes-md", -5);
  const atEnd = timelineDocument("spec-md", -4);
  const opened = pullRequest(7, { opened_at: hoursFromNow(-4.5) });
  const before = timelineDocument("old-md", -7);
  const mergedLater = pullRequest(8, { merged_at: hoursFromNow(-1), opened_at: hoursFromNow(-8) });
  expect(
    outputsIn({ from: TIMELINE_NOW - 5 * HOUR, to: TIMELINE_NOW - 4 * HOUR }, [
      before,
      inside,
      opened,
      atEnd,
      mergedLater,
    ])
  ).toEqual([inside, opened, atEnd]);
  expect(
    outputsIn({ from: TIMELINE_NOW - 5 * HOUR, to: TIMELINE_NOW - 5 * HOUR }, [inside, atEnd])
  ).toEqual([inside]);
});

test("the agents at once count the issue's outside agents, its children's and the folded ones, a single write at its own moment", () => {
  const read = timelineRead([], {
    child_issues: [
      childIssue("C-1", "in_progress", {
        outside_writes: [outsideWrite("child", -3, -2, 4)],
        runs: [],
      }),
    ],
    folded_outside_writes: [
      { from: hoursFromNow(-3), session_id: "folded", to: hoursFromNow(-2.5) },
    ],
    outside_writes: [outsideWrite("own", -3, -3, 1), outsideWrite("own", -2.75, -2.25, 2)],
  });
  expect(
    outsidePresence(read).map(({ session, span }) => [
      session,
      (span.from - TIMELINE_NOW) / MINUTE,
      (span.to - TIMELINE_NOW) / MINUTE,
    ])
  ).toEqual([
    ["own", -180, -180],
    ["own", -165, -135],
    ["child", -180, -120],
    ["folded", -180, -150],
  ]);
  expect(outsidePresence(timelineRead([], { outside_writes: null }))).toEqual([]);
});

test("an outside agent counts at once beside Legion's agents under its own name, never as running now, and never in the running time", () => {
  const tasks = [timelineTask("t1", { runs: [timelineRun("implement", -3, null)] })];
  const outside = [
    { session: "own", span: { from: TIMELINE_NOW - 2 * HOUR, to: TIMELINE_NOW - HOUR } },
    { session: "own", span: { from: TIMELINE_NOW - 0.5 * HOUR, to: TIMELINE_NOW - 0.25 * HOUR } },
  ];
  const alone = agentsAtOnce(tasks, TIMELINE_NOW - 4 * HOUR, TIMELINE_NOW, TIMELINE_NOW);
  const both = agentsAtOnce(tasks, TIMELINE_NOW - 4 * HOUR, TIMELINE_NOW, TIMELINE_NOW, outside);
  expect([alone.most, alone.open, alone.hours / HOUR]).toEqual([1, 1, 3]);
  expect([both.most, both.open, both.hours / HOUR]).toEqual([2, 1, 3]);
  const writesOnly = agentsAtOnce([], TIMELINE_NOW - 4 * HOUR, TIMELINE_NOW, TIMELINE_NOW, outside);
  expect([writesOnly.most, writesOnly.open, writesOnly.hours]).toEqual([1, 0, 0]);
  const slice = both.slices.find((one) => one.from >= TIMELINE_NOW - 2 * HOUR);
  expect(slice === undefined ? undefined : [...slice.roles]).toEqual([
    ["implement", 1],
    ["outside", 1],
  ]);
});

test("a single write counts at its own moment: two a half minute apart are one at once, one inside a run is two, and it stands in the slice it falls in, the last one at the strip's end", () => {
  const at = (minutes: number) => TIMELINE_NOW + minutes * MINUTE;
  const single = (session: string, minutes: number) => ({
    session,
    span: { from: at(minutes), to: at(minutes) },
  });
  const apart = agentsAtOnce([], at(-240), at(0), at(0), [
    single("first", -60),
    single("second", -59.5),
  ]);
  expect(apart.most).toBe(1);
  const inRun = agentsAtOnce(
    [timelineTask("t1", { runs: [timelineRun("implement", -3, -1)] })],
    at(-240),
    at(0),
    at(0),
    [single("writer", -120)]
  );
  expect(inRun.most).toBe(2);
  const onEdge = agentsAtOnce([], at(-240), at(0), at(0), [single("writer", -120)]);
  expect(onEdge.most).toBe(1);
  expect(
    onEdge.slices
      .filter((slice) => slice.total > 0)
      .map((slice) => [(slice.from - TIMELINE_NOW) / MINUTE, [...slice.roles]])
  ).toEqual([[-120, [["outside", 1]]]]);
  const atEnd = agentsAtOnce([], at(-240), at(0), at(0), [single("writer", 0)]);
  expect(
    atEnd.slices
      .filter((slice) => slice.total > 0)
      .map((slice) => (slice.from - TIMELINE_NOW) / MINUTE)
  ).toEqual([-30]);
});

test("what the read left out or could not read of the outside writes is said once, and makes the count an at least one", () => {
  expect(outsideLines(timelineRead())).toEqual([]);
  expect(outsideLeftOut(timelineRead())).toBe(false);
  const omitted = timelineRead([], {
    omitted_outside_writes: 12,
    outside_writes: [outsideWrite("own", -3, -2, 4)],
  });
  expect(outsideLines(omitted)).toEqual([OUTSIDE_WORDS.left_out(12)]);
  expect(OUTSIDE_WORDS.left_out(12)).toBe(
    "12 earlier spans of agents outside Legion are left out."
  );
  expect(OUTSIDE_WORDS.left_out(1)).toBe("1 earlier span of agents outside Legion is left out.");
  expect(outsideLeftOut(omitted)).toBe(true);
  const unread = timelineRead([], { outside_writes: null });
  expect(outsideLines(unread)).toEqual([OUTSIDE_WORDS.unread]);
  expect(OUTSIDE_WORDS.unread).toBe("The writes of agents outside Legion could not be read.");
  expect(outsideLeftOut(unread)).toBe(true);
  const childLeftOut = timelineRead([], {
    child_issues: [
      childIssue("C-1", "in_progress", {
        omitted_outside_writes: 3,
        outside_writes: [outsideWrite("child", -3, -2, 4)],
      }),
    ],
    omitted_folded_outside_writes: 0,
  });
  expect(outsideLeftOut(childLeftOut)).toBe(true);
  expect(outsideLines(childLeftOut)).toEqual([]);
  const foldedUnread = timelineRead([], {
    child_issues: [childIssue("C-1", "done")],
    folded_outside_writes: null,
    omitted_folded_outside_writes: null,
  });
  expect(outsideLeftOut(foldedUnread)).toBe(true);
  expect(outsideLines(foldedUnread)).toEqual([OUTSIDE_WORDS.unread]);
  expect(outsideLeftOut(timelineRead([], { omitted_folded_outside_writes: 2 }))).toBe(true);
});
