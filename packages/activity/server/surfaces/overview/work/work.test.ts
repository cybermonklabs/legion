import { expect, test } from "bun:test";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { pageSize } from "../../../../shared/contract";
import { createHandler } from "../../../http";
import { openModel, type ReadModel } from "../../../model";
import { withSelection } from "../../../selection";
import { createSources } from "../../../sources";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin";
import { overviewSchema } from "../contract";
import { routes as overviewRoutes } from "../index";
import { workPageSchema, workSchema } from "./contract";
import { fitInterval, type StudyRow, scoreStudy, testDays } from "./forecast";
import { readWork, workMigrations, workRefresh, workSection } from "./index";
import { openPrerequisites } from "./read";
import { workCommentsSql, workLivesKeyedSql, workLivesSql, workSnapshotsSql } from "./source";

const directory = temporaryDirectories("overview-work", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});

const from = Date.parse("2026-12-23T15:00:00Z");
const to = Date.parse("2026-12-23T21:00:24.364Z");
const generationObservedAt = to + 1000;
const iso = (at: number) => new Date(at).toISOString();
const at = (time: string) => Date.parse(`2026-12-23T${time}Z`);
const day = 86_400_000;
const minute = 60_000;
type Snapshot = {
  key: string;
  project: string;
  event: string;
  at: number;
  observedAt: number;
  type: string;
  title: string;
  status: string;
  owner: string;
  priority: number | null;
  resolvedPriority: number | null;
  claimed: boolean;
  ancestors: string[];
  blockers: string[];
  labels: string[];
};
const issue = (
  key: string,
  event: number,
  happened: number,
  state: string,
  options: {
    blocked?: string[];
    parents?: string[];
    written?: number;
    created?: boolean;
    labels?: string[];
  } = {}
): Snapshot => ({
  key,
  project: key.slice(0, key.lastIndexOf("-")),
  event: String(event),
  at: happened,
  observedAt: options.written ?? happened,
  type: options.created ? "issue.created" : "issue.updated",
  title: `Title for ${key}`,
  status: state,
  owner: "owner@example.test",
  priority: null,
  resolvedPriority: null,
  claimed: false,
  ancestors: options.parents ?? [],
  blockers: options.blocked ?? [],
  labels: options.labels ?? [],
});
const comment = (
  event: number,
  happened: number,
  actor: string,
  body: string | null,
  suffix: string
) => ({
  key: "TEST-1",
  event: String(event),
  at: happened,
  observedAt: happened,
  id: `11111111-1111-4111-8111-0000000000${suffix}`,
  author: actor,
  body,
});

type Extra = {
  /** A file for the read model, so a test can open more than one connection to it. */
  path?: string;
  /** Scoped issues with no work snapshot: their keys and parents. */
  unrecorded?: [key: string, parent: string][];
  /** Dispatch creation records after the cut, received by the generation's observation time. */
  createdAfterCut?: [key: string, parent: string, at: number, observedAt: number][];
};
const migrations = [...checkinMigrations, ...workMigrations];

async function modelWith(
  snapshots: Snapshot[],
  comments: unknown[] = [],
  { path = ":memory:", unrecorded = [], createdAfterCut = [] }: Extra = {}
) {
  const model = openModel(path, migrations);
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql === workLivesSql || sql === workLivesKeyedSql) return;
    const records =
      sql === workSnapshotsSql ? snapshots : sql === workCommentsSql ? comments : null;
    if (records === null) throw new Error("Unrecognized work source query.");
    for (const row of records as { at: number; observedAt: number }[]) {
      if (row.at <= Number(params.to) && row.observedAt <= Number(params.observedAt))
        yield decode(row);
    }
  };
  const cut = { from, to, observedAt: generationObservedAt, previous: null };
  try {
    for (const step of workRefresh(store)) {
      const result = await step.prepare(cut, AbortSignal.timeout(1_000), {
        db: model.db,
        generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
        last: null,
        budgetEndsAt: Date.now() + 1_000,
      });
      const write = typeof result === "function" ? result : result.write;
      model.db.transaction(() => write(model.db, "sample"))();
    }
    const latest = new Map<string, Snapshot>();
    for (const row of snapshots.toSorted(
      (a, b) => a.at - b.at || Number(a.event) - Number(b.event)
    ))
      latest.set(row.key, row);
    const issues = [
      ...[...latest.values()].map((row) => [row.key, row.ancestors] as const),
      ...[...unrecorded, ...createdAfterCut].map(([key, parent]) => [key, [parent]] as const),
    ];
    for (const [key, ancestors] of issues) {
      model.db.run("INSERT INTO issues VALUES (?, ?, ?, ?)", [
        key,
        key.slice(0, key.lastIndexOf("-")),
        `Title for ${key}`,
        "todo",
      ]);
      for (const ancestor of ancestors)
        model.db.run("INSERT INTO issue_ancestors VALUES (?, ?)", [ancestor, key]);
      // The writer places each issue under its nearest ancestor; the read checks the links agree.
      model.db.run("INSERT INTO issue_tree_nodes VALUES (?, ?, ?, 'todo', ?, 1)", [
        key,
        key.slice(0, key.lastIndexOf("-")),
        `Title for ${key}`,
        ancestors[0] ?? null,
      ]);
    }
    for (const [n, [key, , createdAt, receivedAt]] of createdAfterCut.entries())
      model.db.run(
        `INSERT INTO checkin_dispatch (seq, issue_key, kind, at, observed, actor_kind, text, state, summary)
        VALUES (?, ?, 'issue.created', ?, ?, 'user', ?, 'todo', 0)`,
        [n + 1, key, createdAt, receivedAt, `Title for ${key}`]
      );
    model.db.run(
      `UPDATE generation SET id = 'sample', start_at = ?, end_at = ?,
      observed_at = ?, published_at = ?`,
      [from, to, cut.observedAt, cut.observedAt]
    );
    // The receipt the read model's refresh writes when it holds every issue's snapshot.
    model.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through)
        VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
      [to]
    );
    model.db.run(
      "INSERT OR REPLACE INTO surface_preparations VALUES ('overview', 'sample', ?, NULL, NULL, NULL)",
      [cut.observedAt]
    );
    return Object.assign(model, { [Symbol.dispose]: () => model.close() });
  } catch (error) {
    model.close();
    throw error;
  }
}

