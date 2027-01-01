import type { Database } from "bun:sqlite";
import { expect, test } from "bun:test";
import { mkdtempSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { apiRoutes } from "../../shared/routes";
import { sessionsSchema } from "../../shared/timeline";
import { createHandler } from "../http";
import type { Sources } from "../sources/types";
import { migrations, refresh, routes } from "../surfaces/timeline";
import { openModel, stageTables } from "./index";

const directoriesRoot = temporaryDirectory("activity-stage-tables", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});

const host = "example-host";
const keys = [
  { host, sessionId: "session-1" },
  { host, sessionId: "session-2" },
];
const interval = { from: 40, to: 100, state: "model", classifier: "v1", revision: "10" };
const signal = new AbortController().signal;

/** One issue whose two members worked from 40 to 100, as the sources of a refresh give them. */
const sources: Sources = {
  async *issues() {
    yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
  },
  async *memberships() {
    for (const key of keys)
      yield {
        issueKey: "DEMO-1",
        ...key,
        title: null,
        role: "worker",
        startedAt: 40,
        endedAt: 100,
        evidence: ["folder"],
      };
  },
  async *changedSessions() {
    yield* keys;
  },
  async *intervalRevisions() {
    for (const key of keys) yield { ...key, revision: interval.revision, certified: true };
  },
  async *activity(cut) {
    for (const key of cut.sessions ?? keys) yield { ...key, at: 70, count: 1 };
  },
  async *transcriptSpans(cut) {
    for (const key of cut.sessions ?? keys) yield { ...key, from: 40, to: 99 };
  },
  async *intervals(cut) {
    for (const key of cut.sessions ?? keys)
      yield { ...key, classified: { from: 40, to: 100 }, intervals: [interval] };
  },
  async *recoverableWork() {},
  async *recoverableWorkProofs() {},
  async *markers() {},
  async coverage() {
    return [{ source: "transcripts", host, through: 150, state: "complete", detail: null }];
  },
  async transcript() {
    return [];
  },
};

const firstCut = { from: 0, to: 200, observedAt: 220 };
const secondCut = { from: 10, to: 250, observedAt: 270 };

/** The connection's temporary tables that a refresh stages its rows in. */
const stageNames = (db: Database) =>
  db
    .query<{ name: string }, []>(
      `SELECT name FROM sqlite_temp_master
       WHERE type = 'table' AND (name GLOB 'stage_*' OR name = 'changed_sessions') ORDER BY name`
    )
    .all()
    .map(({ name }) => name);

/**
 * Every row of the main database, with each generation ID by its order. The values a refresh
 * takes from the clock are left out: the refresh times, the write cost and the publication time.
 */
function published(db: Database, generations: readonly string[]) {
  const rows = Object.fromEntries(
    db
      .query<{ name: string }, []>(
        `SELECT name FROM sqlite_schema WHERE type = 'table'
         AND name NOT IN ('refresh_times', 'timeline_write_cost') ORDER BY name`
      )
      .all()
      .map(({ name }) => [
        name,
        db
          .query<Record<string, unknown>, []>(`SELECT * FROM "${name}"`)
          .all()
          .map((row) => {
            if (name === "generation") delete row.published_at;
            return JSON.stringify(row);
          })
          .toSorted(),
      ])
  );
  let text = JSON.stringify(rows);
  for (const [index, id] of generations.entries())
    text = text.replaceAll(id, `generation-${index}`);
  return JSON.parse(text);
}

async function refreshTwice(stagedAtOpen: boolean) {
  const model = openModel(":memory:", migrations);
  try {
    if (stagedAtOpen) stageTables(model.db);
    const generations: string[] = [];
    for (const cut of [firstCut, secondCut])
      generations.push(
        (await model.refresh(sources, cut, signal, refresh(), { now: () => 300 })).id
      );
    return published(model.db, generations);
  } finally {
    model.close();
  }
}

test("a refresh publishes the same rows whether the model made its stage tables at open or at the refresh", async () => {
  const atRefresh = await refreshTwice(false);
  expect(atRefresh.memberships).toHaveLength(2);
  expect(atRefresh.work_hours.length).toBeGreaterThan(0);
  expect(atRefresh).toEqual(await refreshTwice(true));
});

test("a model that opens a saved file and answers a read makes no stage table until it refreshes", async () => {
  const path = join(mkdtempSync(join(directoriesRoot, "row-")), "model.sqlite");
  const writer = openModel(path, migrations);
  const generation = await writer.refresh(sources, firstCut, signal, refresh());
  writer.close();

  const model = openModel(path, migrations);
  try {
    const search = new URLSearchParams({
      project: "DEMO",
      issue: "DEMO-1",
      role: "worker",
      generation: generation.id,
      from: new Date(0).toISOString(),
      to: new Date(200).toISOString(),
    });
    const response = await createHandler(routes({ model, sources }))(
      new Request(`http://localhost${apiRoutes.timelineSessions}?${search}`, {
        headers: { "Tailscale-User-Login": "operator@example.com" },
      })
    );
    expect(response.status).toBe(200);
    expect(sessionsSchema.parse(await response.json()).sessions.rows).toHaveLength(2);
    expect(stageNames(model.db)).toEqual([]);

    await model.refresh(sources, secondCut, signal, refresh());
    expect(stageNames(model.db)).toEqual(
      expect.arrayContaining(["changed_sessions", "stage_memberships"])
    );
  } finally {
    model.close();
  }
});
