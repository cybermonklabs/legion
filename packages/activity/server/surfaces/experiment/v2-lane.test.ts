import { expect } from "bun:test";
import { readdirSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { callerHeader, createHandler } from "../../http";
import { processRow } from "../../process-row";
import { startReadPool } from "../../read-pool";
import { day, hour, prepared, provedExperimentModel, toolHour } from "./read.fixture";
import { experimentSurface } from "./storage";
import { laneReader } from "./v2-lane.fixture";
import { saveToolCut } from "./v2-tools.fixture";

const temp = temporaryDirectories("experiment-lane");
const iso = (ms: number) => new Date(ms).toISOString();

function alive(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

processRow(
  "a comparison that holds its worker past the deadline leaves the store reads beside it and a read of the read model to answer",
  async () => {
    const directory = temp();
    const database = join(directory, "model.db");
    {
      using model = provedExperimentModel();
      // A saved tool hour, its cut and the calls' snapshot make the comparison ask the store.
      prepared(model, experimentSurface, "g", day.to);
      model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
      toolHour(model, ["box-1", "measured"], day.from + hour);
      saveToolCut(model.db);
      model.db.run("VACUUM INTO ?", [database]);
    }
    // Each store read holds its worker longer than the row runs, so only the pool's kill at the
    // deadline ends the comparison.
    const config = { directory, database, holdMs: 60_000 };
    // The service's default ACTIVITY_READ_WORKERS: two reads of the read model at once. Each
    // worker's kill is timed where the pool sends it, not where a poll sees the process gone,
    // which a loaded machine can put after the read beside it ends.
    const spawn = laneReader(config);
    const killedAt = new Map<number, number>();
    const pool = await startReadPool({
      size: 2,
      spawn: (receive, lane) => {
        const worker = spawn(receive, lane);
        const kill = worker.kill.bind(worker);
        worker.kill = (signal) => {
          if (!killedAt.has(worker.pid)) killedAt.set(worker.pid, performance.now());
          kill(signal);
        };
        return worker;
      },
    });
    try {
      await until("every worker to load", () => pool.health().state === "ready");
      const get = async (path: string, deadlineMs = 1_500) => {
        const response = await createHandler(pool, { deadlineMs })(
          new Request(new URL(path, "http://localhost"), { headers: { [callerHeader]: "tester" } })
        );
        await response.text();
        return { status: response.status, endedAt: performance.now() };
      };
      const query = new URLSearchParams({
        experiment: "forest-exp-a",
        from: iso(day.from),
        to: iso(day.from + 8 * hour),
        compare_from: iso(day.from + 8 * hour),
        compare_to: iso(day.from + 16 * hour),
      });
      const comparison = get(`/api/v2/activity/experiment-comparison?${query}`);
      const heldBy = await until("the comparison to hold its worker", () =>
        readdirSync(directory)
          .find((name) => name.startsWith("held-"))
          ?.slice("held-".length)
      );
      // Still in flight when the pool kills the comparison's worker, 100 ms after its deadline.
      const across = get("/api/fixture/store?id=across&ms=2000", 4_000);
      const [store, model] = await Promise.all([
        get("/api/fixture/store?id=beside&ms=50"),
        get("/api/fixture/fast"),
      ]);
      const answered = await comparison;
      // On the comparison's worker, a read could answer only when the pool kills that worker
      // after the comparison's deadline, and then with 503.
      expect([store.status, model.status, answered.status]).toEqual([200, 200, 503]);
      expect(store.endedAt).toBeLessThan(answered.endedAt);
      expect(model.endedAt).toBeLessThan(answered.endedAt);
      await until("the comparison's worker to stop", () => !alive(Number(heldBy)));
      const killed = killedAt.get(Number(heldBy));
      if (killed === undefined) throw new Error("The pool did not kill the comparison's worker.");
      const stillServed = await across;
      expect(stillServed.status).toBe(200);
      expect(stillServed.endedAt).toBeGreaterThan(killed);
    } finally {
      await pool.close();
    }
  }
);
