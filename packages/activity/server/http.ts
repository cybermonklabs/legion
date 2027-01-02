import { z } from "zod";
import type { Selection } from "../shared/contract";
import {
  errorSchema,
  SelectionError,
  selectionFrom,
  selectionParameters,
} from "../shared/contract";
import { ExactMs } from "../shared/experiment-window";
import {
  asProblem,
  isV2Path,
  type ProblemCode,
  ProblemError,
  problemResult,
  v2Code,
  v2RouteCodes,
} from "./problem";
import { routeTable } from "./route-match";
import { v2Document, v2DocumentPath, v2DocumentSchema, v2Operation } from "./v2-openapi";
import {
  type CompiledQuery,
  compileQuery,
  type DecodedQuery,
  type QueryDeclaration,
} from "./v2-query";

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
  /** The values of the path's `{name}` segments, percent-decoded. */
  params: Readonly<Record<string, string>>;
};
export type Parameter = { name: string; required?: boolean; description: string };
/** A route outside `/api/v2`. */
type LegacyRoute<T = unknown> = {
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
  /** Error statuses this route returns beyond the ones every route can return, for OpenAPI. */
  failures?: Readonly<Record<number, string>>;
  query?: never;
};

type V2Path = `/api/v2/${string}`;
type PathParameters<P extends string> = P extends `${string}{${infer Name}}${infer Rest}`
  ? Name | PathParameters<Rest>
  : never;

/**
 * What a `/api/v2` route's handler gets. It reads its query only as `query`, decoded from the
 * route's declaration (INFRA-2946 R4), and gets no selection, URL or request.
 */
type V2RouteContext<Q extends QueryDeclaration, P extends string> = {
  signal: AbortSignal;
  caller: string;
  /** The values of the path's `{name}` segments, percent-decoded. */
  params: Readonly<Record<string extends P ? string : PathParameters<P>, string>>;
  query: DecodedQuery<Q>;
};

/**
 * An answer as a v2 handler gives it: a number may come as an `ExactMs` or a bigint, which the
 * response writes as its exact decimal text (API design, "Duration numbers"; Dispatch's int64
 * offsets), where a double would round it.
 */
export type Sent<T> = T extends number
  ? T | ExactMs | bigint
  : T extends object
    ? { [K in keyof T]: Sent<T[K]> }
    : T;

/**
 * A v2 handler's answer as the bytes that the runner sent for an earlier request of the same
 * answer, after the route's schema check: the runner sends them as they are. Kept bytes, not a
 * value: an exact number is written as its decimal text (`withExact`), which a value read back
 * from JSON would write as a double's.
 */
export class KeptBody {
  constructor(readonly body: string) {}
}

/**
 * A v2 handler's new answer that a later request may reuse: once the answer passes the route's
 * schema check within the request's deadline, the runner gives `keep` the exact bytes it sends.
 * An answer that fails the check, or comes after the deadline, is never given.
 */
export class Keepable<T> {
  constructor(
    readonly answer: Sent<T>,
    readonly keep: (body: string) => void
  ) {}
}

const isPlain = (value: unknown): value is Record<string, unknown> =>
  typeof value === "object" &&
  value !== null &&
  [Object.prototype, null].includes(Object.getPrototypeOf(value));

/**
 * The answer as a JSON reader reads it, each exact number as the double it parses to, so the
 * schema checks what a client gets. A part with no exact number is the same object.
 */
function asRead(value: unknown): unknown {
  if (value instanceof ExactMs) return value.ms;
  if (typeof value === "bigint") return Number(value);
  if (Array.isArray(value)) {
    const read = value.map(asRead);
    return read.some((item, i) => item !== value[i]) ? read : value;
  }
  if (!isPlain(value)) return value;
  const entries = Object.entries(value).map(([key, item]) => [key, asRead(item)] as const);
  return entries.some(([key, item]) => item !== value[key]) ? Object.fromEntries(entries) : value;
}

/**
 * The checked answer `read` with each exact number of `sent` back in its place, written as its
 * decimal text. The schema keeps its own members and their order; a number it changed stays as
 * it is.
 */
