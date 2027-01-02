import { expect, test } from "bun:test";
import type { Coverage } from "../../../shared/contract";
import { pullCreditCoverageReason, pullsCoverageSources } from "../pulls/contract";
import { type Checkin, checkinSchema } from "./checkin/contract";
import {
  type ClaimContext,
  claimsFor,
  type OverviewSources,
  productionSources,
  type SourceState,
} from "./claims";
import { fixtureCut, fixtureQuery, fixtureSince, overviewFixture } from "./claims-fixture";
import { type Overview, overviewSchema } from "./contract";
import type { Production } from "./deploys";
import { claimsSchema } from "./figures";

const minute = 60_000;
const hour = 60 * minute;
const iso = (at: number) => new Date(at).toISOString();
const { from, to, observedAt } = fixtureCut;

const figures = claimsSchema.keyof().options;
type Figure = (typeof figures)[number];
type States = Record<Figure, Coverage["state"]>;

const every = (state: Coverage["state"]) =>
  Object.fromEntries(figures.map((figure) => [figure, state])) as States;
const readyStates: States = {
  ...every("complete"),
  merged: "partial",
  production: "unknown",
  openPulls: "partial",
  doneThrough: "partial",
  notMergedThrough: "partial",
};
const creditReason = /every pull request credit/i;

function claimsOf(overview: Overview, checkin: Checkin): Record<Figure, Coverage> {
  return { ...overview.claims, ...overview.work.claims, ...checkin.claims };
}

function valuesOf(overview: Overview, checkin: Checkin) {
  const point = overview.work.history?.points.at(-1);
  return {
    issues: overview.activity.issues,
    sessions: overview.activity.linkedSessions,
    receiptHosts: overview.receipt.coverage
      .filter(({ source, host }) => source === "transcripts" && host !== null)
      .map(({ host, through }) => [host, through]),
    work: overview.work.counts,
    workRows: overview.work.issues.rows.map(({ key }) => key),
    chain: overview.work.prerequisiteChain.map(({ key }) => key),
    series: point ? { total: point.total, done: point.done, unknown: point.unknown } : null,
    forecast: overview.work.forecast?.status ?? null,
    pulls: checkin.pullCounts,
    merged: (checkin.doneByIssue?.rows ?? []).flatMap(({ pulls }) =>
      pulls.map(({ number, creditAtMerge }) => [number, creditAtMerge])
    ),
    open: (checkin.notMerged?.groups ?? []).flatMap(({ rows }) =>
      rows.map(({ number, hold }) => [number, hold?.kind ?? null])
    ),
    checkin: checkin.counts,
    lists: {
      finished: checkin.doneByIssue?.rows.filter(({ done }) => done).length ?? 0,
      changes: checkin.changes.rows.length,
      decisions: checkin.decisions.rows.length,
      summaries: checkin.summaries.rows.length,
    },
    checkinHosts: checkin.coverage
      .filter(({ source, host }) => source === "transcripts" && host !== null)
      .map(({ host, through }) => [host, through]),
  };
}
type Values = ReturnType<typeof valuesOf>;

const baseline: Values = {
  issues: 5,
  sessions: 2,
  receiptHosts: [
    ["alpha", iso(to)],
    ["beta", iso(to)],
  ],
  work: { total: 5, open: 3, done: 1, closedOther: 0, unknown: 1, blocked: 1, unresolved: 0 },
  workRows: ["DEMO-2", "DEMO-1", "DEMO-6"],
  chain: ["DEMO-2", "DEMO-6"],
  series: { total: 5, done: 1, unknown: 1 },
  forecast: "unavailable",
  pulls: { open: 1, merged: 1, unknown: 0 },
  merged: [[11, "DEMO-3"]],
  open: [[12, "dependency"]],
  checkin: {
    changes: 4,
    comments: 2,
    stateChanges: 1,
    finished: 1,
    deployed: 0,
    summaries: 1,
    decisions: 1,
  },
  lists: { finished: 1, changes: 4, decisions: 1, summaries: 1 },
  checkinHosts: [
    ["alpha", iso(to)],
    ["beta", iso(to)],
  ],
};

type Fixture = Awaited<ReturnType<typeof overviewFixture>>;

async function readCheckin(f: Fixture, query: Record<string, string | null> = {}) {
  const response = await f.get(
    "/api/overview/checkin",
    { since: fixtureSince, ...query },
    { "Activity-Build-Observation": "1" }
  );
  expect(response.status).toBe(200);
  return checkinSchema.parse(response.body);
}

async function read(
  f: Fixture,
  query: Record<string, string | null> = {},
  since: string | null = fixtureSince
) {
  const overview = await f.get("/api/overview", query);
  expect(overview).toMatchObject({ status: 200 });
  const o = overviewSchema.parse(overview.body);
  const c = await readCheckin(f, { ...query, since });
  const claims = claimsOf(o, c);
  return {
    overview: o,
    checkin: c,
    claims,
    states: Object.fromEntries(figures.map((figure) => [figure, claims[figure]?.state])),
    throughs: Object.fromEntries(figures.map((figure) => [figure, claims[figure]?.through])),
    values: valuesOf(o, c),
  };
}

const allThrough = (at: string | null) => ({
  ...Object.fromEntries(figures.map((figure) => [figure, at])),
  production: null,
});

// The issue-snapshot receipt alone proves the tree when the refresh reads no authorized tree.
const snapshotOnly = { authorizedTree: false };

async function withFixture(
  use: (f: Fixture) => Promise<void>,
  options: Parameters<typeof overviewFixture>[1] = {}
) {
  const f = await overviewFixture(":memory:", options);
  try {
    const ready = await read(f);
    expect(ready.states).toEqual(readyStates);
    expect(ready.values).toEqual(baseline);
    expect(ready.throughs).toEqual(allThrough(iso(to)));
    for (const figure of figures) {
      if (figure === "production")
        expect(ready.claims[figure].detail).toContain("could not verify the current deployments");
      else if (readyStates[figure] === "partial")
        expect(ready.claims[figure].detail).toMatch(creditReason);
      else expect(ready.claims[figure]?.detail).toBeNull();
    }
    expect(ready.checkin.production).toBeNull();
    expect(ready.checkin.doneByIssue?.rows.flatMap(({ pulls }) => pulls)).toContainEqual(
      expect.objectContaining({
        number: 11,
        production: { deployed: 2, affected: 2, reason: null, observedAt: iso(observedAt) },
      })
    );
    await use(f);
  } finally {
    f.close();
  }
}

async function recovers(f: Fixture) {
  const after = await read(f);
  expect(after.states).toEqual(readyStates);
  expect(after.values).toEqual(baseline);
  return after;
}

