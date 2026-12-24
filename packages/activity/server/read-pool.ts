import {
  abortedResult,
  errorResult,
  type Health,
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
// "preload": the worker asks to load a new generation's packed points; the pool answers
// "preload" when no request is waiting on that worker, and the worker says "preloaded" when done.
type ToReader = ReadRequest | { type: "cancel"; id: number } | { type: "preload" };
type FromReader =
  | { type: "ready"; operations: readonly RouteOperation[] }
  | { type: "result"; id: number; result: RouteResult }
  | { type: "preload" }
  | { type: "preloaded" };

/** A read worker process with an IPC channel that uses structured clone serialization. */
export interface ReadProcess {
  readonly pid: number;
  readonly exited: Promise<number>;
  send(message: ToReader): void;
  kill(signal: NodeJS.Signals): void;
}
export type ReadPoolOptions = {
  /** How many reads run at the same time. */
  size: number;
  spawn(receive: (message: unknown) => void): ReadProcess;
  /** Stops the workers and rejects the start while no worker has loaded the read model. */
  signal?: AbortSignal;
  /** Called each time a worker stops before it loaded the read model, with the count in a row. */
  onLoadFailure?(failures: number): void;
};
export interface ReadPool extends RouteRunner {
  /** Ready while every worker has loaded the read model; degraded while some have not. */
  health(): Health;
  /** A worker serves the request's route and it reads the read model, not the transcript store. */
  readsModel(request: Request): boolean;
  close(): Promise<void>;
}

type Job = {
  message: ReadRequest;
  finish(result: RouteResult): void;
  /** The route waits on the transcript store (`Route.readsStore`). */
  readsStore: boolean;
  reader?: Reader;
  kill?: Timer;
};
type Reader = {
  process: ReadProcess;
  ready: boolean;
  stopping: boolean;
  /** One read of the read model, or up to `storeJobsPerWorker` reads that wait on the store. */
  jobs: Set<Job>;
  /** The worker loads a new generation's points between requests and takes none meanwhile. */
  preloading?: boolean;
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
 * Starts `size + 1` read workers and resolves when the first one has loaded the read model.
 * At most `size` workers hold requests, so a loaded worker is idle when another is killed.
 * A worker holds one read of the read model, or several reads that wait on the transcript store;
 * at most `size - 1` workers (at least one) hold store reads, so with two or more workers a slow
 * store leaves a worker for reads of the read model.
 * A worker that stops is started again, after a doubling delay if it never loaded, and the
 * others keep serving: one worker that cannot open the read model never stops the service.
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
  const storeLimit = Math.max(1, size - 1);
  let closing = false;
  let operations: readonly RouteOperation[] = [];
  let storeRoutes = new Set<string>();
  let modelRoutes = new Set<string>();
  const routeKey = (method: string, path: string) => `${method} ${path}`;
  const requestKey = (request: Request) => routeKey(request.method, new URL(request.url).pathname);
  let nextId = 0;
  // Workers in a row that stopped before they loaded the read model.
  let loadFailures = 0;

  function launch() {
    const reader: Reader = {
      process: spawn((message) => receive(reader, message as FromReader)),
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
      loadFailures = 0;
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
      started.resolve();
      dispatch();
      return;
    }
    if (message.type === "preload") {
      // One idle worker at a time, and only while another loaded worker can take requests, so no
      // request waits for a load.
      if (!reader.ready || reader.stopping || reader.jobs.size > 0 || reader.preloading) return;
      const others = [...readers].filter((other) => other !== reader && !other.stopping);
      if (others.some(({ preloading }) => preloading)) return;
      if (!others.some(({ ready }) => ready)) return;
      reader.preloading = true;
      try {
        reader.process.send({ type: "preload" } satisfies ToReader);
      } catch {
        reader.preloading = false;
      }
      return;
    }
    if (message.type === "preloaded") {
      reader.preloading = false;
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

  function holdsStore(reader: Reader) {
    return [...reader.jobs].some(({ readsStore }) => readsStore);
  }

  function dispatch() {
    const serving = [...readers].filter(
      ({ ready, stopping, preloading }) => ready && !stopping && !preloading
    );
    // Oldest first; a job that cannot start now does not hold back a later one of the other kind.
    for (const job of [...queue]) {
      // A worker that holds only store reads does not count: its event loop is free, and a read
      // of the read model must not wait for a store read.
      const busy = serving.filter((one) => one.jobs.size > 0 && !holdsStore(one)).length;
      const idle = busy < size ? serving.find(({ jobs }) => jobs.size === 0) : undefined;
      let reader: Reader | undefined;
      if (job.readsStore) {
        reader =
          serving.find((one) => holdsStore(one) && one.jobs.size < storeJobsPerWorker) ??
          (serving.filter(holdsStore).length < storeLimit ? idle : undefined);
      } else {
        reader = idle;
      }
      if (!reader) continue;
      queue.splice(queue.indexOf(job), 1);
      reader.jobs.add(job);
      job.reader = reader;
      const target = reader;
      job.kill = setTimeout(
        () => retire(target),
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
    if (!closing) launch();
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
        launch();
      } else {
        const restartInMs = restartDelayMs(++loadFailures);
        // The start is failing only when no other worker is still loading.
        if (![...readers].some(({ stopping }) => !stopping)) onLoadFailure?.(loadFailures);
        console.error("An Activity read worker stopped before it loaded the read model.", {
          code,
          restartInMs,
        });
        const respawn = setTimeout(() => {
          respawns.delete(respawn);
          launch();
        }, restartInMs);
        respawns.add(respawn);
      }
    }
    dispatch();
  }

  function health(): Health {
    const expected = size + 1;
    const loaded = [...readers].filter(({ ready, stopping }) => ready && !stopping).length;
    if (loaded >= expected) return { state: "ready" };
    const readWorkers = { loaded, expected };
    return loaded === 0
      ? {
          state: "unavailable",
          readWorkers,
          detail: "No read worker has loaded the read model. The service is starting them again.",
        }
      : {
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
  for (let index = 0; index <= size; index++) launch();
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
          readsStore: storeRoutes.has(requestKey(request)),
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

/**
 * A worker's packed activity points: `behind` says a newer generation's points are not loaded
 * yet, and `load` loads them. A worker loads them between requests, when the pool gives it a turn,
 * so no request waits for the load.
 */
export type PointsPreload = { behind(): boolean; load(): void };

// How often an idle worker checks for a newer generation's points.
const preloadCheckMs = 1_000;

/** Serves pooled reads in a worker process until the pool closes the IPC channel. */
export function serveReads(routes: readonly Route[], preload?: PointsPreload): void {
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
    if (message.type === "preload") {
      try {
        preload?.load();
      } finally {
        send({ type: "preloaded" } satisfies FromReader);
      }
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
  if (preload) {
    const check = setInterval(() => {
      if (cancels.size === 0 && preload.behind()) send({ type: "preload" } satisfies FromReader);
    }, preloadCheckMs);
    check.unref();
  }
}
