import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { ZodError } from "zod";
import { ApiValidationError, apiContracts, bindQuery } from "./api-input";
import { apiProblem } from "./api-problem";
import { openApi, referencePage } from "./api-reference";
import { RequestError, type Route } from "./routes";
import { createStore, type Store, StoreReadError } from "./store";
import { askRoute } from "./views/ask";
import { discoveryRoutes } from "./views/discovery";
import { fleetRoute } from "./views/fleet";
import { roundsRoute } from "./views/rounds";
import { sessionsByIssueRoute } from "./views/sessions-by-issue";
import { statusSinceRoute } from "./views/status-since";
import { timelineRoutes } from "./views/timeline";
import { readTree, treeRoutes } from "./views/tree";
import { whenDoneRoute } from "./views/when-done";

const routes: Route[] = [
  ...treeRoutes,
  ...timelineRoutes,
  sessionsByIssueRoute,
  statusSinceRoute,
  roundsRoute,
  whenDoneRoute,
  askRoute,
  ...discoveryRoutes,
  fleetRoute,
];
const registered = new Map(routes.map((route) => [`${route.method} ${route.path}`, route]));
const dist = process.env.ACTIVITY_WEB_DIR
  ? pathToFileURL(`${resolve(process.env.ACTIVITY_WEB_DIR)}/`)
  : new URL("../web/dist/", import.meta.url);

export function createHandler(store: Store) {
  return async (request: Request): Promise<Response> => {
    const url = new URL(request.url);
    if (url.pathname === "/api" || url.pathname === "/api/") {
      if (request.method !== "GET" && request.method !== "HEAD")
        return apiProblem(405, "routing", "Use GET to read the API reference.");
      return new Response(request.method === "HEAD" ? null : referencePage(), {
        headers: { "Content-Type": "text/html; charset=utf-8", "Cache-Control": "no-store" },
      });
    }
    if (url.pathname === "/api/openapi.json") {
      if (request.method !== "GET")
        return apiProblem(405, "routing", "Use GET to read the OpenAPI description.");
      return Response.json(openApi, { headers: { "Cache-Control": "no-store" } });
    }
    if (url.pathname.startsWith("/api/")) {
      const route = registered.get(`${request.method} ${url.pathname}`);
      const contract = apiContracts[url.pathname];
      try {
        if (!route)
          throw new RequestError(
            contract ? 405 : 404,
            contract
              ? `Use ${contract.method} for this endpoint.`
              : "No such endpoint. See /api for available reads."
          );
        if (!contract)
          throw new RequestError(500, "No API contract is registered for this endpoint.");
        bindQuery(contract, url);
        if (
          request.method === "POST" &&
          request.headers.has("origin") &&
          request.headers.get("origin") !== (process.env.ACTIVITY_ORIGIN ?? url.origin)
        ) {
          throw new RequestError(403, "Use the same origin to send this request.");
        }
        const result = await route.handle({ request, url, store, tree: readTree });
        const headers = new Headers(result.headers);
        headers.set("Cache-Control", "no-store");
        return new Response(result.body, { status: result.status, headers });
      } catch (error) {
        if (error instanceof ApiValidationError)
          return apiProblem(error.status, error.stage, error.message, { issues: error.issues });
        if (error instanceof RequestError)
          return apiProblem(error.status, error.stage, error.message);
        if (error instanceof ZodError)
          return apiProblem(
            400,
            "validation",
            error.issues
              .map(({ path, message }) => `${path.join(".") || "request"}: ${message}`)
              .join(" ")
          );
        if (error instanceof StoreReadError)
          return apiProblem(502, "store", error.message, { operation: error.operation });
        console.error(
          `${request.method} ${url.pathname}: ${error instanceof Error ? error.name : "unexpected failure"}`
        );
        return apiProblem(500, "server", "Activity could not load this view.");
      }
    }
    if (request.method !== "GET" && request.method !== "HEAD")
      return new Response(null, { status: 405 });
    const asset = /^\/assets\/[\w.-]+$/.test(url.pathname);
    const file = Bun.file(new URL(asset ? url.pathname.slice(1) : "index.html", dist));
    if (!(await file.exists()))
      return new Response(asset ? "Asset not found." : "Build the web app with bun run build.", {
        status: asset ? 404 : 503,
      });
    return new Response(request.method === "HEAD" ? null : file, {
      headers: {
        "Content-Type": file.type,
        "X-Content-Type-Options": "nosniff",
        "Cache-Control": asset ? "public, max-age=31536000, immutable" : "no-cache",
      },
    });
  };
}

if (import.meta.main) {
  const handle = createHandler(createStore());
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: Number(process.env.ACTIVITY_PORT ?? 8788),
    idleTimeout: 0,
    fetch: handle,
  });
  console.log(`Activity listening on ${server.url}`);
}
