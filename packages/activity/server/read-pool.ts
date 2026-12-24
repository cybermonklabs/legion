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
type ToReader = ReadRequest | { type: "cancel"; id: number };
type FromReader =
  | { type: "ready"; operations: readonly RouteOperation[] }
  | { type: "result"; id: number; result: RouteResult };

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
};
export interface ReadPool extends RouteRunner {
  /** Ready while every worker has loaded the read model; degraded while some have not. */
  health(): Health;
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
type Reader = { process: ReadProcess; ready: boolean; stopping: boolean; job?: Job };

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
 * At most `size` workers hold a request, so a loaded worker is idle when another is killed.
 * At most `size - 1` of them (at least one) hold a request that waits on the transcript store, so
 * with two or more workers a slow store leaves a worker for reads of the read model.
 * A worker that stops is started again, after a doubling delay if it never loaded, and the
 * others keep serving: one worker that cannot open the read model never stops the service.
 */
export async function startReadPool({ size, spawn, signal }: ReadPoolOptions): Promise<ReadPool> {
  const readers = new Set<Reader>();
  const queue: Job[] = [];
  const respawns = new Set<Timer>();
  const started = Promise.withResolvers<void>();
  const storeLimit = Math.max(1, size - 1);
  let closing = false;
  let operations: readonly RouteOperation[] = [];
  let storeRoutes = new Set<string>();
  let nextId = 0;
  // Workers in a row that stopped before they loaded the read model.
  let loadFailures = 0;

  function launch() {
    const reader: Reader = {
      process: spawn((message) => receive(reader, message as FromReader)),
      ready: false,
      stopping: false,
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
          .map(({ method, path }) => `${method} ${path}`)
      );
      started.resolve();
      dispatch();
      return;
    }
    const job = reader.job;
    if (job?.message.id !== message.id) return;
    clearTimeout(job.kill);
    reader.job = undefined;
    job.finish(message.result);
    dispatch();
  }

  function dispatch() {
    const serving = [...readers].filter(({ stopping }) => !stopping);
    let busy = serving.filter(({ job }) => job).length;
    let storeBusy = serving.filter(({ job }) => job?.readsStore).length;
    for (const reader of serving) {
      if (busy >= size || queue.length === 0) return;
      if (!reader.ready || reader.job) continue;
      // The oldest job that may start: a store job waits while the store limit is reached.
      const index = queue.findIndex((job) => !job.readsStore || storeBusy < storeLimit);
      if (index < 0) return;
      const [job] = queue.splice(index, 1) as [Job];
      reader.job = job;
      job.reader = reader;
      busy++;
      if (job.readsStore) storeBusy++;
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
    if (!closing) launch();
    dispatch();
  }

  function exited(reader: Reader, code: number) {
    readers.delete(reader);
    if (reader.job) {
      clearTimeout(reader.job.kill);
      reader.job.finish(workerStoppedResult());
    }
    if (!reader.stopping && !closing) {
      if (reader.ready) {
        console.error("An Activity read worker stopped.", code);
        launch();
      } else {
        const restartInMs = restartDelayMs(++loadFailures);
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
        if (job && reader?.job === job && !reader.stopping) {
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
          readsStore: storeRoutes.has(`${request.method} ${new URL(request.url).pathname}`),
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
