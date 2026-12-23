import { resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { ZodError } from "zod";
import { RequestError, type Route } from "./routes";
import { createStore, type Store, StoreReadError } from "./store";
import { askRoute } from "./views/ask";
import { discoveryRoutes } from "./views/discovery";
import { fleetRoute } from "./views/fleet";
import { roundsRoute } from "./views/rounds";
import { statusSinceRoute } from "./views/status-since";
import { timelineRoutes } from "./views/timeline";
import { readTree, treeRoutes } from "./views/tree";
import { whenDoneRoute } from "./views/when-done";

const routes: Route[] = [
  ...treeRoutes,
  ...timelineRoutes,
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
    if (url.pathname.startsWith("/api/")) {
      const route = registered.get(`${request.method} ${url.pathname}`);
      try {
        if (!route) throw new RequestError(404, "No such endpoint.");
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
        const headers = { "Cache-Control": "no-store" };
        if (error instanceof RequestError)
          return Response.json({ error: error.message }, { status: error.status, headers });
        if (error instanceof ZodError)
          return Response.json(
            { error: "Invalid issue key or request." },
            { status: 400, headers }
          );
        if (error instanceof StoreReadError)
          return Response.json({ error: error.message }, { status: 502, headers });
        console.error(
          `${route?.path}: unexpected failure`,
          error instanceof Error ? error.name : "UnknownError"
        );
        return Response.json({ error: "Could not load this view." }, { status: 500, headers });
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
    idleTimeout: 45,
    fetch(request, serving) {
      if (new URL(request.url).pathname === "/api/ask") serving.timeout(request, 300);
      return handle(request);
    },
  });
  console.log(`Activity listening on ${server.url}`);
}
