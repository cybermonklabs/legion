import type { Database } from "bun:sqlite";
import { errorSchema, type Selection } from "../../../../shared/contract";
import { createHandler } from "../../../http";
import { membershipSources } from "../../../membership-coverage";
import { proveMembership } from "../../../membership-coverage.fixture";
import { openModel, type RefreshStep, type SurfacePreparation } from "../../../model";
import { withSelection } from "../../../selection";
import type { StoreReader } from "../../../sources/store";
import type { ReadCut } from "../../../sources/types";
import { migrations as pullsMigrations } from "../../pulls/schema";
import { migrations as timelineMigrations } from "../../timeline/storage";
import { stampTargets } from "../../timeline/target-work";
import { deploysMigrations } from "../deploys";
import { workMigrations } from "../work";
import type { CheckinInput } from "./contract";
import { type IssueHoursReader, readIssueHours } from "./hours";
import {
  checkinMigrations,
  checkinRefresh,
  checkinRoutes,
  type PullHoldsReader,
  readCheckin,
} from "./index";
import { checkinHistorySql, checkinWindowSql, type DispatchReceipt, windowKinds } from "./storage";

/** The check-in tests' shared fixture: a read model with check-in records, routes and readers. */

export async function prepared(
  step: RefreshStep,
  cut: ReadCut,
  db: Database,
  last: SurfacePreparation | null = null,
  timeoutMs = 5_000
) {
  const result = await step.prepare(cut, AbortSignal.timeout(timeoutMs), {
    db,
    generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
    last,
    budgetEndsAt: Date.now() + timeoutMs,
  });
  return typeof result === "function" ? result : result.write;
}

export const epoch = Date.parse("2026-12-23T00:00:00Z");
export const iso = (offset: number) => new Date(epoch + offset).toISOString();
export const bounds = { from: iso(0), to: iso(200) };
export const selection: Selection = {
  scope: { kind: "roots", roots: ["MAPLE-3001", "MAPLE-3002"] },
  window: bounds,
};
export const caller = "reader@example.org";
export const origin = "https://dispatch.example.org";
export const cut = { from: epoch, to: epoch + 200, observedAt: epoch + 300 };
export type Payload = {
  id?: string;
  slug?: string;
  body?: string;
  question?: string;
  title?: string;
  name?: string;
  state?: string;
  status?: string;
  repo?: string;
  number?: number;
  to?: string;
  askId?: string;
};

export const dispatch = (
  id: string,
  type: string,
  n: number,
  payload: Payload,
  options: { issueKey?: string; observed?: number; actor?: string; actorKind?: string } = {}
): DispatchReceipt => ({
  id,
  kind: type,
  issueKey: options.issueKey ?? "MAPLE-3001",
  at: epoch + n,
  observedAt: epoch + (options.observed ?? n + 1),
  actor: options.actor ?? "session-1",
  actorKind: options.actorKind ?? "session",
  object: payload.id ?? payload.slug ?? "",
  text: payload.body ?? payload.question ?? payload.title ?? payload.name ?? "",
  version: 0,
  state: (type.startsWith("ask.") ? payload.state : payload.status) ?? "",
  repo: payload.repo ?? "",
  number: payload.number ?? 0,
  credit: payload.to ?? "",
  commit: "",
  nativeAt: "",
  askId: payload.askId ?? "",
});

export type SourceRow = DispatchReceipt;

export function sourceReader(dispatchRows: SourceRow[], reads: string[] = []) {
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql !== checkinHistorySql && sql !== checkinWindowSql)
      throw new Error("Unrecognized check-in source query.");
    const windowed = sql === checkinWindowSql;
    reads.push(windowed ? `window ${params.sliceFrom}-${params.sliceTo}` : "history");
    for (const row of dispatchRows) {
      if ((windowKinds as readonly string[]).includes(row.kind) !== windowed) continue;
      if (row.observedAt < Number(params.lower) || row.observedAt >= Number(params.observedAt))
        continue;
      if (windowed && (row.at < Number(params.sliceFrom) || row.at >= Number(params.sliceTo)))
        continue;
      yield decode(row);
    }
  };
  return store;
}

