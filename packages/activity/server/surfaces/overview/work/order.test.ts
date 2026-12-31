import { expect, test } from "bun:test";
import { pageSize } from "../../../../shared/contract";
import { createHandler } from "../../../http";
import { openModel } from "../../../model";
import { type SelectionRead, withSelection } from "../../../selection";
import { createSources } from "../../../sources";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin";
import { claimContext, claimsFor, readOverviewSources } from "../claims";
import { routes } from "../index";
import { type WorkValidation, workGroups, workPageSchema, workSchema } from "./contract";
import { decideForecast, minimumCoverage, minimumSample, noDate, targetCoverage } from "./forecast";
import { workMigrations, workRefresh } from "./index";
import { groupOfRank, readWorkFirst, readWorkPage, type WorkClaims } from "./read";
import { workCommentsSql, workLivesKeyedSql, workLivesSql, workSnapshotsSql } from "./source";

const from = Date.parse("2026-12-23T15:00:00Z");
const to = Date.parse("2026-12-23T21:00:00Z");
const observedAt = to + 1000;
const iso = (at: number) => new Date(at).toISOString();

const snapshot = (
  key: string,
  status: string,
  { blocked = [], event = Number(key.slice(5)) }: { blocked?: string[]; event?: number } = {}
) => ({
  key,
  project: "TEST",
  event: String(event),
  at: from + event * 1000,
  observedAt: from + event * 1000,
  type: "issue.created",
  title: `Title for ${key}`,
  status,
  owner: "owner@example.com",
  priority: null,
  resolvedPriority: null,
  claimed: false,
  ancestors: key === "TEST-1" ? [] : ["TEST-1"],
  blockers: blocked,
  labels: [],
});
type Snapshot = ReturnType<typeof snapshot>;

/** A read model whose open work holds `snapshots`, all under the root TEST-1, and its routes. */
async function openWork(snapshots: Snapshot[]) {
  const model = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql === workLivesSql || sql === workLivesKeyedSql || sql === workCommentsSql) return;
    if (sql !== workSnapshotsSql) throw new Error("Unrecognized work source query.");
    for (const row of snapshots)
      if (row.at <= Number(params.to) && row.observedAt <= Number(params.observedAt))
        yield decode(row);
  };
  for (const step of workRefresh(store)) {
    const result = await step.prepare(
      { from, to, observedAt, previous: null },
      AbortSignal.timeout(1_000),
      {
        db: model.db,
        generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
        last: null,
        budgetEndsAt: Date.now() + 1_000,
      }
    );
    const write = typeof result === "function" ? result : result.write;
    model.db.transaction(() => write(model.db, "sample"))();
  }
  for (const { key, ancestors } of snapshots) {
    model.db.run("INSERT INTO issues VALUES (?, 'TEST', ?, 'todo')", [key, `Title for ${key}`]);
    for (const ancestor of ancestors)
      model.db.run("INSERT INTO issue_ancestors VALUES (?, ?)", [ancestor, key]);
  }
  model.db.run(
    "UPDATE generation SET id = 'sample', start_at = ?, end_at = ?, observed_at = ?, published_at = ?",
    [from, to, observedAt, observedAt]
  );
  model.db.run(
    "INSERT OR REPLACE INTO surface_preparations VALUES ('overview', 'sample', ?, NULL, NULL, NULL)",
    [observedAt]
  );
  const noStore: StoreReader = () => {
    throw new Error("An Overview route must not read the source store.");
  };
  const handle = createHandler(
    routes({ model, store: noStore, sources: createSources({}, noStore) })
  );
  const query = { root: "TEST-1", from: iso(from), to: iso(to) };
  const get = async (path: string, more: Record<string, string> = {}) =>
    (
      await handle(
        new Request(`http://localhost${path}?${new URLSearchParams({ ...query, ...more })}`, {
          headers: { "Tailscale-User-Login": "reader@example.com" },
        })
      )
    ).json();
  /** Runs `use` inside the selection's transaction, with the claims of its sources. */
  const read = <T>(use: (read: SelectionRead, claims: WorkClaims) => T) =>
    withSelection(
      model,
      { scope: { kind: "roots", roots: ["TEST-1"] }, window: { from: iso(from), to: iso(to) } },
      (selected) =>
        use(
          selected,
          claimsFor(readOverviewSources(model.db, selected, { observedAt }), claimContext(selected))
        )
    );
  return Object.assign(model, { get, read, [Symbol.dispose]: () => model.close() });
}

