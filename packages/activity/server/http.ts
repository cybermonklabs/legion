import { z } from "zod";
import type { Scope, Selection } from "../shared/contract";
import {
  errorSchema,
  issueKeySchema,
  SelectionError,
  selectionFrom,
  selectionParameters,
  type Window,
} from "../shared/contract";
import {
  accessDenied,
  accessUnavailable,
  type CurrentGrant,
  checkingGrant,
  grantRevision,
  timelineMarkersPath,
} from "./access";
import { HttpError } from "./http-error";

export { HttpError } from "./http-error";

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
  const signal = AbortSignal.any([timer.signal, parent]);
  const timeout = setTimeout(
    () => timer.abort(checkingGrant(signal) ? accessUnavailable() : undefined),
    at - performance.now()
  );
  requestDeadlines.set(signal, { at, controller: timer });
  return { signal, [Symbol.dispose]: () => clearTimeout(timeout) };
}

export type RouteContext = {
  request: Request;
  url: URL;
  signal: AbortSignal;
  caller: string;
  selection: Selection;
  grant?: string;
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
  /** The route serves no project's rows, so a recorded access hold on a project does not refuse it. */
  projectRows?: false;
};

export function defineRoute<T>(route: Route<T>): Route<T> {
  return route;
}

export type RouteResult = { status: number; body: string; headers?: Record<string, string> };
export type RouteOperation = {
  method: "GET" | "POST";
  path: string;
  operation: Record<string, unknown>;
  readsStore?: true;
  /** The handler refuses the request while its scope includes a project that a hold withdraws. */
  checksHolds?: true;
};
/** Runs routes for `createHandler`, which keeps caller identity, the deadline, and the response. */
export interface RouteRunner {
  readonly operations: readonly RouteOperation[];
  run(request: Request, caller: string, signal: AbortSignal, grant?: string): Promise<RouteResult>;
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
  const timer = requestDeadlines.get(signal)?.controller.signal;
  if (!timer?.aborted) return errorResult(499, "cancelled", "The caller cancelled the request.");
  const cause = timer.reason;
  if (cause instanceof HttpError) return errorResult(cause.status, cause.code, cause.message);
  return errorResult(504, "deadline", "The activity request took too long.");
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
  response.headers.set("Activity-Revision", revision);
  return response;
}

/** The service's state for `/healthz`: degraded while some read workers are not loaded. */
export type Health =
  | { state: "ready" }
  | {
      state: "warming" | "degraded" | "unavailable";
      readWorkers: { loaded: number; expected: number };
      detail: string;
    };