const select = (cut = to) => ({
  scope: { kind: "roots" as const, roots: ["TEST-1"] },
  window: { from: iso(from), to: iso(cut) },
});

const noStore: StoreReader = () => {
  throw new Error("An Overview route must not read the source store.");
};

function routes(model: ReadModel) {
  const handle = createHandler(
    overviewRoutes({ model, store: noStore, sources: createSources({}, noStore) })
  );
  return (path: string, query: Record<string, string | undefined>) => {
    const params = new URLSearchParams();
    for (const [name, value] of Object.entries(query))
      if (value !== undefined) params.set(name, value);
    return handle(
      new Request(`http://localhost${path}?${params}`, {
        headers: { "Tailscale-User-Login": "reader@example.test" },
      })
    );
  };
}

async function failure(response: Promise<Response>) {
  const answer = await response;
  const body = (await answer.json()) as { error: { code: string } };
  return [answer.status, body.error.code];
}

const external = [
  issue("OUT-7", 20, at("12:00:00"), "todo", { created: true }),
  issue("OUT-7", 21, at("16:45:49.733"), "done", { blocked: ["OUT-8"] }),
  issue("OUT-7", 22, at("16:47:09.959"), "backlog", { blocked: ["OUT-8"] }),
  issue("OUT-7", 23, at("18:05:22.693"), "testing", { blocked: ["OUT-8"] }),
  issue("OUT-8", 24, at("12:00:00"), "todo", { created: true }),
];

test("external prerequisite clears at its close and becomes a blocker again after its reopening", async () => {
  using model = await modelWith([
    issue("TEST-1", 1, at("12:00:00"), "todo", { blocked: ["OUT-7"], created: true }),
    ...external,
  ]);
  const read = (cut: number) =>
    withSelection(model, select(cut), (read) => workSchema.parse(readWork(model.db, read)));
  const closed = read(at("16:46:00"));
  expect(closed.counts?.blocked).toBe(0);
  expect(closed.issues.rows[0]?.prerequisites[0]).toMatchObject({
    key: "OUT-7",
    status: "done",
    outsideScope: true,
    state: "cleared",
  });
  expect(closed.prerequisiteChain).toEqual([]);
  const reopened = read(to);
  expect(reopened.counts?.blocked).toBe(1);
  expect(reopened.issues.rows[0]?.prerequisites[0]).toMatchObject({
    key: "OUT-7",
    status: "testing",
    outsideScope: true,
    state: "open",
  });
  expect(reopened.prerequisiteChain.map((node) => node.key)).toEqual(["TEST-1", "OUT-7", "OUT-8"]);
});