function withExact(read: unknown, sent: unknown): unknown {
  if (sent instanceof ExactMs) return read === sent.ms ? sent : read;
  if (typeof sent === "bigint") return read === Number(sent) ? JSON.rawJSON(`${sent}`) : read;
  if (Array.isArray(read) && Array.isArray(sent))
    return read.map((item, i) => withExact(item, sent[i]));
  if (!isPlain(read) || !isPlain(sent)) return read;
  return Object.fromEntries(
    Object.entries(read).map(([key, item]) => [
      key,
      withExact(item, Object.hasOwn(sent, key) ? sent[key] : undefined),
    ])
  );
}

/** A route under `/api/v2`, in the shape of INFRA-2946's rules. */
type V2Route<
  T = unknown,
  Q extends QueryDeclaration = QueryDeclaration,
  P extends V2Path = V2Path,
> = {
  path: P;
  method?: "GET";
  schema: z.ZodType<T>;
  /** Every query key the route reads; the decoder refuses any other. */
  query: Q;
  /** The codes the handler may refuse with, beyond those every v2 route answers (`everyV2Code`). */
  problems?: readonly ProblemCode[];
  summary?: string;
  /** As a route outside `/api/v2` (`LegacyRoute`). */
  readsStore?: true;
  /** With `readsStore`: after the store, the handler reads the read model long enough to hold its
   * worker's event loop, so the read pool gives each such read a store-lane worker of its own. The
   * reads that would share that worker would otherwise wait for it, and stop with it when the pool
   * kills it at the deadline. */
  holdsWorker?: true;
  handle(
    context: V2RouteContext<Q, P>
  ): Sent<T> | KeptBody | Keepable<T> | Promise<Sent<T> | KeptBody | Keepable<T>>;
};

export type Route<T = unknown> = LegacyRoute<T> | V2Route<T>;

export function defineRoute<T>(route: LegacyRoute<T>): LegacyRoute<T> {
  return route;
}

export function defineV2Route<T, const Q extends QueryDeclaration, const P extends V2Path>(
  route: V2Route<T, Q, P>
): V2Route<T, Q, P> {
  return route;
}

