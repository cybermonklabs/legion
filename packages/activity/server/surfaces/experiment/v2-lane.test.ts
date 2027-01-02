import { expect } from "bun:test";
import { readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { callerHeader, createHandler } from "../../http";
import { processRow, processRowMs } from "../../process-row";
import { startReadPool } from "../../read-pool";
import { day, hour, prepared, provedExperimentModel, toolHour } from "./read.fixture";
import { experimentSurface } from "./storage";
import { laneReader } from "./v2-lane.fixture";
import { saveToolCut } from "./v2-tools.fixture";

const temp = temporaryDirectories("experiment-lane", {
  root: memoryRoot({ need: 2 * 1024 * 1024 }),
});
const iso = (ms: number) => new Date(ms).toISOString();
// A machine that stops the row's processes can let the comparison's deadline pass before a fact
// an attempt needs; the row then sends the comparison again, at most this many times in all.
const attempts = 3;

function alive(pid: number) {
  try {
    process.kill(pid, 0);
    return true;
  } catch {
    return false;
  }
}

/** The name the row gives a read, from its path: its `id` parameter, or else its path. */
function readName(path: string) {
  const url = new URL(path, "http://localhost");
  return url.searchParams.get("id") ?? url.pathname;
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
    const spawn = laneReader(config);
    // What the row and the pool did, in the order the test process did it: `call <read>` when the
    // row starts a read, `send <pid> <read>` when the pool gives it to a worker, `kill <pid>`.
    // A read reaches the pool's send in the same turn of the event loop as its call, so no timer
    // runs between them: a read the pool can place comes right after its call, whatever a loaded
    // machine does to the timers.
    const order: string[] = [];
    const pool = await startReadPool({
      // The service's default ACTIVITY_READ_WORKERS: two reads of the read model at once.
      size: 2,
      spawn: (receive, lane) => {
        const worker = spawn(receive, lane);
        const kill = worker.kill.bind(worker);
        const send = worker.send.bind(worker);
        worker.kill = (signal) => {
          order.push(`kill ${worker.pid}`);
          kill(signal);
        };
        worker.send = (message: { type?: string; url?: string }) => {
          if (message.type === "request" && message.url)
            order.push(`send ${worker.pid} ${readName(message.url)}`);
          return send(message);
        };
        return worker;
      },
    });
    try {
      await until("every worker to load", () => pool.health().state === "ready");
      const get = async (path: string, deadlineMs = 1_500) => {
        order.push(`call ${readName(path)}`);
        const response = await createHandler(pool, { deadlineMs })(
          new Request(new URL(path, "http://localhost"), { headers: { [callerHeader]: "tester" } })
        );
        return { status: response.status, body: await response.text() };
      };
      // A store read that is in flight on another worker at every kill below: it ends only when
      // the row releases it, once the comparison's worker has stopped.
      const across = get("/api/fixture/released-store?id=across", processRowMs);
      await until("the read across the kill to start", () =>
        readdirSync(directory).some((name) => name.startsWith("reading-across-"))
      );
      const query = new URLSearchParams({
        experiment: "forest-exp-a",
        from: iso(day.from),
        to: iso(day.from + 8 * hour),
        compare_from: iso(day.from + 8 * hour),
        compare_to: iso(day.from + 16 * hour),
      });
      const misses: string[] = [];
      const seen = new Set<string>();
      let heldBy = 0;
      while (heldBy === 0) {
        if (misses.length === attempts)
          throw new Error(
            `No attempt showed the reads beside a held comparison: ${misses.join("; ")}`
          );
        await until("every worker to load", () => pool.health().state === "ready");
        const start = order.length;
        let early: number | undefined;
        const comparison = get(`/api/v2/activity/experiment-comparison?${query}`).then((result) => {
          early = result.status;
          return result;
        });
        const held = await until("the comparison to hold its worker or answer", () => {
          const name = readdirSync(directory).find(
            (one) => one.startsWith("held-") && !seen.has(one)
          );
          if (name) return name;
          return early === undefined ? undefined : "answered";
        });
        if (held === "answered") {
          misses.push(`the comparison answered ${early} before its store read began`);
          continue;
        }
        seen.add(held);
        const worker = Number(held.slice("held-".length));
        const [store, model] = await Promise.all([
          get("/api/fixture/store?id=beside&ms=50"),
          get("/api/fixture/fast"),
        ]);
        const answered = await comparison;
        // On the comparison's worker, a read could answer only when the pool kills that worker
        // after the comparison's deadline, and then with 503.
        expect([store.status, model.status, answered.status]).toEqual([200, 200, 503]);
        await until("the comparison's worker to stop", () => !alive(worker));
        const events = order.slice(start);
        const killed = events.indexOf(`kill ${worker}`);
        if (killed < 0) throw new Error("The pool did not kill the comparison's worker.");
        let late = false;
        for (const read of ["beside", "/api/fixture/fast"]) {
          const called = events.indexOf(`call ${read}`);
          const sent = events.findIndex(
            (event, index) =>
              index > called && /^send \d+ /.test(event) && event.endsWith(` ${read}`)
          );
          expect(sent).toBeGreaterThan(called);
          expect(events[sent]).not.toBe(`send ${worker} ${read}`);
          // A read that the row started after the kill shows nothing about the held worker.
          if (called > killed) late = true;
          else if (sent !== called + 1)
            throw new Error(`${read} waited for the comparison's worker: ${events.join(", ")}`);
        }
        if (late) misses.push("the deadline's kill came before the reads beside the comparison");
        else heldBy = worker;
      }
      writeFileSync(join(directory, "release-across"), "");
      const stillServed = await across;
      expect(stillServed.status).toBe(200);
      expect(JSON.parse(stillServed.body).pid).not.toBe(heldBy);
    } finally {
      await pool.close();
    }
  }
);
