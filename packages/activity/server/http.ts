import { z } from "zod";
import type { Selection } from "../shared/contract";
import { errorSchema, SelectionError, selectionFrom } from "../shared/contract";

export const callerHeader = "Tailscale-User-Login";
const jsonHeaders = { "Cache-Control": "no-store", "X-Content-Type-Options": "nosniff" };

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
  handle: (context: RouteContext) => T | Promise<T>;
  summary?: string;
  parameters?: readonly Parameter[];
};

export function defineRoute<T>(route: Route<T>): Route<T> {
  return route;
}

export class HttpError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string
  ) {
    super(message);
  }
}

function error(status: number, code: string, message: string): Response {
  return Response.json(errorSchema.parse({ error: { code, message } }), {
    status,
    headers: jsonHeaders,
  });
}

const selectionParameters = [
  { name: "root", description: "The first root issue key." },
  {
    name: "related",
    description: "Additional root issue keys. Repeat this parameter for each key.",
  },
  { name: "project", description: "A project key. Do not combine it with root or scope." },
  {
    name: "scope",
    description: "Set to all to select all projects. This is the default if no scope is set.",
  },
  { name: "hours", description: "A rolling window of 24 or 168 hours. The default is 24." },
  { name: "from", description: "The inclusive start time in UTC. Supply to as well." },
  { name: "to", description: "The exclusive end time in UTC. Supply from as well." },
];

function openApi(routes: readonly Route[]) {
  const content = (schema: z.ZodType) => ({
    "application/json": { schema: z.toJSONSchema(schema, { target: "draft-2020-12" }) },
  });
  const failure = (description: string) => ({ description, content: content(errorSchema) });
  const genericFailures = {
    400: failure("Invalid input"),
    401: failure("No caller identity"),
    404: failure("Not found"),
    409: failure("The selected generation changed"),
    416: failure("Window unavailable"),
    500: failure("Internal error"),
    503: failure("No usable data"),
    504: failure("Request deadline reached"),
  };
  const paths: Record<string, Record<string, unknown>> = {};
  for (const route of routes) {
    const operations = paths[route.path] ?? {};
    paths[route.path] = operations;
    operations[(route.method ?? "GET").toLowerCase()] = {
      ...(route.summary ? { summary: route.summary } : {}),
      parameters: [
        ...(route.path === "/api/preview" ? [] : selectionParameters),
        ...(route.parameters ?? []),
      ].map((parameter: Parameter) => ({
        ...parameter,
        in: "query",
        schema:
          parameter.name === "related"
            ? { type: "array", items: { type: "string" } }
            : { type: "string" },
        ...(parameter.name === "related" ? { style: "form", explode: true } : {}),
      })),
      responses: {
        200: { description: "Success", content: content(route.schema) },
        ...genericFailures,
      },
    };
  }
  return { openapi: "3.1.0", info: { title: "Legion Activity API", version: "1" }, paths };
}

export type HandlerOptions = {
  deadlineMs?: number;
  asset?: (request: Request, path: string) => Response | Promise<Response>;
  revision?: string;
};

export function createHandler(routes: readonly Route[], options: HandlerOptions = {}) {
  const preview = defineRoute({
    path: "/api/preview",
    summary: "Read the packaged revision and authenticated caller.",
    schema: z.strictObject({ revision: z.string().min(1), caller: z.string().min(1) }),
    handle: ({ caller }) => ({ revision: options.revision ?? "unversioned", caller }),
  });
  const registered = [preview, ...routes];
  const byAddress = new Map<string, Route>();
  for (const route of registered) {
    const address = `${route.method ?? "GET"} ${route.path}`;
    if (
      !route.path.startsWith("/api/") ||
      byAddress.has(address) ||
      route.path === "/api/openapi.json"
    ) {
      throw new Error(`Invalid or duplicate activity route: ${address}`);
    }
    byAddress.set(address, route);
  }
  const document = openApi(registered);
  const deadlineMs = options.deadlineMs ?? 4_000;
  return async (request: Request): Promise<Response> => {
    const caller = request.headers.get(callerHeader)?.trim();
    if (!caller || caller.includes(",")) {
      return error(401, "identity_required", "Sign in on the private network to use Activity.");
    }
    const url = new URL(request.url);
    const path = url.pathname;
    if (request.method === "GET" && path === "/api/openapi.json") {
      return Response.json(document, { headers: jsonHeaders });
    }
    const route = byAddress.get(`${request.method} ${path}`);
    if (!route) {
      if (request.method === "GET" && !path.startsWith("/api/") && options.asset) {
        return options.asset(request, path);
      }
      return error(404, "not_found", "This request path does not exist.");
    }

    const timer = new AbortController();
    const deadline = performance.now() + deadlineMs;
    const handlerDeadline = setTimeout(() => timer.abort(), deadlineMs);
    const signal = AbortSignal.any([timer.signal, request.signal]);
    const { promise: cancelled, reject } = Promise.withResolvers<never>();
    const abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, { once: true });
    try {
      signal.throwIfAborted();
      const selection = selectionFrom(url.searchParams);
      const value = await Promise.race([
        route.handle({ request, url, signal, caller, selection }),
        cancelled,
      ]);
      if (performance.now() >= deadline) timer.abort();
      signal.throwIfAborted();
      const parsed = route.schema.safeParse(value);
      if (!parsed.success) {
        console.error(
          "Invalid activity response",
          route.path,
          parsed.error.issues.map(({ path, code }) => ({ path, code }))
        );
        return error(500, "invalid_response", "The service returned data in an invalid format.");
      }
      return Response.json(parsed.data, { headers: jsonHeaders });
    } catch (cause) {
      if (timer.signal.aborted)
        return error(504, "deadline", "The activity request took too long.");
      if (request.signal.aborted)
        return error(499, "cancelled", "The caller cancelled the request.");
      if (cause instanceof HttpError) return error(cause.status, cause.code, cause.message);
      if (cause instanceof SelectionError) return error(400, "invalid_selection", cause.message);
      console.error(
        "Activity request failed",
        route.path,
        cause instanceof Error ? cause.name : "unknown error"
      );
      return error(500, "internal_error", "The service could not complete the request.");
    } finally {
      clearTimeout(handlerDeadline);
      signal.removeEventListener("abort", abort);
    }
  };
}
