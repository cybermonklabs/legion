import {
  abortedResult,
  errorResult,
  type Health,
  laneFailingResult,
  type OverdueReason,
  type Route,
  type RouteOperation,
  type RouteResult,
  type RouteRunner,
  requestDeadline,
  routeRunner,
  withRequestDeadline,
  workerStoppedResult,
} from "./http";

type ReadRequest = {
  type: "request";
  id: number;
  method: string;
  url: string;
  headers: [string, string][];
  body: Uint8Array<ArrayBuffer> | null;
  caller: string;
  deadline: number;
};
type ToReader = ReadRequest | { type: "cancel"; id: number };
type FromReader =
  | { type: "ready"; operations: readonly RouteOperation[] }
  | { type: "result"; id: number; result: RouteResult };

/**
 * A worker's lane: a `model` worker holds one read of the read model at a time and keeps the
 * packed activity points; a `store` worker holds reads of routes that wait on the transcript
 * store, several at a time, and keeps no points.
 */
export type ReadLane = "model" | "store";

/** A read worker process with an IPC channel that uses structured clone serialization. */
export interface ReadProcess {
  readonly pid: number;
  readonly exited: Promise<number>;
  send(message: ToReader): void;
  kill(signal: NodeJS.Signals): void;
}
export type ReadPoolOptions = {
  /** How many reads of the read model run at the same time. */
  size: number;
  spawn(receive: (message: unknown) => void, lane: ReadLane): ReadProcess;
  /** Stops the workers and rejects the start while no model-lane worker has loaded the read model. */
  signal?: AbortSignal;
  /**
   * Called each time a model-lane worker stops before it loaded the read model while no other
   * model-lane worker is still loading, with the lane's count in a row.
   */
  onLoadFailure?(failures: number): void;
};
export interface ReadPool extends RouteRunner {
  /**
   * Unavailable while no worker has loaded the read model, or while a lane fails (no loaded
   * worker, its last start failed, none of its workers starting); warming until every model-lane
   * worker and one store-lane worker have loaded; then ready while every worker has, and degraded
   * while some have not.
   */
  health(): Health;
  /** A worker serves the request's route and it reads the read model, not the transcript store. */
  readsModel(request: Request): boolean;
  /**
   * Why the request passed its deadline, if it waited in the queue the whole time: `warming`
   * while a worker of its lane was starting that could take it once loaded, `unavailable` while
   * its lane failed, else `busy`. Undefined when a worker ran it, so the caller decides (the read
   * itself was slow). A request of a failing lane answers 503 `unavailable` at once instead of
   * waiting.
   */
  overdue(request: Request): OverdueReason | undefined;
  close(): Promise<void>;
}

type Job = {
  message: ReadRequest;
  finish(result: RouteResult): void;
  lane: ReadLane;
  reader?: Reader;
  kill?: Timer;
};
type Reader = {
  process: ReadProcess;
  lane: ReadLane;
  ready: boolean;
  stopping: boolean;
  /** One read of the read model, or up to `storeJobsPerWorker` reads that wait on the store. */
  jobs: Set<Job>;
};

// A read that waits on the store leaves its worker's event loop free, so one worker holds several.
const storeJobsPerWorker = 8;

const firstRestartMs = 1_000;
const longestRestartMs = 30_000;

/** The wait before the next start after `failures` workers in a row stopped before they loaded,
 * so a database that cannot open logs a few lines a minute, not one a second. */
export function restartDelayMs(failures: number): number {
  return Math.min(firstRestartMs * 2 ** (failures - 1), longestRestartMs);
}

// A worker aborts its own request at the deadline and answers within this time unless a
// synchronous read blocks it.
const killGraceMs = 100;

/**
 * Starts the read workers and resolves when the first model-lane worker has loaded the read model:
 * a store-lane worker loads no activity points, so it cannot serve a read of the read model.
 * The model lane has `size + 1` workers and runs at most `size` reads at once, so a loaded worker
 * is idle when another is killed. The store lane has `max(1, size - 1)` workers, each holding up
 * to eight reads that wait on the transcript store, so a slow store never takes a worker from
 * reads of the read model, and two transcript pages do not wait for each other.
 * A worker that stops is started again in its lane, after a doubling delay if it never loaded, and
 * the others keep serving: one worker that cannot open the read model never stops the service.
 * Each lane counts its own failed starts.
 */
