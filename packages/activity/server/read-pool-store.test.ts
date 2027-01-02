import { expect, spyOn } from "bun:test";
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createHandler } from "./http";
import { processRow } from "./process-row";
import { recordedPool } from "./read-pool.fixture";

// The read pool's store lane: routes that wait on the transcript store. The rest of the pool's
// rows are in read-pool.test.ts; the two files run as separate Bazel lanes.
const temp = temporaryDirectories("activity-read-pool-store", {
  root: memoryRoot({ need: 2 * 1024 * 1024 }),
});
const headers = { "Tailscale-User-Login": "operator@example.com" };

// The most periods of `prefix` files in `directory` that overlap at one moment. Each file holds
// its start and end, `<start>,<end>` in epoch milliseconds.
function mostAtOnce(directory: string, prefix: string): number {
  const periods = readdirSync(directory)
    .filter((name) => name.startsWith(prefix))
    .map((name) => readFileSync(join(directory, name), "utf8").split(",").map(Number));
  return Math.max(
    0,
    ...periods.map(
      ([start = 0]) =>
        periods.filter(([from = 0, to = Infinity]) => from <= start && start < to).length
    )
  );
}

processRow(
  "reads that wait on a slow store share one worker and leave another for reads of the read model",
  async () => {
    const directory = temp();
    const { pool } = await recordedPool(2, { directory });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      const store = (id: string) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}`, { headers }));
      const begunStore = performance.now();
      const reads = [store("a"), store("b")];
      await until("both store reads to start", () => started().length === 2);
      const begun = performance.now();
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      expect(performance.now() - begun).toBeLessThan(300);
      expect((await Promise.all(reads)).map(({ status }) => status)).toEqual([200, 200]);
      // Both 2 s store reads ran at once, on one worker, so neither waited for the other.
      expect(performance.now() - begunStore).toBeLessThan(3_500);
      expect(new Set(started().map((name) => name.split("-").at(-1))).size).toBe(1);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "store reads fill one worker before the next, and use no more workers than the store limit",
  async () => {
    const directory = temp();
    // With three reads of the read model at once, the store reads that share a worker use at most
    // two workers; each holds at most eight store reads.
    const { pool } = await recordedPool(3, { directory });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    const workers = () => new Set(started().map((name) => name.split("-").at(-1))).size;
    try {
      const handle = createHandler(pool, { deadlineMs: 20_000 });
      // Each read waits 4 s, so the first sixteen are all in flight however slowly they start.
      const reads = Array.from({ length: 17 }, (_, id) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}&ms=4000`, { headers }))
      );
      await until("the first sixteen store reads to start", () => started().length >= 16);
      expect(workers()).toBe(2);
      // The model lane is untouched.
      const begun = performance.now();
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      expect(performance.now() - begun).toBeLessThan(300);
      expect((await Promise.all(reads)).every(({ status }) => status === 200)).toBe(true);
      expect(mostAtOnce(directory, "store-")).toBe(16);
      expect(workers()).toBe(2);
      // The reads queue in the order sent: the first eight fill one worker, the next eight the
      // other, and the last waits for a free place.
      const worker = new Map(
        started().map((name) => {
          const [, id, pid] = name.split("-");
          return [Number(id), pid] as const;
        })
      );
      const of = (ids: number[]) => new Set(ids.map((id) => worker.get(id)));
      const [first, second] = [of([0, 1, 2, 3, 4, 5, 6, 7]), of([8, 9, 10, 11, 12, 13, 14, 15])];
      expect([first.size, second.size]).toEqual([1, 1]);
      expect(first).not.toEqual(second);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "a read of the read model does not wait for a worker that holds only store reads",
  async () => {
    const directory = temp();
    // A store read runs in the store lane, and two reads of the read model run at once.
    const { pool } = await recordedPool(2, { directory });
    const started = (prefix: string) =>
      readdirSync(directory).filter((name) => name.startsWith(prefix));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      const store = handle(
        new Request("http://localhost/api/fixture/store?id=a&ms=3000", { headers })
      );
      await until("the store read to start", () => started("store-").length === 1);
      const slow = handle(new Request("http://localhost/api/fixture/slow", { headers }));
      await until("the slow read to start", () => started("slow-").length === 1);
      const begun = performance.now();
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      expect(performance.now() - begun).toBeLessThan(300);
      expect([(await store).status, (await slow).status]).toEqual([200, 200]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "after a killed read, a spare worker answers the next read while a store read is in flight",
  async () => {
    const directory = temp();
    const releaseReads = join(directory, "release-reads");
    const restartGate = join(directory, "release-replacement");
    const { pool, spawned } = await recordedPool(2, { directory, releaseReads }, restartGate);
    const warm = [...spawned];
    const started = (prefix: string) =>
      readdirSync(directory).filter((name) => name.startsWith(prefix));
    try {
      const handle = (deadlineMs: number, path: string) =>
        createHandler(pool, { deadlineMs })(new Request(`http://localhost${path}`, { headers }));
      const store = handle(10_000, "/api/fixture/store?id=a");
      const storeMarker = await until("the store read to start", () => started("store-")[0]);
      const slow = handle(10_000, "/api/fixture/slow");
      const slowMarker = await until("the slow read to start", () => started("slow-")[0]);
      const stuck = handle(1_000, "/api/fixture/stuck");
      const stuckMarker = await until("the stuck read to start", () => started("stuck-")[0]);
      const killed = warm.find(({ pid }) => `stuck-${pid}` === stuckMarker);
      if (!killed) throw new Error("No worker ran the stuck read.");
      const spare = warm.find(({ pid }) => pid !== killed.pid && `slow-${pid}` !== slowMarker);
      if (!spare) throw new Error("No warm spare worker started.");
      const kill = spyOn(killed, "kill");
      const send = spare.send.bind(spare);
      let sentKillBeforeDispatch = false;
      spyOn(spare, "send").mockImplementation((message) => {
        sentKillBeforeDispatch = kill.mock.calls.some(([signal]) => signal === "SIGKILL");
        send(message);
      });
      const next = handle(10_000, "/api/fixture/fast");
      const overdue = await stuck;
      expect(overdue.status).toBe(503);
      const overdueAt = performance.now();
      const response = await next;
      expect(response.status).toBe(200);
      const elapsed = performance.now() - overdueAt;
      const { pid } = await response.json();
      expect(pid).toBe(spare.pid);
      expect(sentKillBeforeDispatch).toBe(true);
      expect(elapsed).toBeLessThan(500);
      expect([overdue.headers.get("Retry-After"), (await overdue.json()).error.code]).toEqual([
        "2",
        "busy",
      ]);
      expect(readFileSync(join(directory, storeMarker), "utf8")).toMatch(/^\d+$/);
      await settled("the stuck worker to exit", killed.exited);
      expect(killed.signalCode).toBe("SIGKILL");
      await Bun.write(releaseReads, "");
      expect([(await store).status, (await slow).status]).toEqual([200, 200]);
    } finally {
      await pool.close();
    }
  }
);

processRow("a client that hangs up cancels its read in the worker", async () => {
  const directory = temp();
  const { pool } = await recordedPool(1, { directory });
  const files = (prefix: string) =>
    readdirSync(directory).filter((name) => name.startsWith(prefix));
  try {
    const handle = createHandler(pool, { deadlineMs: 15_000 });
    const client = new AbortController();
    const read = handle(
      new Request("http://localhost/api/fixture/store?id=hung-up&ms=10000", {
        headers,
        signal: client.signal,
      })
    );
    await until("the store read to start", () => files("store-").length === 1);
    client.abort();
    await settled("the hung-up request", read);
    await until("the worker to cancel the read", () => files("cancelled-hung-up").length === 1);
  } finally {
    await pool.close();
  }
});

processRow("a worker that stops answers every store read it held with 503", async () => {
  const directory = temp();
  const { pool } = await recordedPool(2, { directory });
  const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
  const errors = spyOn(console, "error").mockImplementation(() => undefined);
  try {
    const handle = createHandler(pool, { deadlineMs: 10_000 });
    const reads = ["a", "b"].map((id) =>
      handle(new Request(`http://localhost/api/fixture/store?id=${id}&ms=5000`, { headers }))
    );
    await until("both store reads to start", () => started().length === 2);
    const pids = new Set(started().map((name) => Number(name.split("-").at(-1))));
    expect(pids.size).toBe(1);
    for (const pid of pids) process.kill(pid, "SIGKILL");
    const answers = await Promise.all(reads);
    expect(answers.map(({ status }) => status)).toEqual([503, 503]);
    expect(answers.map((answer) => answer.headers.get("Retry-After"))).toEqual(["1", "1"]);
  } finally {
    errors.mockRestore();
    await pool.close();
  }
});

processRow(
  "a store route with a template runs in the store lane, and a literal path it also matches in the model lane",
  async () => {
    const directory = temp();
    const { pool } = await recordedPool(1, { directory });
    // Each worker leaves `lane-<lane>-<pid>` once it has loaded.
    const laneOf = (pid: number) =>
      readdirSync(directory)
        .find((name) => name.startsWith("lane-") && name.endsWith(`-${pid}`))
        ?.split("-")[1];
    try {
      const handle = createHandler(pool);
      const answer = async (path: string) => {
        const response = await handle(new Request(`http://localhost${path}`, { headers }));
        const { pid, id } = await response.json();
        return [response.status, id, laneOf(pid)];
      };
      expect(await answer("/api/fixture/stored/experiment%3Aa")).toEqual([
        200,
        "experiment:a",
        "store",
      ]);
      expect(await answer("/api/fixture/stored/latest")).toEqual([200, "latest", "model"]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "a v2 route in the store lane answers from its worker, and its refusals stay problems",
  async () => {
    const directory = temp();
    const { pool } = await recordedPool(1, { directory });
    try {
      const handle = createHandler(pool);
      const get = async (path: string) => {
        const response = await handle(new Request(`http://localhost${path}`, { headers }));
        return [response.status, response.headers.get("Content-Type"), await response.json()];
      };
      const [status, , served] = await get("/api/v2/fixture/stored/experiment%3Aa");
      expect([status, served.id]).toEqual([200, "experiment:a"]);
      expect(readdirSync(directory)).toContain(`lane-store-${served.pid}`);
      expect(await get("/api/v2/fixture/stored/a?x=1")).toMatchObject([
        400,
        "application/problem+json",
        { code: "QUERY_KEY_UNKNOWN", key: "x", declared: [] },
      ]);
      expect(await get("/api/v2/fixture/stored/missing")).toMatchObject([
        404,
        "application/problem+json",
        { code: "NOT_FOUND", detail: "No stored read has this ID." },
      ]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "a read still queued when the pool stops answers 503 with a time to try again: STOPPING on a v2 path, stopping on an old one",
  async () => {
    const directory = temp();
    // With two reads of the read model at once, the store reads that share a worker use one worker
    // of eight reads.
    const { pool } = await recordedPool(2, { directory });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    let closed: Promise<void> | undefined;
    try {
      const handle = createHandler(pool, { deadlineMs: 20_000 });
      const held = Array.from({ length: 8 }, (_, id) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}&ms=10000`, { headers }))
      );
      await until("the store lane to be full", () => started().length === 8);
      const queued = handle(new Request("http://localhost/api/v2/fixture/stored/a", { headers }));
      // The v2 layer gives a 503 a wait of its own; on an old path only the pool's answer has one.
      const queuedOld = handle(new Request("http://localhost/api/fixture/stored/b", { headers }));
      closed = pool.close();
      const [refused, refusedOld] = await Promise.all([queued, queuedOld]);
      expect([
        refused.status,
        refused.headers.get("Content-Type"),
        refused.headers.get("Retry-After"),
      ]).toEqual([503, "application/problem+json", "1"]);
      expect(await refused.json()).toMatchObject({ code: "STOPPING" });
      expect([
        refusedOld.status,
        refusedOld.headers.get("Content-Type"),
        refusedOld.headers.get("Retry-After"),
      ]).toEqual([503, "application/json;charset=utf-8", "1"]);
      expect(await refusedOld.json()).toMatchObject({ error: { code: "stopping" } });
      await Promise.all(held);
    } finally {
      errors.mockRestore();
      await (closed ?? pool.close());
    }
  }
);

// `held-<id>-<pid>` files: the held reads that have started, with their workers.
function heldReads(directory: string) {
  return readdirSync(directory).filter((name) => name.startsWith("held-"));
}

processRow(
  "store reads that hold their worker each take one alone, at most one per read of the read model at once, and the reads that share a worker do not wait for them",
  async () => {
    const directory = temp();
    // With three reads of the read model at once, the store lane has five workers: three held
    // reads may run, and two workers are left to the reads that share.
    const { pool } = await recordedPool(3, { directory });
    try {
      const patient = createHandler(pool, { deadlineMs: 20_000 });
      const get = (path: string) => patient(new Request(`http://localhost${path}`, { headers }));
      const held = ["a", "b", "c"].map((id) => get(`/api/v2/fixture/held/${id}`));
      await until("three held reads to start", () => heldReads(directory).length === 3);
      const fourth = get("/api/v2/fixture/held/d");
      // A deadline well short of the row guard, so a store read that waits answers 503.
      const beside = await createHandler(pool, { deadlineMs: 1_500 })(
        new Request("http://localhost/api/fixture/store?id=beside&ms=50", { headers })
      );
      expect(beside.status).toBe(200);
      const { pid } = await beside.json();
      // Two workers were still free of held reads, and the fourth held read still waited.
      expect(heldReads(directory).filter((name) => name.startsWith("held-d-"))).toEqual([]);
      expect(heldReads(directory).some((name) => name.endsWith(`-${pid}`))).toBe(false);
      writeFileSync(join(directory, "release-a"), "");
      await until("the fourth held read to start", () => heldReads(directory).length === 4);
      for (const id of ["b", "c", "d"]) writeFileSync(join(directory, `release-${id}`), "");
      const statuses = (await Promise.all([...held, fourth])).map(({ status }) => status);
      expect(statuses).toEqual([200, 200, 200, 200]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "while a store-lane worker starts again, a held read leaves the last worker to the reads that share",
  async () => {
    const directory = temp();
    const restartGate = join(directory, "release-replacement");
    const { pool, store } = await recordedPool(1, { directory }, restartGate);
    try {
      const [stopped] = store;
      if (!stopped) throw new Error("No store-lane worker started.");
      stopped.kill("SIGKILL");
      await until("the stopped worker to leave", () => pool.health().state !== "ready");
      const held = createHandler(pool, { deadlineMs: 20_000 })(
        new Request("http://localhost/api/v2/fixture/held/waiting", { headers })
      );
      // A deadline well short of the 5 s row guard, so a store read that waits answers 503.
      const beside = await createHandler(pool, { deadlineMs: 1_500 })(
        new Request("http://localhost/api/fixture/store?id=beside&ms=50", { headers })
      );
      expect(beside.status).toBe(200);
      expect(heldReads(directory)).toEqual([]);
      writeFileSync(restartGate, "");
      await until("the held read to start on the new worker", () => heldReads(directory).length);
      writeFileSync(join(directory, "release-waiting"), "");
      expect((await held).status).toBe(200);
    } finally {
      await pool.close();
    }
  }
);