function isV2Route(route: Route): route is V2Route {
  return route.query !== undefined;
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
  holdsWorker?: true;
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

/** The answer at `path`: under `/api/v2` a refusal is a problem (INFRA-2946 R7), whichever layer
 * wrote it. */
function answer(path: string, result: RouteResult): Response {
  return respond(isV2Path(path) ? asProblem(result) : result);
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
function warmingResult(progress: number): RouteResult {
  const percent = Math.floor(Math.min(1, Math.max(0, progress)) * 100);
  return {
    ...errorResult(
      503,
      "warming",
      `Activity is loading its data (${percent}%). Try again in a few seconds.`
    ),
    headers: { "Retry-After": String(warmingRetrySeconds) },
  };
}

/** The answer to a request past its deadline: 503 `busy` with Retry-After, never 504. */
function overdueResult(): RouteResult {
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
      return answer(
        path,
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
      return answer(
        path,
        failing
          ? { ...errorResult(503, "unavailable", failing), headers: { "Retry-After": "1" } }
          : warmingResult(progress)
      );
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
      "No usable data yet, or the request passed its deadline (code busy): Retry-After says when to try again",
    content: errorContent,
  },
};

function legacySelectionParameters(route: LegacyRoute) {
  if (route.path === "/api/preview" || route.usesSelection === false) return [];
  return selectionParameters.filter(({ name }) => name !== "experiment" || route.experiments);
}

function legacyOperation(route: LegacyRoute): RouteOperation {
  const parameters = [...legacySelectionParameters(route), ...(route.parameters ?? [])];
  return {
    method: route.method ?? "GET",
    path: route.path,
    ...(route.readsStore && { readsStore: true }),
    operation: {
      ...(route.summary ? { summary: route.summary } : {}),
      parameters: parameters.map((parameter: Parameter) => ({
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

/** The document of the routes outside `/api/v2`; `/api/v2/openapi` documents the others. */
function openApi(operations: readonly RouteOperation[]) {
  const paths: Record<string, Record<string, unknown>> = {};
  for (const { method, path, operation } of operations) {
    if (isV2Path(path)) continue;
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

/**
 * A v2 route as its runner keeps it: the decoder of its query and every code it answers, prepared
 * once, so that the runner and the v2 document read the same ones.
 */
type PreparedV2Route = {
  route: V2Route;
  query: CompiledQuery<QueryDeclaration>;
  codes: readonly ProblemCode[];
};
type PreparedRoute = { route: LegacyRoute } | PreparedV2Route;

const invalidResponseText = "The service returned data in an invalid format.";
const internalText = "The service could not complete the request.";

function noRoute(method: string, path: string): RouteResult {
  return problemResult("NO_ROUTE", `No route serves ${method} ${path}.`);
}

function legacySelection(route: LegacyRoute, url: URL): Selection {
  if (!route.experiments && url.searchParams.has("experiment")) {
    throw new SelectionError("Remove the unsupported query parameter.", "experiment");
  }
  if (route.usesSelection !== undefined) {
    const allowed = [...legacySelectionParameters(route), ...(route.parameters ?? [])];
    for (const field of url.searchParams.keys()) {
      if (!allowed.some(({ name }) => name === field))
        throw new SelectionError("Remove the unsupported query parameter.", field);
    }
  }
  return selectionFrom(
    route.usesSelection === false ? new URLSearchParams() : url.searchParams,
    route.parameters
  );
}

function legacyRefusal(route: LegacyRoute, cause: unknown): RouteResult {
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
  return errorResult(500, "internal_error", internalText);
}

/**
 * A v2 handler's refusal, under a code its row can answer; any other answers INTERNAL, so the v2
 * document lists every code the route answers. A shared layer's `HttpError` takes the v2 code of
 * its condition.
 */
function v2Refusal({ route, codes }: PreparedV2Route, cause: unknown): RouteResult {
  const refusal =
    cause instanceof ProblemError
      ? { code: cause.code, message: cause.message, options: cause.options }
      : cause instanceof HttpError
        ? {
            code: v2Code(cause.code),
            message: cause.message,
            options:
              cause.retryAfterSeconds === undefined
                ? {}
                : { retryAfterSeconds: cause.retryAfterSeconds },
          }
        : undefined;
  if (refusal?.code !== undefined && codes.includes(refusal.code))
    return problemResult(refusal.code, refusal.message, refusal.options);
  console.error(
    "Activity request failed",
    route.path,
    cause instanceof ProblemError || cause instanceof HttpError
      ? `${cause.code} is no code of this route`
      : cause instanceof Error
        ? cause.name
        : "unknown error"
  );
  return problemResult("INTERNAL", internalText);
}

export function routeRunner(routes: readonly Route[]): RouteRunner {
  const prepared = routes.map((route): PreparedRoute => {
    // A template whose segment after /api is a parameter also matches paths under /api/v2, where
    // only a v2 route may answer.
    const reachesV2 = isV2Path(route.path) || /^\/api\/\{/.test(route.path);
    if (isV2Route(route) ? !isV2Path(route.path) : reachesV2)
      throw new Error(
        `A route under /api/v2 declares its query keys (defineV2Route), and no other route does: ${route.path}`
      );
    if (!isV2Route(route)) return { route };
    const query = compileQuery(route.query, route.path);
    return { route, query, codes: v2RouteCodes([...(route.problems ?? []), ...query.codes]) };
  });
  const find = routeTable(
    prepared.map((row) => ({ method: row.route.method ?? "GET", path: row.route.path, value: row }))
  );
  return {
    operations: prepared.map((row) =>
      "query" in row
        ? v2Operation({
            method: row.route.method ?? "GET",
            path: row.route.path,
            summary: row.route.summary,
            readsStore: row.route.readsStore,
            holdsWorker: row.route.holdsWorker,
            schema: row.route.schema,
            parameters: row.query.parameters,
            codes: row.codes,
          })
        : legacyOperation(row.route)
    ),
    async run(request, caller, signal) {
      const url = new URL(request.url);
      const found = find(request.method, url.pathname);
      if (!found)
        return isV2Path(url.pathname)
          ? noRoute(request.method, url.pathname)
          : errorResult(404, "not_found", "This request path does not exist.");
      const { value: prepared, params } = found;
      const { route } = prepared;
      const { promise: cancelled, reject } = Promise.withResolvers<never>();
      const abort = () => reject(signal.reason);
      signal.addEventListener("abort", abort, { once: true });
      try {
        signal.throwIfAborted();
        const handled =
          "query" in prepared
            ? prepared.route.handle({
                signal,
                caller,
                params,
                query: prepared.query.decode(url.search),
              })
            : prepared.route.handle({
                request,
                url,
                signal,
                caller,
                selection: legacySelection(prepared.route, url),
                params,
              });
        const handledValue = await Promise.race([handled, cancelled]);
        const deadline = requestDeadlines.get(signal);
        if (deadline && performance.now() >= deadline.at) deadline.controller.abort();
        signal.throwIfAborted();
        if (handledValue instanceof KeptBody) return { status: 200, body: handledValue.body };
        const value = handledValue instanceof Keepable ? handledValue.answer : handledValue;
        const read = asRead(value);
        const parsed = route.schema.safeParse(read);
        if (!parsed.success) {
          console.error(
            "Invalid activity response",
            route.path,
            parsed.error.issues.map(({ path, code }) => ({ path, code }))
          );
          return "query" in prepared
            ? problemResult("INTERNAL", invalidResponseText)
            : errorResult(500, "invalid_response", invalidResponseText);
        }
        const body = JSON.stringify(read === value ? parsed.data : withExact(parsed.data, value));
        if (handledValue instanceof Keepable) handledValue.keep(body);
        return { status: 200, body };
      } catch (cause) {
        if (signal.aborted) return abortedResult(signal);
        return "query" in prepared
          ? v2Refusal(prepared, cause)
          : legacyRefusal(prepared.route, cause);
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
      handle: ({ caller }) => ({ revision, caller }),
    }),
  ]);
  // The v2 document is a route row like the others, so it refuses a query key it does not read
  // and lists itself with its codes (INFRA-2946 R4, R6).
  const index = routeRunner([
    defineV2Route({
      path: v2DocumentPath,
      summary: "Read the OpenAPI document of the /api/v2 routes.",
      query: {},
      schema: v2DocumentSchema,
      handle: () => documentV2,
    }),
  ]);
  const surfaces: readonly RouteRunner[] =
    "run" in routes
      ? [routes]
      : routes.every((route): route is RouteRunner => "run" in route)
        ? routes
        : [routeRunner(routes as readonly Route[])];
  const runners = [preview, index, ...surfaces];
  const find = routeTable(
    runners.flatMap((runner) =>
      runner.operations.map(({ method, path }) => {
        if (!path.startsWith("/api/") || path === "/api/openapi.json") {
          throw new Error(`Invalid or duplicate activity route: ${method} ${path}`);
        }
        return { method, path, value: runner };
      })
    )
  );
  const operations = runners.flatMap((runner) => runner.operations);
  const document = openApi(operations);
  const documentV2 = v2Document(operations);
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
      return answer(
        path,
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
    const runner = find(request.method, path)?.value;
    if (!runner) {
      if (request.method === "GET" && !path.startsWith("/api/") && options.asset) {
        return options.asset(request, path);
      }
      return isV2Path(path)
        ? answer(path, noRoute(request.method, path))
        : respond(errorResult(404, "not_found", "This request path does not exist."));
    }
    using deadline = withRequestDeadline(
      performance.timeOrigin + performance.now() + deadlineMs,
      request.signal
    );
    const result = await runner.run(request, caller, deadline.signal);
    // A read past its deadline gets 503 `busy` and a time to try again, never a bare 504.
    return answer(path, result.status === 504 ? overdueResult() : result);
  }
}