test("a prerequisite's time and receipt come from the first record of its link, not from a later edit", async () => {
  const linked = issue("TEST-1", 1, at("10:00:00"), "todo", {
    blocked: ["TEST-2"],
    created: true,
    written: at("10:05:00"),
  });
  const readded = issue("TEST-3", 7, at("15:00:00"), "todo", {
    parents: ["TEST-1"],
    blocked: ["TEST-2"],
    written: at("15:30:00"),
  });
  using model = await modelWith([
    issue("TEST-2", 2, at("09:00:00"), "todo", { parents: ["TEST-1"], created: true }),
    linked,
    issue("TEST-3", 5, at("10:00:00"), "todo", {
      parents: ["TEST-1"],
      blocked: ["TEST-2"],
      created: true,
    }),
    issue("TEST-3", 6, at("12:00:00"), "todo", { parents: ["TEST-1"] }),
    readded,
    issue("TEST-2", 8, at("18:00:00"), "in_progress", { parents: ["TEST-1"] }),
    issue("TEST-1", 9, at("19:00:00"), "todo", { blocked: ["TEST-2"] }),
    issue("TEST-3", 10, at("19:00:00"), "todo", { parents: ["TEST-1"], blocked: ["TEST-2"] }),
  ]);
  const work = withSelection(model, select(), (read) => readWork(model.db, read));
  const prerequisite = (key: string) =>
    work.issues.rows.find((row) => row.key === key)?.prerequisites[0];
  expect(prerequisite("TEST-1")).toMatchObject({
    key: "TEST-2",
    state: "open",
    recordedAt: iso(linked.at),
    eventId: linked.event,
  });
  expect(prerequisite("TEST-3")).toMatchObject({
    key: "TEST-2",
    recordedAt: iso(readded.at),
    eventId: readded.event,
  });
  const holds = withSelection(model, select(), () =>
    openPrerequisites(model.db, ["TEST-1", "TEST-3"], to, generationObservedAt)
  );
  expect(Object.fromEntries(holds)).toEqual({
    "TEST-1": {
      issueKey: "TEST-1",
      blocker: "TEST-2",
      open: 1,
      linkedAt: linked.at,
      linkObservedAt: linked.observedAt,
    },
    "TEST-3": {
      issueKey: "TEST-3",
      blocker: "TEST-2",
      open: 1,
      linkedAt: readded.at,
      linkObservedAt: readded.observedAt,
    },
  });
});

test("open work counts the issues of the shared scope, as the page header does", async () => {
  using model = await modelWith([
    issue("TEST-1", 1, at("12:00:00"), "todo", { created: true }),
    issue("TEST-2", 2, at("12:00:00"), "todo", { parents: ["TEST-1"], created: true }),
    issue("TEST-2", 3, at("18:00:00"), "todo", { parents: ["OTHER-1"], written: at("19:00:00") }),
    issue("OTHER-1", 4, at("12:00:00"), "todo", { created: true }),
  ]);
  const get = routes(model);
  for (const observedAt of [at("18:59:59"), generationObservedAt]) {
    const response = await get("/api/overview", {
      ...select().window,
      root: "TEST-1",
      observedAt: iso(observedAt),
    });
    const { activity, work } = overviewSchema.parse(await response.json());
    expect(activity.issues).not.toBeNull();
    expect(work.counts?.total ?? null).toBe(activity.issues);
    expect(work.issues.rows.map(({ key }) => key)).toEqual(["TEST-1"]);
  }
});

const rangeStart = 2736 * minute;
const rangeEnd = 13104 * minute;
const trainingStart = to - 120 * day;

type Population = {
  training: number[];
  tests: { start: number; finish: number | null }[];
  scoped?: number;
  selected?: string;
  others?: boolean;
};

function population({
  training,
  tests,
  scoped = 3,
  selected = "type:task",
  others = true,
}: Population) {
  let event = 100;
  const rows: Snapshot[] = [];
  const add = (key: string, happened: number, state: string, options = {}) =>
    rows.push(issue(key, event++, happened, state, { labels: ["type:task"], ...options }));
  training.forEach((duration, n) => {
    add(`TEST-${1001 + n}`, trainingStart, "todo", { created: true });
    add(`TEST-${1001 + n}`, trainingStart + duration, "done");
  });
  tests.forEach(({ start, finish }, n) => {
    add(`TEST-${2001 + n}`, start, "todo", { created: true });
    if (finish !== null) add(`TEST-${2001 + n}`, finish, "done");
  });
  if (others) {
    add("TEST-3001", to - 2 * day, "todo", { created: true });
    add("TEST-3002", to - 5 * day, "todo", { created: true, labels: ["type:bug"] });
    add("TEST-3003", to - 6 * day, "todo", { created: true, written: to - 5 * day });
    add("TEST-3003", to - 5.5 * day, "done");
  }
  const kind = { labels: [selected] };
  add("TEST-1", to - 20 * day, "todo", { created: true, ...kind });
  add("TEST-2", to - 20 * day, "todo", {
    created: true,
    parents: ["TEST-1"],
    blocked: ["TEST-3"],
    ...kind,
  });
  for (let n = 3; n <= scoped; n++)
    add(`TEST-${n}`, to - 20 * day, "todo", { created: true, parents: ["TEST-1"], ...kind });
  return rows;
}

const tenDays = Array.from({ length: 10 }, (_, n) => (n + 1) * day);

function heldOut({
  moved = false,
  finished = 20,
  overdue = 0,
  ...rest
}: Partial<Population> & {
  moved?: boolean;
  finished?: number;
  overdue?: number;
} = {}) {
  const inside = [2, 2.5, 3, 3.5, 4, 4.5, 5, 5.5, 6, 7, 8, 9].map((days) => days * day);
  const outside = [rangeStart - 1, rangeEnd + 1, day, 10 * day, day / 2, 11 * day];
  const offsets: (number | null)[] = [rangeStart, rangeEnd, ...inside, ...outside]
    .slice(0, finished)
    .map((offset, i) => (i >= finished - overdue ? null : offset));
  if (moved) offsets[2] = 9.5 * day;
  const tests = offsets.map((offset, i) => {
    const start = to - 13 * day + (i + 1) * minute;
    return { start, finish: offset === null ? null : start + offset };
  });
  return population({ training: tenDays, tests, ...rest });
}