export async function startReadPool({
  size,
  spawn,
  signal,
  onLoadFailure,
}: ReadPoolOptions): Promise<ReadPool> {
  const readers = new Set<Reader>();
  const queue: Job[] = [];
  const respawns = new Set<Timer>();
  const started = Promise.withResolvers<void>();
  const lanes: Record<ReadLane, number> = { model: size + 1, store: Math.max(1, size - 1) };
  let closing = false;
  let operations: readonly RouteOperation[] = [];
  let storeRoutes = new Set<string>();
  let modelRoutes = new Set<string>();
  const routeKey = (method: string, path: string) => `${method} ${path}`;
  const requestKey = (request: Request) => routeKey(request.method, new URL(request.url).pathname);
  let nextId = 0;
  // Per lane, workers in a row that stopped before they loaded the read model.
  const failures: Record<ReadLane, number> = { model: 0, store: 0 };
  // Every model-lane worker and a store-lane worker have loaded at the same time once. Only a
  // worker's `ready` can make it true.
  let fullyStarted = false;
  // The reason of each request that passed its deadline in the queue.
  const waited = new WeakMap<Request, OverdueReason>();

  function loadedIn(lane: ReadLane) {
    return [...readers].filter((one) => one.lane === lane && one.ready && !one.stopping).length;
  }

  // A worker of the lane has started and not yet loaded the read model. A worker that waits for
  // its delayed restart has not started.
  function starting(lane: ReadLane) {
    return [...readers].some((one) => one.lane === lane && !one.ready && !one.stopping);
  }

  // The lane has no loaded worker, its last start failed, and no worker of it is starting: its
  // reads cannot be served soon. While a worker of the lane starts, its reads wait for it, as the
  // start's failure report does.
  function failing(lane: ReadLane) {
    return loadedIn(lane) === 0 && failures[lane] > 0 && !starting(lane);
  }

  // Why a request of `lane` that is still in the queue at its deadline did not run: `warming`
  // only while a worker of its lane starts that could take it once loaded (a model-lane worker
  // adds room only while fewer than `size` are loaded, as at most `size` reads run at once; a
  // store-lane worker always adds room), `unavailable` while the lane fails, else `busy`.
  function queueReason(lane: ReadLane): OverdueReason {
    if (failing(lane)) return "unavailable";
    const addsRoom = lane === "store" || loadedIn(lane) < size;
    return starting(lane) && addsRoom ? "warming" : "busy";
  }

  function launch(lane: ReadLane) {
    const reader: Reader = {
      process: spawn((message) => receive(reader, message as FromReader), lane),
      lane,
      ready: false,
      stopping: false,
      jobs: new Set(),
    };
    readers.add(reader);
    void reader.process.exited.then((code) => exited(reader, code));
  }

  function receive(reader: Reader, message: FromReader) {
    if (message.type === "ready") {
      if (reader.ready) return;
      reader.ready = true;
      failures[reader.lane] = 0;
      fullyStarted ||= loadedIn("model") >= lanes.model && loadedIn("store") >= 1;
      operations = message.operations;
      storeRoutes = new Set(
        operations
          .filter(({ readsStore }) => readsStore)
          .map(({ method, path }) => routeKey(method, path))
      );
      modelRoutes = new Set(
        operations
          .filter(({ readsStore }) => !readsStore)
          .map(({ method, path }) => routeKey(method, path))
      );
      if (reader.lane === "model") started.resolve();
      dispatch();
      return;
    }
    const job = [...reader.jobs].find(({ message: { id } }) => id === message.id);
    if (!job) return;
    clearTimeout(job.kill);
    reader.jobs.delete(job);
    job.finish(message.result);
    dispatch();
  }

  // The worker that takes `job` now, if one may.
  function workerFor(job: Job, serving: readonly Reader[]): Reader | undefined {
    const lane = serving.filter((one) => one.lane === job.lane);
    if (job.lane === "store") {
      // Fill a worker that already holds store reads before the next one.
      return (
        lane.find(({ jobs }) => jobs.size > 0 && jobs.size < storeJobsPerWorker) ??
        lane.find(({ jobs }) => jobs.size === 0)
      );
    }
    if (lane.filter(({ jobs }) => jobs.size > 0).length >= size) return undefined;
    return lane.find(({ jobs }) => jobs.size === 0);
  }

  function dispatch() {
    const serving = [...readers].filter(({ ready, stopping }) => ready && !stopping);
    // Oldest first; a job that cannot start now does not hold back a later one of the other lane.
    for (const job of [...queue]) {
      const reader = workerFor(job, serving);
      if (!reader) continue;
      queue.splice(queue.indexOf(job), 1);
      reader.jobs.add(job);
      job.reader = reader;
      job.kill = setTimeout(
        () => retire(reader),
        Math.max(0, job.message.deadline + killGraceMs - performance.timeOrigin - performance.now())
      );
      try {
        reader.process.send(job.message);
      } catch {
        retire(reader);
        return;
      }
    }
  }

  // SIGKILL also stops a synchronous SQLite statement, which no message can interrupt.
  function retire(reader: Reader) {
    if (reader.stopping) return;
    reader.stopping = true;
    reader.process.kill("SIGKILL");
    if (!closing) launch(reader.lane);
    dispatch();
  }

  function exited(reader: Reader, code: number) {
    readers.delete(reader);
    for (const job of reader.jobs) {
      clearTimeout(job.kill);
      job.finish(workerStoppedResult());
    }
    reader.jobs.clear();
    if (!reader.stopping && !closing) {
      if (reader.ready) {
        console.error("An Activity read worker stopped.", code);
        launch(reader.lane);
      } else {
        const restartInMs = restartDelayMs(++failures[reader.lane]);
        // The start is failing only when no other model-lane worker is still loading.
        if (
          reader.lane === "model" &&
          ![...readers].some(({ lane, stopping }) => lane === "model" && !stopping)
        )
          onLoadFailure?.(failures.model);
        console.error("An Activity read worker stopped before it loaded the read model.", {
          code,
          restartInMs,
        });
        const respawn = setTimeout(() => {
          respawns.delete(respawn);
          launch(reader.lane);
        }, restartInMs);
        respawns.add(respawn);
        // The lane now fails: the requests waiting for it answer now, not at their deadline.
        if (failing(reader.lane))
          for (const job of queue.filter(({ lane }) => lane === reader.lane)) {
            queue.splice(queue.indexOf(job), 1);
            job.finish(laneFailingResult());
          }
      }
    }
    dispatch();
  }

  function health(): Health {
    const expected = lanes.model + lanes.store;
    const loaded = loadedIn("model") + loadedIn("store");
    if (loaded >= expected) return { state: "ready" };
    const readWorkers = { loaded, expected };
    if (loaded === 0)
      return {
        state: "unavailable",
        readWorkers,
        detail: "No read worker has loaded the read model. The service is starting them again.",
      };
    const down = (["model", "store"] as const).filter(failing);
    if (down.length > 0)
      return {
        state: "unavailable",
        readWorkers,
        detail: `No ${down.join(" or ")}-lane read worker has loaded the read model, and the last start failed. The service is starting them again.`,
      };
    // Until the spare has loaded, a killed read would leave the next one waiting, so the pod is
    // not ready yet.
    if (!fullyStarted)
      return {
        state: "warming",
        readWorkers,
        detail: `${loaded} of ${expected} read workers have loaded the read model. The service is starting the others.`,
      };
    return {
      state: "degraded",
      readWorkers,
      detail: `${loaded} of ${expected} read workers have loaded the read model. The service is starting the others again.`,
    };
  }

  async function close() {
    closing = true;
    for (const timer of respawns) clearTimeout(timer);
    for (const job of queue.splice(0)) {
      job.finish(errorResult(503, "stopping", "The activity service is stopping."));
    }
    const exits = [...readers].map(({ process }) => {
      process.kill("SIGKILL");
      return process.exited;
    });
    await Promise.all(exits);
  }

  const stopStart = () => started.reject(new Error("The read pool stopped before it started."));
  signal?.addEventListener("abort", stopStart, { once: true });
  for (const lane of ["model", "store"] as const)
    for (let index = 0; index < lanes[lane]; index++) launch(lane);
  try {
    if (signal?.aborted) stopStart();
    await started.promise;
  } catch (cause) {
    await close();
    throw cause;
  } finally {
    signal?.removeEventListener("abort", stopStart);
  }

  return {
    operations,
    health,
    readsModel: (request) => modelRoutes.has(requestKey(request)),
    overdue: (request) => waited.get(request),
    close,
    async run(request, caller, signal) {
      const deadline = requestDeadline(signal);
      if (deadline === undefined) throw new Error("A pooled read needs a request deadline.");
      if (signal.aborted) return abortedResult(signal);
      const outcome = Promise.withResolvers<RouteResult>();
      let job: Job | undefined;
      const abort = () => {
        outcome.resolve(abortedResult(signal));
        const queued = job ? queue.indexOf(job) : -1;
        if (queued >= 0) queue.splice(queued, 1);
        // A request that never reached a worker passed its deadline in the queue: say why.
        if (job && queued >= 0) waited.set(request, queueReason(job.lane));
        const reader = job?.reader;
        if (job && reader?.jobs.has(job) && !reader.stopping) {
          try {
            reader.process.send({ type: "cancel", id: job.message.id });
          } catch {
            retire(reader);
          }
        }
      };
      signal.addEventListener("abort", abort, { once: true });
      try {
        const body = request.body
          ? await Promise.race([request.bytes(), outcome.promise.then(() => null)])
          : null;
        if (signal.aborted) return await outcome.promise;
        const lane: ReadLane = storeRoutes.has(requestKey(request)) ? "store" : "model";
        // A lane whose last start failed and that has no loaded worker will not serve this
        // request before its deadline, so it answers now instead of after a full wait.
        if (failing(lane)) return laneFailingResult();
        job = {
          message: {
            type: "request",
            id: nextId++,
            method: request.method,
            url: request.url,
            headers: [...request.headers],
            body,
            caller,
            deadline,
          },
          finish: outcome.resolve,
          lane,
        };
        queue.push(job);
        dispatch();
        return await outcome.promise;
      } catch (cause) {
        if (signal.aborted) return abortedResult(signal);
        console.error(
          "Activity request failed",
          new URL(request.url).pathname,
          cause instanceof Error ? cause.name : "unknown error"
        );
        return errorResult(500, "internal_error", "The service could not complete the request.");
      } finally {
        signal.removeEventListener("abort", abort);
      }
    },
  };
}

