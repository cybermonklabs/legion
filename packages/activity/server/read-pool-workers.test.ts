import { expect, spyOn, test } from "bun:test";
import { mkdtempSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { type ApiRoute, apiRoutes } from "../shared/routes";
import { createHandler, type RouteRunner } from "./http";
import { runService } from "./index";
import { processRow } from "./process-row";
import { type ReadProcess, restartDelayMs, startReadPool } from "./read-pool";
import {
  type FixturePoolRoute,
  fixturePoolRoutes,
  fixtureReader,
  holdRestartTimers,
  recordedPool,
} from "./read-pool.fixture";
import { serviceEntry } from "./service.fixture";

// The read pool's workers: kills past a deadline, the queue, starts that fail and restarts. These
// rows run in a Bazel target of their own beside server/read-pool.test.ts, so each target stays
// under half its time limit.

// Each row works in a directory of its own inside one that is removed after the last row: a
// removal after each row started a process each time.
const root = temporaryDirectory("activity-read-pool-workers", {
  root: memoryRoot({ need: 1024 * 1024 }),
});
const temp = () => mkdtempSync(join(root, "row-"));
const headers = { "Tailscale-User-Login": "operator@example.com" };
// A read that must answer 503 busy gets a short deadline: the pool answers and kills its worker at
// the deadline however long the worker takes. A read that must answer 200 gets a long one.
const busyDeadlineMs = 200;
const patientDeadlineMs = 10_000;

// A read worker that stops with code 3 before it loads, as one that cannot open the read model
// does, once `stop` settles (at once by default). It starts no process: the pool sees only a
// worker's exit, and a process start costs more than the rest of such a row.
let stoppedWorkers = 0;
function exitAtStart(stop: Promise<unknown> = Promise.resolve()): ReadProcess {
  const exit = Promise.withResolvers<number>();
  void stop.then(() => exit.resolve(3));
  return {
    // No process has a negative pid.
    pid: -++stoppedWorkers,
    exited: exit.promise,
    send() {
      throw new Error("A worker that stopped before it loaded takes no read.");
    },
    kill: () => exit.resolve(137),
  };
}

// Records each read the pool sends `workers` and each signal it sends one, in order, from now on.
// A row waits for the pool's sends, never for a worker to start a read: a worker that runs late is
// killed at its read's deadline all the same.
function watchReads(workers: readonly Bun.Subprocess[]) {
  const events: string[] = [];
  for (const worker of workers) {
    const send = worker.send.bind(worker);
    spyOn(worker, "send").mockImplementation((message) => {
      if (message.type === "request") events.push(`${new URL(message.url).pathname} ${worker.pid}`);
      send(message);
    });
    const kill = worker.kill.bind(worker);
    spyOn(worker, "kill").mockImplementation((signal) => {
      events.push(`${signal} ${worker.pid}`);
      kill(signal);
    });
  }
  const sentTo = (route: FixturePoolRoute) =>
    events
      .filter((event) => event.startsWith(`${route} `))
      .map((event) => Number(event.split(" ")[1]));
  return { events, sentTo };
}

processRow(
  "a read past its deadline gets 503 busy, its worker process is killed, and a warm worker answers the next read",
  async () => {
    const directory = temp();
    // The killed worker's replacement waits for this file before it loads, and the row never
    // writes it, so only a worker that loaded before the stuck read can answer the next one.
    const restartGate = join(directory, "restart-gate");
    const { pool, spawned } = await recordedPool(1, { directory }, restartGate);
    try {
      const handle = createHandler(pool, { deadlineMs: busyDeadlineMs });
      const warm = spawned.map(({ pid }) => pid);
      expect(warm).toHaveLength(2);
      const { sentTo } = watchReads(spawned);
      const stuck = await handle(new Request("http://localhost/api/fixture/stuck", { headers }));
      expect([
        stuck.status,
        stuck.headers.get("Retry-After"),
        (await stuck.json()).error.code,
      ]).toEqual([503, "2", "busy"]);
      const killed = spawned.find(({ pid }) => pid === sentTo("/api/fixture/stuck")[0]);
      if (!killed) throw new Error("No warm worker got the stuck read.");
      await settled("the stuck worker to exit", killed.exited);
      expect(killed.signalCode).toBe("SIGKILL");

      // A pool that waited for the replacement, or started a worker for this read, would answer
      // 503 busy at this deadline, whatever the machine's speed.
      const patient = createHandler(pool, { deadlineMs: patientDeadlineMs });
      const next = await patient(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(next.status).toBe(200);
      const { pid } = await next.json();
      expect(warm.filter((warmPid) => warmPid !== killed.pid)).toEqual([pid]);
      expect(spawned).toHaveLength(3);
      const replacement = spawned[2];
      if (!replacement) throw new Error("The pool did not start a replacement.");
      expect(readdirSync(directory)).not.toContain(`lane-model-${replacement.pid}`);
    } finally {
      await pool.close();
    }
    expect(spawned.every(({ killed }) => killed)).toBe(true);
  }
);

processRow(
  "while the spare still loads, reads past their deadline answer 503 busy, never 504, and readiness waits for the spare",
  async () => {
    const directory = temp();
    const [spare, later] = [join(directory, "spare"), join(directory, "later")];
    const loaded = fixtureReader({ directory });
    // The second model-lane worker (the spare) and the stuck worker's replacement wait for
    // `spare`; workers after them wait for `later`.
    const [early, late] = [
      fixtureReader({ directory, gate: spare }),
      fixtureReader({ directory, gate: later }),
    ];
    const model: Bun.Subprocess[] = [];
    const pool = await startReadPool({
      size: 1,
      spawn(receive, lane) {
        if (lane === "store") return loaded(receive, lane);
        const reader = (model.length === 0 ? loaded : model.length < 3 ? early : late)(
          receive,
          lane
        );
        model.push(reader);
        return reader;
      },
    });
    try {
      const handle = createHandler(pool, {
        deadlineMs: busyDeadlineMs,
        health: () => pool.health(),
      });
      const patient = createHandler(pool, { deadlineMs: patientDeadlineMs });
      const get = (route: ApiRoute | FixturePoolRoute) =>
        handle(new Request(`http://localhost${route}`, { headers }));
      const answer = async (response: Response) => [
        response.status,
        response.headers.get("Retry-After"),
        (await response.json()).error.code,
      ];
      await until("the first model-lane and the store-lane worker to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      const notReady = await get(apiRoutes.health);
      expect([notReady.status, (await notReady.json()).state]).toEqual([503, "warming"]);
      // The only loaded model-lane worker ran the read and was slow: busy, and the worker is
      // killed after the deadline.
      expect(await answer(await get("/api/fixture/stuck"))).toEqual([503, "2", "busy"]);
      const [stuckWorker] = model;
      if (!stuckWorker) throw new Error("No model-lane worker started.");
      await settled("the stuck worker to exit", stuckWorker.exited);
      // No model-lane worker is loaded now, so this read waits in the queue past its deadline.
      expect(await answer(await get("/api/fixture/fast"))).toEqual([503, "2", "busy"]);

      await Bun.write(spare, "");
      await until("every worker to load", () => pool.health().state === "ready");
      const fast = await patient(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(fast.status).toBe(200);
      // Once every worker has loaded, a lost worker leaves the pod serving: degraded, not warming.
      model[1]?.kill("SIGKILL");
      await until("the killed worker to leave", () => pool.health().state !== "ready");
      const degraded = await get(apiRoutes.health);
      expect([degraded.status, (await degraded.json()).state]).toEqual([200, "degraded"]);
      await Bun.write(later, "");
      await until("its replacement to load", () => pool.health().state === "ready");
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "readiness waits for a store-lane worker after every model-lane worker has loaded",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const loaded = fixtureReader({ directory });
    const gated = fixtureReader({ directory, gate: release });
    const pool = await startReadPool({
      size: 1,
      spawn: (receive, lane) => (lane === "store" ? gated : loaded)(receive, lane),
    });
    try {
      await until("both model-lane workers to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      expect(pool.health()).toMatchObject({
        state: "warming",
        readWorkers: { loaded: 2, expected: 3 },
      });
      await Bun.write(release, "");
      await until("the store-lane worker to load", () => pool.health().state === "ready");
    } finally {
      await pool.close();
    }
  }
);

test("the wait before restarting a worker that stopped before it loaded doubles from 1 s to at most 30 s", () => {
  expect([1, 2, 3, 4, 5, 6, 7, 40].map(restartDelayMs)).toEqual([
    1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000, 30_000,
  ]);
});

processRow(
  "a worker that keeps stopping before it loads starts again after a doubling delay, each stop logged, and a loaded worker resets the delay",
  async () => {
    const fixture = fixtureReader({ directory: temp() });
    // After the two warm workers, each start follows this plan.
    const plan = ["fails", "fails", "loads", "fails", "loads"];
    const starts: { kind: string; pid: number }[] = [];
    const ready: number[] = [];
    const stoppedEarly = "An Activity read worker stopped before it loaded the read model.";
    // The pool logs each failed start with its restart delay, then sets its restart timer. The
    // row holds that timer, with the number of starts so far, until it releases it, so no real
    // delay passes and a start that did not wait for its timer shows in the count.
    const { errors, held, restore } = holdRestartTimers(() => starts.length);
    const pool = await startReadPool({
      size: 1,
      spawn(receive, lane) {
        // The store lane's worker loads at once; the plan is for the model lane.
        if (lane === "store") return fixture(receive, lane);
        const kind = starts.length < 2 ? "warm" : (plan.shift() ?? "loads");
        const reader =
          kind === "fails"
            ? exitAtStart()
            : fixture((message) => {
                if (
                  typeof message === "object" &&
                  message !== null &&
                  "type" in message &&
                  message.type === "ready"
                )
                  ready.push(reader.pid);
                receive(message);
              });
        starts.push({ kind, pid: reader.pid });
        return reader;
      },
    });
    const loaded = (index: number) => {
      const start = starts[index];
      return start !== undefined && ready.includes(start.pid);
    };
    const release = async (index: number) => {
      const timer = await until(`restart timer ${index + 1}`, () => held[index]);
      expect(starts).toHaveLength(timer.mark);
      timer.release();
    };
    try {
      // The pool serves once one worker loads; kill a worker only after both have loaded.
      await until("both warm workers to load", () => loaded(0) && loaded(1));
      process.kill(starts[0]?.pid ?? 0, "SIGKILL");
      await release(0);
      await release(1);
      await until("the planned worker to load after two failures", () => loaded(4));
      process.kill(starts[4]?.pid ?? 0, "SIGKILL");
      await release(2);
      await until("the last planned worker to load", () => loaded(6));
      expect(starts.map(({ kind }) => kind)).toEqual([
        "warm",
        "warm",
        "fails",
        "fails",
        "loads",
        "fails",
        "loads",
      ]);
      // Each restart waited for its timer, and the timers double and reset after a load.
      expect(held.map(({ ms, mark }) => [ms, mark])).toEqual([
        [1_000, 3],
        [2_000, 4],
        [1_000, 6],
      ]);
      expect(errors.mock.calls.filter(([message]) => message === stoppedEarly)).toEqual(
        [1_000, 2_000, 1_000].map((restartInMs) => [stoppedEarly, { code: 3, restartInMs }])
      );
    } finally {
      restore();
      await pool.close();
    }
  }
);

processRow(
  "a worker that cannot load the read model at start leaves the others serving, and readiness says warming until its restart loads",
  async () => {
    const directory = temp();
    const release = join(directory, "release");
    const fixture = fixtureReader({ directory });
    // The restart waits for `release`, so the health check reads the warming state however long
    // the first worker takes to load on a busy machine.
    const restart = fixtureReader({ directory, gate: release });
    let spawns = 0;
    const { errors, held, restore } = holdRestartTimers();
    const pool = await startReadPool({
      size: 1,
      spawn(receive, lane) {
        if (lane === "store") return fixture(receive, lane);
        spawns++;
        if (spawns === 2) return fixture(receive);
        if (spawns > 2) return restart(receive);
        return exitAtStart();
      },
    });
    try {
      // The failed start's restart runs at once, not after its delay of 1 s.
      (await until("the failed start's restart timer", () => held[0])).release();
      const handle = createHandler(pool, { health: () => pool.health() });
      for (const _ of [1, 2]) {
        const answer = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
        expect(answer.status).toBe(200);
      }
      await until("the store lane's worker to load", () => {
        const health = pool.health();
        return "readWorkers" in health && health.readWorkers.loaded === 2;
      });
      // Until every model-lane worker has loaded once, the pod is not ready: a killed read would
      // have no spare.
      const warming = await handle(new Request(new URL(apiRoutes.health, "http://localhost")));
      expect([warming.status, warming.headers.get("Retry-After"), await warming.json()]).toEqual([
        503,
        "5",
        {
          state: "warming",
          started: expect.any(String),
          readWorkers: { loaded: 2, expected: 3 },
          detail:
            "2 of 3 read workers have loaded the read model. The service is starting the others.",
        },
      ]);
      await Bun.write(release, "");
      await until("the restarted worker to load", () => pool.health().state === "ready");
      const ready = await handle(new Request(new URL(apiRoutes.health, "http://localhost")));
      expect([ready.status, await ready.json()]).toEqual([
        200,
        { state: "ready", started: expect.any(String) },
      ]);
      expect(errors.mock.calls).toEqual([
        [
          "An Activity read worker stopped before it loaded the read model.",
          { code: 3, restartInMs: 1_000 },
        ],
      ]);
    } finally {
      restore();
      await pool.close();
    }
  }
);

processRow(
  "a request whose worker stops gets 503 with Retry-After, and the next request answers",
  async () => {
    const { pool } = await recordedPool(1, { directory: temp() });
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    try {
      const handle = createHandler(pool);
      const stopped = await handle(new Request("http://localhost/api/fixture/exit", { headers }));
      expect([stopped.status, stopped.headers.get("Retry-After"), await stopped.json()]).toEqual([
        503,
        "1",
        {
          error: {
            code: "unavailable",
            message: "The read worker for this request stopped. Try again in a few seconds.",
          },
        },
      ]);
      const next = await handle(new Request("http://localhost/api/fixture/fast", { headers }));
      expect(next.status).toBe(200);
    } finally {
      errors.mockRestore();
      await pool.close();
    }
  }
);

// The pool kills a worker 100 ms after its read's deadline (killGraceMs in read-pool.ts).
const poolKillGraceMs = 100;

// The queued read leaves the queue when the first read's worker is killed, and must start on the
// spare before its own deadline. Pinned to two CPUs beside other copies of this file and busy
// loops, it started up to 1.58 s after it arrived when its deadline was 6 s; under a 1.6 s
// deadline it was still queued 1.99 s after it arrived in one run. The deadline is twice that.
const queuedDeadlineMs = 4_000;

processRow(
  "a read waits in the queue while every worker is busy, and its deadline and its worker's kill count from its arrival",
  async () => {
    const directory = temp();
    const releaseSlow = join(directory, "release-slow");
    const { pool, spawned, kills, onKill } = await recordedPool(1, {
      directory,
      holdSlow: releaseSlow,
    });
    const started = (route: string) =>
      readdirSync(directory).filter((name) => name.startsWith(`${route}-`));
    const epoch = () => performance.timeOrigin + performance.now();
    const killOf = (pid: number) => {
      const kill = kills.find((one) => one.pid === pid);
      if (!kill) throw new Error(`The pool never killed worker ${pid}.`);
      return kill;
    };
    try {
      const reads = watchReads(spawned);
      // Each read's path as it reaches the pool. A read without a body is in the pool's queue, or
      // sent to a worker, by the time the pool's `run` returns.
      const arrived: string[] = [];
      const noted: RouteRunner = {
        operations: pool.operations,
        run(request, caller, signal) {
          const answer = pool.run(request, caller, signal);
          arrived.push(new URL(request.url).pathname);
          return answer;
        },
      };
      const patient = createHandler(noted, { deadlineMs: patientDeadlineMs });
      const answered: string[] = [];
      const slow = patient(new Request("http://localhost/api/fixture/slow", { headers })).finally(
        () => answered.push("slow")
      );
      await until("the slow read to reach the pool", () =>
        arrived.includes(fixturePoolRoutes.slow)
      );
      const fast = patient(new Request("http://localhost/api/fixture/fast", { headers })).finally(
        () => answered.push("fast")
      );
      await until("the fast read to reach the pool", () =>
        arrived.includes(fixturePoolRoutes.fast)
      );
      // A pool of size 1 runs one read of the read model at a time, and the slow read holds its
      // worker until the row releases it: the fast read waits in the queue beside the idle spare.
      expect([
        reads.sentTo(fixturePoolRoutes.slow).length,
        reads.sentTo(fixturePoolRoutes.fast),
      ]).toEqual([1, []]);
      writeFileSync(releaseSlow, "");
      expect([(await slow).status, (await fast).status, answered]).toEqual([
        200,
        200,
        ["slow", "fast"],
      ]);

      const stuck = (deadlineMs: number) =>
        createHandler(pool, { deadlineMs })(
          new Request("http://localhost/api/fixture/stuck", { headers })
        );
      const first = stuck(1_000);
      const firstPid = await until(
        "the pool to send the first stuck read",
        () => reads.sentTo("/api/fixture/stuck")[0]
      );
      // Two sentinel timers race the pool's own real kill timer for the queued read in this event
      // loop, and the kill must fire before each. Timers of one event loop fire in the order they
      // are due, however late they all run, so these orders hold under any load.
      // - "leave", armed as the pool kills the first stuck read's worker (the queued read leaves
      //   the queue a little after that), is due 10 ms before a kill timer that counted the
      //   deadline and the grace from that kill, so it is due before one counted from the queued
      //   read's leaving too. The pool's timer counts from the read's arrival, so it is due
      //   sooner by the time the read waited in the queue: about 1.1 s, less the time from the
      //   first stuck read's arrival to the second's. The row needs that wait to exceed 10 ms.
      // - "late", armed as the queued read arrives, is due 100 ms after the pool's kill, both
      //   counted from the arrival. A kill that comes later than that, or never, fails.
      const order: string[] = [];
      let armed = false;
      onKill.push((pid) => {
        order.push(`kill-${pid}`);
        if (armed || pid !== firstPid) return;
        armed = true;
        setTimeout(() => order.push("leave"), queuedDeadlineMs + poolKillGraceMs - 10);
      });
      const arrivedFrom = epoch();
      const second = stuck(queuedDeadlineMs);
      const arrivedBy = epoch();
      setTimeout(() => order.push("late"), queuedDeadlineMs + poolKillGraceMs + 100);
      order.push("arrived");
      expect([(await first).status, (await second).status]).toEqual([503, 503]);
      const firstReader = spawned.find(({ pid }) => pid === firstPid);
      if (!firstReader) throw new Error("No warm worker got the first stuck read.");
      const queuedPid = await until(
        "the pool to send the queued stuck read",
        () => reads.sentTo("/api/fixture/stuck")[1]
      );
      const queuedReader = spawned.find(({ pid }) => pid === queuedPid && pid !== firstPid);
      if (!queuedReader) throw new Error("No second warm worker got the queued read.");
      const queuedMarker = `stuck-${queuedReader.pid}`;
      const deadline = await until(
        "the queued read to record its deadline",
        () =>
          started("stuck").includes(queuedMarker) &&
          Number(readFileSync(join(directory, queuedMarker), "utf8"))
      );
      // The deadline counts from the read's arrival: the deadline the worker recorded, against the
      // times just before and just after the read arrived.
      expect(deadline - arrivedFrom).toBeGreaterThanOrEqual(queuedDeadlineMs);
      expect(deadline - arrivedBy).toBeLessThanOrEqual(queuedDeadlineMs);

      // The kill, by the order of events alone: the read arrived before the first read's worker was
      // killed, so it waited in the queue, and the pool killed its worker before both sentinels.
      // The row reads the order only once the kill has come, so a kill that never comes fails on
      // that wait, and a kill that comes after a sentinel fails on the order with the sentinel it
      // missed.
      await until(
        "both sentinels to fire",
        () => order.includes("leave") && order.includes("late")
      );
      await until("the pool to kill the queued read's worker", () =>
        order.includes(`kill-${queuedReader.pid}`)
      );
      const at = (event: string) => order.indexOf(event);
      const queuedKill = at(`kill-${queuedReader.pid}`);
      expect({
        arrivedWhileTheFirstRan: at("arrived") < at(`kill-${firstReader.pid}`),
        killedBeforeLate: queuedKill < at("late"),
        killedBeforeLeave: queuedKill < at("leave"),
      }).toEqual({
        arrivedWhileTheFirstRan: true,
        killedBeforeLate: true,
        killedBeforeLeave: true,
      });
      // The pool sent the queued read only after it killed the first stuck read's worker.
      const killThenSend = [`SIGKILL ${firstPid}`, `/api/fixture/stuck ${queuedReader.pid}`];
      expect(reads.events.filter((event) => killThenSend.includes(event))).toEqual(killThenSend);
      await settled("the queued read's worker to exit", queuedReader.exited);
      expect(queuedReader.signalCode).toBe("SIGKILL");
      // The one other check of the kill compares two recorded times: the pool's kill is not before
      // the deadline the worker recorded.
      const { signal, at: killedAt } = killOf(queuedReader.pid);
      expect([signal, killedAt >= deadline]).toEqual(["SIGKILL", true]);
    } finally {
      await pool.close();
    }
  }
);

processRow(
  "one worker that stops at start does not report a failing start while others load",
  async () => {
    const directory = temp();
    const gate = join(directory, "gate");
    // The other workers load only once the row writes `gate`, after the pool has handled the
    // first worker's stop.
    const fixture = fixtureReader({ directory, gate });
    const controller = new AbortController();
    let spawns = 0;
    const failures: number[] = [];
    const { errors, held, restore } = holdRestartTimers();
    const starting = startReadPool({
      size: 2,
      signal: controller.signal,
      spawn(receive, lane) {
        spawns++;
        return spawns > 1 ? fixture(receive, lane) : exitAtStart();
      },
      onLoadFailure: (count) => failures.push(count),
    });
    starting.catch(() => undefined);
    try {
      // The pool sets the restart timer once it has logged the stop and decided on the report.
      await until("the pool to handle the first worker's stop", () => held[0]);
      writeFileSync(gate, "");
      await settled("the start to go through", starting);
      // The first worker stopped while the others still loaded, and the start went through.
      expect(errors.mock.calls.length).toBeGreaterThan(0);
      expect(failures).toEqual([]);
    } finally {
      controller.abort();
      restore();
      await starting.then((pool) => pool.close()).catch(() => undefined);
    }
  }
);

test("a read worker refuses a lane other than model or store", async () => {
  await expect(
    runService(serviceEntry, [process.execPath, "entry.ts", "--read", "modle"], {})
  ).rejects.toThrow('A read worker\'s lane is "model" or "store", not "modle".');
});

processRow(
  "each lane counts its own failed starts, so store-lane failures do not lengthen the model lane's",
  async () => {
    const controller = new AbortController();
    const failures: number[] = [];
    const { held, restore } = holdRestartTimers();
    // The store lane's worker stops at every start; the model lane's two workers stop once the
    // store lane has failed twice and started a third time.
    const thirdStoreStart = Promise.withResolvers<void>();
    let storeStarts = 0;
    const starting = startReadPool({
      size: 1,
      signal: controller.signal,
      spawn(_receive, lane) {
        if (lane === "model") return exitAtStart(thirdStoreStart.promise);
        if (++storeStarts === 3) thirdStoreStart.resolve();
        return exitAtStart();
      },
      onLoadFailure: (count) => failures.push(count),
    });
    starting.catch(() => undefined);
    try {
      // The store lane's first two restarts run at once; its later ones and the model lane's wait.
      for (const index of [0, 1])
        (await until(`the store lane's restart timer ${index + 1}`, () => held[index])).release();
      await until("both model-lane workers to stop", () => failures.length > 0);
      // Two model-lane starts failed; the store lane's failures are not in that count.
      expect(failures[0]).toBe(2);
    } finally {
      controller.abort();
      restore();
      await starting.then((pool) => pool.close()).catch(() => undefined);
    }
  }
);

processRow(
  "the start waits for a model-lane worker, and reports a failing start when only the model lane cannot load",
  async () => {
    const directory = temp();
    const fixture = fixtureReader({ directory });
    const failures: number[] = [];
    const controller = new AbortController();
    const errors = spyOn(console, "error").mockImplementation(() => undefined);
    let storeReady = false;
    // The store lane loads at once; every model-lane worker stops before it loads.
    const starting = startReadPool({
      size: 1,
      signal: controller.signal,
      spawn: (receive, lane) =>
        lane === "store"
          ? fixture((message) => {
              receive(message);
              if ((message as { type?: string }).type === "ready") storeReady = true;
            }, lane)
          : exitAtStart(),
      onLoadFailure: (count) => failures.push(count),
    });
    try {
      await until(
        "the pool to get the store-lane worker's ready and a failing start",
        () => storeReady && failures.length > 0
      );
      // A store-lane worker cannot read the read model, so the start has not gone through, also
      // after the event loop turns.
      const turn = new Promise((resolve) => setImmediate(() => resolve("waiting")));
      const outcome = starting.then(
        () => "started",
        () => "stopped"
      );
      expect(await Promise.race([outcome, turn])).toBe("waiting");
      controller.abort();
      expect(
        await starting.then(
          () => "started",
          () => "stopped"
        )
      ).toBe("stopped");
    } finally {
      controller.abort();
      errors.mockRestore();
      await starting.then((pool) => pool.close()).catch(() => undefined);
    }
  }
);
