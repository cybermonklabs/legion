import { loadavg } from "node:os";
import { z } from "zod";
import type { Selection } from "../shared/contract";
import {
  errorSchema,
  SelectionError,
  selectionFrom,
  selectionParameters,
  type Window,
} from "../shared/contract";
import { revisionHeader } from "../shared/page-markers";
import { apiRoutes } from "../shared/routes";
import type { FirstRead } from "../web/src/surface";

/** Checks the first-read export that the server uses to preload a page's data. */
export function checkFirstRead(module: unknown, file: string): FirstRead {
  const firstRead = (module as { firstRead?: Partial<FirstRead> } | null)?.firstRead;
  if (
    typeof firstRead?.path !== "string" ||
    !firstRead.path.startsWith("/") ||
    typeof firstRead.read !== "function"
  ) {
    throw new Error(`A page's first-read.ts must export firstRead: ${file}`);
  }
  return firstRead as FirstRead;
}

export const callerHeader = "Tailscale-User-Login";
const jsonHeaders = { "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff" };
const requestDeadlines = new WeakMap<AbortSignal, { at: number; controller: AbortController }>();

export function remainingRequestSeconds(signal: AbortSignal, reserveMs: number): number {
  signal.throwIfAborted();
  const deadline = requestDeadlines.get(signal);
  if (!deadline) return Infinity;
  const remaining = Math.floor((deadline.at - performance.now() - reserveMs) / 1_000);
  // The store accepts a minimum execution limit of one second.
  if (remaining < 1) {
    deadline.controller.abort();
    signal.throwIfAborted();
  }
  return remaining;
}

/** The request deadline as epoch milliseconds, which another process can compare with its own clock. */
export function requestDeadline(signal: AbortSignal): number | undefined {
  const deadline = requestDeadlines.get(signal);
  return deadline && performance.timeOrigin + deadline.at;
}

export function withRequestDeadline(epochMs: number, parent: AbortSignal) {
  const timer = new AbortController();
  const at = epochMs - performance.timeOrigin;
  const timeout = setTimeout(() => timer.abort(), at - performance.now());
  const signal = AbortSignal.any([timer.signal, parent]);
  requestDeadlines.set(signal, { at, controller: timer });
  return { signal, [Symbol.dispose]: () => clearTimeout(timeout) };
}

export type RouteContext = {
  request: Request;
  url: URL;
  signal: AbortSignal;
  caller: string;
  selection: Selection;
};
export type Parameter = { name: string; required?: boolean; description: string };
export type Route<T = unknown> = {
  path: string;
  method?: "GET" | "POST";
  schema: z.ZodType<T>;
  requestSchema?: z.ZodType;
  handle: (context: RouteContext) => T | Promise<T>;
  summary?: string;
  experiments?: true;
  parameters?: readonly Parameter[];
  /** The handler waits on the transcript store. The read pool runs fewer of these at once than it
   * has workers, so a slow store cannot hold every worker. */
  readsStore?: true;
  usesSelection?: false;
  fixedWindow?: (from: string, to: string) => Window;
  /** Error statuses this route returns beyond the ones every route can return, for OpenAPI. */
  failures?: Readonly<Record<number, string>>;
};

export function defineRoute<T>(route: Route<T>): Route<T> {
  return route;
}

export class HttpError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** Sent as `Retry-After`, for an answer that a later try can change. */
    readonly retryAfterSeconds?: number,
    /** The request field the error is about, for a body or query error. */
    readonly field?: string
  ) {
    super(message);
  }
}

export type RouteResult = { status: number; body: string; headers?: Record<string, string> };
export type RouteOperation = {
  method: "GET" | "POST";
  path: string;
  operation: Record<string, unknown>;
  readsStore?: true;
};
/** Runs routes for `createHandler`, which keeps caller identity, the deadline, and the response. */
export interface RouteRunner {
  readonly operations: readonly RouteOperation[];
  run(request: Request, caller: string, signal: AbortSignal): Promise<RouteResult>;
}

export function errorResult(
  status: number,
  code: string,
  message: string,
  field?: string
): RouteResult {
  return { status, body: JSON.stringify(errorSchema.parse({ error: { code, message, field } })) };
}

export function abortedResult(signal: AbortSignal): RouteResult {
  return requestDeadlines.get(signal)?.controller.signal.aborted
    ? errorResult(504, "deadline", "The activity request took too long.")
    : errorResult(499, "cancelled", "The caller cancelled the request.");
}