test("the should-move card reads the same default checkpoint the check-in resolves, not the window start", async () => {
  const f = await overviewFixture();
  try {
    const overview = overviewSchema.parse((await f.get("/api/overview")).body);
    const checkin = checkinSchema.parse((await f.get("/api/overview/checkin")).body);
    // The default checkpoint is the reader's last comment, so it is not the window start.
    expect(checkin.checkpoint.at).toBe(iso(to - 16 * hour));
    expect(checkin.checkpoint.at).not.toBe(iso(from));
    expect(overview.work.shouldMove.checkpoint).toBe(checkin.checkpoint.at);
  } finally {
    f.close();
  }
});

test("the should-move card reads the reader's own checkpoint when the page asks for one", async () => {
  const f = await overviewFixture();
  try {
    const overview = overviewSchema.parse(
      (await f.get("/api/overview", { since: fixtureSince })).body
    );
    const checkin = checkinSchema.parse(
      (await f.get("/api/overview/checkin", { since: fixtureSince })).body
    );
    // The explicit checkpoint is not the default the reader's last comment gives, so a card that
    // drops `since` reads a different period from Done and the check-in on the same page.
    expect(fixtureSince).not.toBe(iso(to - 16 * hour));
    expect(checkin.checkpoint.at).toBe(fixtureSince);
    expect(overview.work.shouldMove.checkpoint).toBe(fixtureSince);
    expect(overview.work.shouldMove.checkpoint).toBe(checkin.checkpoint.at);
  } finally {
    f.close();
  }
});

for (const [name, flip] of [
  ["stamped to another generation", "staleSessions"],
  ["with no periods at all", "noSessions"],
] as const)
  test(`S2 session periods ${name}: only the session count and host receipts become unknown`, () =>
    withFixture(async (f) => {
      const restore = f.flip[flip]();
      const stale = await read(f);
      expect(stale.states).toEqual({ ...readyStates, sessions: "unknown", hosts: "unknown" });
      expect(stale.values).toEqual({
        ...baseline,
        sessions: null,
        receiptHosts: [],
        checkinHosts: [],
      });
      for (const figure of ["sessions", "hosts"] as const) {
        expect(stale.claims[figure].through).toBeNull();
        expect(stale.claims[figure].detail).not.toBeNull();
      }
      restore();
      await recovers(f);
    }));

test("S3+S4 behind: check-in and work figures have the older time, while Pulls keeps positive counts without credit at merge or the prerequisite fallback", () =>
  withFixture(async (f) => {
    const older = to - 30 * minute;
    const restore = f.flip.overviewBehind(older);
    const behind = await read(f);
    expect(behind.states).toEqual({
      ...every("partial"),
      sessions: "complete",
      hosts: "complete",
      production: "unknown",
      agentHours: "complete",
    });
    expect(behind.values).toEqual({
      ...baseline,
      issues: 6,
      work: { total: 6, open: 3, done: 1, closedOther: 0, unknown: 2, blocked: 1, unresolved: 0 },
      workRows: ["DEMO-2", "DEMO-1", "DEMO-6"],
      series: { total: 6, done: 1, unknown: 2 },
      merged: [[11, null]],
      open: [[12, null]],
    });
    expect(behind.throughs).toEqual({
      ...allThrough(iso(older)),
      issues: iso(to),
      sessions: iso(to),
      hosts: iso(to),
      agentHours: iso(to),
      merged: iso(to),
      openPulls: iso(to),
      doneThrough: iso(to),
      notMergedThrough: iso(to),
    });
    for (const figure of figures)
      if (behind.states[figure] === "partial") expect(behind.claims[figure].detail).not.toBeNull();
    restore();
    await recovers(f);
  }));

test("S3+S4 behind after a real failed refresh: the core keeps the earlier preparation and the figures say so, then a good refresh brings them back", () =>
  withFixture(async (f) => {
    await f.republish({ overview: true });
    const failed = await read(f);
    for (const figure of [
      "issues",
      "finished",
      "records",
      "checkpoint",
      "counts",
      "series",
      "forecast",
      "workThrough",
      "recordsThrough",
      "openPulls",
    ] as const)
      expect([figure, failed.states[figure]]).toEqual([figure, "partial"]);
    expect(failed.claims.merged.state).toBe("partial");
    expect(failed.claims.merged.detail).toMatch(creditReason);
    expect(failed.claims.merged.detail).not.toContain("its refresh failed");
    expect(failed.overview.receipt.surfaceData?.reason).toBeTruthy();
    await f.republish();
    await recovers(f);
  }));

test("S3+S4 never prepared, with its earlier rows left in its tables: no check-in or work figure shows a number, the header counts every scoped issue as partial", () =>
  withFixture(async (f) => {
    const restore = f.flip.overviewMissing();
    const missing = await read(f);
    expect(missing.states).toEqual({
      ...every("unknown"),
      issues: "partial",
      sessions: "complete",
      hosts: "complete",
      merged: "partial",
      agentHours: "complete",
      openPulls: "partial",
      doneThrough: "partial",
      notMergedThrough: "partial",
    });
    expect(missing.values).toEqual({
      ...baseline,
      issues: 6,
      work: null,
      workRows: [],
      chain: [],
      series: null,
      forecast: null,
      merged: [[11, null]],
      open: [[12, null]],
      checkin: null,
      lists: { finished: 0, changes: 0, decisions: 0, summaries: 0 },
    });
    for (const figure of figures)
      if (missing.states[figure] === "unknown") {
        expect([figure, missing.claims[figure].through]).toEqual([figure, null]);
        expect(missing.claims[figure].detail).not.toBeNull();
      }
    expect(missing.throughs.doneThrough).toBe(iso(to));
    expect(missing.checkin.checkpoint.kind).toBe("explicit");
    const ready = await (async () => {
      restore();
      const found = await read(f, {}, null);
      f.flip.overviewMissing();
      return found;
    })();
    expect(ready.checkin.checkpoint.kind).toBe("comment");
    const unset = await read(f, {}, null);
    expect(unset.checkin.checkpoint).toMatchObject({ kind: "window_start", comment: null });
    restore();
    await recovers(f);
  }));

test("S3+S4 never prepared: the work figures share one reason and the check-in figures another, so each names its own block's data", () =>
  withFixture(async (f) => {
    const restore = f.flip.overviewMissing();
    const missing = await read(f);
    const reasons = (figures: readonly Figure[]) =>
      new Set(figures.map((figure) => missing.claims[figure].detail));
    const work = reasons(["counts", "series", "forecast", "workThrough"]);
    const checkin = reasons(["finished", "records", "recordsThrough"]);
    expect([work.size, checkin.size]).toEqual([1, 1]);
    const [workReason] = work;
    const [checkinReason] = checkin;
    expect(workReason).toBeTruthy();
    expect(checkinReason).toBeTruthy();
    expect(workReason).not.toBe(checkinReason);
    restore();
    await recovers(f);
  }));