const sixtyPercentTests = Array.from({ length: 60 }, (_, i) => {
  const start = to - testDays * day + Math.floor((i * testDays * day) / 60) + 1;
  const finish = start + (i % 5 < 3 ? 4.5 : 40) * day;
  return { start, finish: finish < to ? finish : null };
});

function sixtyPercent() {
  return population({
    training: [3, 4, 5, 7, 9, 11, 13, 15, 18, 19].map((days) => days * day),
    tests: sixtyPercentTests,
    others: false,
  });
}

async function readForecast(rows: Snapshot[], query: Record<string, string> = { root: "TEST-1" }) {
  using model = await modelWith(rows);
  const response = await routes(model)("/api/overview/work", { ...select().window, ...query });
  expect(response.status).toBe(200);
  return workSchema.parse(await response.json());
}

test("the route dates open work when 14 of 20 held-out outcomes fall in range", async () => {
  const work = await readForecast(heldOut());
  expect(work.forecast).toEqual({
    status: "available",
    reason: null,
    dated: 3,
    validation: expect.objectContaining({
      testFrom: iso(to - testDays * day),
      testTo: iso(to),
      finished: 20,
      overdue: 0,
      sample: 20,
      covered: 14,
      coverage: 0.7,
      abstained: 2,
      censored: 1,
      training: 10,
    }),
  });
  const start = to - 20 * day;
  const tenthPercentileOfAllFinishes = day;
  const ninetiethPercentileOfAllFinishes = rangeEnd + 1;
  const range = {
    from: iso(start + tenthPercentileOfAllFinishes),
    to: iso(start + ninetiethPercentileOfAllFinishes),
  };
  expect(
    work.issues.rows
      .toSorted((x, y) => (x.key < y.key ? -1 : 1))
      .map(({ key, range }) => [key, range])
  ).toEqual(["TEST-1", "TEST-2", "TEST-3"].map((key) => [key, range]));
});

test.each([
  {
    name: "one covered finish moves outside its range",
    rows: () => heldOut({ moved: true }),
    validation: { finished: 20, overdue: 0, sample: 20, covered: 13, coverage: 0.65 },
    numbers: [13, 20],
  },
  {
    name: "only 19 test issues finished",
    rows: () => heldOut({ finished: 19 }),
    validation: { finished: 19, overdue: 0, sample: 19, covered: 14 },
    numbers: [19, 20],
  },
  {
    name: "14 test issues finished and 6 are still open after their ranges ended",
    rows: () => heldOut({ overdue: 6 }),
    validation: { finished: 14, overdue: 6, sample: 20, covered: 14, coverage: 0.7 },
    numbers: [14, 6, 20],
  },
  {
    name: "the method holds 60% of outcomes and no test range has ended",
    rows: sixtyPercent,
    validation: {
      finished: 0,
      overdue: 0,
      sample: 0,
      covered: 0,
      coverage: null,
      abstained: 0,
      censored: sixtyPercentTests.length,
    },
    numbers: [0, 20],
  },
  {
    name: "no selected open issue has 10 earlier finishes of its kind",
    rows: () => heldOut({ selected: "type:bug" }),
    validation: { finished: 20, overdue: 0, sample: 20, covered: 14, coverage: 0.7 },
    numbers: [],
  },
])("the route shows no date when $name", async ({ rows, validation, numbers }) => {
  const work = await readForecast(rows());
  expect(work.forecast).toMatchObject({ status: "unavailable", validation });
  for (const number of numbers)
    expect(work.forecast?.reason).toMatch(new RegExp(`\\b${number}\\b`));
  expect(work.forecast?.reason?.match(/[.?!]\s/g) ?? []).toEqual([]);
  expect(work.issues.rows.map(({ range }) => range)).toEqual([null, null, null]);
});

test("an experiment selection has no open work figures: each says why, and none is a zero", async () => {
  const work = await readForecast(heldOut(), { experiment: "trial-one" });
  expect(work.counts).toBeNull();
  expect(work.issues).toEqual({ rows: [], next: null, total: null });
  expect(work.prerequisiteChain).toEqual([]);
  expect(work.history).toBeNull();
  expect(work.forecast).toBeNull();
  const claims = Object.values(work.claims);
  expect(claims.map(({ state }) => state)).toEqual(claims.map(() => "unknown"));
  expect(new Set(claims.map(({ detail }) => detail)).size).toBe(1);
  expect(claims[0]?.detail).toBeTruthy();
});

const claim = {
  source: "Dispatch issue snapshots",
  host: null,
  through: iso(to),
  state: "complete",
  detail: null,
};

