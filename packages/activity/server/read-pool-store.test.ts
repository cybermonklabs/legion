import { expect, spyOn } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { createHandler } from "./http";
import { processRow } from "./process-row";
import { type FixturePoolRoute, recordedPool } from "./read-pool.fixture";

// The read pool's store lane: routes that wait on the transcript store. The rest of the pool's
// rows are in read-pool.test.ts and read-pool-workers.test.ts; each file runs as a Bazel lane of
// its own.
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

function workersOf(markers: readonly string[]): string[] {
  return [...new Set(markers.map((name) => name.split("-").at(-1) ?? ""))];
}

function endings(reads: readonly Promise<unknown>[]): () => number {
  let ended = 0;
  for (const read of reads) void read.finally(() => ended++);
  return () => ended;
}

processRow(
  "reads that wait on a slow store share one worker and leave another for reads of the read model",
  async () => {
    const directory = temp();
    const releaseReads = join(directory, "release-reads");
    const { pool } = await recordedPool(2, { directory, releaseReads });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      const store = (id: string) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}`, { headers }));
      const reads = [store("a"), store("b")];
      await until("both store reads to start", () => started().length === 2);
      const ended = endings(reads);
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      const { pid } = await fast.json();
      expect([fast.status, ended(), workersOf(started()).length]).toEqual([200, 0, 1]);
      expect(workersOf(started())).not.toContain(String(pid));
      await Bun.write(releaseReads, "");
      expect((await Promise.all(reads)).map(({ status }) => status)).toEqual([200, 200]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "store reads fill one worker before the next, and use no more workers than the store limit",
  async () => {
    const directory = temp();
    // With three reads of the read model at once, the store lane has two workers; each holds at
    // most eight store reads.
    const releaseReads = join(directory, "release-reads");
    const { pool } = await recordedPool(3, { directory, releaseReads });
    const started = () => readdirSync(directory).filter((name) => name.startsWith("store-"));
    const workers = () => new Set(started().map((name) => name.split("-").at(-1))).size;
    try {
      const handle = createHandler(pool, { deadlineMs: 20_000 });
      const reads = Array.from({ length: 17 }, (_, id) =>
        handle(new Request(`http://localhost/api/fixture/store?id=${id}`, { headers }))
      );
      await until("the first sixteen store reads to start", () => started().length >= 16);
      expect([started().length, workers()]).toEqual([16, 2]);
      const ended = endings(reads);
      // The model lane is untouched.
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      const { pid } = await fast.json();
      expect([fast.status, ended()]).toEqual([200, 0]);
      expect(workersOf(started())).not.toContain(String(pid));
      await Bun.write(releaseReads, "");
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
    const releaseReads = join(directory, "release-reads");
    // A store read runs in the store lane, and two reads of the read model run at once.
    const { pool } = await recordedPool(2, { directory, releaseReads });
    const started = (prefix: string) =>
      readdirSync(directory).filter((name) => name.startsWith(prefix));
    try {
      const handle = createHandler(pool, { deadlineMs: 10_000 });
      const store = handle(new Request("http://localhost/api/fixture/store?id=a", { headers }));
      await until("the store read to start", () => started("store-").length === 1);
      const slow = handle(new Request("http://localhost/api/fixture/slow", { headers }));
      await until("the slow read to start", () => started("slow-").length === 1);
      const ended = endings([store, slow]);
      const fast = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      const { pid } = await fast.json();
      expect([fast.status, ended()]).toEqual([200, 0]);
      expect(workersOf([...started("store-"), ...started("slow-")])).not.toContain(String(pid));
      await Bun.write(releaseReads, "");
      expect([(await store).status, (await slow).status]).toEqual([200, 200]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "after a killed read, a loaded spare answers the next read while the replacement still waits to load and a store read is in flight",
  async () => {
    const directory = temp();
    const releaseReads = join(directory, "release-reads");
    const restartGate = join(directory, "release-replacement");
    const { pool, spawned } = await recordedPool(2, { directory, releaseReads }, restartGate);
    const warm = [...spawned];
    const started = (prefix: string) =>
      readdirSync(directory).filter((name) => name.startsWith(prefix));
    // Each read the pool sends a warm worker and each signal it sends one, in order. The row
    // watches them from before its first read and waits for the pool's sends, never for a worker
    // to start a read: a stuck read's worker that runs late is killed at the deadline all the same.
    const events: string[] = [];
    for (const worker of warm) {
      const send = worker.send.bind(worker);
      spyOn(worker, "send").mockImplementation((message) => {
        if (message.type === "request")
          events.push(`${new URL(message.url).pathname} ${worker.pid}`);
        send(message);
      });
      const kill = worker.kill.bind(worker);
      spyOn(worker, "kill").mockImplementation((signal) => {
        events.push(`${signal} ${worker.pid}`);
        kill(signal);
      });
    }
    const sentTo = (route: FixturePoolRoute) =>
      events.find((event) => event.startsWith(`${route} `))?.split(" ")[1];
    try {
      const handle = (deadlineMs: number, route: FixturePoolRoute, query = "") => {
        const url = new URL(route, "http://localhost");
        url.search = query;
        return createHandler(pool, { deadlineMs })(new Request(url, { headers }));
      };
      const store = handle(10_000, "/api/fixture/store", "id=a");
      const storeMarker = await until("the store read to start", () => started("store-")[0]);
      const slow = handle(10_000, "/api/fixture/slow");
      const slowWorker = await until("the pool to send the slow read", () =>
        sentTo("/api/fixture/slow")
      );
      const stuck = handle(1_000, "/api/fixture/stuck");
      const stuckWorker = await until("the pool to send the stuck read", () =>
        sentTo("/api/fixture/stuck")
      );
      const killed = warm.find(({ pid }) => String(pid) === stuckWorker);
      if (!killed) throw new Error("No warm worker got the stuck read.");
      const spare = warm.find(({ pid }) => pid !== killed.pid && String(pid) !== slowWorker);
      if (!spare) throw new Error("No warm spare worker started.");
      const next = handle(10_000, "/api/fixture/fast");
      const overdue = await stuck;
      expect(overdue.status).toBe(503);
      const response = await next;
      expect(response.status).toBe(200);
      const { pid } = await response.json();
      expect(pid).toBe(spare.pid);
      // The pool killed the stuck read's worker before it sent the next read to the spare.
      const killThenSend = [`SIGKILL ${killed.pid}`, `/api/fixture/fast ${spare.pid}`];
      expect(events.filter((event) => killThenSend.includes(event))).toEqual(killThenSend);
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
