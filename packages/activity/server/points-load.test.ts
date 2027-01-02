import { expect } from "bun:test";
import { mkdirSync, mkdtempSync } from "node:fs";
import { dirname, join } from "node:path";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { apiRoutes } from "../shared/routes";
import { start } from "./index";
import { openModel } from "./model";
import { processRow } from "./process-row";
import { probeSurfaces, serviceSettings } from "./service.fixture";
import { storeAnswer } from "./sources/store.fixture";
import type { Sources } from "./sources/types";

// The service's read workers with a read model this test publishes itself, the way the writer
// publishes: a model-lane worker loads a new generation's points in the background, and a
// store-lane worker holds none.
// A busy shared disk must not set the time of a row that writes SQLite files. Each row makes its
// folder in one folder of the file, which is removed once after the last row: each removal starts
// a process. Both rows' read models are there at the end.
const tempRoot = temporaryDirectory("activity-points-load", {
  root: memoryRoot({ need: 16 * 1024 * 1024 }),
});
const temp = () => mkdtempSync(join(tempRoot, "row-"));
const entryRoot = temporaryDirectory("activity-points-load-entry", { root: bunModuleRoot() });
const headers = { "Tailscale-User-Login": "operator@example.com" };

/** `count` sessions of host `good` whose IDs start with `prefix`. */
function sessions(prefix: string, count: number): Sources {
  return {
    async *issues() {
      yield { key: "DEMO-1", project: "DEMO", title: null, status: null, ancestors: [] };
    },
    async *memberships() {},
    async *activity() {
      for (let index = 0; index < count; index++)
        yield { host: "good", sessionId: `${prefix}-${index}`, at: 50, count: 1 };
    },
    async *intervals() {},
    async *markers() {},
    async coverage() {
      return [];
    },
    async transcript() {
      return [];
    },
  };
}
/** The digest a worker reports for the points of `count` sessions starting with `prefix`. */
const digest = (prefix: string, count: number) =>
  String(
    Bun.hash(
      Array.from({ length: count }, (_, index) => `${prefix}-${index}`)
        .sort()
        .join(",")
    )
  );
// The second generation's load takes several slices of at most 2,000 sessions, so reads land
// during it; 6,000 keeps the publish short on a busy machine.
const [oldCount, newCount] = [10, 6_000];

type Answer = {
  pid: number;
  openedWith: string | null;
  current: string | null;
  points: Record<string, string | null>;
};

/**
 * Starts the service on a read model with one published generation. Its writer process does
 * nothing, so only this test publishes. `/api/points` (model lane) and `/api/points-store`
 * (store lane) report, for each generation in `ids`, a digest of the sessions of host `good`
 * whose points the answering worker holds, or null when it holds none for that generation.
 */
async function startWithModel() {
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => storeAnswer("") });
  const directory = temp();
  const settings = await serviceSettings(directory, store.url);
  mkdirSync(dirname(settings.ACTIVITY_DB_PATH), { recursive: true });
  const model = openModel(settings.ACTIVITY_DB_PATH);
  const publish = (prefix: string, count: number, observedAt: number) =>
    model.refresh(
      sessions(prefix, count),
      { from: 0, to: 100, observedAt },
      new AbortController().signal
    );
  const first = await publish("a", oldCount, 200);
  const entryPath = join(entryRoot, "entry.ts");
  // The workers serve the points surface beside the probe surfaces and load no Activity surface
  // module, which took most of each worker's start.
  await Bun.write(
    entryPath,
    `if (process.argv[2] === "--refresh") {
  // The test publishes; this writer waits until the service goes.
  process.once("disconnect", () => process.exit(0));
  await new Promise(() => {});
}
// Imported here, not at the top: a static import loads before the writer's wait.
const { z } = await import(${JSON.stringify(Bun.resolveSync("zod", import.meta.dir))});
const { defineRoute } = await import(${JSON.stringify(join(import.meta.dir, "http.ts"))});
const { runService } = await import(${JSON.stringify(join(import.meta.dir, "index.ts"))});
const { probeSurfaces } = await import(${JSON.stringify(join(import.meta.dir, "service.fixture.ts"))});
const schema = z.strictObject({
  pid: z.int(),
  openedWith: z.string().nullable(),
  current: z.string().nullable(),
  points: z.record(z.string(), z.string().nullable()),
});
const parameters = [{ name: "ids", required: true, description: "Generation IDs." }];
const points = {
  routes: ({ model }) => {
    // The generation saved when this worker started: a restarted worker opens with the new one.
    const openedWith = model.current()?.id ?? null;
    const handle = ({ url }) => ({
      pid: process.pid,
      openedWith,
      current: model.current()?.id ?? null,
      points: Object.fromEntries(
        (url.searchParams.get("ids") ?? "").split(",").map((id) => {
          const held = model.activityPointsFor(id);
          const keys = held === undefined ? null : [...(held.get("good")?.keys() ?? [])].sort();
          return [id, keys === null ? null : String(Bun.hash(keys.join(",")))];
        })
      ),
    });
    return [
      defineRoute({ path: "/api/points", parameters, schema, handle }),
      defineRoute({ path: "/api/points-store", readsStore: true, parameters, schema, handle }),
    ];
  },
};
await runService(() => ({ path: import.meta.path, surfaces: [...probeSurfaces, points] }));
`
  );
  const service = await start(settings, { path: entryPath, surfaces: probeSurfaces });
  const get = async (
    route: "/api/points" | "/api/points-store",
    query: string
  ): Promise<[number, Answer]> => {
    const url = new URL(route, service.server.url);
    url.search = query;
    const response = await fetch(url, { headers });
    return [response.status, await response.json()];
  };
  return {
    first,
    publish,
    get,
    async stop() {
      await service.stop();
      model.close();
      await store.stop(true);
    },
    service,
  };
}