test("the contract refuses a date without a passing test or with an unavailable forecast", () => {
  const validation = {
    method: "Earlier finishes",
    outcome: "First close to done",
    targetCoverage: 0.8,
    minimumCoverage: 0.7,
    minimumSample: 20,
    testFrom: iso(to - testDays * day),
    testTo: iso(to),
    training: 10,
    finished: 20,
    overdue: 0,
    sample: 20,
    covered: 0,
    coverage: 0,
    abstained: 0,
    censored: 0,
  };
  const work = {
    asOf: iso(to),
    observedAt: iso(to),
    counts: { total: 1, open: 1, done: 0, closedOther: 0, unknown: 0, blocked: 0, unresolved: 0 },
    issues: {
      rows: [
        {
          key: "TEST-1",
          title: null,
          status: "todo",
          group: "rest",
          href: "dispatch://TEST-1",
          owner: null,
          ownerEstimate: null,
          range: { from: iso(to), to: iso(to + day) },
          prerequisites: [],
        },
      ],
      next: null,
      total: 1,
    },
    prerequisiteChain: [],
    history: null,
    shouldMove: {
      checkpoint: iso(from),
      count: 0,
      unclaimed: 0,
      priorityUnknown: 0,
      statusWithheld: 0,
      basis: "The count is of issues with no change since a checkpoint.",
      note: null,
      rows: [],
      next: null,
    },
    claims: {
      counts: claim,
      series: claim,
      forecast: claim,
      shouldMove: claim,
      workThrough: claim,
    },
  };
  const passing = { ...validation, covered: 14, coverage: 0.7 };
  const forecast = (value: unknown) => workSchema.safeParse({ ...work, forecast: value }).success;
  expect(forecast({ status: "available", reason: null, validation: passing, dated: 1 })).toBe(true);
  expect(forecast({ status: "available", reason: null, validation, dated: 1 })).toBe(false);
  expect(forecast({ status: "unavailable", reason: "No test.", validation: passing })).toBe(false);
  const overdueMisses = { ...passing, finished: 14, overdue: 6 };
  expect(forecast({ status: "available", reason: null, validation: overdueMisses, dated: 1 })).toBe(
    false
  );
  const page = (forecastStatus: string) =>
    workPageSchema.safeParse({
      asOf: work.asOf,
      observedAt: work.observedAt,
      claims: { counts: claim, forecast: claim },
      forecastStatus,
      issues: { rows: work.issues.rows, next: work.issues.next },
    }).success;
  expect(page("available")).toBe(true);
  expect(page("unavailable")).toBe(false);
});

test("an unobserved removal cannot erase a witnessed link and a missing state cannot clear it", async () => {
  using model = await modelWith([
    issue("TEST-1", 1, at("12:00:00"), "todo", { blocked: ["OUT-99"], created: true }),
    issue("TEST-1", 2, at("18:00:00"), "todo", { written: at("19:00:00") }),
    issue("TEST-2", 3, at("17:00:00"), "todo", {
      parents: ["TEST-1"],
      written: at("19:00:00"),
      created: true,
    }),
  ]);
  const read = (observedAt: number) =>
    withSelection(model, select(), (read) => readWork(model.db, read, { observedAt }));
  const before = read(at("18:59:59.999"));
  expect(before.counts).toEqual({
    total: 2,
    open: 1,
    done: 0,
    closedOther: 0,
    unknown: 1,
    blocked: 0,
    unresolved: 1,
  });
  expect(before.issues.rows[0]?.prerequisites).toMatchObject([
    { key: "OUT-99", status: null, state: "unknown" },
  ]);
  const after = read(at("19:00:00"));
  expect(after.issues.rows.map(({ key }) => key)).toEqual(["TEST-1", "TEST-2"]);
  expect(after.issues.rows[0]?.prerequisites).toEqual([]);
});

test("history counts a known creation, closure and reopening in the fixed window-end scope", async () => {
  const cut = at("19:00:00");
  using model = await modelWith([
    issue("TEST-1", 1, at("12:00:00"), "todo", { created: true }),
    issue("TEST-2", 2, at("16:00:00"), "todo", { parents: ["TEST-1"], created: true }),
    issue("TEST-2", 3, at("17:00:00"), "done", { parents: ["TEST-1"] }),
    issue("TEST-2", 4, at("18:00:00"), "testing", { parents: ["TEST-1"] }),
  ]);
  const work = withSelection(model, select(cut), (read) => readWork(model.db, read));
  expect(work.history).toEqual({
    basis: "scope-at-end",
    points: [
      { at: iso(from), total: 1, done: 0, unknown: 0 },
      { at: iso(at("16:00:00")), total: 2, done: 0, unknown: 0 },
      { at: iso(at("17:00:00")), total: 2, done: 1, unknown: 0 },
      { at: iso(at("18:00:00")), total: 2, done: 0, unknown: 0 },
      { at: iso(cut), total: 2, done: 0, unknown: 0 },
    ],
  });
});