/** The readiness path. A probe sends no caller, so it answers before the caller check. */
export const healthPath = "/healthz";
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
  return async (request: Request): Promise<Response> => {
    const path = new URL(request.url).pathname;
    const progress = Math.min(1, Math.max(0, options.progress()));
    const failing = options.unavailable?.();
    if (path === healthPath)
      return Response.json(
        failing
          ? { state: "unavailable", detail: failing }
          : { state: "warming", progress: Math.floor(progress * 100) / 100 },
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
    if (request.method === "GET" && path === "/api/preview")
      return Response.json({ revision, caller }, { headers: jsonHeaders });
    if (request.method === "GET" && path === "/api" && options.guide)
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

function content(schema: z.ZodType) {
  return { "application/json": { schema: z.toJSONSchema(schema, { target: "draft-2020-12" }) } };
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
      "No usable data yet, or the request passed its deadline (code busy): Retry-After says when to try again. Code access_unverified: Activity could not check current access, so the result is unknown",
    content: errorContent,
  },
};

const heldDescription =
  "Code access_denied: a recorded withdrawal covers a project in the selection, so the route returns no rows";
const heldFailure = { 403: { description: heldDescription, content: errorContent } };
/**
 * The 403 description, for `failures`, of a route that reads one session's transcript or what is
 * read from it: it also refuses a withheld session while the rest of the selection is served.
 */
export const transcriptWithheldFailure = `${heldDescription}. Code transcript_withheld: the session links to an issue that a recorded withdrawal covers, or to an issue of no known project while a withdrawal is recorded, so its title and transcript are withheld`;

function routeOperation(route: Route): RouteOperation {
  const checksHolds = route.usesSelection !== false && route.projectRows !== false;
  return {
    method: route.method ?? "GET",
    path: route.path,
    ...(route.readsStore && { readsStore: true }),
    ...(checksHolds && { checksHolds: true }),
    operation: {
      ...(route.summary ? { summary: route.summary } : {}),
      parameters: [
        ...(route.path === "/api/preview" || route.usesSelection === false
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
        ...(checksHolds && heldFailure),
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
      description:
        "Read GET /api for the agent guide: how to select work, read receipts and coverage, and ask questions.",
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
    async run(request, caller, signal, grant) {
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
          route.handle({ request, url, signal, caller, selection, grant }),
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
  /** The service's state; a service with no read pool is always ready. */
  health?: () => Health;
  guide?: string;
  currentGrant?: CurrentGrant;
  timelineAccessRevision?: (issue: string) => string;
  /**
   * Whether a scope includes a project whose access a recorded hold withdraws. The handler asks
   * before and after each read of a route that serves project rows, and answers 403
   * `access_denied` while it is true. It throws an `HttpError` when it cannot read the holds.
   */
  scopeHeld?: (scope: Scope) => boolean;
};

export function createHandler(
  routes: readonly Route[] | RouteRunner | readonly RouteRunner[],
  options: HandlerOptions = {}
) {
  const revision = options.revision ?? "unversioned";
  const preview = routeRunner([
    defineRoute({
      path: "/api/preview",
      summary: "Read the packaged revision and authenticated caller.",
      schema: z.strictObject({ revision: z.string().min(1), caller: z.string().min(1) }),
      projectRows: false,
      handle: ({ caller }) => ({ revision, caller }),
    }),
  ]);
  const surfaces: readonly RouteRunner[] =
    "run" in routes
      ? [routes]
      : routes.every((route): route is RouteRunner => "run" in route)
        ? routes
        : [routeRunner(routes as readonly Route[])];
  const runners = new Map<string, RouteRunner>();
  const checked = new Set<string>();
  for (const runner of [preview, ...surfaces]) {
    for (const { method, path, checksHolds } of runner.operations) {
      const address = `${method} ${path}`;
      if (!path.startsWith("/api/") || runners.has(address) || path === "/api/openapi.json") {
        throw new Error(`Invalid or duplicate activity route: ${address}`);
      }
      runners.set(address, runner);
      if (checksHolds) checked.add(address);
    }
  }
  const document = openApi([preview, ...surfaces].flatMap((runner) => runner.operations));
  const deadlineMs = options.deadlineMs ?? 4_000;
  return async (request: Request): Promise<Response> => {
    const path = new URL(request.url).pathname;
    if (path === healthPath) {
      const health = options.health?.() ?? { state: "ready" };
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
    if (request.method === "GET" && path === "/api" && options.guide) {
      return new Response(options.guide, {
        headers: { ...jsonHeaders, "Content-Type": "text/markdown; charset=utf-8" },
      });
    }
    if (request.method === "GET" && path === "/api/openapi.json") {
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
    const url = new URL(request.url);
    const scope = checked.has(`${request.method} ${path}`) ? requestScope(url) : undefined;
    const refused = holdRefusal(scope);
    if (refused) return respond(refused);
    const result = await read(request, url, runner, caller, deadline.signal);
    // A hold recorded while the route read, or a cached answer from before it, is refused too.
    const refusedAfter = holdRefusal(scope);
    if (refusedAfter) return respond(refusedAfter);
    // A read past its deadline gets 503 `busy` and a time to try again, never a bare 504.
    return respond(result.status === 504 ? overdueResult() : result);
  }

  /** 403 `access_denied` while a recorded hold withdraws a project in `scope`. */
  function holdRefusal(scope: Scope | undefined): RouteResult | undefined {
    if (scope === undefined || !options.scopeHeld) return undefined;
    try {
      if (!options.scopeHeld(scope)) return undefined;
      const denied = accessDenied();
      return errorResult(denied.status, denied.code, denied.message);
    } catch (cause) {
      const failure = cause instanceof HttpError ? cause : accessUnavailable();
      return errorResult(failure.status, failure.code, failure.message, failure.field);
    }
  }

  async function read(
    request: Request,
    { pathname, searchParams }: URL,
    runner: RouteRunner,
    caller: string,
    signal: AbortSignal
  ): Promise<RouteResult> {
    if (
      pathname !== timelineMarkersPath ||
      !(options.currentGrant || options.timelineAccessRevision) ||
      searchParams.has("experiment")
    )
      return runner.run(request, caller, signal);
    try {
      const issues = searchParams.getAll("issue");
      const issue = issues.length === 1 ? issueKeySchema.safeParse(issues[0]).data : undefined;
      if (issue === undefined)
        return errorResult(400, "invalid_parameter", "Supply one valid issue value.");
      const recorded = options.timelineAccessRevision?.(issue);
      const target = options.currentGrant
        ? {
            caller,
            issue,
            scope: selectionFrom(
              searchParams,
              [...searchParams.keys()].map((name) => ({ name }))
            ).scope,
          }
        : null;
      const grant = target ? await grantRevision(options.currentGrant, target, signal) : null;
      const result = await runner.run(request, caller, signal, grant ?? undefined);
      const afterRead = options.timelineAccessRevision?.(issue);
      if (result.status === 504) return result;
      signal.throwIfAborted();
      const currentGrant = target
        ? await grantRevision(options.currentGrant, target, signal)
        : null;
      const currentRecorded = target ? options.timelineAccessRevision?.(issue) : afterRead;
      if (result.status === 200 && (currentGrant !== grant || currentRecorded !== recorded))
        return errorResult(
          409,
          "stale_generation",
          "Access changed. Read the current selection again."
        );
      return result;
    } catch (cause) {
      if (signal.aborted) return abortedResult(signal);
      if (cause instanceof SelectionError)
        return errorResult(400, "invalid_selection", cause.message, cause.field);
      if (cause instanceof HttpError)
        return errorResult(cause.status, cause.code, cause.message, cause.field);
      throw cause;
    }
  }
}

/**
 * The scope a request selects, as its route reads it. An invalid selection has none: the route
 * answers it with 400 and no rows.
 */
function requestScope({ searchParams }: URL): Scope | undefined {
  try {
    return selectionFrom(
      searchParams,
      [...searchParams.keys()].map((name) => ({ name })),
      (from, to) => ({ from, to })
    ).scope;
  } catch {
    return undefined;
  }
}
