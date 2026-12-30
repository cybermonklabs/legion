import { expect, test } from "bun:test";
import type { Model } from "../../model";
import type { StoreReader } from "../../sources/store";
import { experimentIssueTimeSurface, issueCoverageSql } from "./issue-time";
import { day, hour } from "./read.fixture";
import {
  issueModel,
  parityHours,
  paritySessions,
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

test("the first read asks the window's hours 12 at a time, and the next asks only the hours settled since", async () => {
  using model = await issueModel(paritySessions, parityHours);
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
  using model = await issueModel(paritySessions, parityHours);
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

test("a row of a session or hour the read did not ask for fails the step, and the last write stays", async () => {
  using model = await issueModel(paritySessions, parityHours);
  const [ranges, rows] = [readRanges(model), keptRows(model)];
  const coverage = { markerThrough: day.to + hour, completeFrom: day.from };
  const stray: StoreReader = async function* (sql, params, decode, signal) {
    yield* splitStore(parityHours, [], coverage)(sql, params, decode, signal);
    if (sql !== issueCoverageSql)
      yield decode({
        host: "box-9",
        sessionId: "sess-z",
        hour: String(day.to),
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
  await publishSplit(model, stray, cutTo(day.to + hour));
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
});

test("a session that is no longer a member, and hours before the window, leave the kept split", async () => {
  using model = await issueModel(paritySessions, parityHours);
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