test("only a current owner's own visible estimate counts and deleting its comment removes it", async () => {
  const estimate = comment(6, at("18:00:00"), "owner@example.test", "ETA: 2026-12-28", "02");
  using model = await modelWith(
    [issue("TEST-1", 1, at("12:00:00"), "todo", { created: true })],
    [
      comment(5, at("17:00:00"), "other@example.test", "ETA: 2026-12-29", "01"),
      estimate,
      comment(7, at("18:10:00"), "owner@example.test", "Might be quick. Not an estimate.", "03"),
      comment(8, at("20:00:00"), "owner@example.test", null, "02"),
    ]
  );
  const read = (cut: number) =>
    withSelection(model, select(cut), (read) =>
      readWork(model.db, read, { dispatchOrigin: "https://dispatch.example" })
    );
  expect(read(at("17:30:00")).issues.rows[0]?.ownerEstimate).toBeNull();
  const visible = read(at("19:00:00")).issues.rows[0]?.ownerEstimate;
  expect(visible).toMatchObject({
    text: estimate.body,
    owner: estimate.author,
    at: iso(estimate.at),
  });
  expect(visible?.href).toEndWith(estimate.id);
  expect(read(to).issues.rows[0]?.ownerEstimate).toBeNull();
});

test("a later page of open work refuses a cursor from another generation, selection, section or observation time", async () => {
  const keys = Array.from({ length: pageSize + 1 }, (_, i) => `TEST-${i + 1}`);
  using model = await modelWith(
    keys.map((key, i) =>
      issue(key, i + 1, at("12:00:00"), "todo", {
        parents: i === 0 ? [] : ["TEST-1"],
        created: true,
      })
    )
  );
  const get = routes(model);
  const observedAt = iso(at("20:00:00"));
  const selection = { ...select().window, root: "TEST-1", observedAt };
  expect(
    await failure(
      get("/api/overview/work", { ...selection, observedAt: iso(generationObservedAt + 1) })
    )
  ).toEqual([409, "observation_not_ready"]);
  const first = workSchema.parse(await (await get("/api/overview/work", selection)).json());
  expect(first.issues.rows).toHaveLength(pageSize);
  expect(first.counts?.open).toBe(keys.length);
  const cursor = first.issues.next;
  if (cursor === null) throw new Error("The first page of open work has no cursor.");
  const later = (changes: Record<string, string | undefined> = {}) =>
    get("/api/overview/work/page", { ...selection, cursor, ...changes });
  const next = await later();
  expect(next.status).toBe(200);
  expect(workPageSchema.parse(await next.json()).issues).toEqual({
    rows: [expect.objectContaining({ key: keys.toSorted().at(-1) })],
    next: null,
  });
  const decoded: unknown[] = JSON.parse(Buffer.from(cursor, "base64url").toString("utf8"));
  const otherSection = Buffer.from(
    JSON.stringify(decoded.map((value) => (value === workSection ? "openPulls" : value)))
  ).toString("base64url");
  for (const changes of [
    { root: "TEST-2" },
    { from: iso(from + 1) },
    { observedAt: iso(at("19:00:00")) },
    { observedAt: undefined },
    { cursor: otherSection },
    { cursor: "not-a-cursor" },
  ])
    expect(await failure(later(changes))).toEqual([400, "invalid_cursor"]);
  expect(await failure(later({ observedAt: iso(generationObservedAt + 1) }))).toEqual([
    409,
    "observation_not_ready",
  ]);
  model.db.run("UPDATE generation SET id = 'another'");
  expect(await failure(later())).toEqual([409, "stale_generation"]);
  expect(await failure(later({ generation: "another" }))).toEqual([409, "stale_generation"]);
});

test("a later page of open work keeps the first page's forecast test instead of running it again", async () => {
  using model = await modelWith(heldOut({ scoped: pageSize + 1 }));
  const get = routes(model);
  const selection = { ...select().window, root: "TEST-1" };
  const first = workSchema.parse(await (await get("/api/overview/work", selection)).json());
  expect(first.forecast?.status).toBe("available");
  expect(first.issues.rows.every(({ range }) => range !== null)).toBe(true);
  model.db.run("DELETE FROM overview_work_snapshot WHERE issue_key GLOB 'TEST-2???'");
  const cursor = first.issues.next;
  if (cursor === null) throw new Error("The first page of open work has no cursor.");
  const next = await get("/api/overview/work/page", { ...selection, cursor });
  expect(next.status).toBe(200);
  const page = workPageSchema.parse(await next.json());
  expect(page.forecastStatus).toBe("available");
  expect(page.issues.rows).toHaveLength(1);
  expect(page.issues.rows[0]?.range).not.toBeNull();
});

test("a later page shows no range after a failed forecast test, and a cursor that carries a forecast verdict is refused", async () => {
  using model = await modelWith(heldOut({ scoped: pageSize + 1, moved: true }));
  const get = routes(model);
  const selection = { ...select().window, root: "TEST-1" };
  const first = workSchema.parse(await (await get("/api/overview/work", selection)).json());
  expect(first.forecast?.status).toBe("unavailable");
  const cursor = first.issues.next;
  if (cursor === null) throw new Error("The first page of open work has no cursor.");
  const next = await get("/api/overview/work/page", { ...selection, cursor });
  expect(next.status).toBe(200);
  const page = workPageSchema.parse(await next.json());
  expect(page.forecastStatus).toBe("unavailable");
  expect(page.issues.rows.map(({ range }) => range)).toEqual([null]);
  const decoded: unknown[] = JSON.parse(Buffer.from(cursor, "base64url").toString("utf8"));
  const withVerdict = Buffer.from(
    JSON.stringify([...decoded.slice(0, -1), "available", decoded.at(-1)])
  ).toString("base64url");
  const edited = await get("/api/overview/work/page", { ...selection, cursor: withVerdict });
  expect(edited.status).toBe(400);
});

