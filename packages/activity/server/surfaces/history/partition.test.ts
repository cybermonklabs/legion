import { describe, expect, test } from "bun:test";
import {
  lifetimesFrom,
  longestWaits,
  partition,
  type Span,
  statePriority,
  type Wait,
  type WaitState,
} from "./partition";

const hour = 3_600_000;
const at = (hours: number) => hours * hour;
const ref = (label: string) => ({ label, href: `https://example.test/${label}` });

function wait(state: WaitState, from: number, to: number | null, label: string = state): Wait {
  return {
    state,
    from: at(from),
    to: to === null ? null : at(to),
    what: label,
    subject: `Subject of ${label}`,
    who: state === "person" ? "Avery" : null,
    reason: state === "unknown" ? "The pull request could not be read." : null,
    ref: ref(label),
  };
}

/** Each span as [state, from hour, to hour], so a test reads the whole bar at once. */
function bar(spans: readonly Span[]) {
  return spans.map((span) => [span.state, span.from / hour, span.to / hour]);
}

describe("partition", () => {
  test("a bar with no waits and no recorded work is all 'nothing recorded'", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: at(10) }],
      waits: [],
      work: [],
      now: at(10),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([["idle", 0, 10]]);
  });

  test("a wait that ends before it starts covers nothing, and does not run on to now", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: null }],
      waits: [wait("ci", 5, 3)],
      work: [],
      now: at(10),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([["idle", 0, 10]]);
  });

  test("an event counts as work for the stated hours after it, then the bar is idle again", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: at(10) }],
      waits: [],
      work: [at(1)],
      now: at(10),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([
      ["idle", 0, 1],
      ["work", 1, 3],
      ["idle", 3, 10],
    ]);
  });

  test("work hours set the length of each work span", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: at(10) }],
      waits: [],
      work: [at(1)],
      now: at(10),
      workHours: 4,
    });
    expect(bar(spans)).toEqual([
      ["idle", 0, 1],
      ["work", 1, 5],
      ["idle", 5, 10],
    ]);
  });

  test.each(["person", "unknown", "queue", "approved", "review", "ci", "failed"] as const)(
    "a %s wait alone colours its interval and names its record",
    (state) => {
      const spans = partition({
        lifetimes: [{ from: 0, to: at(10) }],
        waits: [wait(state, 2, 5)],
        work: [],
        now: at(10),
        workHours: 2,
      });
      expect(bar(spans)).toEqual([
        ["idle", 0, 2],
        [state, 2, 5],
        ["idle", 5, 10],
      ]);
      expect(spans[1]?.causes.map((cause) => cause.ref.label)).toEqual([state]);
    }
  );

  test("of overlapping waits the higher one shows, and the lower shows around it", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: at(10) }],
      waits: [wait("review", 1, 8), wait("person", 2, 6)],
      work: [],
      now: at(10),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([
      ["idle", 0, 1],
      ["review", 1, 2],
      ["person", 2, 6],
      ["review", 6, 8],
      ["idle", 8, 10],
    ]);
  });

  test("the order is an open question, unknown, merge queue, approved, review, CI running, failed check, draft, work, then nothing recorded", () => {
    expect(statePriority).toEqual([
      "person",
      "unknown",
      "queue",
      "approved",
      "review",
      "ci",
      "failed",
      "draft",
      "work",
      "idle",
    ]);
    const all: WaitState[] = [
      "person",
      "unknown",
      "queue",
      "approved",
      "review",
      "ci",
      "failed",
      "draft",
    ];
    for (const [index, top] of all.entries()) {
      const spans = partition({
        lifetimes: [{ from: 0, to: at(4) }],
        waits: all.slice(index).map((state) => wait(state, 0, 4)),
        work: [0],
        now: at(4),
        workHours: 4,
      });
      expect(bar(spans)).toEqual([[top, 0, 4]]);
    }
    const work = partition({
      lifetimes: [{ from: 0, to: at(4) }],
      waits: [],
      work: [0],
      now: at(4),
      workHours: 4,
    });
    expect(bar(work)).toEqual([["work", 0, 4]]);
  });

  test("a wait with no end runs to now and says it is still waiting", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: null }],
      waits: [wait("person", 3, null)],
      work: [],
      now: at(9),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([
      ["idle", 0, 3],
      ["person", 3, 9],
    ]);
    expect(spans[1]?.open).toBe(true);
    expect(spans[0]?.open).toBe(false);
  });

  test("a wait that ended exactly now is not open", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: null }],
      waits: [wait("review", 3, 9)],
      work: [],
      now: at(9),
      workHours: 2,
    });
    expect(spans.at(-1)?.open).toBe(false);
  });

  test("an unknown that hides only CI ranks below review and above CI and work", () => {
    const ciUnknown: Wait = { ...wait("unknown", 0, 4), hides: "ci" };
    const under = partition({
      lifetimes: [{ from: 0, to: at(4) }],
      waits: [ciUnknown, wait("review", 1, 2), wait("ci", 2, 3)],
      work: [0],
      now: at(4),
      workHours: 4,
    });
    expect(bar(under)).toEqual([
      ["unknown", 0, 1],
      ["review", 1, 2],
      ["unknown", 2, 4],
    ]);
  });

  test("an unknown span keeps its reason", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: at(6) }],
      waits: [wait("unknown", 0, 6)],
      work: [],
      now: at(6),
      workHours: 2,
    });
    expect(spans[0]?.state).toBe("unknown");
    expect(spans[0]?.causes[0]?.reason).toBe("The pull request could not be read.");
  });

  test("a closed and reopened issue draws nothing while it was closed", () => {
    const spans = partition({
      lifetimes: [
        { from: 0, to: at(4) },
        { from: at(6), to: at(10) },
      ],
      waits: [wait("person", 3, 7)],
      work: [],
      now: at(12),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([
      ["idle", 0, 3],
      ["person", 3, 4],
      ["person", 6, 7],
      ["idle", 7, 10],
    ]);
  });

  test("an ask answered after the issue closed waits only until the close", () => {
    const spans = partition({
      lifetimes: [{ from: 0, to: at(5) }],
      waits: [wait("person", 2, 8)],
      work: [],
      now: at(12),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([
      ["idle", 0, 2],
      ["person", 2, 5],
    ]);
    expect(spans[1]?.open).toBe(false);
  });

  test("work that starts before the issue opened only counts inside it", () => {
    const spans = partition({
      lifetimes: [{ from: at(2), to: at(6) }],
      waits: [],
      work: [at(1)],
      now: at(6),
      workHours: 2,
    });
    expect(bar(spans)).toEqual([
      ["work", 2, 3],
      ["idle", 3, 6],
    ]);
  });
});

describe("lifetimesFrom", () => {
  test("an issue never closed is open from its creation to now", () => {
    expect(lifetimesFrom(at(1), [])).toEqual([{ from: at(1), to: null }]);
  });

  test("a close and a reopen split the issue's life in two", () => {
    expect(
      lifetimesFrom(at(0), [
        { at: at(4), closed: true },
        { at: at(6), closed: false },
        { at: at(10), closed: true },
      ])
    ).toEqual([
      { from: 0, to: at(4) },
      { from: at(6), to: at(10) },
    ]);
  });

  test("a second close while closed does not move the first close", () => {
    expect(
      lifetimesFrom(at(0), [
        { at: at(4), closed: true },
        { at: at(5), closed: true },
      ])
    ).toEqual([{ from: 0, to: at(4) }]);
  });
});

describe("longestWaits", () => {
  const row = (key: string, lifetimes: { from: number; to: number | null }[], waits: Wait[]) => ({
    key,
    lifetimes,
    waits,
  });

  test("lists waits longest first, clipped to the time the issue was open", () => {
    const list = longestWaits(
      [
        row("A-1", [{ from: 0, to: at(5) }], [wait("person", 2, 8, "ask-1")]),
        row("A-2", [{ from: 0, to: null }], [wait("review", 1, 5, "pr-1")]),
      ],
      at(12),
      10
    );
    expect(
      list.map((item) => [item.ref.label, item.from / hour, item.to / hour, item.ms / hour])
    ).toEqual([
      ["pr-1", 1, 5, 4],
      ["ask-1", 2, 5, 3],
    ]);
  });

  test("an open wait runs to now and says so", () => {
    const [item] = longestWaits(
      [row("A-1", [{ from: 0, to: null }], [wait("person", 2, null, "ask-1")])],
      at(12),
      10
    );
    expect(item?.ms).toBe(at(10));
    expect(item?.open).toBe(true);
  });

  test("one record linked from two issues is listed once", () => {
    const list = longestWaits(
      [
        row("A-1", [{ from: 0, to: null }], [wait("review", 1, 5, "pr-1")]),
        row("A-2", [{ from: 0, to: null }], [wait("review", 1, 5, "pr-1")]),
      ],
      at(12),
      10
    );
    expect(list).toHaveLength(1);
  });

  test("keeps at most the limit", () => {
    const waits = Array.from({ length: 12 }, (_, index) =>
      wait("ci", 0, index + 1, `run-${index}`)
    );
    const list = longestWaits([row("A-1", [{ from: 0, to: null }], waits)], at(20), 10);
    expect(list).toHaveLength(10);
    expect(list[0]?.ref.label).toBe("run-11");
  });

  test("an unknown interval is not a wait", () => {
    const list = longestWaits(
      [row("A-1", [{ from: 0, to: null }], [wait("unknown", 0, 5)])],
      at(12),
      10
    );
    expect(list).toEqual([]);
  });
});