test("open work lists the blocked issues first, then those in progress, then the rest, each by key, and names each row's group", async () => {
  using model = await openWork([
    snapshot("TEST-1", "todo"),
    snapshot("TEST-2", "in_progress"),
    snapshot("TEST-3", "todo", { blocked: ["TEST-9"] }),
    snapshot("TEST-4", "testing"),
    snapshot("TEST-5", "triage"),
    snapshot("TEST-6", "in_progress", { blocked: ["TEST-7"] }),
    snapshot("TEST-7", "done"),
    snapshot("TEST-8", "backlog", { blocked: ["TEST-9"] }),
    snapshot("TEST-9", "icebox"),
    snapshot("TEST-10", "not_a_known_status"),
  ]);
  const work = workSchema.parse(await model.get("/api/overview/work"));
  expect(work.issues.rows.map(({ key, group }) => [key, group])).toEqual([
    ["TEST-3", "blocked"],
    ["TEST-8", "blocked"],
    ["TEST-2", "in_progress"],
    ["TEST-4", "in_progress"],
    ["TEST-6", "in_progress"],
    ["TEST-1", "rest"],
    ["TEST-10", "rest"],
    ["TEST-5", "rest"],
    ["TEST-9", "rest"],
  ]);
  expect(work.issues.total).toBe(work.issues.rows.length);
  expect(work.counts?.blocked).toBe(2);
});

test("a later page of open work continues after the rank and key its cursor carries, and the pages hold the whole list once", async () => {
  const rest = Array.from({ length: pageSize + 1 }, (_, i) => snapshot(`TEST-${i + 1}`, "todo"));
  using model = await openWork([
    ...rest,
    snapshot("TEST-60", "in_progress"),
    snapshot("TEST-61", "needs_review"),
    snapshot("TEST-62", "todo", { blocked: ["TEST-61"] }),
  ]);
  const first = workSchema.parse(await model.get("/api/overview/work"));
  const keys = [
    "TEST-62",
    "TEST-60",
    "TEST-61",
    ...rest.map(({ key }) => key).toSorted((a, b) => (a < b ? -1 : 1)),
  ];
  expect(first.issues.total).toBe(keys.length);
  expect(first.issues.rows.map(({ key }) => key)).toEqual(keys.slice(0, pageSize));
  const cursor = first.issues.next ?? expect.unreachable();
  const second = workPageSchema.parse(await model.get("/api/overview/work/page", { cursor }));
  expect(second.issues.next).toBeNull();
  // The page boundary is the list's own: the second page starts right after the first page's last row.
  expect(second.issues.rows[0]?.key).toBe(keys[pageSize]);
  expect([...first.issues.rows, ...second.issues.rows].map(({ key }) => key)).toEqual(keys);
  // A page read from the first page's cursor again repeats that page, so the cursor names a place, not a count.
  const again = workPageSchema.parse(await model.get("/api/overview/work/page", { cursor }));
  expect(again.issues.rows.map(({ key }) => key)).toEqual(second.issues.rows.map(({ key }) => key));
});

const validation = (finished: number, covered: number, overdue = 0): WorkValidation => ({
  method: "Earlier finishes of the same project and type",
  outcome: "First done record",
  targetCoverage,
  minimumCoverage,
  minimumSample,
  testFrom: iso(from),
  testTo: iso(to),
  training: 40,
  finished,
  overdue,
  sample: finished + overdue,
  covered,
  coverage: finished + overdue ? covered / (finished + overdue) : null,
  abstained: 0,
  censored: 0,
});

test("the forecast says why there is no date in one line that starts with it, and its coverage never rounds up to the minimum", () => {
  const reasons = [
    decideForecast(validation(12, 9), 3),
    decideForecast(validation(14, 10, 6), 3),
    decideForecast(validation(200, 139), 3),
    decideForecast(validation(20, 15), 0),
  ].map(({ reason }) => reason ?? expect.unreachable());
  for (const reason of reasons) {
    expect(reason.startsWith(noDate)).toBe(true);
    expect([reason, reason.slice(0, -1).match(/[.?!]\s/g)]).toEqual([reason, null]);
    expect(reason).not.toMatch(/ended range|at the cut/);
  }
  const numbers = (text: string) => text.match(/\d+%?/g);
  expect(numbers(reasons[0] ?? "")).toEqual(["12", String(minimumSample)]);
  expect(numbers(reasons[1] ?? "")).toEqual(["14", "6", String(minimumSample)]);
  expect(numbers(reasons[2] ?? "")).toEqual(["139", "200", "69%", `${minimumCoverage * 100}%`]);
  expect(numbers(reasons[3] ?? "")).toEqual(["10"]);
  expect(decideForecast(validation(20, 14), 3)).toMatchObject({
    status: "available",
    reason: null,
  });
});