test("a later page keeps the first page's status when the test passed but no open issue of the selection can be dated", async () => {
  using model = await modelWith(heldOut({ scoped: pageSize + 1, selected: "type:rare" }));
  const get = routes(model);
  const selection = { ...select().window, root: "TEST-1" };
  const first = workSchema.parse(await (await get("/api/overview/work", selection)).json());
  expect(first.forecast).toMatchObject({ status: "unavailable", validation: { finished: 20 } });
  const cursor = first.issues.next;
  if (cursor === null) throw new Error("The first page of open work has no cursor.");
  const page = workPageSchema.parse(
    await (await get("/api/overview/work/page", { ...selection, cursor })).json()
  );
  expect(page.forecastStatus).toBe("unavailable");
  expect(page.issues.rows.every(({ range }) => range === null)).toBe(true);
});

test("the header, the open-work total and each series point count one set: an issue with no snapshot is in it as unknown but not listed, and one created after the cut is in none of them", async () => {
  using model = await modelWith(
    [
      issue("TEST-1", 1, at("12:00:00"), "todo", { created: true }),
      issue("TEST-2", 2, at("12:00:00"), "todo", { parents: ["TEST-1"], created: true }),
      issue("TEST-2", 3, at("16:00:00"), "done", { parents: ["TEST-1"] }),
    ],
    [],
    {
      unrecorded: [["TEST-3", "TEST-1"]],
      createdAfterCut: [["TEST-4", "TEST-1", to + 500, to + 800]],
    }
  );
  const get = routes(model);
  const read = async (observedAt: number) => {
    const query = { ...select().window, root: "TEST-1", observedAt: iso(observedAt) };
    const { activity, work } = overviewSchema.parse(
      await (await get("/api/overview", query)).json()
    );
    const points = work.history?.points ?? [];
    return {
      header: activity.issues,
      counts: work.counts,
      rows: work.issues.rows.map(({ key }) => key),
      first: points[0] && { total: points[0].total, done: points[0].done },
      last: points.at(-1) && {
        total: points.at(-1)?.total,
        done: points.at(-1)?.done,
        unknown: points.at(-1)?.unknown,
      },
    };
  };
  const counts = { open: 1, done: 1, closedOther: 0, unknown: 1, blocked: 0, unresolved: 0 };
  expect(await read(generationObservedAt)).toEqual({
    header: 3,
    counts: { ...counts, total: 3 },
    rows: ["TEST-1"],
    first: { total: 3, done: 0 },
    last: { total: 3, done: 1, unknown: 1 },
  });
  expect(await read(to + 700)).toEqual({
    header: 4,
    counts: { ...counts, total: 4, unknown: 2 },
    rows: ["TEST-1"],
    first: { total: 4, done: 0 },
    last: { total: 4, done: 1, unknown: 2 },
  });
});

const rareTree = (count: number) => [
  issue("TEST-9000", 9000, to - 20 * day, "todo", { created: true, labels: ["type:rare"] }),
  ...Array.from({ length: count }, (_, n) =>
    issue(`TEST-${9001 + n}`, 9001 + n, to - 20 * day, "todo", {
      created: true,
      parents: ["TEST-9000"],
      labels: ["type:rare"],
    })
  ),
];

test.each([
  { name: "another scope at the same cut", target: { root: "TEST-9000" }, change: undefined },
  {
    name: "another observation time",
    target: { root: "TEST-1", observedAt: iso(to - 13 * day) },
    change: undefined,
  },
  {
    name: "a new generation",
    target: { root: "TEST-1" },
    change: (model: ReadModel) =>
      model.db.exec(`
        DELETE FROM overview_work_snapshot WHERE issue_key GLOB 'TEST-2???';
        UPDATE generation SET id = 'next';
        UPDATE surface_preparations SET generation_id = 'next' WHERE surface = 'overview';
      `),
  },
])(
  "a later page follows its own first page after $name warmed the same connection, and a fresh connection agrees",
  async ({ target, change }) => {
    const path = join(directory(), "activity.sqlite");
    using model = await modelWith(
      [...heldOut({ scoped: pageSize + 1 }), ...rareTree(pageSize + 1)],
      [],
      {
        path,
      }
    );
    const opened: ReadModel[] = [];
    const connection = () => {
      const other = openModel(path, migrations);
      opened.push(other);
      return routes(other);
    };
    try {
      const window = select().window;
      const warmed = connection();
      const warm = workSchema.parse(
        await (await warmed("/api/overview/work", { ...window, root: "TEST-1" })).json()
      );
      expect(warm.forecast?.status).toBe("available");
      change?.(model);
      const first = workSchema.parse(
        await (await connection()("/api/overview/work", { ...window, ...target })).json()
      );
      expect(first.forecast?.status).toBe("unavailable");
      const cursor = first.issues.next ?? expect.unreachable();
      for (const get of [warmed, connection()]) {
        const response = await get("/api/overview/work/page", { ...window, ...target, cursor });
        const page = workPageSchema.parse(await response.json());
        expect(page.forecastStatus).toBe("unavailable");
        expect(page.issues.rows.map(({ range }) => range)).toEqual(
          page.issues.rows.map(() => null)
        );
      }
    } finally {
      for (const other of opened) other.close();
    }
  }
);