processRow(
  "a model-lane worker loads a new generation's points within its check, and until then answers from the old generation's points or SQLite, never a mix",
  async () => {
    const running = await startWithModel();
    try {
      await running.service.ready;
      // The service is ready once one model-lane worker has loaded; the others may still start.
      // One that opened after the publish below would hold the new generation's points from its
      // start and, first in the pool's order, answer every read, so no read would come from a
      // worker that loads them itself. Health says ready once every read worker has loaded.
      await until("every read worker to load", async () => {
        const health = await fetch(new URL(apiRoutes.health, running.service.server.url));
        return health.status === 200 && (await health.json()).state === "ready";
      });
      const g1 = running.first.id;
      expect(await running.get("/api/points", `ids=${g1}`)).toEqual([
        200,
        {
          pid: expect.any(Number),
          openedWith: g1,
          current: g1,
          points: { [g1]: digest("a", oldCount) },
        },
      ]);
      const g2 = (await running.publish("b", newCount, 300)).id;
      const answers: Answer[] = [];
      // Two reads at a time, so both model-lane workers that serve answer, also during their
      // loads. A worker that opened with the old generation loads the new points itself; a
      // restarted worker, which loads them when it opens, does not count. A worker that never
      // checks for new points fails here at the row's guard; how often it checks is not timed.
      await until("a model-lane worker to load the new generation's points", async () => {
        const batch = await Promise.all(
          [1, 2].map(() => running.get("/api/points", `ids=${g1},${g2}`))
        );
        for (const [status, answer] of batch) {
          expect(status).toBe(200);
          answers.push(answer);
        }
        return batch.some(([, answer]) => answer.openedWith === g1 && answer.points[g2] !== null);
      });
      // Each answer holds exactly one generation's whole points: the old generation's until the
      // worker's load completes, then the new one's, never both and never none.
      for (const { points } of answers) {
        const held = [g1, g2].filter((id) => points[id] !== null);
        expect(held).toHaveLength(1);
        if (points[g1] !== null) expect(points[g1]).toBe(digest("a", oldCount));
        if (points[g2] !== null) expect(points[g2]).toBe(digest("b", newCount));
      }
      // A worker that opened with the old generation never goes back to it after its load.
      for (const pid of new Set(answers.map((answer) => answer.pid))) {
        const seen = answers
          .filter((answer) => answer.pid === pid && answer.openedWith === g1)
          .map(({ points }) => (points[g2] === null ? "old" : "new"));
        const loadedAt = seen.indexOf("new");
        if (loadedAt >= 0) expect(seen.slice(loadedAt)).not.toContain("old");
      }
      expect(answers.some(({ points }) => points[g2] === digest("b", newCount))).toBe(true);
    } finally {
      await running.stop();
    }
  }
);

processRow(
  "a store-lane worker opens the read model without points and answers store routes",
  async () => {
    const running = await startWithModel();
    try {
      await running.service.ready;
      const g1 = running.first.id;
      // A model-lane worker holds the generation's points; the store-lane worker does not.
      expect(await running.get("/api/points", `ids=${g1}`)).toEqual([
        200,
        {
          pid: expect.any(Number),
          openedWith: g1,
          current: g1,
          points: { [g1]: digest("a", oldCount) },
        },
      ]);
      expect(await running.get("/api/points-store", `ids=${g1}`)).toEqual([
        200,
        { pid: expect.any(Number), openedWith: g1, current: g1, points: { [g1]: null } },
      ]);
    } finally {
      await running.stop();
    }
  }
);
