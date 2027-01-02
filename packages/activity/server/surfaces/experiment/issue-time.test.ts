import { expect, test } from "bun:test";
import { type Model, openModel } from "../../model";
import { nullPairSessions, nullPairs } from "../../model/unlisted.fixture";
import type { StoreReader } from "../../sources/store";
import { migrations } from "./index";
import { dropStaleSessionsSql, experimentIssueTimeSurface, issueCoverageSql } from "./issue-time";
import { day, hour } from "./read.fixture";
import {
  parityHours,
  paritySessions,
  provedIssueModel,
  publishSplit,
  splitStore,
} from "./v2-issues.fixture";

const hoursFrom = (first: number, count: number) =>
  Array.from({ length: count }, (_, i) => day.from + (first + i) * hour);
const cutTo = (to: number, from = day.from) => ({
  from,
  to,
  observedAt: to + 300_000,
  previous: null,
});
const readRanges = (model: Model) =>
  model.db
    .query(
      "SELECT host, session_id, read_from, read_to FROM experiment_issue_time_sessions ORDER BY host, session_id"
    )
    .values();
const keptRows = (model: Model) =>
  model.db
    .query(
      "SELECT host, session_id, hour, issue_key, ms FROM experiment_issue_time ORDER BY host, session_id, hour, issue_key"
    )
    .values();

test("the first read asks the window's hours in batches, and the next asks only the hours settled since", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  const rows = keptRows(model);
  // Without its kept read, the step reads every hour again.
  model.db.run("DELETE FROM experiment_issue_time_read");
  const first: number[][] = [];
  await publishSplit(model, splitStore(parityHours, first));
  expect(first).toEqual([hoursFrom(0, 12), hoursFrom(12, 12)]);
  expect(keptRows(model)).toEqual(rows);

  // Three hours later the split's marker has passed only two of them.
  const next: number[][] = [];
  const later = splitStore(parityHours, next, {
    markerThrough: day.to + 2 * hour,
    completeFrom: day.from,
  });
  await publishSplit(model, later, cutTo(day.to + 3 * hour));
  expect(next).toEqual([[day.to, day.to + hour]]);
  expect(readRanges(model)).toEqual([
    ["box-1", "sess-a", day.from, day.to + 2 * hour],
    ["box-1", "sess-b", day.from, day.to + 2 * hour],
    ["box-2", "sess-c", day.from, day.to + 2 * hour],
  ]);
});

test("no hour before the split's first fill is proven done is read, and no hour at all without its receipt", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  model.db.run("DELETE FROM experiment_issue_time_read");
  const asked: number[][] = [];
  const store = splitStore(parityHours, asked, {
    markerThrough: day.to,
    completeFrom: day.from + 5.5 * hour,
  });
  await publishSplit(model, store);
  expect(asked).toEqual([hoursFrom(6, 12), hoursFrom(18, 6)]);
  expect(readRanges(model)).toEqual([
    ["box-1", "sess-a", day.from + 6 * hour, day.to],
    ["box-1", "sess-b", day.from + 6 * hour, day.to],
    ["box-2", "sess-c", day.from + 6 * hour, day.to],
  ]);
  expect(keptRows(model)).toEqual([]);

  const none: number[][] = [];
  await publishSplit(
    model,
    splitStore(parityHours, none, { markerThrough: null, completeFrom: null }),
    cutTo(day.to + 3 * hour)
  );
  expect(none).toEqual([]);
  expect(readRanges(model).map((range) => range[3])).toEqual([day.to, day.to, day.to]);
});

test.each([
  ["a session", { host: "box-9", sessionId: "sess-z", hour: day.to }],
  ["an hour", { host: "box-1", sessionId: "sess-a", hour: day.to + 5 * hour }],
])(
  "a row of %s the read did not ask for fails the step, and the last write stays",
  async (_name, stray) => {
    using model = await provedIssueModel(paritySessions, parityHours);
    const [ranges, rows] = [readRanges(model), keptRows(model)];
    const coverage = { markerThrough: day.to + hour, completeFrom: day.from };
    const asked: number[][] = [];
    const store: StoreReader = async function* (sql, params, decode, signal) {
      yield* splitStore(parityHours, asked, coverage)(sql, params, decode, signal);
      if (sql !== issueCoverageSql)
        yield decode({
          ...stray,
          hour: String(stray.hour),
          issueKey: "ACME-1",
          attribution: "claim",
          issues: ["ACME-1"],
          ms: "1",
        });
    };
    const state = () =>
      model.db
        .query<{ failedAt: number | null; reason: string | null }, [string]>(
          "SELECT failed_at AS failedAt, reason FROM surface_preparations WHERE surface = ?"
        )
        .get(experimentIssueTimeSurface);
    await publishSplit(model, store, cutTo(day.to + hour));
    // The read asked for the one hour settled since, so the stray row is wrong in one way only.
    expect(asked).toEqual([[day.to]]);
    expect(state()).toEqual({
      failedAt: day.to + hour + 300_000,
      reason: "its refresh failed: the store's answer could not be read",
    });
    expect([readRanges(model), keptRows(model)]).toEqual([ranges, rows]);
    // The same read without the stray row is kept.
    await publishSplit(model, splitStore(parityHours, [], coverage), cutTo(day.to + hour));
    expect(state()).toEqual({ failedAt: null, reason: null });
    expect(readRanges(model).map((range) => range[3])).toEqual([
      day.to + hour,
      day.to + hour,
      day.to + hour,
    ]);
  }
);