/** The answer to a request whose read worker stopped before it answered. */
export function workerStoppedResult(): RouteResult {
  return {
    ...errorResult(
      503,
      "unavailable",
      "The read worker for this request stopped. Try again in a few seconds."
    ),
    headers: { "Retry-After": "1" },
  };
}

function respond(
  { status, body, headers: own }: RouteResult,
  headers: Record<string, string> = {}
): Response {
  return new Response(body, {
    status,
    headers: {
      ...jsonHeaders,
      "Content-Type": "application/json;charset=utf-8",
      ...own,
      ...headers,
    },
  });
}

function withActivityRevision(response: Response, revision: string): Response {
  response.headers.set(revisionHeader, revision);
  return response;
}

/** The read pool's readiness, before the service attaches its start identity. */
export type WorkerHealth =
  | { state: "ready" }
  | {
      state: "warming" | "degraded" | "unavailable";
      readWorkers: { loaded: number; expected: number };
      detail: string;
    };

/** Read worker readiness and the identity of the service start reporting it. */
export type Health = WorkerHealth & { started: string };

const previewSchema = z.strictObject({
  revision: z.string().min(1),
  caller: z.string().min(1),
  started: z.string().min(1),
  load1: z.number(),
});

function previewReceipt(revision: string, caller: string, started: string) {
  const [load1] = loadavg();
  return { revision, caller, started, load1 };
}
const warmingRetrySeconds = 5;

/** The answer to a data request while the read model is read into memory. */
export function warmingResponse(progress: number): Response {
  const percent = Math.floor(Math.min(1, Math.max(0, progress)) * 100);
  return respond(
    errorResult(
      503,
      "warming",
      `Activity is loading its data (${percent}%). Try again in a few seconds.`
    ),
    { "Retry-After": String(warmingRetrySeconds) }
  );
}

/** The answer to a request past its deadline: 503 `busy` with Retry-After, never 504. */
export function overdueResult(): RouteResult {
  return {
    ...errorResult(
      503,
      "busy",
      "Activity took too long to answer this read. Try again in a few seconds."
    ),
    headers: { "Retry-After": "2" },
  };
}

/**
 * Serves while the read model loads at start: assets and the preview work, data requests wait, and
 * `/healthz` answers 503 so that no traffic arrives. `unavailable` names why no read worker could
 * load the read model; then health and data requests answer 503 "unavailable" instead of
 * "warming", so neither waits for a load that is failing.
 */
export function warmingHandler(
  options: HandlerOptions & {
    progress: () => number;
    unavailable?: () => string | undefined;
  }
) {
  const revision = options.revision ?? "unversioned";
  const started = options.started ?? crypto.randomUUID();
  return async (request: Request): Promise<Response> => {
    const path = new URL(request.url).pathname;
    const progress = Math.min(1, Math.max(0, options.progress()));
    const failing = options.unavailable?.();
    if (path === apiRoutes.health)
      return Response.json(
        failing
          ? { state: "unavailable", detail: failing, started }
          : { state: "warming", progress: Math.floor(progress * 100) / 100, started },
        {
          status: 503,
          headers: { ...jsonHeaders, "Retry-After": String(failing ? 1 : warmingRetrySeconds) },
        }
      );
    const caller = request.headers.get(callerHeader)?.trim();
    if (!caller || caller.includes(","))
      return respond(
        errorResult(401, "identity_required", "Sign in on the private network to use Activity.")
      );
    return withActivityRevision(await serve(request, path, caller, progress, failing), revision);
  };

  async function serve(
    request: Request,
    path: string,
    caller: string,
    progress: number,
    failing: string | undefined
  ): Promise<Response> {
    if (request.method === "GET" && path === apiRoutes.preview)
      return Response.json(previewReceipt(revision, caller, started), { headers: jsonHeaders });
    if (request.method === "GET" && path === apiRoutes.guide && options.guide)
      return new Response(options.guide, {
        headers: { ...jsonHeaders, "Content-Type": "text/markdown; charset=utf-8" },
      });
    if (path.startsWith("/api/"))
      return failing
        ? respond(errorResult(503, "unavailable", failing), { "Retry-After": "1" })
        : warmingResponse(progress);
    if (request.method === "GET" && options.asset) return options.asset(request, path);
    return respond(errorResult(404, "not_found", "This request path does not exist."));
  }
}

// z.toJSONSchema takes milliseconds for a large schema, and each handler documents every route it
// serves: a schema's document is made once and shared, as errorContent is.
const contents = new WeakMap<z.ZodType, { "application/json": { schema: unknown } }>();