test("S3+S4 complete only from a day before the check-in lists start: the check-in figures stay complete, and the work figures, which read every earlier record, are partial", () =>
  withFixture(async (f) => {
    const completeFrom = Date.parse("2026-12-22T00:00:00.000Z");
    expect(completeFrom).toBeLessThan(Date.parse(fixtureQuery.from));
    const restore = f.flip.overviewLoading(completeFrom);
    const loading = await read(f);
    expect(loading.states).toMatchObject({
      finished: "complete",
      records: "complete",
      recordsThrough: "complete",
      checkpoint: "complete",
      counts: "partial",
      series: "partial",
      forecast: "partial",
      workThrough: "partial",
    });
    restore();
    await recovers(f);
  }));

test("S3+S4 still loading earlier days: every check-in and work figure is partial and keeps its numbers", () =>
  withFixture(async (f) => {
    const restore = f.flip.overviewLoading(Date.parse("2026-12-23T00:00:00.000Z"));
    const loading = await read(f);
    expect(loading.states).toEqual({
      ...every("partial"),
      sessions: "complete",
      hosts: "complete",
      production: "unknown",
      agentHours: "complete",
    });
    expect(loading.values).toEqual({ ...baseline, merged: [[11, null]], open: [[12, null]] });
    restore();
    await recovers(f);
  }));

test("S5 missing while S3 is current: the Pulls figures are unknown with no number or row, and each block shows its other source's time and names Pulls", () =>
  withFixture(async (f) => {
    const restore = f.flip.pullsMissing();
    const missing = await read(f);
    expect(missing.states).toEqual({
      ...readyStates,
      merged: "unknown",
      openPulls: "unknown",
    });
    expect(missing.values).toEqual({ ...baseline, pulls: null, merged: [], open: [] });
    expect(missing.throughs).toMatchObject({
      merged: null,
      openPulls: null,
      doneThrough: iso(to),
      notMergedThrough: iso(to),
    });
    const pullsGap = missing.claims.merged.detail ?? expect.unreachable();
    expect(pullsGap).toMatch(/not ready/i);
    expect(pullsGap).not.toMatch(creditReason);
    expect(missing.claims.doneThrough.detail).toContain(pullsGap);
    expect(missing.claims.notMergedThrough.detail).toContain(pullsGap);
    restore();
    await recovers(f);
  }));

test("S5 behind after a real failed Pulls refresh: the Pulls figures keep the last good rows, partial, with that data's time and the reason", () =>
  withFixture(async (f) => {
    const nextObservation = observedAt + 30 * minute;
    await f.republish({ pulls: true }, nextObservation);
    const failed = await read(f);
    expect(failed.checkin.observedAt).toBe(iso(nextObservation));
    expect(failed.checkin.pullsObservedAt).toBe(iso(observedAt));
    const earlier = await read(f, { observedAt: iso(observedAt - minute) });
    expect(earlier.checkin.pullsObservedAt).toBe(iso(observedAt - minute));
    expect(failed.states).toMatchObject({
      merged: "partial",
      openPulls: "partial",
      doneThrough: "partial",
      notMergedThrough: "partial",
    });
    expect(failed.values.merged).toEqual(baseline.merged);
    expect(failed.values.open).toEqual(baseline.open);
    expect(failed.claims.merged.detail).toContain("its refresh failed");
    await f.republish({}, nextObservation);
    const recovered = await recovers(f);
    expect(recovered.checkin.pullsObservedAt).toBe(iso(nextObservation));
  }));

test("S5 stamped for this generation with no prepared cut: the reader refuses, and the Pulls figures are unknown with no row", () =>
  withFixture(async (f) => {
    const restore = f.flip.pullsCutMissing();
    const refused = await read(f);
    expect(refused.states).toMatchObject({ merged: "unknown", openPulls: "unknown" });
    expect(refused.values).toMatchObject({ pulls: null, merged: [], open: [] });
    restore();
    await recovers(f);
  }));

test("S5 behind on the same generation's tables: partial with the older data's time and its reason, never complete", () =>
  withFixture(async (f) => {
    const older = to - 30 * minute;
    const restore = f.flip.pullsBehind(older);
    const behind = await read(f);
    expect(behind.states).toMatchObject({ merged: "partial", openPulls: "partial" });
    expect(behind.throughs.merged).toBe(iso(older));
    for (const figure of ["merged", "openPulls"] as const) {
      expect(behind.claims[figure].detail).toContain("20:30");
      expect(behind.claims[figure].detail).toContain("its refresh failed: the read failed");
    }
    restore();
    await recovers(f);
  }));

test("omitting a finished issue's only saved credit leaves its Pulls counts unknown", async () => {
  const f = await overviewFixture();
  try {
    const query = { root: "DEMO-3" };
    const control = await readCheckin(f, query);
    expect(control.pullCounts?.merged).toBe(1);
    const [finished] = control.doneByIssue?.rows ?? [];
    expect(finished?.key).toBe("DEMO-3");
    expect(finished?.pulls.map(({ number }) => number)).toEqual([11]);

    f.flip.omitPullCredit(11);
    expect(
      f.db
        .query("SELECT state FROM pulls_snapshot WHERE number = 11 ORDER BY received DESC LIMIT 1")
        .get()
    ).toEqual({ state: "merged" });
    const checkin = await readCheckin(f, query);
    const receipt = checkin.coverage.find(({ source }) => source === pullsCoverageSources.credit);
    expect(receipt).toMatchObject({
      state: "unknown",
      detail: expect.stringMatching(creditReason),
    });
    expect(checkin.claims).toMatchObject({
      merged: { state: "unknown", through: null, detail: expect.stringMatching(creditReason) },
      openPulls: { state: "unknown", through: null, detail: expect.stringMatching(creditReason) },
      doneThrough: { state: "partial", detail: expect.stringMatching(creditReason) },
      notMergedThrough: { state: "partial", detail: expect.stringMatching(creditReason) },
      finished: { state: "complete" },
      records: { state: "complete" },
      agentHours: { state: "complete" },
    });
    expect(checkin.pullCounts).toBeNull();
    expect(checkin.notMerged).toBeNull();
    expect(checkin.counts).toEqual(control.counts);
    expect(checkin.counts?.finished).toBe(1);
    expect(checkin.doneByIssue).toMatchObject({
      total: 1,
      rows: [{ key: "DEMO-3", done: true, merges: null, pulls: [], agentMs: finished?.agentMs }],
    });
  } finally {
    f.close();
  }
});

