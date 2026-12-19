// The dashboard built at the merge base, served beside the row's own so one row reads both
// against one server: `main`'s bundle, on a loopback port of its own, and every path the Dispatch
// server answers itself relayed to the row's own Dispatch server. A page loaded from here is
// `main`'s page reading this tree's server, so what it draws is what `main` draws of the same
// data, and a row compares the page of this tree with it in the same run
// (e2e/referenced-by-as-main.main-bundle.ts).
//
//   DISPATCH_E2E_MAIN_WEB_DIST=<main's web/dist> DISPATCH_E2E_MAIN_TARGET=<origin> bun e2e/main-bundle.ts
//
// It serves the bundle as the Go router serves its own (packages/envoy/internal/dispatch/routes/
// router.go, `staticHandler`): a file the bundle holds is answered as it is, `/` and every route
// of the app are answered with `index.html`, and a missing asset is a 404, never the document.
// Every path under the server's own roots (`serverRoots` there: `/api`, `/v1`, `/auth`, `/ws`
// and `/healthz`) is relayed through e2e/http-relay.ts, as the preview's proxy and the suite's
// plain-HTTP proxy relay: with the server's own `Host`, which its dev sign-in fence requires, and
// with the page's `Origin` changed to the server's, which a write with a session cookie must
// carry. The session cookie is host-only on 127.0.0.1, so the context the row signed in sends it
// to this port too.
//
// DISPATCH_E2E_MAIN_WEB_DIST names the bundle, absolute or from this package's directory, and is
// checked here, when the rows run: a directory with no `index.html` stops this program before it
// listens. Its Playwright config (e2e/main-bundle.config.ts) does not read the variable, so a
// listing runs with no bundle behind it. Once it serves, it prints
//   main bundle on http://127.0.0.1:<port> for <target> over <dist>
// on stdout, the line its caller reads the port from, and runs until it is stopped.
import { statSync } from "node:fs";
import { basename, extname, join, normalize, resolve } from "node:path";

import {
  forwardedHeaders,
  isWebSocketUpgrade,
  type RelaySocket,
  relayHttp,
  relayWebSocket,
  requestBody,
  upstreamUrl,
} from "./http-relay";

function required(name: string): string {
  const value = process.env[name];
  if (value === undefined || value === "") throw new Error(`${name} must be set`);
  return value;
}

const dist = resolve(required("DISPATCH_E2E_MAIN_WEB_DIST"));
if (statSync(join(dist, "index.html"), { throwIfNoEntry: false })?.isFile() !== true) {
  throw new Error(
    `DISPATCH_E2E_MAIN_WEB_DIST names ${dist}, which holds no index.html: build the dashboard at ` +
      "the merge base (`bun install && bun run build:web` in its packages/dispatch) and name " +
      "that build's web/dist"
  );
}
const target = new URL(required("DISPATCH_E2E_MAIN_TARGET"));

/** The path roots the Dispatch server answers itself (`serverRoots`, routes/router.go). */
const serverRoots = ["/api", "/v1", "/auth", "/ws", "/healthz"];

/** The content types the built SPA holds, as e2e/stub/static-server.ts answers them. A file whose
 *  extension is none of these is answered as bytes. */
const contentTypes: Readonly<Record<string, string>> = {
  ".css": "text/css; charset=utf-8",
  ".html": "text/html; charset=utf-8",
  ".ico": "image/x-icon",
  ".js": "text/javascript; charset=utf-8",
  ".json": "application/json",
  ".map": "application/json",
  ".png": "image/png",
  ".svg": "image/svg+xml",
  ".txt": "text/plain; charset=utf-8",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
};

/** Whether `path`, rooted and clean, is one of `roots` or under one (`isReservedPath`). */
function under(path: string, roots: readonly string[]): boolean {
  return roots.some((root) => path === root || path.startsWith(`${root}/`));
}

/** The file of the bundle `path` names, or undefined where it names none. */
function fileFor(path: string): string | undefined {
  const file = join(dist, path);
  if (!file.startsWith(`${dist}/`)) return undefined;
  return statSync(file, { throwIfNoEntry: false })?.isFile() === true ? file : undefined;
}

/** Whether a path the bundle holds no file for takes the app's own document (`isBrowserRoute`,
 *  routes/router.go): never under `/assets`, always under `/issues` and `/people`, whose ids and
 *  logins hold a dot, and otherwise only where the last segment holds none. */
function takesTheDocument(path: string): boolean {
  if (under(path, ["/assets"])) return false;
  if (under(path, ["/issues"]) || path.startsWith("/people/")) return true;
  return !basename(path).includes(".");
}

/** The bundle's answer to `path`: its file, its document, or a 404. */
function served(path: string): Response {
  const asked = path === "/" ? "/index.html" : path;
  const file = fileFor(asked) ?? (takesTheDocument(asked) ? join(dist, "index.html") : undefined);
  if (file === undefined) {
    return new Response("not found\n", {
      headers: { "content-type": "text/plain; charset=utf-8" },
      status: 404,
    });
  }
  return new Response(Bun.file(file), {
    headers: {
      // The Go router's two: a page is revalidated before it runs, since it names the hashed
      // assets of the build that wrote it, and a hashed asset is kept for a year.
      "cache-control":
        extname(file) === ".html" ? "no-cache" : "public, max-age=31536000, immutable",
      "content-type": contentTypes[extname(file)] ?? "application/octet-stream",
    },
  });
}

const listener = Bun.serve<RelaySocket>({
  hostname: "127.0.0.1",
  // A request the server is slow to answer sends nothing while it waits, and Bun's default 10 s
  // idle timeout would cut it; the browser and the server keep their own deadlines.
  idleTimeout: 0,
  port: 0,
  async fetch(request, server) {
    // A rooted clean path holds no `..`, so every file joined under the bundle stays in it.
    const path = normalize(`/${new URL(request.url).pathname}`);
    if (!under(path, serverRoots)) return served(path);
    const websocket = isWebSocketUpgrade(request);
    const url = upstreamUrl(request, target, websocket);
    // The upstream sees the target's own Host (the fetch, or the socket, sets it from the URL).
    const headers = forwardedHeaders(request.headers, websocket);
    if (headers.get("origin") === browserOrigin) headers.set("origin", target.origin);
    if (websocket) {
      const upgraded = server.upgrade(request, {
        data: { headers: Object.fromEntries(headers), pending: [], url: url.href },
      });
      return upgraded ? undefined : new Response("WebSocket upgrade failed", { status: 400 });
    }
    return relayHttp(request, url, headers, await requestBody(request));
  },
  websocket: relayWebSocket(),
});

// Set before any request can arrive: a handler runs on a later turn of the event loop.
const browserOrigin = listener.url.origin;
console.log(`main bundle on ${browserOrigin} for ${target.origin} over ${dist}`);
