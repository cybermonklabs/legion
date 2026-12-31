import { readdirSync } from "node:fs";
import { setPriority } from "node:os";
import { setTimeout as delay } from "node:timers/promises";
import type { AnswerCache } from "../../answer-cache";
import { routeRunner } from "../../http";
import type { ReadModel } from "../../model";
import { commitStamp } from "../../model/commit-stamp";
import type { StoreReader } from "../../sources/store";
import { routes } from "./v2";

/**
 * How long the warm process lets one comparison run. It has no request deadline: a cold
 * comparison can take longer than a request's 4 s, which is what the warm answer saves.
 */
export const warmDeadlineMs = 300_000;

// Between looks at the wanted queries and the read model's stamp while there is nothing to warm.
const idleMs = 1_000;

/**
 * One warm step: runs the comparison route for the newest wanted query (`AnswerCache.wanted`)
 * that has no answer kept at the read model's current commit stamp, and resolves true; or
 * resolves false when no query needs it. The route keeps the answer as a worker's request would.
 * A query whose answer the cache does not keep, such as a refusal or an answer whose store check
 * failed, is not tried again before the stamp moves.
 */
export function comparisonWarmer({
  model,
  store,
  answers,
}: {
  model: ReadModel;
  store: StoreReader;
  answers: AnswerCache;
}) {
  // The warm process's own requests are not a client's, so they keep no query wanted.
  const runner = routeRunner(routes({ model, store, answers: { ...answers, want() {} } }));
  const tried = new Map<string, string>();
  return async (signal: AbortSignal): Promise<boolean> => {
    const stamp = commitStamp(model.db);
    if (stamp === null) return false;
    const wanted = answers.wanted();
    const current = new Set(wanted.map(({ request }) => request));
    for (const request of tried.keys()) if (!current.has(request)) tried.delete(request);
    const next = wanted.find(
      ({ request }) => tried.get(request) !== stamp && !answers.has(request, stamp)
    );
    if (next === undefined) return false;
    tried.set(next.request, stamp);
    await runner.run(
      new Request(new URL(next.url, "http://activity.warm")),
      "answer-cache-warm",
      AbortSignal.any([signal, AbortSignal.timeout(warmDeadlineMs)])
    );
    return true;
  };
}

/** Lowers one thread's CPU priority; `nice` throws when Linux refuses it. */
export type PrioritySteps = {
  /** The IDs of this process's threads. */
  threads(): number[];
  /** Gives the thread nice 19. */
  nice(thread: number): void;
};

// Linux's error number for a thread that has ended.
const noSuchThread = 3;

/** The steps on Linux: the threads in `/proc/self/task`, and `setpriority` for each. */
export const linuxPrioritySteps: PrioritySteps = {
  threads: () => readdirSync("/proc/self/task").map(Number),
  nice(thread) {
    try {
      setPriority(thread, 19);
    } catch (cause) {
      // Node's system error holds the negated error number.
      if (!(cause instanceof Error && "errno" in cause && cause.errno === -noSuchThread))
        throw cause;
    }
  },
};

/**
 * Gives every thread of this process nice 19, Linux's lowest CPU priority. Linux keeps the nice
 * value per thread, and the runtime starts its helper threads, such as its JIT compiler's, its
 * collector's and its pool's, before this runs, so each thread is set; a thread started later takes
 * the value of the thread that starts it. A thread that Linux refuses keeps its priority, and one
 * warning says so. Returns whether every thread took nice 19.
 */
export function lowerCpuPriority(steps: PrioritySteps = linuxPrioritySteps): boolean {
  let refused: unknown;
  for (const thread of steps.threads()) {
    try {
      steps.nice(thread);
    } catch (cause) {
      refused ??= cause;
    }
  }
  if (refused === undefined) return true;
  console.warn(
    "The Activity warm process could not lower the CPU priority of each of its threads.",
    refused instanceof Error ? refused.message : "unknown error"
  );
  return false;
}

/**
 * Warms the wanted comparisons, one at a time, until `signal` aborts. The process first takes the
 * lowest CPU priority (`lowerCpuPriority`): the request workers must keep the CPU while it computes.
 */
export async function warmComparisons(
  deps: Parameters<typeof comparisonWarmer>[0],
  signal: AbortSignal
): Promise<void> {
  lowerCpuPriority();
  const warmOne = comparisonWarmer(deps);
  while (!signal.aborted) {
    if (await warmOne(signal)) continue;
    await delay(idleMs, undefined, { signal }).catch(() => undefined);
  }
}