test("an omitted open credit leaves no supported Done or Not merged list in its issue scope", async () => {
  const f = await overviewFixture();
  try {
    const query = { root: "DEMO-2" };
    const control = await readCheckin(f, query);
    expect(
      control.notMerged?.groups.flatMap(({ rows }) => rows.map(({ number }) => number))
    ).toEqual([12]);

    f.flip.omitPullCredit(12);
    const checkin = await readCheckin(f, query);
    expect(checkin.pullCounts).toBeNull();
    expect(checkin.doneByIssue).toBeNull();
    expect(checkin.notMerged).toBeNull();
    expect(checkin.claims.finished.state).toBe("complete");
    expect(checkin.counts?.finished).toBe(0);
  } finally {
    f.close();
  }
});

test("an omitted credit keeps the other observed count and rows partial", async () => {
  const f = await overviewFixture();
  try {
    const withoutMerge = f.flip.omitPullCredit(11);
    const open = await readCheckin(f);
    expect(open.pullCounts).toEqual({ open: 1, merged: 0, unknown: 0 });
    expect(open.claims.openPulls).toMatchObject({
      state: "partial",
      detail: expect.stringMatching(creditReason),
    });
    expect(open.claims.merged).toMatchObject({
      state: "unknown",
      detail: expect.stringMatching(creditReason),
    });
    expect(open.notMerged?.groups.flatMap(({ rows }) => rows.map(({ number }) => number))).toEqual([
      12,
    ]);
    expect(open.doneByIssue?.rows).toMatchObject([{ key: "DEMO-3", done: true, merges: null }]);
    withoutMerge();

    const withoutOpen = f.flip.omitPullCredit(12);
    const merged = await readCheckin(f);
    expect(merged.pullCounts).toEqual({ open: 0, merged: 1, unknown: 0 });
    expect(merged.claims.merged).toMatchObject({
      state: "partial",
      detail: expect.stringMatching(creditReason),
    });
    expect(merged.claims.openPulls).toMatchObject({
      state: "unknown",
      detail: expect.stringMatching(creditReason),
    });
    expect(
      merged.doneByIssue?.rows.flatMap(({ pulls }) => pulls.map(({ number }) => number))
    ).toEqual([11]);
    expect(merged.notMerged).toBeNull();
    withoutOpen();

    const control = await readCheckin(f);
    expect(control.pullCounts).toEqual(baseline.pulls);
    expect(control.doneByIssue?.rows[0]?.pulls[0]?.number).toBe(11);
    expect(control.notMerged?.groups[0]?.rows[0]?.number).toBe(12);
  } finally {
    f.close();
  }
});

test("S5 with rows the last read left behind: the Pulls figures and the Done and Not merged lines are partial and count them, the credit receipt says so, and the numbers stay", () =>
  withFixture(async (f) => {
    const changedAt = to - 45 * minute;
    const creditRow = (checkin: Checkin) =>
      checkin.coverage.find(({ source }) => source.includes("credit"));
    // With nothing behind, the credit receipt says nothing of rows left behind.
    const clean = creditRow((await read(f)).checkin);
    expect(clean?.detail).not.toContain("Changed since");
    const restore = f.flip.pullsRowsBehind(12, changedAt);
    const behind = await read(f);
    expect(behind.states).toEqual(readyStates);
    for (const figure of ["merged", "openPulls", "doneThrough", "notMergedThrough"] as const) {
      const detail = behind.claims[figure].detail ?? "";
      expect([figure, detail.includes("1 pull request")]).toEqual([figure, true]);
      expect([figure, detail.includes("20:15")]).toEqual([figure, true]);
    }
    // The lists keep the rows of the last read, so every figure keeps its value.
    expect(behind.values).toEqual(baseline);
    const credit = creditRow(behind.checkin);
    expect(credit?.state).toBe("partial");
    expect(credit?.detail).toContain("Changed since their rows were read: 1 of 2");
    // The receipt keeps the gap it already had beside the new one.
    expect(credit?.detail).toContain(clean?.detail ?? expect.unreachable());
    restore();
    await recovers(f);
  }));

test("S5 still loading earlier days: the Pulls figures are partial and keep their numbers and holds", () =>
  withFixture(async (f) => {
    const restore = f.flip.pullsLoading(Date.parse("2026-12-23T00:00:00.000Z"));
    const loading = await read(f);
    expect(loading.states).toEqual(readyStates);
    for (const figure of ["merged", "openPulls", "doneThrough", "notMergedThrough"] as const) {
      expect(loading.claims[figure].detail).toContain("23 Dec");
      expect(loading.claims[figure].detail).toMatch(creditReason);
    }
    expect(loading.values).toEqual(baseline);
    restore();
    await recovers(f);
  }));

test("S5 complete only from before the window (probe F): only the open list and its line add the date unless the checkpoint reaches earlier", () =>
  withFixture(async (f) => {
    const completeFrom = Date.parse("2026-12-22T00:00:00.000Z");
    expect(fixtureQuery.from).toBe("2026-12-22T21:00:00.000Z");
    const restore = f.flip.pullsLoading(completeFrom);
    const loading = await read(f);
    expect(loading.states).toEqual(readyStates);
    for (const figure of ["openPulls", "notMergedThrough"] as const)
      expect([figure, loading.claims[figure].detail?.includes("22 Dec")]).toEqual([figure, true]);
    for (const figure of ["merged", "doneThrough"] as const)
      expect(loading.claims[figure].detail).not.toContain("22 Dec");
    expect(loading.values).toEqual(baseline);
    const earlyCheckpoint = await read(f, {}, "2026-12-21T12:00:00.000Z");
    expect(earlyCheckpoint.states).toMatchObject({ merged: "partial", doneThrough: "partial" });
    expect(earlyCheckpoint.claims.merged.detail).toContain("22 Dec");
    expect(earlyCheckpoint.claims.doneThrough.detail).toContain("22 Dec");
    restore();
    const control = await recovers(f);
    for (const figure of ["merged", "openPulls", "doneThrough", "notMergedThrough"] as const)
      expect(control.claims[figure].detail).not.toContain("22 Dec");
    const earlyControl = await read(f, {}, "2026-12-21T12:00:00.000Z");
    expect(earlyControl.states).toEqual(readyStates);
    expect(earlyControl.claims.merged.detail).not.toContain("22 Dec");
  }));