/** Serves pooled reads in a worker process until the pool closes the IPC channel. */
export function serveReads(routes: readonly Route[]): void {
  const send = process.send?.bind(process);
  if (!send) throw new Error("Start the Activity read worker from the read pool.");
  const runner = routeRunner(routes);
  const cancels = new Map<number, AbortController>();
  process.on("message", async (received: unknown) => {
    const message = received as ToReader;
    if (message.type === "cancel") {
      cancels.get(message.id)?.abort();
      return;
    }
    const cancel = new AbortController();
    cancels.set(message.id, cancel);
    using deadline = withRequestDeadline(message.deadline, cancel.signal);
    try {
      const request = new Request(message.url, {
        method: message.method,
        headers: message.headers,
        body: message.body,
        signal: cancel.signal,
      });
      const result = await runner.run(request, message.caller, deadline.signal);
      send({ type: "result", id: message.id, result } satisfies FromReader);
    } finally {
      cancels.delete(message.id);
    }
  });
  // The pool owns this process: it exits when the pool kills it or the IPC channel closes,
  // not when a terminal or service manager signals the whole process group.
  process.on("SIGINT", () => undefined);
  process.on("SIGTERM", () => undefined);
  process.on("disconnect", () => process.exit(0));
  send({ type: "ready", operations: runner.operations } satisfies FromReader);
}
