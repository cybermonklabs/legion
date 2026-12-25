import { expect, test } from "bun:test";
import { pageSize } from "../../../../shared/contract";
import { createHandler } from "../../../http";
import { openModel } from "../../../model";
import { createSources } from "../../../sources";
import type { StoreReader } from "../../../sources/store";
import { checkinMigrations } from "../checkin";
import { routes } from "../index";
import { type WorkValidation, workPageSchema, workSchema } from "./contract";
import { decideForecast } from "./forecast";
import { workMigrations, workRefresh } from "./index";
import { workCommentsSql, workLivesSql, workSnapshotsSql } from "./source";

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
  ancestors: key === "TEST-1" ? [] : ["TEST-1"],
  blockers: blocked,
  labels: [],
});
type Snapshot = ReturnType<typeof snapshot>;

/** A read model whose open work holds `snapshots`, all under the root TEST-1, and its routes. */
async function openWork(snapshots: Snapshot[]) {
  const model = openModel(":memory:", [...checkinMigrations, ...workMigrations]);
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql === workLivesSql || sql === workCommentsSql) return;
    if (sql !== workSnapshotsSql) throw new Error("Unrecognized work source query.");
    for (const row of snapshots)
      if (row.at <= Number(params.to) && row.observedAt <= Number(params.observedAt))
        yield decode(row);
  };
  for (const step of workRefresh(store)) {
    const result = await step.prepare(
      { from, to, observedAt, previous: null },
      AbortSignal.timeout(1_000),
      { db: model.db, last: null, budgetEndsAt: Date.now() + 1_000 }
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
  return Object.assign(model, { get, [Symbol.dispose]: () => model.close() });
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
  const decoded: unknown[] = JSON.parse(Buffer.from(cursor, "base64url").toString("utf8"));
  expect(decoded.slice(-2)).toEqual([2, keys[pageSize - 1]]);
  const second = workPageSchema.parse(await model.get("/api/overview/work/page", { cursor }));
  expect(second.issues.next).toBeNull();
  expect([...first.issues.rows, ...second.issues.rows].map(({ key }) => key)).toEqual(keys);
  const earlier = Buffer.from(JSON.stringify([...decoded.slice(0, -2), 0, "TEST-62"])).toString(
    "base64url"
  );
  const fromBlocked = workPageSchema.parse(
    await model.get("/api/overview/work/page", { cursor: earlier })
  );
  expect(fromBlocked.issues.rows[0]?.key).toBe("TEST-60");
});

const validation = (finished: number, covered: number, overdue = 0): WorkValidation => ({
  method: "Earlier finishes of the same project and type",
  outcome: "First done record",
  targetCoverage: 0.8,
  minimumCoverage: 0.7,
  minimumSample: 20,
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
    expect(reason.startsWith("No date: ")).toBe(true);
    expect([reason, reason.slice(0, -1).match(/[.?!]\s/g)]).toEqual([reason, null]);
    expect(reason).not.toMatch(/ended range|at the cut/);
  }
  const numbers = (text: string) => text.match(/\d+%?/g);
  expect(numbers(reasons[0] ?? "")).toEqual(["12", "20"]);
  expect(numbers(reasons[1] ?? "")).toEqual(["14", "6", "20"]);
  expect(numbers(reasons[2] ?? "")).toEqual(["139", "200", "69%", "70%"]);
  expect(numbers(reasons[3] ?? "")).toEqual(["10"]);
  expect(decideForecast(validation(20, 14), 3)).toMatchObject({
    status: "available",
    reason: null,
  });
});