export const noPulls: PullHoldsReader = () => ({
  open: { rows: [], next: null, total: 0, held: 0, unknown: 0 },
  merged: { rows: [], next: null, total: 0 },
  behind: null,
  coverage: [],
});

/**
 * The check-in tests' read model. `hours` writes the Timeline's prepared agent time of an issue
 * tree, in whole hours from the epoch, so a test can give a tree hours, leave it with none, or
 * drop the stamp and see the rows say the hours are not known. A test that needs hours inside
 * this fixture's short window passes its own reader instead, because the prepared rows hold
 * whole hours and this window holds none.
 */
export async function fixture(
  dispatchRows: SourceRow[],
  pulls: PullHoldsReader = noPulls,
  hours: IssueHoursReader = readIssueHours
) {
  const model = openModel(":memory:", [
    ...checkinMigrations,
    ...workMigrations,
    ...timelineMigrations,
    ...deploysMigrations,
    ...pullsMigrations,
  ]);
  const { db } = model;
  db.query(
    `UPDATE generation SET id = 'first', start_at = ?, end_at = ?, observed_at = ?, published_at = ?,
      session_spans_generation_id = 'first'`
  ).run(cut.from, cut.to, cut.observedAt, cut.observedAt);
  // The check-in arithmetic fixtures use a proved cohort.
  proveMembership(model, cut.to, membershipSources.issue);
  db.run(`INSERT INTO issues (issue_key, project, title, status) VALUES
    ('MAPLE-3001', 'MAPLE', 'Root A', 'todo'), ('MAPLE-3002', 'MAPLE', 'Root B', 'todo'),
    ('MAPLE-3013', 'MAPLE', 'Outside', 'todo')`);
  db.run(
    `INSERT INTO issue_tree_nodes SELECT issue_key, project, title, status, NULL, 1 FROM issues`
  );
  db.run("INSERT INTO issue_tree_read VALUES (NULL, 'complete', NULL, ?, ?, 'first')", [
    cut.observedAt,
    cut.to,
  ]);
  // The refresh that wrote these issues read the snapshot of each, so its receipt proves them.
  db.run(
    `INSERT INTO coverage (source, host, through, state, detail, complete_through)
      VALUES ('issue snapshots', NULL, ?1, 'complete', NULL, ?1)`,
    [cut.to]
  );
  const started = performance.now();
  for (const step of checkinRefresh(sourceReader(dispatchRows))) {
    const write = await prepared(step, { ...cut, previous: null }, db);
    write(db, "first");
  }
  for (const surface of ["overview", "pulls"])
    db.run("INSERT INTO surface_preparations VALUES (?, 'first', ?, NULL, NULL, NULL)", [
      surface,
      cut.observedAt,
    ]);
  const refreshMs = performance.now() - started;
  stampTargets(db, "first", null);
  const handle = createHandler(checkinRoutes({ model, dispatchOrigin: origin, pulls, hours }));
  return {
    db,
    refreshMs,
    close: () => model.close(),
    /** Prepares `ms` of agent time for the issue tree `key` in the whole hour `hour`. */
    hours: (key: string, hour: number, ms: number) =>
      db.run(
        `INSERT INTO timeline_target_hours (kind, target, hour, state, classifier_tag, ms)
        VALUES ('issue', ?, ?, 'model', '', ?)`,
        [key, hour, ms]
      ),
    /** Drops the Timeline's stamp, so the prepared hours are not this generation's. */
    dropHours: () => db.run("DELETE FROM timeline_work_generation"),
    read: (options: Partial<CheckinInput> = {}, chosen: Selection = selection) =>
      withSelection(model, chosen, (read) =>
        readCheckin(
          db,
          read,
          { caller, window: chosen.window, dispatchOrigin: origin, ...options },
          pulls,
          hours
        )
      ),
    get: (route: "" | "/page", params: URLSearchParams, headers: Record<string, string> = {}) =>
      handle(
        new Request(`http://localhost/api/overview/checkin${route}?${params}`, {
          headers: { ...headers, "Tailscale-User-Login": caller },
        })
      ),
  };
}

export async function failure(response: Response) {
  return { status: response.status, code: errorSchema.parse(await response.json()).error.code };
}