test("S5 with no recorded merge since the checkpoint leaves production unknown", () =>
  withFixture(async (f) => {
    const completeFrom = Date.parse(fixtureQuery.from) - 60_000;
    const afterTheMerge = iso(to - 30 * minute);
    const restore = f.flip.pullsLoading(completeFrom);
    const covered = await read(f, {}, afterTheMerge);
    expect(covered.claims.merged).toMatchObject({
      state: "unknown",
      through: null,
      detail: expect.stringMatching(creditReason),
    });
    expect(covered.claims.openPulls.state).toBe("partial");
    expect(covered.checkin.pullCounts).toEqual({ open: 1, merged: 0, unknown: 0 });
    expect(covered.claims.production.state).toBe("unknown");
    expect(covered.claims.production.detail).toMatch(/verify.*every pull request credit/);
    expect(covered.checkin.production).toBeNull();
    restore();
    // A window still loading also lacks a complete credit census.
    const inside = f.flip.pullsLoading(Date.parse("2026-12-23T12:00:00.000Z"));
    const loading = await read(f, {}, afterTheMerge);
    expect(loading.claims.merged.detail).toContain("23 Dec");
    expect(loading.claims.production.state).toBe("unknown");
    expect(loading.checkin.production).toBeNull();
    inside();
    await recovers(f);
  }));

test("S5 complete only from a day after the cut: every Pulls figure is partial and says that no day up to the cut is complete yet, not a date after the cut", () =>
  withFixture(async (f) => {
    const restore = f.flip.pullsLoading(Date.parse("2026-12-24T00:00:00.000Z"));
    const loading = await read(f);
    expect(loading.states).toEqual(readyStates);
    for (const figure of ["merged", "openPulls", "doneThrough", "notMergedThrough"] as const) {
      const detail = loading.claims[figure].detail ?? "";
      expect([figure, detail.includes("23 Dec 21:00")]).toEqual([figure, true]);
      expect([figure, detail.includes("24 Dec")]).toEqual([figure, false]);
    }
    restore();
    await recovers(f);
  }));

test("S5 behind and still loading earlier days: the Pulls figures name both gaps", () =>
  withFixture(async (f) => {
    const older = to - 30 * minute;
    const behind = f.flip.pullsBehind(older);
    const loading = f.flip.pullsLoading(Date.parse("2026-12-22T00:00:00.000Z"));
    const both = await read(f);
    expect(both.states).toMatchObject({ openPulls: "partial", notMergedThrough: "partial" });
    for (const figure of ["openPulls", "notMergedThrough"] as const)
      for (const text of ["20:30", "its refresh failed: the read failed", "22 Dec"])
        expect([figure, text, both.claims[figure].detail?.includes(text)]).toEqual([
          figure,
          text,
          true,
        ]);
    loading();
    behind();
    await recovers(f);
  }));

test("the Overview API qualifies an empty experiment count with the recorded membership gap", async () => {
  const f = await overviewFixture(":memory:", { experimentSource: true });
  try {
    const query = { root: null, experiment: "case-one" };
    const response = await f.get("/api/overview", query);
    expect(response.status).toBe(200);
    const page = overviewSchema.parse(response.body);
    expect(page.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "experiment membership", state: "unknown" })
    );
    expect(page.activity.linkedSessions).toBeNull();
    expect(page.claims.sessions.state).toBe("unknown");
    expect(page.claims.sessions.detail).toBeTruthy();
    expect(page.claims.sessions.detail).not.toMatch(/generation|observation|legacy/i);

    const restore = f.flip.experimentMembership("complete");
    try {
      const known = await f.get("/api/overview", query);
      expect(known.status).toBe(200);
      const covered = overviewSchema.parse(known.body);
      expect(covered.activity.linkedSessions).toBe(0);
      expect(covered.claims.sessions.state).toBe("complete");
    } finally {
      restore();
    }
  } finally {
    f.close();
  }
});

test("the Overview API keeps counted sessions when the membership evidence is incomplete", () =>
  withFixture(async (f) => {
    const restore = f.flip.issueLinksUnknown();
    try {
      const response = await f.get("/api/overview");
      expect(response.status).toBe(200);
      const page = overviewSchema.parse(response.body);
      expect(page.receipt.coverage).toContainEqual(
        expect.objectContaining({ source: "issue links", state: "unknown" })
      );
      expect(page.activity.linkedSessions).toBe(2);
    } finally {
      restore();
    }
  }));

test("the Overview API refuses an empty issue count and open list when issue snapshots were unreadable", () =>
  withFixture(async (f) => {
    const reason = "Issue snapshots could not be read from the store.";
    f.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through)
        VALUES ('issue snapshots', NULL, NULL, 'partial', ?, NULL)`,
      [reason]
    );
    const empty = await read(f, { root: "DEMO-99" });
    expect(empty.overview.receipt.coverage).toContainEqual({
      source: "issue snapshots",
      host: null,
      through: null,
      state: "partial",
      detail: reason,
    });
    expect(empty.claims.issues).toMatchObject({ state: "unknown", through: null, detail: reason });
    expect(empty.overview.activity.issues).toBeNull();
    expect(empty.overview.work.claims.counts).toMatchObject({
      state: "unknown",
      through: null,
      detail: reason,
    });
    expect(empty.overview.work.counts).toBeNull();
    expect(empty.overview.work.issues).toEqual({ rows: [], next: null, total: null });
    expect(empty.overview.work.claims.series).toMatchObject({ state: "unknown", detail: reason });
    expect(empty.overview.work.history).toBeNull();
    expect(empty.overview.work.forecast?.status).toBe("unavailable");
  }, snapshotOnly));

test("the Overview API keeps recorded issues and open rows when issue snapshots are incomplete", () =>
  withFixture(async (f) => {
    f.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through)
        VALUES ('issue snapshots', NULL, NULL, 'partial', 'Some issue snapshots could not be read.', NULL)`
    );
    const page = await read(f);
    expect(page.overview.activity.issues).toBe(5);
    expect(page.claims.issues.state).not.toBe("unknown");
    expect(page.overview.work.counts?.open).toBe(3);
    expect(page.overview.work.issues.rows.map(({ key }) => key)).toEqual([
      "DEMO-2",
      "DEMO-1",
      "DEMO-6",
    ]);
  }));

test("the Overview API qualifies an empty open list even when issue snapshots include a closed issue", () =>
  withFixture(async (f) => {
    const root = "DEMO-3";
    const complete = await read(f, { root });
    expect(complete.overview.activity.issues).toBe(1);
    expect(complete.overview.work.counts?.done).toBe(1);
    expect(complete.overview.work.issues.total).toBe(0);
    const reason = "Issue snapshots could not be read from the store.";
    f.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through)
        VALUES ('issue snapshots', NULL, NULL, 'partial', ?, NULL)`,
      [reason]
    );
    const incomplete = await read(f, { root });
    expect(incomplete.overview.activity.issues).toBe(1);
    expect(incomplete.overview.work.claims.counts).toMatchObject({
      state: "unknown",
      detail: reason,
    });
    expect(incomplete.overview.work.issues).toEqual({ rows: [], next: null, total: null });
  }));

test("the Overview API keeps a proved zero and empty open list when issue snapshots were read", () =>
  withFixture(async (f) => {
    f.db.run(
      `INSERT INTO coverage (source, host, through, state, detail, complete_through)
        VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
      [to]
    );
    const empty = await read(f, { root: "DEMO-99" });
    expect(empty.overview.activity.issues).toBe(0);
    expect(empty.claims.issues.state).toBe("complete");
    expect(empty.overview.work.claims.counts.state).toBe("complete");
    expect(empty.overview.work.counts?.open).toBe(0);
    expect(empty.overview.work.issues).toEqual({ rows: [], next: null, total: 0 });
  }, snapshotOnly));