function content(schema: z.ZodType) {
  let made = contents.get(schema);
  if (!made) {
    made = { "application/json": { schema: z.toJSONSchema(schema, { target: "draft-2020-12" }) } };
    contents.set(schema, made);
  }
  return made;
}

const errorContent = content(errorSchema);
const genericFailures = {
  400: { description: "Invalid input", content: errorContent },
  401: { description: "No caller identity", content: errorContent },
  404: { description: "Not found", content: errorContent },
  409: {
    description: "The selected generation changed, or the request conflicts with the selection",
    content: errorContent,
  },
  416: { description: "Window unavailable", content: errorContent },
  499: { description: "The caller cancelled the request", content: errorContent },
  500: { description: "Internal error", content: errorContent },
  503: {
    description:
      "No usable data yet, or the request passed its deadline (code busy): Retry-After says when to try again",
    content: errorContent,
  },
};

function routeOperation(route: Route): RouteOperation {
  return {
    method: route.method ?? "GET",
    path: route.path,
    ...(route.readsStore && { readsStore: true }),
    operation: {
      ...(route.summary ? { summary: route.summary } : {}),
      parameters: [
        ...(route.path === apiRoutes.preview || route.usesSelection === false
          ? []
          : selectionParameters.filter(({ name }) => name !== "experiment" || route.experiments)),
        ...(route.parameters ?? []),
      ].map((parameter: Parameter) => ({
        ...parameter,
        in: "query",
        schema:
          parameter.name === "related" || parameter.name === "experiment"
            ? { type: "array", items: { type: "string" } }
            : { type: "string" },
        ...(parameter.name === "related" || parameter.name === "experiment"
          ? { style: "form", explode: true }
          : {}),
      })),
      ...(route.requestSchema
        ? { requestBody: { required: true, content: content(route.requestSchema) } }
        : {}),
      responses: {
        200: { description: "Success", content: content(route.schema) },
        ...genericFailures,
        ...(route.requestSchema
          ? {
              415: {
                description: "Request body must use application/json",
                content: errorContent,
              },
            }
          : {}),
        ...Object.fromEntries(
          Object.entries(route.failures ?? {}).map(([status, description]) => [
            status,
            { description, content: errorContent },
          ])
        ),
      },
    },
  };
}

function openApi(operations: readonly RouteOperation[]) {
  const paths: Record<string, Record<string, unknown>> = {};
  for (const { method, path, operation } of operations) {
    paths[path] = { ...paths[path], [method.toLowerCase()]: operation };
  }
  return {
    openapi: "3.1.0",
    info: {
      title: "Legion Activity API",
      version: "1",
      description: `Read GET ${apiRoutes.guide} for the agent guide: how to select work, read receipts and coverage, and ask questions.`,
    },
    paths,
  };
}

export function routeRunner(routes: readonly Route[]): RouteRunner {
  const byAddress = new Map(
    routes.map((route) => [`${route.method ?? "GET"} ${route.path}`, route])
  );
  return {
    operations: routes.map(routeOperation),
    async run(request, caller, signal) {
      const url = new URL(request.url);
      const route = byAddress.get(`${request.method} ${url.pathname}`);
      if (!route) return errorResult(404, "not_found", "This request path does not exist.");
      const { promise: cancelled, reject } = Promise.withResolvers<never>();
      const abort = () => reject(signal.reason);
      signal.addEventListener("abort", abort, { once: true });
      try {
        signal.throwIfAborted();
        if (!route.experiments && url.searchParams.has("experiment")) {
          throw new SelectionError("Remove the unsupported query parameter.", "experiment");
        }
        if (route.usesSelection === false) {
          for (const field of url.searchParams.keys()) {
            if (!route.parameters?.some(({ name }) => name === field))
              throw new SelectionError("Remove the unsupported query parameter.", field);
          }
        }
        const selection = selectionFrom(
          route.usesSelection === false ? new URLSearchParams() : url.searchParams,
          route.parameters,
          route.fixedWindow
        );
        const value = await Promise.race([
          route.handle({ request, url, signal, caller, selection }),
          cancelled,
        ]);
        const deadline = requestDeadlines.get(signal);
        if (deadline && performance.now() >= deadline.at) deadline.controller.abort();
        signal.throwIfAborted();
        const parsed = route.schema.safeParse(value);
        if (!parsed.success) {
          console.error(
            "Invalid activity response",
            route.path,
            parsed.error.issues.map(({ path, code }) => ({ path, code }))
          );
          return errorResult(
            500,
            "invalid_response",
            "The service returned data in an invalid format."
          );
        }
        return { status: 200, body: JSON.stringify(parsed.data) };
      } catch (cause) {
        if (signal.aborted) return abortedResult(signal);
        if (cause instanceof HttpError)
          return {
            ...errorResult(cause.status, cause.code, cause.message, cause.field),
            ...(cause.retryAfterSeconds !== undefined && {
              headers: { "Retry-After": String(cause.retryAfterSeconds) },
            }),
          };
        if (cause instanceof SelectionError)
          return errorResult(400, "invalid_selection", cause.message, cause.field);
        console.error(
          "Activity request failed",
          route.path,
          cause instanceof Error ? cause.name : "unknown error"
        );
        return errorResult(500, "internal_error", "The service could not complete the request.");
      } finally {
        signal.removeEventListener("abort", abort);
      }
    },
  };
}

