import { errorSchema } from "../shared/contract";
import { apiRoutes } from "../shared/routes";
import { lazyDateTimeFormat } from "./lazy-format";
import { openReadModel, refreshOperations } from "./model";

/** The writer's messages to the service: the stage a refresh starts, and a refresh that failed. */
export type WriterMessage =
  | { kind: "refresh-operation"; operation: string }
  | { kind: "refresh-failed"; reason: string; nextAt: number };

/** The answer of a read worker while no generation exists and no refresh has failed. */
export const firstDataSetWords =
  "Activity is preparing its first data set. This page loads when the data set is ready.";
export const firstDataSetRetrySeconds = 10;

const headers = {
  "Cache-Control": "no-store",
  "Content-Type": "application/json;charset=utf-8",
  "Retry-After": String(firstDataSetRetrySeconds),
  "X-Content-Type-Options": "nosniff",
};

const clock = lazyDateTimeFormat("en-GB", {
  hour: "2-digit",
  minute: "2-digit",
  timeZone: "UTC",
});

/**
 * What the writer has told the service about the first data set: the last known stage of the
 * running refresh, when the writer started, and the last refresh that failed with when the next
 * try runs.
 */
export type FirstGenerationWatch = {
  observe(message: unknown): void;
  /** The warming words while the first data set builds and no refresh has failed. */
  building(): { progress: number; detail: string };
  /** The words for a failed first data set; `recorded` is the read model's recorded failure. */
  failed(recorded: string): string;
};

export function firstGenerationWatch(now: () => number = Date.now): FirstGenerationWatch {
  let startedAt: number | null = null;
  let operation: string | null = null;
  let failure: { reason: string; nextAt: number } | null = null;
  // Set by the first stage after a failure: the next try is running.
  let retrying = false;
  // The furthest stage of the running try. A refresh can read coverage early or late and read
  // recovery proofs twice, so the step a reader sees never goes back within one try.
  let furthest = -1;
  const step = () =>
    operation === null ? null : `${furthest + 1} of ${refreshOperations.length}: ${operation}`;
  return {
    /** Takes the writer's messages; anything else, and a stage it does not know, is ignored. */
    observe(message: unknown) {
      const value = message as Partial<WriterMessage & { reason: unknown; nextAt: unknown }> | null;
      if (
        value?.kind === "refresh-operation" &&
        typeof value.operation === "string" &&
        refreshOperations.includes(value.operation)
      ) {
        startedAt ??= now();
        const index = refreshOperations.indexOf(value.operation);
        furthest = index === 0 ? 0 : Math.max(furthest, index);
        operation = value.operation;
        if (failure) retrying = true;
      } else if (
        value?.kind === "refresh-failed" &&
        typeof value.reason === "string" &&
        typeof value.nextAt === "number" &&
        Number.isFinite(value.nextAt)
      ) {
        failure = { reason: value.reason, nextAt: value.nextAt };
        retrying = false;
      }
    },
    building() {
      const known = step();
      if (known === null || startedAt === null) return { progress: 0, detail: firstDataSetWords };
      const minutes = Math.floor((now() - startedAt) / 60_000);
      return {
        progress: Math.floor((Math.max(0, furthest) / refreshOperations.length) * 100) / 100,
        detail: `Activity is preparing its first data set. Step ${known}. It started ${minutes} ${minutes === 1 ? "minute" : "minutes"} ago. This page loads when the data set is ready.`,
      };
    },
    failed(recorded: string) {
      const reason = failure?.reason ?? recorded;
      const next = retrying
        ? ` A new try is running: step ${step()}.`
        : failure
          ? ` The next try starts at ${clock.format(failure.nextAt)} UTC.`
          : "";
      return `Activity could not prepare its first data set. ${reason}${next}`;
    },
  };
}

/** Whether the read model has published a generation, and its recorded refresh failure. */
export type FirstGenerationState = { published: boolean; failure: string | null };

/** Reads only the generation row: no activity points are loaded. `failure` is the recorded reason
 * as the writer wrote it, not the fixed words a receipt shows. */
export function readFirstGeneration(path: string): FirstGenerationState {
  const model = openReadModel(path, { preload: false });
  try {
    const recorded = model.db
      .query<{ reason: string | null }, []>("SELECT refresh_error AS reason FROM generation")
      .get();
    return { published: model.current() !== null, failure: recorded?.reason ?? null };
  } finally {
    model.close();
  }
}

/**
 * Answers for the service until its first generation serves. The handler answers first, so
 * identity refusals and every other answer come from it unchanged. Only a ready `/healthz`
 * answer and a data answer that no generation exists (503 "model_building" or
 * "model_unavailable") make the gate read the read model's state with `check`:
 * - while the first data set builds, they say "warming" with the writer's last known stage, so no
 *   probe sends traffic and the page shows the words while it waits;
 * - once a refresh failed, `/healthz` says "unavailable" and a data read 503 "model_unavailable",
 *   both with the reason and when the next try runs;
 * - once a generation is published, the handler's answer passes, and the gate never checks again.
 * If `check` fails, the handler's answer stands.
 */
export function firstGenerationGate(
  handler: (request: Request) => Response | Promise<Response>,
  watch: FirstGenerationWatch,
  check: () => FirstGenerationState
) {
  let served = false;
  return async (request: Request): Promise<Response> => {
    const response = await handler(request);
    if (served) return response;
    const health = new URL(request.url).pathname === apiRoutes.health;
    // Only a 200 health answer or a 503 data answer can say ready or no generation.
    if (response.status !== (health ? 200 : 503)) return response;
    const body = (await response
      .clone()
      .json()
      .catch(() => null)) as unknown;
    if (health) {
      if ((body as { state?: unknown } | null)?.state !== "ready") return response;
    } else {
      const answer = errorSchema.safeParse(body);
      const code = answer.success ? answer.data.error.code : undefined;
      if (code !== "model_building" && code !== "model_unavailable") return response;
    }
    let state: FirstGenerationState;
    try {
      state = check();
    } catch (cause) {
      console.warn("Activity could not read whether its first generation is published.", cause);
      return response;
    }
    if (state.published) {
      served = true;
      return response;
    }
    const { started } = (body ?? {}) as { started?: string };
    if (state.failure !== null) {
      const detail = watch.failed(state.failure);
      const failed = health
        ? { state: "unavailable", detail, started }
        : errorSchema.parse({ error: { code: "model_unavailable", message: detail } });
      return new Response(JSON.stringify(failed), { status: 503, headers });
    }
    const building = watch.building();
    const warming = health
      ? { state: "warming", ...building, started }
      : errorSchema.parse({ error: { code: "warming", message: building.detail } });
    return new Response(JSON.stringify(warming), { status: 503, headers });
  };
}