test("S7 a participating host with no transcript receipt: the session count and host receipts are partial, and the host is listed as not read", () =>
  withFixture(async (f) => {
    const restore = f.flip.hostMissing("beta");
    const missing = await read(f);
    expect(missing.states).toEqual({ ...readyStates, sessions: "partial", hosts: "partial" });
    expect(missing.values).toEqual({
      ...baseline,
      receiptHosts: [
        ["alpha", iso(to)],
        ["beta", null],
      ],
      checkinHosts: [
        ["alpha", iso(to)],
        ["beta", null],
      ],
    });
    restore();
    await recovers(f);
  }));

test("S7 a host read through the cutoff is complete, and one read a millisecond short of it is partial", () =>
  withFixture(async (f) => {
    const atCutoff = f.flip.hostThrough("beta", to);
    expect((await read(f)).states).toEqual(readyStates);
    atCutoff();
    const restore = f.flip.hostThrough("beta", to - 1);
    const short = await read(f);
    expect(short.states).toEqual({ ...readyStates, sessions: "partial", hosts: "partial" });
    expect(short.values.checkinHosts).toEqual([
      ["alpha", iso(to)],
      ["beta", iso(to - 1)],
    ]);
    restore();
    await recovers(f);
  }));

test("S7 a host receipt read through the cutoff but not complete there: the session count and host receipts are partial, and the gap names the host, its read time and the receipt's detail", () =>
  withFixture(async (f) => {
    const detail = "Example transcript gap on farm-1.";
    const restore = f.flip.hostPartial("beta", to - hour, detail);
    const partial = await read(f);
    expect(partial.states).toEqual({ ...readyStates, sessions: "partial", hosts: "partial" });
    expect(partial.values.checkinHosts).toEqual([
      ["alpha", iso(to)],
      ["beta", iso(to)],
    ]);
    for (const text of ["beta", "21:00", detail])
      expect([text, partial.claims.sessions.detail?.includes(text)]).toEqual([text, true]);
    expect(partial.claims.sessions.detail).not.toContain("alpha");
    restore();
    await recovers(f);
  }));

test("S8 a failed latest refresh keeps the last good values and adds the failure to each read-through line", () =>
  withFixture(async (f) => {
    const restore = f.flip.refreshFailed();
    const failed = await read(f);
    expect(failed.states).toEqual({
      ...readyStates,
      recordsThrough: "partial",
      workThrough: "partial",
    });
    expect(failed.values).toEqual(baseline);
    expect(failed.throughs).toEqual(allThrough(iso(to)));
    const lines = ["doneThrough", "notMergedThrough", "recordsThrough", "workThrough"] as const;
    const notice = failed.claims.recordsThrough.detail ?? expect.unreachable();
    expect(notice).toMatch(/latest data refresh failed/i);
    for (const line of lines) expect(failed.claims[line].detail).toContain(notice);
    restore();
    await recovers(f);
  }));

test("S8 with every source of a block missing: the unknown block's reason keeps the refresh-failure notice", () =>
  withFixture(async (f) => {
    const failedOnly = f.flip.refreshFailed();
    const notice = (await read(f)).claims.recordsThrough.detail ?? expect.unreachable();
    const missing = f.flip.overviewMissing();
    const both = await read(f);
    for (const line of ["recordsThrough", "workThrough"] as const) {
      expect([line, both.states[line]]).toEqual([line, "unknown"]);
      expect([line, both.claims[line].detail?.includes(notice)]).toEqual([line, true]);
    }
    missing();
    failedOnly();
    await recovers(f);
  }));

test("a checkpoint before the retained start adds a gap to the finished count, records, checkpoint and Done line", () =>
  withFixture(async (f) => {
    const early = await read(f, {}, iso(from - hour));
    expect(early.states).toEqual({
      ...readyStates,
      finished: "partial",
      records: "partial",
      checkpoint: "partial",
    });
    expect(early.claims.checkpoint.detail).toBe(early.claims.records.detail);
    expect(early.claims.finished.detail).toBe(early.claims.records.detail);
    const gap = early.claims.records.detail ?? expect.unreachable();
    expect(early.claims.doneThrough.detail).toContain(gap);
    const atStart = await read(f, {}, iso(from));
    expect(atStart.states).toEqual(readyStates);
    expect(atStart.claims.doneThrough.detail).not.toContain(gap);
  }));

test("an experiment selection: every issue-record figure is unknown with one reason, never a zero", () =>
  withFixture(async (f) => {
    const experiments = await read(f, { root: null, experiment: "case-one" }, null);
    // Every figure of the schema except the three that read no issue record, so a figure added
    // later is covered here without anyone remembering to list it.
    const readsNoIssueRecord: readonly Figure[] = ["issues", "sessions", "hosts"];
    const issueRecords = figures.filter((figure) => !readsNoIssueRecord.includes(figure));
    expect(issueRecords.length).toBeGreaterThan(readsNoIssueRecord.length);
    for (const figure of issueRecords)
      expect([figure, experiments.states[figure]]).toEqual([figure, "unknown"]);
    const reasons = new Set(issueRecords.map((figure) => experiments.claims[figure].detail));
    expect(reasons.size).toBe(1);
    expect([...reasons][0]).toBeTruthy();
    expect(experiments.values).toMatchObject({
      work: null,
      forecast: null,
      series: null,
      pulls: null,
      checkin: null,
      workRows: [],
      merged: [],
      open: [],
    });
  }));

test("a proved empty cohort reads zeros and an unverified root keeps its totals unknown", () =>
  withFixture(async (f) => {
    const empty = await read(f, { root: "DEMO-6" });
    const emptyStates: States = { ...readyStates, merged: "unknown", openPulls: "unknown" };
    expect(empty.states).toEqual(emptyStates);
    expect(empty.values).toMatchObject({
      issues: 1,
      sessions: 0,
      work: { total: 1, open: 1, done: 0, unknown: 0 },
      pulls: null,
      checkin: { changes: 0, finished: 0, decisions: 0, summaries: 0 },
    });
    const none = await read(f, { root: "DEMO-99" });
    expect(none.states.counts).toBe("unknown");
    expect(none.values).toMatchObject({ issues: null, workRows: [] });
    expect(none.overview.receipt.coverage).toContainEqual(
      expect.objectContaining({ source: "issue tree", state: "unknown" })
    );
    expect(none.overview.work.history).toBeNull();
  }));