test("an issue whose state is not known at the cut has no range on any page", async () => {
  using model = await modelWith([
    ...heldOut({ scoped: pageSize + 1 }),
    issue("TEST-999", 9998, to - 20 * day, "todo", {
      created: true,
      parents: ["TEST-1"],
      labels: ["type:task"],
    }),
    issue("TEST-999", 9999, to - 19 * day, "blocked", {
      parents: ["TEST-1"],
      labels: ["type:task"],
    }),
  ]);
  model.db.exec(`INSERT INTO issue_tree_read
    SELECT NULL, 'complete', NULL, observed_at, end_at, id FROM generation;
    INSERT OR IGNORE INTO issue_tree_nodes SELECT issue_key, project, title, status,
      (SELECT min(a.ancestor) FROM issue_ancestors a WHERE a.issue_key = issues.issue_key), 1
    FROM issues`);
  const get = routes(model);
  const query = { ...select().window, root: "TEST-1" };
  const first = workSchema.parse(await (await get("/api/overview/work", query)).json());
  expect(first.forecast?.status).toBe("available");
  const cursor = first.issues.next ?? expect.unreachable();
  const second = workPageSchema.parse(
    await (await get("/api/overview/work/page", { ...query, cursor })).json()
  );
  expect(second.claims.counts.state).toBe("complete");
  const rows = [...first.issues.rows, ...second.issues.rows];
  expect(rows.find(({ key }) => key === "TEST-999")).toMatchObject({
    status: "blocked",
    range: null,
  });
  expect(second.issues.rows.map(({ key }) => key)).toContain("TEST-999");
  expect(rows.filter(({ key }) => key !== "TEST-999").every(({ range }) => range !== null)).toBe(
    true
  );
});

const known = (stratum: string, count: number, lastKnownAt?: number): StudyRow[] =>
  Array.from({ length: count }, (_, n) => ({
    key: `${stratum}-${n + 1}`,
    stratum,
    startAt: 0,
    forecastAt: 0,
    finishAt: (n + 1) * day,
    finishObservedAt: n === count - 1 && lastKnownAt !== undefined ? lastKnownAt : (n + 1) * day,
  }));
const tested = (key: string, stratum: string, start: number, finishAt: number | null = null) => ({
  key,
  stratum,
  startAt: start,
  forecastAt: start,
  finishAt,
  finishObservedAt: finishAt,
});
const cut = 100 * day;

test("a test issue counts only after its range ends, whether it finished or is still open", () => {
  const ended = cut - 13 * day;
  const running = cut - 5 * day;
  expect(
    scoreStudy(
      [
        ...known("s", 10),
        tested("open-ended", "s", ended),
        tested("inside-ended", "s", ended, ended + 3 * day),
        tested("outside-ended", "s", ended, ended + day / 2),
        tested("open-running", "s", running),
        tested("inside-running", "s", running, running + 3 * day),
        tested("outside-running", "s", running, running + day / 2),
        ...known("untouched", 10),
        tested("ends-at-cut", "untouched", cut - rangeEnd),
      ],
      cut
    )
  ).toMatchObject({
    finished: 2,
    overdue: 1,
    sample: 3,
    covered: 1,
    coverage: 1 / 3,
    censored: 4,
    abstained: 0,
    training: 10,
  });
});

test("a test forecast trains only on finishes recorded before it and abstains when its outcome is known", () => {
  const lastLateFinish = cut - 13.5 * day;
  expect(
    scoreStudy(
      [
        ...known("s", 10),
        ...known("late", 10, lastLateFinish),
        tested("before-last-late-finish", "late", cut - 13.9 * day, cut - 13.6 * day),
        tested("after-both-late-finishes", "late", cut - 13.4 * day, cut - 10 * day),
        tested("window-start", "s", cut - testDays * day, cut - 12 * day),
        tested("known", "s", cut - 5 * day, cut - 6 * day),
        tested("at-cut", "s", cut),
      ],
      cut
    )
  ).toMatchObject({
    testFrom: new Date(cut - testDays * day).toISOString(),
    testTo: new Date(cut).toISOString(),
    finished: 2,
    overdue: 0,
    sample: 2,
    covered: 2,
    coverage: 1,
    abstained: 2,
    censored: 0,
    training: 21,
  });
});

test("the candidate fits the central 80% of witnessed earlier durations", () => {
  expect(fitInterval([100, 200, 300, 400, 500, 600, 700, 800, 900, 1000], 2000)).toEqual({
    from: 2190,
    to: 2910,
  });
  expect(fitInterval([100, 200], 2000)).toBeNull();
});