test.each([
  [
    "of another generation",
    (model: Model) => model.db.run("UPDATE experiment_issue_time_read SET generation_id = 'g0'"),
    cutTo(day.to),
    [hoursFrom(0, 12), hoursFrom(12, 12)],
  ],
  [
    "observed after the cut",
    () => undefined,
    cutTo(day.to - hour),
    [hoursFrom(0, 12), hoursFrom(12, 11)],
  ],
] as const)(
  "a kept read %s is not kept: the step reads every settled hour again",
  async (_name, change, cut, hours) => {
    using model = await provedIssueModel(paritySessions, parityHours);
    change(model);
    const asked: number[][] = [];
    await publishSplit(model, splitStore(parityHours, asked), cut);
    expect(asked).toEqual([...hours]);
    expect(readRanges(model).map((range) => range[3])).toEqual([cut.to, cut.to, cut.to]);
  }
);

test("two store rows that differ only by project are one row with their time summed", async () => {
  // The view groups by project as well, so one issue's hour can come back as two rows.
  const twice = parityHours.map((entry) =>
    entry.sessionId === "sess-a" && entry.hour === day.from
      ? {
          ...entry,
          rows: [
            ["ACME-1", "claim", ["ACME-1"], 2_600_000],
            ["ACME-1", "claim", ["ACME-1"], 1_000_000],
          ] as const,
        }
      : entry
  );
  using model = await provedIssueModel(paritySessions, twice);
  expect(
    keptRows(model).filter(([, sessionId, at]) => sessionId === "sess-a" && at === day.from)
  ).toEqual([["box-1", "sess-a", day.from, "ACME-1", 3_600_000]]);
});

test("one store read names at most 512 sessions", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  // 512 more members besides the three: 515 sessions, read 512 and 3 at a time.
  const insert = model.db.query(
    `INSERT INTO experiment_memberships
     VALUES ('forest-exp-a', 'box-9', ?, NULL, 'prover', ?, NULL, '["experiment_path"]')`
  );
  for (let i = 0; i < 512; i += 1) insert.run(`extra-${String(i).padStart(3, "0")}`, day.from);
  model.db.run("DELETE FROM experiment_issue_time_read");
  const named: number[] = [];
  const store = splitStore(parityHours);
  const counting: StoreReader = (sql, params, decode, signal) => {
    if (sql !== issueCoverageSql) named.push((params.sessions as string[]).length);
    return store(sql, params, decode, signal);
  };
  await publishSplit(model, counting);
  expect(named).toEqual([512, 3, 512, 3]);
});

test("a session that is no longer a member, and hours before the window, leave the kept split", async () => {
  using model = await provedIssueModel(paritySessions, parityHours);
  model.db.run("DELETE FROM experiment_memberships WHERE session_id = 'sess-b'");
  const asked: number[][] = [];
  await publishSplit(model, splitStore(parityHours, asked), cutTo(day.to, day.from + 2 * hour));
  expect(asked).toEqual([]);
  expect(readRanges(model)).toEqual([
    ["box-1", "sess-a", day.from + 2 * hour, day.to],
    ["box-2", "sess-c", day.from + 2 * hour, day.to],
  ]);
  const left = keptRows(model);
  expect(left.length).toBeGreaterThan(0);
  expect(
    left.filter(
      ([, sessionId, at]) => sessionId === "sess-b" || (at as number) < day.from + 2 * hour
    )
  ).toEqual([]);
});

test("the stale-session delete keeps each session a member pair with a null could name, as NOT IN does", () => {
  const model = openModel(":memory:", migrations);
  try {
    const add = model.db.query("INSERT INTO experiment_issue_time_sessions VALUES (?, ?, 0, 10)");
    for (const [host, session] of nullPairSessions) add.run(host, session);
    model.db.run(dropStaleSessionsSql, [0, nullPairs]);
    expect(readRanges(model).map(([host, session]) => [host, session])).toEqual([
      ["box-1", "listed"],
      ["box-1", "named-by-null"],
      ["box-9", "any"],
    ]);
  } finally {
    model.close();
  }
});