const reason = "its refresh failed: the read failed";
const sourceStates = {
  current: { state: "current", observed: observedAt, completeFrom: null },
  loadingOld: { state: "current", observed: observedAt, completeFrom: from - 24 * hour },
  loading: { state: "current", observed: observedAt, completeFrom: to - hour },
  behind: { state: "behind", observed: to - hour, reason, completeFrom: null },
  behindLoading: { state: "behind", observed: to - hour, reason, completeFrom: to - hour },
  missing: { state: "missing", reason: "the last refresh did not prepare it" },
} satisfies Record<string, SourceState>;
type SourceCase = keyof typeof sourceStates;
const hostRow = (host: string, through: number | null): Coverage => ({
  source: "transcripts",
  host,
  through: through === null ? null : iso(through),
  state: through === null ? "unknown" : through >= to ? "complete" : "partial",
  detail: null,
});
const hostCases = {
  read: [hostRow("alpha", to)],
  gapped: [{ ...hostRow("alpha", to), state: "partial", detail: "Example gap." }],
  lagging: [hostRow("alpha", to - hour)],
  unread: [hostRow("alpha", null)],
} satisfies Record<string, Coverage[]>;
type Case = {
  sessions: "current" | "missing";
  overview: SourceCase;
  pulls: SourceCase;
  /** The Timeline's prepared hours answer either way: the reader reads them or it does not. */
  hours: "current" | "missing";
  hosts: keyof typeof hostCases;
  refresh: "good" | "failed";
  checkpoint: "inside" | "early";
};
const sourceCases = Object.keys(sourceStates) as SourceCase[];
const options = {
  sessions: ["current", "missing"],
  overview: sourceCases,
  pulls: sourceCases,
  hours: ["current", "missing"],
  hosts: ["read", "gapped", "lagging", "unread"],
  refresh: ["good", "failed"],
  checkpoint: ["inside", "early"],
} as const;
const sourceSteps: Partial<Record<SourceCase, readonly SourceCase[]>> = {
  current: ["loadingOld", "behind"],
  loadingOld: ["loading"],
  loading: ["behindLoading", "missing"],
  behind: ["behindLoading", "missing"],
  behindLoading: ["missing"],
};
const worse: { [K in keyof Case]: Partial<Record<Case[K], readonly Case[K][]>> } = {
  sessions: { current: ["missing"] },
  overview: sourceSteps,
  pulls: sourceSteps,
  hours: { current: ["missing"] },
  hosts: { read: ["gapped", "lagging"], gapped: ["unread"], lagging: ["unread"] },
  refresh: { good: ["failed"] },
  checkpoint: { inside: ["early"] },
};

function claimsOfCase(item: Case, experiments = false) {
  const sources: OverviewSources = {
    sessions: sourceStates[item.sessions],
    overview: sourceStates[item.overview],
    pulls: sourceStates[item.pulls],
    deploys: sourceStates[item.pulls],
    hours: sourceStates[item.hours],
    hosts: item.sessions === "current" ? hostCases[item.hosts] : [],
    refreshError: item.refresh === "failed" ? "The activity data refresh failed." : null,
  };
  const context: ClaimContext = {
    experiments,
    from,
    to,
    checkpoint: item.checkpoint === "early" ? from - hour : to - hour,
    retainedFrom: from,
  };
  return claimsFor(sources, context);
}

function* cases(): Generator<Case> {
  for (const sessions of options.sessions)
    for (const overview of options.overview)
      for (const pulls of options.pulls)
        for (const hours of options.hours)
          for (const hosts of options.hosts)
            for (const refresh of options.refresh)
              for (const checkpoint of options.checkpoint)
                yield { sessions, overview, pulls, hours, hosts, refresh, checkpoint };
}

const rank = { unknown: 0, partial: 1, complete: 2 } as const;

test("claim properties: all sources current gives every figure complete, with its time and no detail", () => {
  const claims = claimsOfCase({
    sessions: "current",
    overview: "current",
    pulls: "current",
    hours: "current",
    hosts: "read",
    refresh: "good",
    checkpoint: "inside",
  });
  for (const figure of figures)
    expect([figure, claims[figure]]).toEqual([
      figure,
      expect.objectContaining({ state: "complete", through: iso(to), detail: null }),
    ]);
});

test("claim properties: no source current gives no figure complete", () => {
  for (const item of cases()) {
    if (
      item.sessions === "current" ||
      sourceStates[item.overview].state === "current" ||
      sourceStates[item.pulls].state === "current" ||
      sourceStates[item.hours].state === "current" ||
      item.hosts === "read" ||
      item.refresh === "good" ||
      item.checkpoint === "inside"
    )
      continue;
    const claims = claimsOfCase(item);
    for (const figure of figures)
      expect([item, figure, claims[figure].state]).not.toEqual([item, figure, "complete"]);
  }
});

test("claim properties: making one source worse never makes a figure better", () => {
  let pairs = 0;
  for (const item of cases()) {
    const claims = claimsOfCase(item);
    for (const key of Object.keys(options) as (keyof Case)[]) {
      const steps = worse[key] as Partial<Record<string, readonly string[]>>;
      for (const next of steps[item[key]] ?? []) {
        const worsened = claimsOfCase({ ...item, [key]: next });
        pairs++;
        for (const figure of figures)
          expect([
            item,
            key,
            next,
            figure,
            rank[worsened[figure].state] <= rank[claims[figure].state],
          ]).toEqual([item, key, next, figure, true]);
      }
    }
  }
  expect(pairs).toBeGreaterThan(1_000);
});

test("claim properties: an unknown claim has a reason and no time, a partial one has its gap and a time, a complete one has a time and no word", () => {
  for (const item of cases())
    for (const experiments of [false, true]) {
      const claims = claimsOfCase(item, experiments);
      for (const figure of figures) {
        const { state, through, detail } = claims[figure];
        const shape = {
          unknown: { through: null, detail: true },
          partial: { through: true, detail: true },
          complete: { through: true, detail: null },
        }[state];
        expect([
          figure,
          through === null ? null : true,
          detail === null ? null : detail.length > 0,
        ]).toEqual([figure, shape.through, shape.detail]);
      }
    }
});