// Fails if the forecast's reason counts one past issue, or one more open issue, in the plural.
test("the forecast's reason counts one past issue in the singular and more in the plural", () => {
  expect(decideForecast(validation(1, 1, 1), 3).reason).toContain(
    "only 1 past issue finished in the test, and 1 more is still open after the predicted range;"
  );
  expect(decideForecast(validation(2, 1, 2), 3).reason).toContain(
    "only 2 past issues finished in the test, and 2 more are still open after the predicted range;"
  );
});

test("the whole list's size stands on the first page of a known list, on no later page, and on no unknown one", async () => {
  using model = await openWork([
    ...Array.from({ length: pageSize + 1 }, (_, i) => snapshot(`TEST-${i + 1}`, "todo")),
  ]);
  const first = workSchema.parse(await model.get("/api/overview/work"));
  expect(first.issues.total).toBe(pageSize + 1);
  const cursor = first.issues.next ?? expect.unreachable();
  const later = workPageSchema.parse(await model.get("/api/overview/work/page", { cursor }));
  expect(later.issues.rows.length).toBeGreaterThan(0);
  // The reader of a later page does not count the list, and the response states no size.
  expect(JSON.stringify(later)).not.toContain('"total"');
  const page = model.read((read, claims) =>
    readWorkPage(
      { db: model.db, read, observedAt, dispatchOrigin: undefined },
      { rank: 2, key: "TEST-1" },
      claims
    )
  );
  expect(page.total).toBeNull();
  expect(
    model.read((read, claims) =>
      readWorkFirst({ db: model.db, read, observedAt, dispatchOrigin: undefined }, claims)
    ).issues.total
  ).toBe(pageSize + 1);
  // With the work data gone, the counts are unknown, so the page states no size at all.
  model.db.run("DELETE FROM surface_preparations WHERE surface = 'overview'");
  const unknown = workSchema.parse(await model.get("/api/overview/work"));
  expect(unknown.claims.counts.state).toBe("unknown");
  expect(unknown.issues).toEqual({ rows: [], next: null, total: null });
});

test("the groups of the open-work list are its ranks, so an unnamed rank is a fault, not a row in the rest", async () => {
  using model = await openWork([
    snapshot("TEST-1", "in_progress"),
    snapshot("TEST-2", "todo", { blocked: ["TEST-1"] }),
    snapshot("TEST-3", "todo"),
  ]);
  const work = workSchema.parse(await model.get("/api/overview/work"));
  expect(work.issues.rows.map(({ key, group }) => [key, group])).toEqual([
    ["TEST-2", "blocked"],
    ["TEST-1", "in_progress"],
    ["TEST-3", "rest"],
  ]);
  // Each group stands once: no two rows of one group hold ranks that the order cannot tell apart.
  const ranks = work.issues.rows.map(({ group }) => workGroups.indexOf(group));
  expect(ranks).toEqual(ranks.toSorted((a, b) => a - b));
  expect(new Set(ranks).size).toBe(workGroups.length);
  // A rank the order does not name is a fault, never a row quietly put in the rest.
  expect(() => groupOfRank(workGroups.length)).toThrow();
  const last = workGroups.at(-1) ?? expect.unreachable();
  expect([groupOfRank(workGroups.length - 1)]).toEqual([last]);
});

test("a work cursor whose rank no longer holds its key is refused, so a changed list never drops or repeats rows", async () => {
  const rows = Array.from({ length: pageSize + 1 }, (_, i) => snapshot(`TEST-${i + 1}`, "todo"));
  using model = await openWork(rows);
  const first = workSchema.parse(await model.get("/api/overview/work"));
  const cursor = first.issues.next ?? expect.unreachable();
  const page = (query = {}) => model.get("/api/overview/work/page", { cursor, ...query });
  expect(workPageSchema.parse(await page()).issues.rows.length).toBeGreaterThan(0);
  // The cursor's last row moves out of the rest, so its rank no longer holds its key.
  const moved = first.issues.rows[pageSize - 1]?.key ?? expect.unreachable();
  model.db.run("UPDATE overview_work_snapshot SET status = 'in_progress' WHERE issue_key = ?", [
    moved,
  ]);
  const refused = (await page()) as { error?: { code?: string } };
  expect(refused.error?.code).toBe("invalid_cursor");
});