export type HandlerOptions = {
  deadlineMs?: number;
  asset?: (request: Request, path: string) => Response | Promise<Response>;
  revision?: string;
  /** One identity shared by all handlers of the same service start. */
  started?: string;
  /** The service's state; a service with no read pool is always ready. */
  health?: () => WorkerHealth;
  guide?: string;
};

export function createHandler(
  routes: readonly Route[] | RouteRunner | readonly RouteRunner[],
  options: HandlerOptions = {}
) {
  const revision = options.revision ?? "unversioned";
  const started = options.started ?? crypto.randomUUID();
  const preview = routeRunner([
    defineRoute({
      path: apiRoutes.preview,
      summary:
        "Read the packaged revision, authenticated caller, start identity, and one-minute load.",
      schema: previewSchema,
      handle: ({ caller }) => previewReceipt(revision, caller, started),
    }),
  ]);
  const surfaces: readonly RouteRunner[] =
    "run" in routes
      ? [routes]
      : routes.every((route): route is RouteRunner => "run" in route)
        ? routes
        : [routeRunner(routes as readonly Route[])];
  const runners = new Map<string, RouteRunner>();
  for (const runner of [preview, ...surfaces]) {
    for (const { method, path } of runner.operations) {
      const address = `${method} ${path}`;
      if (!path.startsWith("/api/") || runners.has(address) || path === apiRoutes.openapi) {
        throw new Error(`Invalid or duplicate activity route: ${address}`);
      }
      runners.set(address, runner);
    }
  }
  const document = openApi([preview, ...surfaces].flatMap((runner) => runner.operations));
  const deadlineMs = options.deadlineMs ?? 4_000;
  return async (request: Request): Promise<Response> => {
    const path = new URL(request.url).pathname;
    if (path === apiRoutes.health) {
      const health: Health = { ...(options.health?.() ?? { state: "ready" }), started };
      // A degraded service still serves, so the probe keeps it in rotation; a warming or
      // unavailable one does not.
      return health.state === "unavailable" || health.state === "warming"
        ? Response.json(health, {
            status: 503,
            headers: {
              ...jsonHeaders,
              "Retry-After": String(health.state === "warming" ? warmingRetrySeconds : 1),
            },
          })
        : Response.json(health, { headers: jsonHeaders });
    }
    const caller = request.headers.get(callerHeader)?.trim();
    if (!caller || caller.includes(",")) {
      return respond(
        errorResult(401, "identity_required", "Sign in on the private network to use Activity.")
      );
    }
    return withActivityRevision(await serve(request, path, caller), revision);
  };

  async function serve(request: Request, path: string, caller: string): Promise<Response> {
    if (request.method === "GET" && path === apiRoutes.guide && options.guide) {
      return new Response(options.guide, {
        headers: { ...jsonHeaders, "Content-Type": "text/markdown; charset=utf-8" },
      });
    }
    if (request.method === "GET" && path === apiRoutes.openapi) {
      return Response.json(document, { headers: jsonHeaders });
    }
    const runner = runners.get(`${request.method} ${path}`);
    if (!runner) {
      if (request.method === "GET" && !path.startsWith("/api/") && options.asset) {
        return options.asset(request, path);
      }
      return respond(errorResult(404, "not_found", "This request path does not exist."));
    }
    using deadline = withRequestDeadline(
      performance.timeOrigin + performance.now() + deadlineMs,
      request.signal
    );
    const result = await runner.run(request, caller, deadline.signal);
    // A read past its deadline gets 503 `busy` and a time to try again, never a bare 504.
    if (result.status === 504) return respond(overdueResult());
    return respond(result);
  }
}
