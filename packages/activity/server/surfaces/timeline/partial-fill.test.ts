import type { Database } from "bun:sqlite";
import { expect, spyOn, test } from "bun:test";
import { mkdtempSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { pageSize } from "../../../shared/contract";
import { apiRoutes } from "../../../shared/routes";
import { timelinePageSchema, timelineSchema } from "../../../shared/timeline";
import { createHandler } from "../../http";
import {
  migratedModelImage,
  openModel,
  openReadModel,
  type ReadModel,
  surfacePreparation,
} from "../../model";
import { fillSurfaceHistory } from "../../model/surface-history";
import type { Evidence, Sources } from "../../sources/types";
import { routes } from "./index";
import { migrations, planTimelinePart, refresh, timelineSurface } from "./storage";
import { preparedTargets } from "./target-work";

// Each row makes its folders in one folder of the file, which is removed once after the last
// row: each removal starts a process, and one after each row took seconds of the file's time.
const directoriesRoot = temporaryDirectory("activity-timeline-parts", {
  root: memoryRoot({ need: 8 * 1024 * 1024 }),
});
const directories = (suffix?: string) => mkdtempSync(join(directoriesRoot, `${suffix ?? "row"}-`));
// A model on a file in a new folder. The file starts as the database the migrations give, which
// the process holds as the image its in-memory models copy, so opening it runs no migration.
function fileModel(suffix: string) {
  const path = join(directories(suffix), "model.sqlite");
  writeFileSync(path, migratedModelImage(migrations));
  return { path, model: openModel(path, migrations) };
}
const hour = 3_600_000;
const day = 24 * hour;
const start = Date.UTC(2026, 11, 20);
const cut = { from: start, to: start + 3 * day, observedAt: start + 3 * day };
const signal = new AbortController().signal;
const header = { "Tailscale-User-Login": "operator@example.com" };
const steps = refresh();
// Every table the Timeline's step writes, so a fill's rows are compared with a whole write's.
const tables = [
  "timeline_ties",
  "timeline_target_hours",
  "timeline_target_ranks",
  "timeline_rank_windows",
  "timeline_role_ranks",
  "timeline_role_rank_windows",
  "timeline_issue_density",
  "timeline_density_windows",
];
// Issues enough for two pages, so a page has a cursor.
const issueKeys = Array.from({ length: pageSize + 2 }, (_, i) => `DEMO-${i + 1}`);
const window = `project=DEMO&from=${new Date(cut.from).toISOString()}&to=${new Date(cut.to).toISOString()}`;

type Link = { issue: string; session: string; from: number; to: number; evidence?: Evidence[] };

// Sessions whose work falls in every day of the window, and ties that cross a day boundary, so a
// fill in parts must join a tie that the newer part already holds.
const links: Link[] = issueKeys.flatMap((issue, index) => [
  {
    issue,
    session: `session-${index}`,
    from: start + (index % 3) * day + 2 * hour,
    to: start + (index % 3) * day + 7 * hour + 30 * 60_000,
  },
  ...(index % 5 === 0
    ? [
        {
          issue,
          session: `crossing-${index}`,
          from: start + day - 90 * 60_000,
          to: start + day + 150 * 60_000,
          evidence: ["folder"] as Evidence[],
        },
      ]
    : []),
]);

function sources(): Sources {
  const sessions = [...new Set(links.map(({ session }) => session))];
  return {
    async *issues() {
      for (const key of issueKeys)
        yield { key, project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {
      for (const link of links)
        yield {
          issueKey: link.issue,
          host: "box",
          sessionId: link.session,
          title: null,
          role: "worker",
          startedAt: link.from,
          endedAt: link.to,
          evidence: link.evidence ?? ["title"],
        };
    },
    async *experiments() {
      for (const link of links.slice(0, 4))
        yield {
          experimentId: "trial-a",
          host: "box",
          sessionId: link.session,
          title: null,
          role: "worker",
          startedAt: link.from,
          endedAt: link.to,
          evidence: "experiment_path" as const,
        };
    },
    async *activity() {
      for (const link of links)
        for (let at = link.from; at < link.to; at += 45 * 60_000)
          yield { host: "box", sessionId: link.session, at, count: 2 };
    },
    async *intervals() {
      for (const session of sessions) {
        const own = links.filter((link) => link.session === session);
        const from = Math.min(...own.map((link) => link.from));
        const to = Math.max(...own.map((link) => link.to));
        yield {
          host: "box",
          sessionId: session,
          classified: { from, to },
          intervals: own.flatMap((link) => [
            {
              from: link.from,
              to: link.to - 20 * 60_000,
              state: "model",
              classifier: "c1",
              revision: "1",
            },
            {
              from: link.to - 20 * 60_000,
              to: link.to,
              state: "tool",
              classifier: "c1",
              revision: "1",
            },
          ]),
        };
      }
    },
    async *intervalRevisions() {
      for (const session of sessions)
        yield { host: "box", sessionId: session, revision: "1", certified: true };
    },
    async *markers() {},
    async coverage() {
      return [
        {
          source: "transcripts",
          host: "box",
          through: cut.to,
          state: "complete" as const,
          detail: null,
        },
      ];
    },
    async transcript() {
      return [];
    },
  };
}

/** A measured cost that makes the plan size its part: `msPerHour` for each hour of the part. */
function storeCost(db: Database, msPerHour: number, populationMs = 0) {
  db.run(
    `INSERT INTO timeline_write_cost VALUES (1, ?, ?) ON CONFLICT(singleton) DO UPDATE
     SET population_ms = excluded.population_ms, ms_per_hour = excluded.ms_per_hour`,
    [populationMs, msPerHour]
  );
}

/** Each table's rows as sorted text, without the generation each write stamps, so the rows of
 * two writes are compared whatever order they stored them in. */
function rowsByTable(db: Database): Record<string, string[]> {
  return Object.fromEntries(
    tables.map((table) => [
      table,
      db
        .query<Record<string, unknown>, []>(`SELECT * FROM ${table}`)
        .all()
        .map(({ generation_id: _stamp, ...row }) => JSON.stringify(row))
        .sort(),
    ])
  );
}

const checkpointOf = (db: Database) =>
  surfacePreparation(db, timelineSurface)?.completeFrom ?? null;

async function timeline(handle: (request: Request) => Promise<Response>, query: string) {
  const response = await handle(
    new Request(`http://localhost${apiRoutes.timeline}?${query}`, { headers: header })
  );
  expect(response.status).toBe(200);
  return timelineSchema.parse(await response.json());
}

test("a fill in parts writes the same rows as one whole write", async () => {
  const { model: whole } = fileModel("whole");
  const { path: partsPath, model: parts } = fileModel("parts");
  let reader: ReadModel | undefined;
  try {
    await whole.refresh(sources(), cut, signal, steps);
    expect(checkpointOf(whole.db)).toBeNull();
    const wanted = rowsByTable(whole.db);
    expect(wanted.timeline_ties?.length).toBeGreaterThan(100);

    // A cost of about 10.5 hours inside the budget: the refresh writes the newest 10 hours.
    storeCost(parts.db, 10_000 / 10.5);
    const published = await parts.refresh(
      { ...sources(), async proveReplica() {} },
      cut,
      signal,
      steps,
      { surfaceBudgetMs: 25_000 }
    );
    const proof = parts.db.query("SELECT replica_proof_generation_id FROM generation");
    const inherited = proof.values();
    expect(inherited).toEqual([[expect.stringContaining(published.id)]]);
    expect(surfacePreparation(parts.db, timelineSurface)).toMatchObject({
      generation: published.id,
      failedAt: null,
      reason: null,
      completeFrom: cut.to - 10 * hour,
    });
    // The control for the comparison below: a fill that is not complete has other rows.
    expect(rowsByTable(parts.db)).not.toEqual(wanted);

    reader = openReadModel(partsPath, { preload: false });
    const checkpoints: (number | null)[] = [checkpointOf(reader.db)];
    for (let turn = 0; turn < 10 && checkpoints.at(-1) !== null; turn++) {
      await fillSurfaceHistory(parts, partsPath, () => steps, Date.now() + 2_000, signal);
      checkpoints.push(checkpointOf(reader.db));
    }
    // Every checkpoint it passed through after the first part's hours is a whole UTC day.
    for (const checkpoint of checkpoints.slice(1, -1)) expect((checkpoint ?? 0) % day).toBe(0);
    expect(checkpoints.at(-1)).toBeNull();
    expect(rowsByTable(parts.db)).toEqual(wanted);
    expect(proof.values()).toEqual(inherited);
    expect(preparedTargets(parts.db, published.id, cut.from)).toBe(true);
  } finally {
    reader?.close();
    whole.close();
    parts.close();
  }
});

test("one history part reaches back exactly one UTC day", async () => {
  const { model } = fileModel("one-part");
  const step = steps[0];
  try {
    const published = await model.refresh(sources(), cut, signal, steps);
    const last = {
      generation: published.id,
      observedAt: cut.observedAt,
      completeFrom: cut.to - 10 * hour,
      failedAt: null,
      reason: null,
    };
    // The step reads its own checkpoint from its tables, so set both to the same hour.
    model.db.run("UPDATE timeline_work_generation SET complete_from = ?", [last.completeFrom]);
    const context = {
      db: model.db,
      generation: { experimentHosts: () => [], hasExperimentMembers: () => false },
      last,
      budgetEndsAt: Date.now() + 60_000,
    };
    const historyCut = { ...cut, previous: null };
    const ready = await step?.prepareHistory?.(historyCut, signal, context);
    expect(ready).toMatchObject({ completeFrom: cut.to - day });
    // The control: a checkpoint the step's own tables do not hold prepares nothing.
    expect(
      await step?.prepareHistory?.(historyCut, signal, {
        ...context,
        last: { ...last, completeFrom: cut.to - 11 * hour },
      })
    ).toBeNull();
  } finally {
    model.close();
  }
});

test("the step takes the part that fits its budget and leaves the rest pending", async () => {
  const { model } = fileModel("budget");
  try {
    const first = await model.refresh(sources(), cut, signal, steps);
    // With no measured cost, the first refresh writes the whole window.
    expect(checkpointOf(model.db)).toBeNull();
    expect(preparedTargets(model.db, first.id, cut.from)).toBe(true);
    expect(
      model.db
        .query<{ msPerHour: number }, []>(
          "SELECT ms_per_hour AS msPerHour FROM timeline_write_cost"
        )
        .get()?.msPerHour
    ).toBeGreaterThan(0);

    // A second per hour of window does not fit 60 s: the plan keeps the newest 27 hours.
    storeCost(model.db, 1_000);
    const second = await model.refresh(sources(), cut, signal, steps);
    expect(surfacePreparation(model.db, timelineSurface)).toMatchObject({
      generation: second.id,
      reason: null,
      failedAt: null,
      completeFrom: cut.to - 27 * hour,
    });
    expect(preparedTargets(model.db, second.id, cut.from)).toBe(false);
    expect(preparedTargets(model.db, second.id, cut.to - 27 * hour)).toBe(true);
    // The control: the next refresh, with the cost it measured, covers the whole window again.
    const third = await model.refresh(sources(), cut, signal, steps);
    expect(checkpointOf(model.db)).toBeNull();
    expect(preparedTargets(model.db, third.id, cut.from)).toBe(true);
  } finally {
    model.close();
  }
});

test("after a refresh that did not keep the Timeline, the next one starts from the newest day", () => {
  const { model } = fileModel("after-failure");
  try {
    const last = {
      generation: "older",
      observedAt: cut.observedAt,
      completeFrom: null,
      failedAt: cut.observedAt,
      reason: "its refresh took longer than 60 s",
    };
    const context = { db: model.db, last, budgetEndsAt: Date.now() + 60_000 };
    expect(planTimelinePart(cut, context)).toBe(cut.to - day);
    // The control: the same plan without that failure takes the whole window.
    expect(planTimelinePart(cut, { ...context, last: { ...last, failedAt: null } })).toBeNull();
  } finally {
    model.close();
  }
});

test("a page whose window starts before the fill says so and counts from the core tables", async () => {
  const { model } = fileModel("notice");
  try {
    const first = await model.refresh(sources(), cut, signal, steps);
    const handle = createHandler(routes({ model, sources: sources() }));
    const complete = await timeline(handle, window);
    expect(complete.receipt.surfaceData).toBeUndefined();
    expect(preparedTargets(model.db, first.id, cut.from)).toBe(true);

    storeCost(model.db, 1_000);
    await model.refresh(sources(), cut, signal, steps);
    const loading = await timeline(handle, window);
    expect(loading.receipt.surfaceData).toEqual({
      dataFrom: null,
      reason: null,
      completeFrom: new Date(cut.to - 27 * hour).toISOString(),
    });
    // The numbers are those of the whole window: the read falls back to the core tables.
    expect(loading.totals).toEqual(complete.totals);
    expect(loading.density).toEqual(complete.density);
    expect(loading.issues.rows).toEqual(complete.issues.rows);
    // The control: a window inside the part shows no loading line.
    const inside = await timeline(
      handle,
      `project=DEMO&from=${new Date(cut.to - 24 * hour).toISOString()}&to=${new Date(cut.to).toISOString()}`
    );
    expect(inside.receipt.surfaceData).toBeUndefined();
  } finally {
    model.close();
  }
});

test("a Timeline page continued after a part landed is read again", async () => {
  const { path, model } = fileModel("cursor");
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    await model.refresh(sources(), cut, signal, steps);
    storeCost(model.db, 1_000);
    const published = await model.refresh(sources(), cut, signal, steps);
    const handle = createHandler(routes({ model, sources: sources() }));
    const response = await handle(
      new Request(`http://localhost${apiRoutes.timeline}?${window}`, { headers: header })
    );
    expect(response.status).toBe(200);
    const next = timelinePageSchema.parse(await response.json()).issues.next;
    expect(next).not.toBeNull();
    const more = (cursor: string) =>
      handle(
        new Request(
          `http://localhost${apiRoutes.timeline}?${window}&generation=${published.id}&cursor=${encodeURIComponent(cursor)}`,
          { headers: header }
        )
      );
    // The control: the same cursor answers while the checkpoint stands.
    expect((await more(next ?? "")).status).toBe(200);
    await fillSurfaceHistory(model, path, () => steps, Date.now() + 2_000, signal);
    expect(checkpointOf(model.db)).not.toBe(cut.to - 27 * hour);
    const stale = await more(next ?? "");
    expect(stale.status).toBe(409);
    expect((await stale.json()) as { error: { code: string } }).toMatchObject({
      error: { code: "stale_generation" },
    });
  } finally {
    errors.mockRestore();
    model.close();
  }
});