const current: SourceState = { state: "current", observed: to, completeFrom: null };
const base: OverviewSources = {
  sessions: current,
  overview: current,
  pulls: current,
  deploys: current,
  hours: current,
  hosts: [],
  refreshError: null,
};
const ctx: ClaimContext = { experiments: false, from, to };

test("C1: the production claim reads the deploy records, so a missing deploys makes it unknown", () => {
  const whenPresent = claimsFor(base, ctx).production;
  expect(whenPresent.state).toBe("complete");
  const missingDeploys = claimsFor(
    { ...base, deploys: { state: "missing", reason: "the last refresh did not prepare it" } },
    ctx
  ).production;
  // A claim that ignored the deploy tables would stay complete here.
  expect(missingDeploys.state).toBe("unknown");
  expect(missingDeploys.detail).toContain("the last refresh did not prepare it");
});

test("C2: the production claim keeps its not-placed gap, and states the reasons in one place only", () => {
  const claim = claimsFor(
    {
      ...base,
      productionNotKnown: {
        merges: 3,
        reasons: [
          { reason: "the mirror does not hold the merge commit", merges: 2 },
          { reason: "a changed path lies outside every program folder", merges: 1 },
        ],
      },
    },
    ctx
  ).production;
  expect(claim.state).toBe("partial");
  const detail = claim.detail ?? expect.unreachable();
  // The gap says the answer is selection-shaped, which the card cannot say for itself.
  expect(detail).toContain("not a count for a whole repository");
  // The card states the count and each reason under the figure, so the gap must not repeat them.
  expect(detail).not.toContain("3 of this selection's merges are not known");
  expect(detail).not.toContain("the mirror does not hold the merge commit");
  expect(detail).not.toContain("a changed path lies outside every program folder");
});

test("C3: a figure of the selection's issues, or of their sessions, pull requests or records, takes the issue gap", () => {
  const reason = "Activity could not verify issue snapshots for this selection.";
  // No merge and no open pull request found, with nothing else unknown about the pull requests.
  const found = { ...base, pullsRead: { coverage: [], counts: { open: 0, merged: 0 } } };
  const proved = claimsFor(found, ctx);
  const unproved = claimsFor({ ...found, issueGap: reason }, ctx);
  const scoped = [
    "issues",
    "sessions",
    "merged",
    "production",
    "finished",
    "records",
    "openPulls",
    "counts",
    "series",
    "shouldMove",
    "agentHours",
  ] as const;
  for (const figure of scoped) {
    expect([figure, proved[figure].state]).toEqual([figure, "complete"]);
    expect([figure, unproved[figure].state, unproved[figure].detail]).toEqual([
      figure,
      expect.stringMatching(/^(partial|unknown)$/),
      reason,
    ]);
  }
  // A proved 0 stays a 0; without that proof, no merge and no open pull request is unknown.
  for (const figure of ["merged", "openPulls"] as const)
    expect(unproved[figure]).toMatchObject({ state: "unknown", through: null });
  // These read every record, not the selection's issues.
  for (const figure of ["hosts", "checkpoint", "forecast"] as const)
    expect([figure, unproved[figure]]).toEqual([figure, proved[figure]]);
  // Experiments have no issue records, so the gap is not theirs.
  const experiments = claimsFor({ ...found, issueGap: reason }, { ...ctx, experiments: true });
  expect(experiments.sessions).toEqual(claimsFor(found, { ...ctx, experiments: true }).sessions);
});

test("C4: production's 0 is unknown wherever the merged count's 0 is, so no '0 merges live' sits beside it", () => {
  const reason = "Activity could not verify issue snapshots for this selection.";
  const found = { ...base, pullsRead: { coverage: [], counts: { open: 0, merged: 0 } } };
  // A proved 0 stays a 0.
  expect(claimsFor({ ...found, productionRecorded: 0 }, ctx).production.state).toBe("complete");
  const unproved = claimsFor({ ...found, issueGap: reason, productionRecorded: 0 }, ctx);
  expect(unproved.merged).toMatchObject({ state: "unknown", through: null, detail: reason });
  expect(unproved.production).toMatchObject({ state: "unknown", through: null, detail: reason });
  // A recorded merge in production stays a lower bound with the reason.
  expect(
    claimsFor({ ...found, issueGap: reason, productionRecorded: 2 }, ctx).production
  ).toMatchObject({ state: "partial", detail: reason });
  // Merge credit that is not complete hides merges as the issue gap does.
  const credit = {
    ...found,
    pullsRead: {
      coverage: [
        {
          source: pullsCoverageSources.credit,
          host: null,
          through: null,
          state: "partial" as const,
          detail: null,
        },
      ],
      counts: { open: 0, merged: 0 },
    },
  };
  const creditClaims = claimsFor({ ...credit, productionRecorded: 0 }, ctx);
  expect(creditClaims.merged.state).toBe("unknown");
  expect(creditClaims.production).toMatchObject({
    state: "unknown",
    detail: expect.stringContaining(pullCreditCoverageReason),
  });
});

test("C5: the production step answered for each merge it placed or could not place, so only no answer is a 0", () => {
  const reason = "Activity could not verify issue snapshots for this selection.";
  const found = { ...base, pullsRead: { coverage: [], counts: { open: 0, merged: 1 } } };
  const notPlaced = "its repository has no deploy record";
  const answer = (notKnown: number, unknownReason: string | null = null): Production => ({
    rows: new Map(),
    counts: { inProduction: 0, partly: 0, waiting: 0, notKnown },
    reasons: notKnown > 0 ? [{ reason: notPlaced, merges: notKnown }] : [],
    repositories: [],
    newestDeployAt: null,
    unknownReason,
    readThrough: fixtureCut.to,
    coversFrom: fixtureCut.from,
  });
  // The one merge cannot be placed: none is live, but the step answered for it, so the figure
  // is a lower bound with the reason, not a 0 no receipt proves.
  const placedNone = productionSources(answer(1));
  expect(placedNone).toEqual({
    productionNotKnown: { merges: 1, reasons: [{ reason: notPlaced, merges: 1 }] },
    productionRecorded: 1,
  });
  expect(claimsFor({ ...found, issueGap: reason, ...placedNone }, ctx).production).toMatchObject({
    state: "partial",
    detail: expect.stringContaining(reason),
  });
  // No answer for any merge is that 0.
  const answeredNone = productionSources(answer(0));
  expect(answeredNone.productionRecorded).toBe(0);
  expect(claimsFor({ ...found, issueGap: reason, ...answeredNone }, ctx).production).toMatchObject({
    state: "unknown",
    through: null,
    detail: reason,
  });
  // Why current production is unknown passes on as it is.
  expect(productionSources(answer(1, "the deploys are not read")).productionUnknown).toBe(
    "the deploys are not read"
  );
});
