import { errorSchema } from "../shared/contract";
import { healthPath } from "./http";
import { refreshOperations } from "./model";

/** The writer's message when it starts a refresh stage. */
export type RefreshOperationMessage = { kind: "refresh-operation"; operation: string };

const retrySeconds = 10;
const headers = {
  "Cache-Control": "no-store",
  "Content-Type": "application/json;charset=utf-8",
  "Retry-After": String(retrySeconds),
  "X-Content-Type-Options": "nosniff",
};

/**
 * Whether the read model has published a generation yet, and if not, how far the first build is.
 * `published` reads the read model; once it reports a generation the watch never asks again,
 * because a published generation is never removed.
 */
export type FirstGenerationWatch = {
  observe(message: unknown): void;
  warming(): { progress: number; detail: string } | null;
};

export function firstGenerationWatch(
  published: () => boolean,
  now: () => number = Date.now
): FirstGenerationWatch {
  const startedAt = now();
  let operation: string | null = null;
  let served = false;
  return {
    /** Takes the writer's messages; anything else is ignored. */
    observe(message: unknown) {
      const value = message as Partial<RefreshOperationMessage> | null;
      if (value?.kind === "refresh-operation" && typeof value.operation === "string")
        operation = value.operation;
    },
    /** Null once a generation serves; until then the warming state with its stage. */
    warming(): { progress: number; detail: string } | null {
      if (served) return null;
      if (published()) {
        served = true;
        return null;
      }
      const index = operation === null ? -1 : refreshOperations.indexOf(operation);
      const minutes = Math.floor((now() - startedAt) / 60_000);
      const stage =
        index < 0
          ? "It is starting."
          : `Step ${index + 1} of ${refreshOperations.length}: ${operation}.`;
      return {
        progress: Math.floor((Math.max(0, index) / refreshOperations.length) * 100) / 100,
        detail: `Activity is building its first data set after a restart. ${stage} It started ${minutes} ${minutes === 1 ? "minute" : "minutes"} ago. This page loads when the data set is ready.`,
      };
    },
  };
}

/**
 * Answers for the service until its first generation serves. Where `/healthz` would say ready, it
 * says warming, so no probe sends traffic. A read that fails only because no generation exists yet (503
 * "model_unavailable") gets 503 "warming" with the same plain words, which the page shows while
 * it waits. Every other answer, identity refusals and the revision route included, comes from
 * `handler` unchanged.
 */
export function firstGenerationGate(
  handler: (request: Request) => Response | Promise<Response>,
  watch: FirstGenerationWatch
) {
  return async (request: Request): Promise<Response> => {
    const warming = watch.warming();
    if (!warming) return handler(request);
    const response = await handler(request);
    if (new URL(request.url).pathname === healthPath) {
      // A more specific state of the service, such as a read worker that cannot load, stays.
      const health = (await response
        .clone()
        .json()
        .catch(() => null)) as { state?: unknown } | null;
      if (health?.state !== "ready") return response;
      return new Response(JSON.stringify({ state: "warming", ...warming }), {
        status: 503,
        headers,
      });
    }
    if (response.status !== 503) return response;
    const answer = errorSchema.safeParse(
      await response
        .clone()
        .json()
        .catch(() => null)
    );
    if (!answer.success || answer.data.error.code !== "model_unavailable") return response;
    const body = errorSchema.parse({ error: { code: "warming", message: warming.detail } });
    return new Response(JSON.stringify(body), { status: 503, headers });
  };
}
