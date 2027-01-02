import { expect } from "bun:test";
import { defaultSpanView, spanExperimentQuery } from "./spans";
import { runOn, storeTest } from "./store-fixture.test-helper";

const hour = 3_600_000;
const cut = { from: 1_900_000_000_000 };
const views: string[] = [defaultSpanView, "events.langfuse_spans"];

// The rows of the store's own view test: `experiment` is the value of a span's first
// `experiment:` tag, as the view computes it, and the harness spans carry no tag.
const standIn = (start: number) => {
  const t = (offset: number) => `fromUnixTimestamp64Milli(${start + offset}, 'UTC')`;
  const row = (id: string, tags: string[], begin: number, end: string, arrived: number) =>
    `('s-${id}', [${tags.map((tag) => `'${tag}'`).join(", ")}], ${t(begin)}, ${end}, ${t(arrived)})`;
  const rows = [
    row(
      "g-experiment",
      [
        "project:demo",
        "lane:demo-lane",
        "project:second",
        "experiment:t-abc",
        "arm:e1-worker:model-a",
        "User-Agent: client/1.0",
      ],
      0,
      t(1000),
      3000
    ),
    row("g-two", ["experiment:t-abc", "experiment:t-other"], 0, t(1000), 3000),
    row("g-empty", ["experiment:", "experiment:t-abc"], 0, t(1000), 3000),
    row("g-arm", ["arm:experiment:t-abc", "experiments:t-abc"], 0, t(1000), 3000),
    row("g-none", [], 0, t(1000), 3000),
    row("h-task", [], 0, t(1000), 3000),
    row("g-open", ["experiment:t-abc"], 5000, "NULL", 6000),
    row("g-before", ["experiment:t-abc"], -1, t(1000), 3000),
    row("g-at-end", ["experiment:t-abc"], hour, t(hour + 1), hour + 2),
    row("g-arrives-late", ["experiment:t-abc"], 0, t(1000), hour + 60_000),
  ];
  return `(SELECT session_id, substring(arrayFirst(tag -> startsWith(tag, 'experiment:'), tags), 12) AS experiment,
      start_time, end_time, created_at
    FROM values('session_id String, tags Array(String), start_time DateTime64(6), end_time Nullable(DateTime64(6)), created_at DateTime64(6)',
      ${rows.join(",\n      ")}))`;
};

for (const view of views) {
  storeTest(
    `on ClickHouse, the span read of ${view} names the tagged sessions of the window`,
    async () => {
      const window = {
        from: cut.from,
        to: cut.from + hour,
        previous: null,
        observedAt: cut.from + hour + 60_000,
      };
      const { sql, params } = spanExperimentQuery(view, window);
      const rows = await runOn(sql, { [view]: standIn(cut.from) }, params);
      expect(
        rows.map(({ sessionId, experimentId, startedAt, endedAt }) => [
          sessionId,
          experimentId,
          Number(startedAt) - cut.from,
          Number(endedAt) - cut.from,
        ])
      ).toEqual([
        ["s-g-experiment", "t-abc", 0, 1000],
        ["s-g-open", "t-abc", 5000, 5000],
        ["s-g-two", "t-abc", 0, 1000],
      ]);
    }
  );
}

storeTest(
  "on ClickHouse, a sweep's span read names only the sessions whose spans arrived in its range",
  async () => {
    const window = { from: cut.from, to: cut.from + hour, previous: null };
    const sweep = async (createdFrom: number, observedAt: number) => {
      const { sql, params } = spanExperimentQuery(
        defaultSpanView,
        { ...window, observedAt: cut.from + observedAt },
        cut.from + createdFrom
      );
      const rows = await runOn(sql, { [defaultSpanView]: standIn(cut.from) }, params);
      return rows.map(({ sessionId }) => sessionId);
    };
    // The range's start is in it: g-open arrived at 6000, the tagged calls before it at 3000.
    expect(await sweep(6000, hour + 60_001)).toEqual(["s-g-arrives-late", "s-g-open"]);
    // The range's end is not: g-arrives-late arrived at the end of this range.
    expect(await sweep(6001, hour + 60_000)).toEqual([]);
    // A range that holds every arrival names every tagged session of the window.
    expect(await sweep(0, hour + 60_001)).toEqual([
      "s-g-arrives-late",
      "s-g-experiment",
      "s-g-open",
      "s-g-two",
    ]);
  }
);
